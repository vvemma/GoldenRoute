package stream

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/goldenroute/state/internal/bed"
	"github.com/goldenroute/state/internal/noshow"
	"github.com/redis/go-redis/v9"
)

type captureSink struct{ got []bed.Transition }

func (c *captureSink) Publish(_ context.Context, ts []bed.Transition) { c.got = append(c.got, ts...) }

func (c *captureSink) take() []bed.Transition {
	out := c.got
	c.got = nil
	return out
}

var (
	snuh  = [2]float64{37.5796, 126.9990}
	route = [][2]float64{{37.5547, 126.9707}, {37.5652, 126.9850}, snuh}
	t0    = time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
)

func setup(t *testing.T) (*Worker, *captureSink) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	store, err := bed.NewStore(rdb)
	if err != nil {
		t.Fatal(err)
	}
	store.Now = func() time.Time { return t0 }
	sink := &captureSink{}
	w := &Worker{Store: store, Redis: rdb, Policy: noshow.DefaultPolicy(), Sink: sink, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return w, sink
}

func send(t *testing.T, w *Worker, topic string, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	if err := w.Handle(context.Background(), topic, b); err != nil {
		t.Fatal(err)
	}
}

func assign(amb, resv string, ktas int) Dispatch {
	return Dispatch{Type: "assign", ReservationID: resv, AmbulanceID: amb, HospitalID: "SNUH",
		HospitalLat: snuh[0], HospitalLng: snuh[1], KTAS: ktas, ETASeconds: 720, Route: route, At: t0.UnixMilli()}
}

func gps(amb string, lat, lng float64, eta int, after time.Duration) Telemetry {
	return Telemetry{AmbulanceID: amb, Lat: lat, Lng: lng, ETASeconds: eta, At: t0.Add(after).UnixMilli()}
}

func states(ts []bed.Transition) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.ReservationID+":"+t.To+"("+t.Reason+")")
	}
	return out
}

func expect(t *testing.T, got []bed.Transition, want ...string) {
	t.Helper()
	g := states(got)
	if len(g) != len(want) {
		t.Fatalf("transitions = %v, want %v", g, want)
	}
	for i := range want {
		if g[i] != want[i] {
			t.Fatalf("transitions = %v, want %v", g, want)
		}
	}
}

// 경로 이탈 3회 → 선점 해제 → 대기열 구급차가 같은 호출에서 승계
func TestDeviationReleasesAndPromotes(t *testing.T) {
	w, sink := setup(t)
	send(t, w, TopicHospital, HospitalStatus{HospitalID: "SNUH", Capacity: 1})
	send(t, w, TopicDispatch, assign("A1", "r1", 3))
	send(t, w, TopicDispatch, assign("A2", "r2", 2))
	expect(t, sink.take(), "r1:SOFT_LOCKED(reserved)", "r2:QUEUED(full)")

	send(t, w, TopicTelemetry, gps("A1", 37.5652, 126.9850, 600, time.Minute)) // 경로 위
	expect(t, sink.take())

	for i := 0; i < 2; i++ {
		send(t, w, TopicTelemetry, gps("A1", 37.53, 126.93, 600, 2*time.Minute))
	}
	expect(t, sink.take()) // 유예 중
	send(t, w, TopicTelemetry, gps("A1", 37.53, 126.93, 600, 2*time.Minute))
	expect(t, sink.take(), "r1:RELEASED(route_deviation)", "r2:SOFT_LOCKED(promoted)")

	// 해제된 구급차의 이후 텔레메트리는 무시
	send(t, w, TopicTelemetry, gps("A1", 37.53, 126.93, 600, 3*time.Minute))
	expect(t, sink.take())

	// A2 가 병원 1km 안으로 → 확정
	send(t, w, TopicTelemetry, gps("A2", 37.5750, 126.9990, 60, 10*time.Minute))
	expect(t, sink.take(), "r2:HARD_LOCKED(geofence)")

	send(t, w, TopicDispatch, Dispatch{Type: "handover", ReservationID: "r2", AmbulanceID: "A2", HospitalID: "SNUH"})
	send(t, w, TopicDispatch, Dispatch{Type: "discharge", ReservationID: "r2", AmbulanceID: "A2", HospitalID: "SNUH"})
	expect(t, sink.take(), "r2:OCCUPIED(handover)", "r2:COMPLETED(discharge)")
}

func TestHospitalInfoSnapshot(t *testing.T) {
	w, _ := setup(t)
	send(t, w, TopicHospital, HospitalStatus{HospitalID: "SNUH", Capacity: 3, Name: "서울대병원", Lat: snuh[0], Lng: snuh[1]})
	send(t, w, TopicDispatch, assign("A1", "r1", 3))
	snaps, err := w.Store.Snapshots(context.Background())
	if err != nil || len(snaps) != 1 {
		t.Fatalf("snapshots = %v, %v", snaps, err)
	}
	s := snaps[0]
	if s.Name != "서울대병원" || s.Lat != snuh[0] || s.Capacity != 3 || s.Soft != 1 || s.Available != 2 {
		t.Fatalf("snapshot = %+v", s)
	}
}

func TestETADelayReleases(t *testing.T) {
	w, sink := setup(t)
	send(t, w, TopicHospital, HospitalStatus{HospitalID: "SNUH", Capacity: 2})
	send(t, w, TopicDispatch, assign("A1", "r1", 3))
	sink.take()

	// 6분 경과, 남은 ETA 16분 → 도착 예상이 12분 → 22분으로 10분 지연
	send(t, w, TopicTelemetry, gps("A1", 37.5652, 126.9850, 960, 6*time.Minute))
	expect(t, sink.take(), "r1:RELEASED(eta_delay)")
}

func TestCancelFromTerminal(t *testing.T) {
	w, sink := setup(t)
	send(t, w, TopicHospital, HospitalStatus{HospitalID: "SNUH", Capacity: 1})
	send(t, w, TopicDispatch, assign("A1", "r1", 3))
	sink.take()
	send(t, w, TopicDispatch, Dispatch{Type: "cancel", ReservationID: "r1", AmbulanceID: "A1", HospitalID: "SNUH", Reason: "reroute"})
	expect(t, sink.take(), "r1:RELEASED(reroute)")

	// 같은 취소가 다시 와도(at-least-once 재전달) 아무 일도 없다
	send(t, w, TopicDispatch, Dispatch{Type: "cancel", ReservationID: "r1", AmbulanceID: "A1", HospitalID: "SNUH"})
	expect(t, sink.take())
}

func TestRedeliveredAssignIsIdempotent(t *testing.T) {
	w, sink := setup(t)
	send(t, w, TopicHospital, HospitalStatus{HospitalID: "SNUH", Capacity: 1})
	send(t, w, TopicDispatch, assign("A1", "r1", 3))
	send(t, w, TopicDispatch, assign("A1", "r1", 3))
	expect(t, sink.take(), "r1:SOFT_LOCKED(reserved)")
}

func TestPoisonRecord(t *testing.T) {
	w, _ := setup(t)
	if err := w.Handle(context.Background(), TopicTelemetry, []byte("{not json")); err == nil {
		t.Fatal("expected poison error")
	}
}
