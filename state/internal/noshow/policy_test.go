package noshow

import (
	"math"
	"testing"
	"time"
)

// 서울역 → 서울대병원 근처를 잇는 단순 경로
var (
	seoulStation = Point{37.5547, 126.9707}
	midpoint     = Point{37.5652, 126.9850}
	snuh         = Point{37.5796, 126.9990}
)

func newTrack() *Track {
	return &Track{Hospital: snuh, Route: []Point{seoulStation, midpoint, snuh}, InitialETA: 12 * time.Minute, CurrentETA: 12 * time.Minute}
}

func TestHaversineKnownDistance(t *testing.T) {
	// 위도 1도 ≈ 111.2km
	d := Haversine(Point{37, 127}, Point{38, 127})
	if math.Abs(d-111195) > 100 {
		t.Fatalf("1 degree latitude = %.0f m", d)
	}
}

func TestOnRouteRefreshes(t *testing.T) {
	p := DefaultPolicy()
	if a := p.Evaluate(newTrack(), midpoint); a != Refresh {
		t.Fatalf("on route = %v, want refresh", a)
	}
}

func TestGeofenceConfirms(t *testing.T) {
	p := DefaultPolicy()
	near := Point{snuh.Lat - 0.005, snuh.Lng} // 약 550m
	if a := p.Evaluate(newTrack(), near); a != Confirm {
		t.Fatalf("near hospital = %v, want confirm", a)
	}
}

func TestDeviationNeedsConsecutiveSamples(t *testing.T) {
	p := DefaultPolicy()
	tr := newTrack()
	far := Point{37.5300, 126.9300} // 경로에서 수 km 떨어진 곳
	for i := 1; i < p.DeviationGrace; i++ {
		if a := p.Evaluate(tr, far); a == ReleaseDeviation {
			t.Fatalf("released after %d samples", i)
		}
	}
	if a := p.Evaluate(tr, far); a != ReleaseDeviation {
		t.Fatalf("after grace = %v, want route_deviation", a)
	}
	// 경로로 돌아오면 카운터 초기화
	tr2 := newTrack()
	p.Evaluate(tr2, far)
	p.Evaluate(tr2, midpoint)
	if tr2.DeviationCount != 0 {
		t.Fatalf("counter not reset: %d", tr2.DeviationCount)
	}
}

func TestETADelayReleases(t *testing.T) {
	p := DefaultPolicy()
	tr := newTrack()
	tr.Elapsed = 6 * time.Minute
	tr.CurrentETA = 16 * time.Minute // 도착 예상 12분 → 22분
	if a := p.Evaluate(tr, midpoint); a != ReleaseETADelay {
		t.Fatalf("delayed = %v, want eta_delay", a)
	}
}
