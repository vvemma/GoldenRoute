// fleetsim: 관제 화면용 실시간 부하 생성기.
//
// 엔진·구급차 단말·병원 HIS 역할을 한꺼번에 흉내 내며 실제 토픽에 쓴다.
//   - 사고 발생(포아송) → stated 의 /hospitals 현황으로 병원 선택 → dispatch.events(assign)
//   - 구급차마다 1초 간격 telemetry.gps
//   - 일부는 경로 이탈·정체(ETA 지연)·단말 취소 → stated 가 노쇼로 해제
//   - 도착하면 인계(handover), 시간이 지나면 퇴실(discharge)
//   - 도착했는데 병상이 없으면(대기열에 남은 채) 재이송으로 집계하고 취소
//
// bed.events 를 읽어 자기 예약의 상태를 따라간다(해제되면 그 구급차는 복귀).
//
//	KAFKA_BROKERS  (기본 localhost:19092)
//	STATED_URL     (기본 http://localhost:8080)
//	SPEEDUP        시뮬레이션 배속 (기본 6)
//	RATE_PER_MIN   시뮬레이션 1분당 사고 수 (기본 1.2)
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/goldenroute/state/internal/bed"
	"github.com/goldenroute/state/internal/noshow"
	"github.com/goldenroute/state/internal/stream"
	"github.com/twmb/franz-go/pkg/kgo"
)

type hospital struct {
	ID, Name string
	Lat, Lng float64
	Capacity int
}

// 주요 권역·지역 응급의료센터(좌표는 데모용 근사치, 병상 수는 가정값)
var hospitals = []hospital{
	{"snuh", "서울대병원", 37.5796, 126.9990, 8},
	{"sev", "세브란스", 37.5622, 126.9408, 8},
	{"amc", "서울아산", 37.5267, 127.1080, 10},
	{"smc", "삼성서울", 37.4881, 127.0856, 8},
	{"cmc", "서울성모", 37.5016, 127.0050, 7},
	{"kuah", "고대안암", 37.5871, 127.0265, 5},
	{"kbsmc", "강북삼성", 37.5683, 126.9677, 4},
	{"hyumc", "한양대", 37.5596, 127.0447, 5},
	{"eumc", "이대목동", 37.5363, 126.8863, 4},
	{"brmc", "보라매", 37.4932, 126.9244, 5},
}

type ambulance struct {
	id, resv string
	h        hospital
	origin   noshow.Point
	pos      noshow.Point
	dist     float64 // 출발지 → 병원 직선거리(m)
	done     float64 // 달린 거리(m)
	speed    float64 // m/s (시뮬레이션 시간)
	ktas     int
	state    string // bed 상태: QUEUED, SOFT_LOCKED, HARD_LOCKED, OCCUPIED
	deviate  float64
	jam      float64
	dischAt  float64
}

type sim struct {
	mu        sync.Mutex
	ambs      map[string]*ambulance // resv → ambulance
	prod      *kgo.Client
	stated    string
	clock     float64 // 시뮬레이션 초
	start     time.Time
	seq       int
	run       string
	log       *slog.Logger
	redirects int
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	brokers := strings.Split(env("KAFKA_BROKERS", "localhost:19092"), ",")
	speedup := envFloat("SPEEDUP", 6)
	rate := envFloat("RATE_PER_MIN", 1.2)

	prod, err := stream.NewProducerClient(brokers)
	must(err)
	defer prod.Close()
	s := &sim{ambs: map[string]*ambulance{}, prod: prod, stated: env("STATED_URL", "http://localhost:8080"),
		start: time.Now(), run: fmt.Sprintf("F%d", time.Now().Unix()%100000), log: log}

	for _, h := range hospitals {
		s.send(ctx, stream.TopicHospital, h.ID, stream.HospitalStatus{HospitalID: h.ID, Capacity: h.Capacity, Name: h.Name, Lat: h.Lat, Lng: h.Lng, At: s.nowMs()})
	}

	cons, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(stream.TopicBed),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()))
	must(err)
	defer cons.Close()
	go s.follow(ctx, cons)

	log.Info("fleetsim started", "run", s.run, "speedup", speedup, "ratePerMin", rate)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	report := time.NewTicker(30 * time.Second)
	defer report.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-report.C:
			s.mu.Lock()
			log.Info("fleet", "active", len(s.ambs), "redirects", s.redirects, "simMinutes", int(s.clock/60))
			s.mu.Unlock()
		case <-tick.C:
			dt := speedup
			s.mu.Lock()
			s.clock += dt
			s.mu.Unlock()
			if rand.Float64() < 1-math.Exp(-rate/60*dt) {
				s.incident(ctx)
			}
			s.step(ctx, dt)
		}
	}
}

