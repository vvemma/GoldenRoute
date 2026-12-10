// Package absim 은 Baseline(최단 거리 선착순)과 GoldenRoute(비용 함수 + 병상 선점)를
// 같은 사고 기록 위에서 비교하는 이산 사건 시뮬레이터다(기획서 §2.3, §5.2).
//
// GoldenRoute 쪽은 흉내가 아니라 실제 병상 상태 머신(internal/bed 의 Lua 스크립트)을
// miniredis 위에서 시뮬레이션 시계로 돌린다. 그래서 이 결과는 비용 함수만이 아니라
// 선점·TTL·대기열 승계 프로토콜 자체의 효과를 잰다.
//
// 도로망은 쓰지 않는다. 주행 시간 = 직선거리 × 우회 계수 / 시간대 속도 × 잡음.
// 엔진(engine/)의 그래프 탐색은 별도로 검증하고, 여기서는 병상 경합과 배차 정책의 차이만 본다.
package absim

import (
	"math"
	"math/rand/v2"
	"sort"
	"time"
)

type Capability string

const (
	CT            Capability = "CT"
	Angio         Capability = "ANGIO"
	Neurosurgeon  Capability = "NEURO"
	TraumaSurgeon Capability = "TRAUMA"
	Ventilator    Capability = "VENT"
	Cardiologist  Capability = "CARDIO"
)

type Symptom string

const (
	CardiacArrest Symptom = "cardiac_arrest"
	Stroke        Symptom = "stroke"
	Stemi         Symptom = "stemi"
	MajorTrauma   Symptom = "major_trauma"
	General       Symptom = "general"
)

// Required 는 증상별 필수 자원이다(engine/src/cost.rs 와 같은 표).
func (s Symptom) Required() []Capability {
	switch s {
	case CardiacArrest:
		return []Capability{Ventilator}
	case Stroke:
		return []Capability{CT, Neurosurgeon}
	case Stemi:
		return []Capability{Angio, Cardiologist}
	case MajorTrauma:
		return []Capability{CT, TraumaSurgeon}
	}
	return nil
}

// GoldenTime 은 사고 접수부터 처치 시작까지의 목표다(기획서 §5.2). 없으면 0.
func (s Symptom) GoldenTime() time.Duration {
	switch s {
	case CardiacArrest, Stroke, Stemi:
		return 30 * time.Minute
	case MajorTrauma:
		return 60 * time.Minute
	}
	return 0
}

type Point struct{ Lat, Lng float64 }

type Hospital struct {
	ID       string
	Name     string
	Pos      Point
	Capacity int
	Caps     map[Capability]bool
	// WalkInsPerHour 는 구급차 외 내원 환자 도착률이다. 병상 경합의 주된 원인.
	WalkInsPerHour float64
}

func (h Hospital) Has(req []Capability) bool {
	for _, c := range req {
		if !h.Caps[c] {
			return false
		}
	}
	return true
}

// Incident 는 사고 한 건이다. 두 전략이 똑같은 목록을 받는다.
type Incident struct {
	ID         int
	At         time.Duration // 시뮬레이션 시작부터
	Pos        Point
	Symptom    Symptom
	KTAS       int
	SceneTime  time.Duration // 출동 + 현장 처치. 이 뒤에 이송이 시작된다
	DriveNoise float64       // 실제 주행 시간 / 예측 주행 시간
	// CancelAt 이 0 이 아니면 이송 중 그 비율 지점에서 취소(상태 변화로 타 기관 전환 등)
	CancelAt float64
}

// WalkIn 은 내원 환자 한 명이다.
type WalkIn struct {
	At       time.Duration
	Hospital string
	LOS      time.Duration
}

type Scenario struct {
	Name      string
	Duration  time.Duration
	Hospitals []Hospital
	Incidents []Incident
	WalkIns   []WalkIn
	// 환자별 재원 시간(응급실 병상 점유)을 결정적으로 뽑기 위한 시드
	LOSSeed uint64
	// RushHour 가 참이면 도심 속도를 낮춘다(출근 시간대)
	RushHour bool
	// WarmUp 이전에 접수된 사고는 지표에서 뺀다
	WarmUp time.Duration
}

// 주요 권역·지역 응급의료센터. 좌표는 데모용 근사치, 병상 수·자원·내원율은 가정값이다.
// 평시 주간 점유율이 70% 안팎, 야간 포화 시나리오에서 95% 안팎이 되도록 맞췄다.
func SeoulHospitals() []Hospital {
	all := map[Capability]bool{CT: true, Angio: true, Neurosurgeon: true, TraumaSurgeon: true, Ventilator: true, Cardiologist: true}
	caps := func(cs ...Capability) map[Capability]bool {
		m := map[Capability]bool{}
		for _, c := range cs {
			m[c] = true
		}
		return m
	}
	return []Hospital{
		{"snuh", "서울대병원", Point{37.5796, 126.9990}, 16, all, 3.0},
		{"sev", "세브란스", Point{37.5622, 126.9408}, 16, all, 3.0},
		{"amc", "서울아산", Point{37.5267, 127.1080}, 20, all, 3.6},
		{"smc", "삼성서울", Point{37.4881, 127.0856}, 16, all, 3.0},
		{"cmc", "서울성모", Point{37.5016, 127.0050}, 14, all, 2.6},
		{"kuah", "고대안암", Point{37.5871, 127.0265}, 10, caps(CT, Angio, Neurosurgeon, Ventilator, Cardiologist), 1.8},
		{"kbsmc", "강북삼성", Point{37.5683, 126.9677}, 8, caps(CT, Angio, Ventilator, Cardiologist), 1.5},
		{"hyumc", "한양대", Point{37.5596, 127.0447}, 10, caps(CT, Neurosurgeon, Ventilator, TraumaSurgeon), 1.8},
		{"eumc", "이대목동", Point{37.5363, 126.8863}, 8, caps(CT, Ventilator, Cardiologist, Angio), 1.5},
		{"brmc", "보라매", Point{37.4932, 126.9244}, 10, caps(CT, Ventilator, Neurosurgeon), 1.8},
	}
}

