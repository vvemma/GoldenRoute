package absim

import (
	"sort"
	"time"
)

// Metrics 는 기획서 §5.2 KPI 를 한 실행에서 계산한 값이다.
type Metrics struct {
	Strategy        string              `json:"strategy"`
	Transports      int                 `json:"transports"`    // 취소 제외 이송 건수
	RedirectRate    float64             `json:"redirectRate"`  // 재이송이 한 번이라도 있었던 비율
	RedirectsMean   float64             `json:"redirectsMean"` // 건당 평균 재이송 횟수
	GoldenRate      map[Symptom]float64 `json:"goldenRate"`    // 증상별 골든타임 내 처치 시작 비율
	GoldenAll       float64             `json:"goldenAll"`     // 시간 민감 증상 전체
	ToTreatP50      time.Duration       `json:"toTreatP50"`
	ToTreatP90      time.Duration       `json:"toTreatP90"`
	DoorWaitMean    time.Duration       `json:"doorWaitMean"`
	WalkInsRefused  int                 `json:"walkInsRefused"`
	CancelReleases  int                 `json:"cancelReleases,omitempty"`
	CancelHandovers int                 `json:"cancelHandovers,omitempty"`
	TTLExpired      int                 `json:"ttlExpired,omitempty"`
}

func Measure(r Result) Metrics {
	m := Metrics{Strategy: r.Strategy, GoldenRate: map[Symptom]float64{}, WalkInsRefused: r.WalkInsRefused,
		CancelReleases: r.CancelReleases, CancelHandovers: r.CancelHandovers, TTLExpired: r.TTLExpired}
	var treat []time.Duration
	var door time.Duration
	redirected, redirects := 0, 0
	hit, total := map[Symptom]int{}, map[Symptom]int{}
	for _, o := range r.Outcomes {
		if o.Cancelled || o.At < r.WarmUp {
			continue
		}
		m.Transports++
		treat = append(treat, o.ToTreat)
		door += o.DoorWait
		redirects += o.Redirects
		if o.Redirects > 0 {
			redirected++
		}
		if g := o.Symptom.GoldenTime(); g > 0 {
			total[o.Symptom]++
			if o.ToTreat <= g {
				hit[o.Symptom]++
			}
		}
	}
	if m.Transports == 0 {
		return m
	}
	m.RedirectRate = float64(redirected) / float64(m.Transports)
	m.RedirectsMean = float64(redirects) / float64(m.Transports)
	m.DoorWaitMean = door / time.Duration(m.Transports)
	allHit, allTotal := 0, 0
	for s, n := range total {
		m.GoldenRate[s] = float64(hit[s]) / float64(n)
		allHit += hit[s]
		allTotal += n
	}
	if allTotal > 0 {
		m.GoldenAll = float64(allHit) / float64(allTotal)
	}
	m.ToTreatP50 = Percentile(treat, 0.50)
	m.ToTreatP90 = Percentile(treat, 0.90)
	return m
}

// Percentile 은 최근접 순위 방식 백분위다.
func Percentile(ds []time.Duration, q float64) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := int(q*float64(len(s))+0.5) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(s) {
		i = len(s) - 1
	}
	return s[i]
}