func (s *sim) nowMs() int64 { return s.start.UnixMilli() + int64(s.clock*1000) }

// incident 는 사고를 만들고 병원을 골라 배차한다. 비용 = 주행 시간 + 혼잡 가중 + 만석 벌점.
func (s *sim) incident(ctx context.Context) {
	snaps, err := s.snapshots(ctx)
	if err != nil {
		s.log.Warn("snapshots", "err", err)
		return
	}
	avail := map[string]bed.Snapshot{}
	for _, sn := range snaps {
		avail[sn.ID] = sn
	}
	origin := noshow.Point{Lat: 37.47 + rand.Float64()*0.14, Lng: 126.86 + rand.Float64()*0.25}
	ktas := 1 + rand.IntN(5)
	speed := (35 + rand.Float64()*15) / 3.6

	best, bestCost := hospitals[0], math.Inf(1)
	for _, h := range hospitals {
		sn := avail[h.ID]
		drive := noshow.Haversine(origin, noshow.Point{Lat: h.Lat, Lng: h.Lng}) / speed
		cost := drive
		if sn.Capacity > 0 {
			load := float64(sn.Hard+sn.Occupied) / float64(sn.Capacity)
			if ktas > 1 {
				cost += load * 900 * float64(ktas) / 5
			}
			if sn.Available <= 0 {
				cost += 1800 + float64(sn.Queued)*600
			}
		}
		if cost < bestCost {
			best, bestCost = h, cost
		}
	}

	s.mu.Lock()
	s.seq++
	a := &ambulance{
		id: fmt.Sprintf("%s-A%d", s.run, s.seq), resv: fmt.Sprintf("%s-R%d", s.run, s.seq), h: best,
		origin: origin, pos: origin, speed: speed, ktas: ktas, state: "DISPATCHED",
		dist: noshow.Haversine(origin, noshow.Point{Lat: best.Lat, Lng: best.Lng}),
	}
	switch r := rand.Float64(); {
	case r < 0.04:
		a.deviate = 0.2 + rand.Float64()*0.4 // 이 지점부터 옆길로 샌다
	case r < 0.08:
		a.jam = 0.2 + rand.Float64()*0.3 // 이 지점부터 정체로 25% 속도
	}
	s.ambs[a.resv] = a
	s.mu.Unlock()

	route := make([][2]float64, 11)
	for i := range route {
		f := float64(i) / 10
		route[i] = [2]float64{origin.Lat + (best.Lat-origin.Lat)*f, origin.Lng + (best.Lng-origin.Lng)*f}
	}
	s.send(ctx, stream.TopicDispatch, a.id, stream.Dispatch{Type: "assign", IncidentID: a.resv, ReservationID: a.resv,
		AmbulanceID: a.id, HospitalID: best.ID, HospitalLat: best.Lat, HospitalLng: best.Lng, KTAS: ktas,
		ETASeconds: int(a.dist / speed), Route: route, At: s.nowMs()})
}