// ScenarioConfig 는 시나리오 생성 손잡이다.
type ScenarioConfig struct {
	Name            string
	Seed            uint64
	Duration        time.Duration
	IncidentsPerMin float64
	// Hotspot 이 있으면 사고의 HotspotShare 만큼이 그 주변 1.5km 안에서 난다(다중 추돌 등)
	Hotspot      *Point
	HotspotShare float64
	CancelRate   float64 // 이송 중 취소 비율
	WalkInScale  float64 // 내원율 배수(야간 포화 = 1.5 등)
	RushHour     bool
	// WarmUp 동안의 사고는 KPI 에서 뺀다(빈 응급실에서 시작하는 편향 제거). 0 이면 2시간
	WarmUp time.Duration
}

// Generate 는 결정적인 시나리오를 만든다. 같은 Seed 면 같은 사고 기록.
func Generate(c ScenarioConfig) Scenario {
	r := rand.New(rand.NewPCG(c.Seed, c.Seed^0x9E3779B97F4A7C15))
	hs := SeoulHospitals()
	if c.WarmUp == 0 {
		c.WarmUp = 2 * time.Hour
	}
	c.Duration += c.WarmUp
	sc := Scenario{Name: c.Name, Duration: c.Duration, Hospitals: hs, LOSSeed: c.Seed + 1, RushHour: c.RushHour, WarmUp: c.WarmUp}

	expo := func(ratePerMin float64) time.Duration {
		return time.Duration(r.ExpFloat64() / ratePerMin * float64(time.Minute))
	}
	for t, id := expo(c.IncidentsPerMin), 1; t < c.Duration; t, id = t+expo(c.IncidentsPerMin), id+1 {
		var pos Point
		if c.Hotspot != nil && r.Float64() < c.HotspotShare {
			ang, d := r.Float64()*2*math.Pi, r.Float64()*1500
			pos = Point{c.Hotspot.Lat + d*math.Sin(ang)/111_195, c.Hotspot.Lng + d*math.Cos(ang)/(111_195*math.Cos(c.Hotspot.Lat*math.Pi/180))}
		} else {
			pos = Point{37.47 + r.Float64()*0.14, 126.86 + r.Float64()*0.25}
		}
		sym, ktas := drawSymptom(r)
		inc := Incident{
			ID: id, At: t, Pos: pos, Symptom: sym, KTAS: ktas,
			SceneTime:  time.Duration((8 + r.Float64()*7) * float64(time.Minute)),
			DriveNoise: math.Exp(r.NormFloat64() * 0.18), // 실제/예측 주행 시간 비, 대략 0.7~1.4
		}
		if r.Float64() < c.CancelRate {
			inc.CancelAt = 0.2 + r.Float64()*0.6
		}
		sc.Incidents = append(sc.Incidents, inc)
	}

	scale := c.WalkInScale
	if scale == 0 {
		scale = 1
	}
	for _, h := range hs {
		rate := h.WalkInsPerHour * scale / 60
		for t := expo(rate); t < c.Duration; t += expo(rate) {
			sc.WalkIns = append(sc.WalkIns, WalkIn{At: t, Hospital: h.ID, LOS: los(r, 2*time.Hour)})
		}
	}
	sort.Slice(sc.WalkIns, func(i, j int) bool { return sc.WalkIns[i].At < sc.WalkIns[j].At })
	return sc
}

func drawSymptom(r *rand.Rand) (Symptom, int) {
	switch x := r.Float64(); {
	case x < 0.05:
		return CardiacArrest, 1
	case x < 0.15:
		return Stroke, 2
	case x < 0.20:
		return Stemi, 2
	case x < 0.30:
		return MajorTrauma, 1 + r.IntN(2)
	default:
		return General, 3 + r.IntN(3)
	}
}

// los 는 평균 mean 의 로그정규 재원 시간이다(응급실 체류 분포의 꼬리를 흉내).
func los(r *rand.Rand, mean time.Duration) time.Duration {
	const sigma = 0.5
	mu := math.Log(float64(mean)) - sigma*sigma/2
	return time.Duration(math.Exp(mu + sigma*r.NormFloat64()))
}

// 주행 시간 모델 ---------------------------------------------------------------

const detour = 1.35 // 직선거리 → 도로 거리

func haversine(a, b Point) float64 {
	const R = 6371008.8
	rad := math.Pi / 180
	dLat, dLng := (b.Lat-a.Lat)*rad, (b.Lng-a.Lng)*rad
	h := math.Sin(dLat/2)*math.Sin(dLat/2) + math.Cos(a.Lat*rad)*math.Cos(b.Lat*rad)*math.Sin(dLng/2)*math.Sin(dLng/2)
	return 2 * R * math.Asin(math.Sqrt(h))
}

// predictedDrive 는 배차 시점에 쓸 수 있는 예측 주행 시간이다(사이렌 포함 평균 속도).
func predictedDrive(a, b Point, rush bool) time.Duration {
	kmh := 32.0
	if rush {
		kmh = 22
	}
	return time.Duration(haversine(a, b) * detour / (kmh / 3.6) * float64(time.Second))
}
