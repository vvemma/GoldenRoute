// telemsim: Redpanda 를 거치는 종단 간 시나리오 검증기.
//
// hospital.events · dispatch.events · telemetry.gps 를 실제 토픽에 쓰고,
// stated 가 bed.events 로 내보내는 전이를 읽어 기대한 순서대로 나오는지 확인한다.
// 기대와 다르면 종료 코드 1. 단계마다 "보낸 시각 → 전이 수신" 지연을 출력한다.
//
//	KAFKA_BROKERS (기본 localhost:19092)
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/goldenroute/state/internal/bed"
	"github.com/goldenroute/state/internal/stream"
	"github.com/twmb/franz-go/pkg/kgo"
)

var (
	run   = fmt.Sprintf("SIM%d", time.Now().UnixMilli()%1_000_000)
	snuh  = [2]float64{37.5796, 126.9990}
	route = [][2]float64{{37.5547, 126.9707}, {37.5652, 126.9850}, snuh}
	start = time.Now()
)

func main() {
	brokers := strings.Split(envOr("KAFKA_BROKERS", "localhost:19092"), ",")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	prod, err := stream.NewProducerClient(brokers)
	check(err)
	defer prod.Close()

	// 이번 실행의 병원 ID 로 들어온 bed.events 만 본다(처음부터 읽고 키로 거름).
	cons, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(stream.TopicBed),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	check(err)
	defer cons.Close()
	events := make(chan bed.Transition, 64)
	go func() {
		for {
			f := cons.PollFetches(ctx)
			if ctx.Err() != nil {
				return
			}
			f.EachRecord(func(r *kgo.Record) {
				if !strings.HasPrefix(string(r.Key), run) {
					return
				}
				var t bed.Transition
				if json.Unmarshal(r.Value, &t) == nil {
					events <- t
				}
			})
		}
	}()

	H1, H2 := run+"-SNUH", run+"-SEV"
	s := &sim{ctx: ctx, prod: prod, events: events}

	fmt.Printf("run %s, brokers %v\n\n", run, brokers)

	s.step("병원 병상 수 등록(H1=1, H2=2)", func() {
		s.send(stream.TopicHospital, H1, stream.HospitalStatus{HospitalID: H1, Capacity: 1})
		s.send(stream.TopicHospital, H2, stream.HospitalStatus{HospitalID: H2, Capacity: 2})
	})
	time.Sleep(300 * time.Millisecond) // hospital.events 와 dispatch.events 는 다른 토픽이라 순서가 보장되지 않는다

	s.step("A1·A2 를 H1 에 배차 (병상 1개)", func() {
		s.send(stream.TopicDispatch, "A1", assign("A1", "r1", H1, 3))
		s.send(stream.TopicDispatch, "A2", assign("A2", "r2", H1, 2))
	}, "r1:SOFT_LOCKED", "r2:QUEUED")

	s.step("A1 경로 주행(정상) ×2", func() {
		s.send(stream.TopicTelemetry, "A1", gps("A1", 37.5600, 126.9780, 600, time.Minute))
		s.send(stream.TopicTelemetry, "A1", gps("A1", 37.5652, 126.9850, 540, 2*time.Minute))
	})
	s.quiet(500 * time.Millisecond)

	s.step("A1 경로 이탈 ×3 → 노쇼 해제, A2 승계", func() {
		for i := 0; i < 3; i++ {
			s.send(stream.TopicTelemetry, "A1", gps("A1", 37.5300, 126.9300, 600, 3*time.Minute))
		}
	}, "r1:RELEASED", "r2:SOFT_LOCKED")

	s.step("A2 병원 1km 진입 → 확정", func() {
		s.send(stream.TopicTelemetry, "A2", gps("A2", 37.5750, 126.9990, 60, 10*time.Minute))
	}, "r2:HARD_LOCKED")

	s.step("A3 를 H2 에 배차 후 정체로 ETA 10분 지연 → 해제", func() {
		s.send(stream.TopicDispatch, "A3", assign("A3", "r3", H2, 3))
	}, "r3:SOFT_LOCKED")
	s.step("", func() {
		s.send(stream.TopicTelemetry, "A3", gps("A3", 37.5652, 126.9850, 960, 6*time.Minute))
	}, "r3:RELEASED")

	s.step("A4 를 H2 에 배차 후 단말 취소", func() {
		s.send(stream.TopicDispatch, "A4", assign("A4", "r4", H2, 4))
	}, "r4:SOFT_LOCKED")
	s.step("", func() {
		s.send(stream.TopicDispatch, "A4", stream.Dispatch{Type: "cancel", ReservationID: "r4", AmbulanceID: run + "-A4", HospitalID: H2, Reason: "cancel", At: now()})
	}, "r4:RELEASED")

	fmt.Println("\nPASS")
}

type sim struct {
	ctx    context.Context
	prod   *kgo.Client
	events chan bed.Transition
}

func (s *sim) send(topic, key string, v any) {
	b, _ := json.Marshal(v)
	check(s.prod.ProduceSync(s.ctx, &kgo.Record{Topic: topic, Key: []byte(key), Value: b}).FirstErr())
}

// step 은 act 를 실행하고 want 전이("예약ID:상태")가 순서대로 올 때까지 기다린다.
func (s *sim) step(title string, act func(), want ...string) {
	if title != "" {
		fmt.Println("▶", title)
	}
	sent := time.Now()
	act()
	for _, w := range want {
		select {
		case t := <-s.events:
			got := t.ReservationID + ":" + t.To
			if got != w {
				fail("expected %s, got %s (%s)", w, got, t.Reason)
			}
			fmt.Printf("   %-22s %-12s %6.1fms\n", got, "("+t.Reason+")", float64(time.Since(sent).Microseconds())/1000)
		case <-time.After(10 * time.Second):
			fail("timeout waiting for %s", w)
		}
	}
}

// quiet 은 d 동안 전이가 하나도 오지 않아야 함을 확인한다.
func (s *sim) quiet(d time.Duration) {
	select {
	case t := <-s.events:
		fail("unexpected transition %s:%s (%s)", t.ReservationID, t.To, t.Reason)
	case <-time.After(d):
		fmt.Println("   (전이 없음 — TTL 만 갱신)")
	}
}

func assign(amb, resv, hospital string, ktas int) stream.Dispatch {
	return stream.Dispatch{Type: "assign", ReservationID: resv, AmbulanceID: run + "-" + amb, HospitalID: hospital,
		HospitalLat: snuh[0], HospitalLng: snuh[1], KTAS: ktas, ETASeconds: 720, Route: route, At: now()}
}

// gps 의 시각은 시나리오 시작 기준으로 앞당겨 찍는다(ETA 지연 판단용 시뮬레이션 시각).
func gps(amb string, lat, lng float64, eta int, after time.Duration) stream.Telemetry {
	return stream.Telemetry{AmbulanceID: run + "-" + amb, Lat: lat, Lng: lng, ETASeconds: eta, At: start.Add(after).UnixMilli()}
}

func now() int64 { return start.UnixMilli() }

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func check(err error) {
	if err != nil {
		fail("%v", err)
	}
}

func fail(format string, a ...any) {
	fmt.Printf("FAIL: "+format+"\n", a...)
	os.Exit(1)
}
