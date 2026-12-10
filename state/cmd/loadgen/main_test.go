package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/goldenroute/state/internal/bed"
	"github.com/goldenroute/state/internal/stream"
)

func TestPercentile(t *testing.T) {
	input := []float64{100, 1, 2, 3, 4}
	for _, tc := range []struct {
		values []float64
		p      float64
		want   float64
	}{
		{nil, .99, 0}, {input, .5, 3}, {input, .95, 100},
		{input, .99, 100}, {input, 0, 1}, {input, 1, 100},
	} {
		if got := percentile(tc.values, tc.p); got != tc.want {
			t.Errorf("percentile(%v, %v) = %v, want %v", tc.values, tc.p, got, tc.want)
		}
	}
	if !reflect.DeepEqual(input, []float64{100, 1, 2, 3, 4}) {
		t.Fatal("입력이 변경됐다")
	}
}

func TestMissingAndLatency(t *testing.T) {
	start := time.Unix(1, 0)
	expected := map[string]time.Time{"a": start, "b": start, "c": start}
	observed := map[string]time.Time{"a": start.Add(time.Millisecond), "b": start.Add(3 * time.Millisecond), "extra": start}
	if got := missing(expected, observed); got != 1 {
		t.Fatalf("missing = %d, want 1", got)
	}
	if got := latency(expected, observed); got != (distribution{2, 1, 3, 3, 3}) {
		t.Fatalf("latency = %+v", got)
	}
}

func TestObserve(t *testing.T) {
	m := newMeasurements()
	now := time.Now()
	m.assign["a"] = now
	m.deviate["a"] = now
	m.handover["a"] = stream.Dispatch{Type: "handover"}
	m.observe(bed.Transition{ReservationID: "other", To: bed.SoftLocked}, now)
	m.observe(bed.Transition{ReservationID: "a", To: bed.Queued}, now.Add(time.Millisecond))
	m.observe(bed.Transition{ReservationID: "a", To: bed.SoftLocked}, now.Add(2*time.Millisecond))
	m.observe(bed.Transition{ReservationID: "a", To: bed.Released, Reason: "cancel"}, now.Add(3*time.Millisecond))
	m.observe(bed.Transition{ReservationID: "a", To: bed.Released, Reason: "route_deviation"}, now.Add(4*time.Millisecond))
	d, ok := m.observe(bed.Transition{ReservationID: "a", To: bed.HardLocked}, now)
	if !ok || d.Type != "handover" {
		t.Fatal("확정 후 인계가 예약되지 않았다")
	}
	if _, ok := m.observe(bed.Transition{ReservationID: "a", To: bed.HardLocked}, now); ok {
		t.Fatal("중복 확정에 인계를 다시 보냈다")
	}
	r := m.result("run", time.Second)
	if r.Assign.P50 != 1 || r.Deviation.P50 != 4 || r.AssignMissing != 0 || r.DeviationMissing != 0 || r.Transitions != 6 {
		t.Fatalf("result = %+v", r)
	}
}

func TestWaitHospitals(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"id":"run-H0","capacity":2},{"id":"other-H0","capacity":2}]`)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := waitHospitals(ctx, config{statedURL: server.URL, hospitals: 1, beds: 2}, "run"); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	if err := waitHospitals(ctx2, config{statedURL: server.URL, hospitals: 2, beds: 2}, "run"); err == nil {
		t.Fatal("다른 실행의 병원은 등록 확인에 포함하면 안 된다")
	}
}

func TestReadConfigValidation(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"HOSPITALS", "0"}, {"BEDS", "-1"}, {"AMBULANCES", "bad"},
		{"DEVIATE_PCT", "NaN"}, {"DEVIATE_PCT", "101"}, {"DURATION", "500ms"},
	} {
		t.Run(tc.key+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			if _, err := readConfig(); err == nil {
				t.Fatal("잘못된 설정을 허용했다")
			}
		})
	}
}
