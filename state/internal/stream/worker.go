package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/goldenroute/state/internal/api"
	"github.com/goldenroute/state/internal/bed"
	"github.com/goldenroute/state/internal/noshow"
	"github.com/redis/go-redis/v9"
)

// Worker 는 토픽 레코드 하나를 처리한다. Kafka 와 무관한 순수 처리부라 단위 테스트가 쉽다.
//
// 이송 트랙(경로·최초 ETA·이탈 횟수)은 Redis 에 둔다. telemetry.gps 와 dispatch.events 는
// 파티션 수가 달라 같은 구급차의 레코드가 다른 인스턴스로 갈 수 있기 때문이다.
type Worker struct {
	Store    *bed.Store
	Redis    redis.UniversalClient
	Policy   noshow.Policy
	Sink     api.Sink
	Log      *slog.Logger
	TrackTTL time.Duration
}

type track struct {
	ReservationID  string         `json:"reservationId"`
	HospitalID     string         `json:"hospitalId"`
	Hospital       noshow.Point   `json:"hospital"`
	Route          []noshow.Point `json:"route"`
	InitialETAms   int64          `json:"initialEtaMs"`
	ReservedAt     int64          `json:"reservedAtMs"`
	DeviationCount int            `json:"deviationCount"`
}

func trackKey(ambulanceID string) string { return "gr:track:" + ambulanceID }

// Handle 은 토픽 이름으로 레코드를 나눠 처리한다.
func (w *Worker) Handle(ctx context.Context, topic string, value []byte) error {
	switch topic {
	case TopicHospital:
		var e HospitalStatus
		if err := json.Unmarshal(value, &e); err != nil {
			return poison(err)
		}
		if e.Name != "" {
			if err := w.Store.SetInfo(ctx, e.HospitalID, e.Name, e.Lat, e.Lng); err != nil {
				return err
			}
		}
		if e.AvailableBeds != nil {
			res, err := w.Store.SetAvailable(ctx, e.HospitalID, *e.AvailableBeds)
			if err != nil {
				return err
			}
			w.Sink.Publish(ctx, res.Transitions)
			return nil
		}
		return w.Store.SetCapacity(ctx, e.HospitalID, e.Capacity)
	case TopicDispatch:
		var e Dispatch
		if err := json.Unmarshal(value, &e); err != nil {
			return poison(err)
		}
		return w.HandleDispatch(ctx, e)
	case TopicTelemetry:
		var e Telemetry
		if err := json.Unmarshal(value, &e); err != nil {
			return poison(err)
		}
		return w.HandleTelemetry(ctx, e)
	}
	return nil
}

// ErrPoison 은 다시 시도해도 소용없는 레코드(깨진 JSON 등)다. 소비자는 건너뛴다.
var ErrPoison = errors.New("poison record")

func poison(err error) error { return fmt.Errorf("%w: %v", ErrPoison, err) }

func (w *Worker) HandleDispatch(ctx context.Context, e Dispatch) error {
	switch e.Type {
	case "assign":
		res, err := w.Store.Reserve(ctx, bed.ReserveRequest{
			HospitalID: e.HospitalID, ReservationID: e.ReservationID, AmbulanceID: e.AmbulanceID,
			KTAS: e.KTAS, ETA: time.Duration(e.ETASeconds) * time.Second, Enqueue: true,
		})
		if err != nil {
			return err
		}
		w.Sink.Publish(ctx, res.Transitions)
		if res.State == bed.Full {
			return nil // 엔진이 bed.events 를 보고 차순위로 재배차한다
		}
		route := make([]noshow.Point, len(e.Route))
		for i, p := range e.Route {
			route[i] = noshow.Point{Lat: p[0], Lng: p[1]}
		}
		return w.saveTrack(ctx, e.AmbulanceID, track{
			ReservationID: e.ReservationID, HospitalID: e.HospitalID,
			Hospital: noshow.Point{Lat: e.HospitalLat, Lng: e.HospitalLng}, Route: route,
			InitialETAms: int64(e.ETASeconds) * 1000, ReservedAt: e.At,
		})
	case "cancel":
		reason := e.Reason
		if reason == "" {
			reason = "cancel"
		}
		res, err := w.Store.Release(ctx, e.HospitalID, e.ReservationID, reason)
		if err != nil {
			return err
		}
		w.Sink.Publish(ctx, res.Transitions)
		return w.Redis.Del(ctx, trackKey(e.AmbulanceID)).Err()
	case "handover", "discharge":
		var res bed.Result
		var err error
		if e.Type == "handover" {
			res, err = w.Store.Handover(ctx, e.HospitalID, e.ReservationID)
		} else {
			res, err = w.Store.Discharge(ctx, e.HospitalID, e.ReservationID)
		}
		if err != nil {
			return err
		}
		w.Sink.Publish(ctx, res.Transitions)
		return nil
	}
	return poison(fmt.Errorf("unknown dispatch type %q", e.Type))
}

func (w *Worker) HandleTelemetry(ctx context.Context, e Telemetry) error {
	raw, err := w.Redis.Get(ctx, trackKey(e.AmbulanceID)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil // 이송 중이 아닌 구급차(대기·복귀)
	}
	if err != nil {
		return err
	}
	var t track
	if err := json.Unmarshal(raw, &t); err != nil {
		return poison(err)
	}

	nt := noshow.Track{
		Hospital:       t.Hospital,
		Route:          t.Route,
		InitialETA:     time.Duration(t.InitialETAms) * time.Millisecond,
		Elapsed:        time.Duration(e.At-t.ReservedAt) * time.Millisecond,
		CurrentETA:     time.Duration(e.ETASeconds) * time.Second,
		DeviationCount: t.DeviationCount,
	}
	action := w.Policy.Evaluate(&nt, noshow.Point{Lat: e.Lat, Lng: e.Lng})

	var res bed.Result
	done := false
	switch action {
	case noshow.Confirm:
		res, err = w.Store.Confirm(ctx, t.HospitalID, t.ReservationID)
		done = err == nil && res.OK
	case noshow.ReleaseDeviation, noshow.ReleaseETADelay:
		res, err = w.Store.Release(ctx, t.HospitalID, t.ReservationID, action.String())
		done = err == nil
	case noshow.Refresh:
		res, err = w.Store.RefreshETA(ctx, t.HospitalID, t.ReservationID, nt.CurrentETA)
	}
	if err != nil {
		return err
	}
	w.Sink.Publish(ctx, res.Transitions)

	if done {
		return w.Redis.Del(ctx, trackKey(e.AmbulanceID)).Err()
	}
	if nt.DeviationCount != t.DeviationCount {
		t.DeviationCount = nt.DeviationCount
		return w.saveTrack(ctx, e.AmbulanceID, t)
	}
	return nil
}

func (w *Worker) saveTrack(ctx context.Context, ambulanceID string, t track) error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	ttl := w.TrackTTL
	if ttl == 0 {
		ttl = 2 * time.Hour
	}
	return w.Redis.Set(ctx, trackKey(ambulanceID), b, ttl).Err()
}