func (s *sim) step(ctx context.Context, dt float64) {
	var recs []*kgo.Record
	var later []func()
	s.mu.Lock()
	for resv, a := range s.ambs {
		switch a.state {
		case "OCCUPIED":
			if s.clock >= a.dischAt {
				d := stream.Dispatch{Type: "discharge", ReservationID: resv, AmbulanceID: a.id, HospitalID: a.h.ID, At: s.nowMs()}
				later = append(later, func() { s.send(ctx, stream.TopicDispatch, d.AmbulanceID, d) })
				delete(s.ambs, resv)
			}
			continue
		case "DISPATCHED":
			continue // stated 가 선점 결과를 내기 전
		}

		// 이송 중 단말 취소: 시뮬레이션 1분당 1%
		if rand.Float64() < 1-math.Exp(-0.01/60*dt) {
			d := stream.Dispatch{Type: "cancel", ReservationID: resv, AmbulanceID: a.id, HospitalID: a.h.ID, Reason: "cancel", At: s.nowMs()}
			later = append(later, func() { s.send(ctx, stream.TopicDispatch, d.AmbulanceID, d) })
			delete(s.ambs, resv)
			continue
		}

		speed := a.speed
		if a.jam > 0 && a.done/a.dist > a.jam {
			speed *= 0.25
		}
		a.done = math.Min(a.dist, a.done+speed*dt)
		f := a.done / a.dist
		a.pos = noshow.Point{Lat: a.origin.Lat + (a.h.Lat-a.origin.Lat)*f, Lng: a.origin.Lng + (a.h.Lng-a.origin.Lng)*f}
		if a.deviate > 0 && f > a.deviate {
			off := (f - a.deviate) * a.dist * 0.8 / 111_195 // 경로에 수직으로 벗어남
			a.pos.Lat += off * (a.h.Lng - a.origin.Lng) / math.Hypot(a.h.Lat-a.origin.Lat, a.h.Lng-a.origin.Lng)
			a.pos.Lng -= off * (a.h.Lat - a.origin.Lat) / math.Hypot(a.h.Lat-a.origin.Lat, a.h.Lng-a.origin.Lng)
			a.done -= speed * dt * 0.7 // 병원 쪽으로는 거의 못 간다
		}

		if f >= 1 {
			if a.state == "HARD_LOCKED" {
				d := stream.Dispatch{Type: "handover", ReservationID: resv, AmbulanceID: a.id, HospitalID: a.h.ID, At: s.nowMs()}
				later = append(later, func() { s.send(ctx, stream.TopicDispatch, d.AmbulanceID, d) })
				a.state = "OCCUPIED"
				a.dischAt = s.clock + 1200 + rand.Float64()*2400
			} else {
				// 도착했는데 병상이 없다(대기열) → 재이송
				s.redirects++
				d := stream.Dispatch{Type: "cancel", ReservationID: resv, AmbulanceID: a.id, HospitalID: a.h.ID, Reason: "no_bed_on_arrival", At: s.nowMs()}
				later = append(later, func() { s.send(ctx, stream.TopicDispatch, d.AmbulanceID, d) })
				delete(s.ambs, resv)
			}
			continue
		}
		eta := int((a.dist - a.done) / speed)
		b, _ := json.Marshal(stream.Telemetry{AmbulanceID: a.id, Lat: a.pos.Lat, Lng: a.pos.Lng, ETASeconds: eta, At: s.nowMs()})
		recs = append(recs, &kgo.Record{Topic: stream.TopicTelemetry, Key: []byte(a.id), Value: b})
	}
	s.mu.Unlock()

	if len(recs) > 0 {
		if err := s.prod.ProduceSync(ctx, recs...).FirstErr(); err != nil && ctx.Err() == nil {
			s.log.Warn("telemetry", "err", err)
		}
	}
	for _, f := range later {
		f()
	}
}

// follow 는 bed.events 로 자기 예약의 상태를 따라간다.
func (s *sim) follow(ctx context.Context, cl *kgo.Client) {
	for {
		f := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			return
		}
		f.EachRecord(func(r *kgo.Record) {
			var t bed.Transition
			if json.Unmarshal(r.Value, &t) != nil || !strings.HasPrefix(t.ReservationID, s.run+"-") {
				return
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			a, ok := s.ambs[t.ReservationID]
			if !ok {
				return
			}
			switch t.To {
			case bed.Released, bed.Completed:
				delete(s.ambs, t.ReservationID)
			case bed.Queued, bed.SoftLocked, bed.HardLocked:
				if a.state != "OCCUPIED" {
					a.state = t.To
				}
			}
		})
	}
}

func (s *sim) snapshots(ctx context.Context) ([]bed.Snapshot, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, s.stated+"/hospitals", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out []bed.Snapshot
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

func (s *sim) send(ctx context.Context, topic, key string, v any) {
	b, _ := json.Marshal(v)
	if err := s.prod.ProduceSync(ctx, &kgo.Record{Topic: topic, Key: []byte(key), Value: b}).FirstErr(); err != nil && ctx.Err() == nil {
		s.log.Warn("produce", "topic", topic, "err", err)
	}
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func envFloat(k string, d float64) float64 {
	if f, err := strconv.ParseFloat(os.Getenv(k), 64); err == nil {
		return f
	}
	return d
}

func must(err error) {
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
}
