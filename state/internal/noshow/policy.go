// Package noshow 는 구급차 텔레메트리로 선점 상태를 어떻게 바꿀지 판단한다.
// 순수 함수라서 Redpanda 소비자(telemetry.gps)와 시뮬레이터가 같이 쓴다.
package noshow

import (
	"math"
	"time"
)

type Point struct{ Lat, Lng float64 }

type Policy struct {
	GeofenceMeters  float64       // 이 안에 들어오면 HARD_LOCKED 로 확정
	DeviationMeters float64       // 예정 경로에서 이만큼 벗어나면 해제
	DeviationGrace  int           // 연속 이탈 표본 수(GPS 튐 방지)
	MaxETADelay     time.Duration // 최초 ETA 대비 지연 허용치
}

func DefaultPolicy() Policy {
	return Policy{GeofenceMeters: 1000, DeviationMeters: 500, DeviationGrace: 3, MaxETADelay: 10 * time.Minute}
}

// Track 은 한 예약의 누적 관측치다.
type Track struct {
	Hospital       Point
	Route          []Point       // 배차 시 확정된 경로 폴리라인
	InitialETA     time.Duration // 배차 시 ETA (예약 시점 기준 상대 시간)
	Elapsed        time.Duration // 예약 이후 흐른 시간
	CurrentETA     time.Duration // 최신 ETA
	DeviationCount int
}

type Action int

const (
	Keep Action = iota
	Refresh
	Confirm
	ReleaseDeviation
	ReleaseETADelay
)

func (a Action) String() string {
	return [...]string{"keep", "refresh", "confirm", "route_deviation", "eta_delay"}[a]
}

// Evaluate 는 새 GPS 표본 pos 로 트랙을 갱신하고 할 일을 정한다.
func (p Policy) Evaluate(t *Track, pos Point) Action {
	if Haversine(pos, t.Hospital) <= p.GeofenceMeters {
		return Confirm
	}
	if DistanceToPolyline(pos, t.Route) > p.DeviationMeters {
		t.DeviationCount++
		if t.DeviationCount >= p.DeviationGrace {
			return ReleaseDeviation
		}
	} else {
		t.DeviationCount = 0
	}
	// 예상 도착 시각(예약 기준)이 처음보다 MaxETADelay 이상 늦어졌는가.
	if t.Elapsed+t.CurrentETA-t.InitialETA >= p.MaxETADelay {
		return ReleaseETADelay
	}
	return Refresh
}

const earthRadius = 6371008.8

func Haversine(a, b Point) float64 {
	rad := math.Pi / 180
	dLat := (b.Lat - a.Lat) * rad
	dLng := (b.Lng - a.Lng) * rad
	h := math.Sin(dLat/2)*math.Sin(dLat/2) +
		math.Cos(a.Lat*rad)*math.Cos(b.Lat*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * earthRadius * math.Asin(math.Sqrt(h))
}

// DistanceToPolyline 은 도시 규모에서 충분한 등장방형(equirectangular) 근사로
// 점과 폴리라인 사이 최단 거리(m)를 구한다.
func DistanceToPolyline(p Point, line []Point) float64 {
	if len(line) == 0 {
		return math.Inf(1)
	}
	if len(line) == 1 {
		return Haversine(p, line[0])
	}
	rad := math.Pi / 180
	kx := math.Cos(p.Lat*rad) * rad * earthRadius
	ky := rad * earthRadius
	best := math.Inf(1)
	for i := 0; i+1 < len(line); i++ {
		ax, ay := (line[i].Lng-p.Lng)*kx, (line[i].Lat-p.Lat)*ky
		bx, by := (line[i+1].Lng-p.Lng)*kx, (line[i+1].Lat-p.Lat)*ky
		dx, dy := bx-ax, by-ay
		t := 0.0
		if l2 := dx*dx + dy*dy; l2 > 0 {
			t = math.Max(0, math.Min(1, -(ax*dx+ay*dy)/l2))
		}
		cx, cy := ax+t*dx, ay+t*dy
		best = math.Min(best, math.Hypot(cx, cy))
	}
	return best
}
