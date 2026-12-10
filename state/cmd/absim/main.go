// absim 은 Baseline 과 GoldenRoute 를 같은 사고 기록 위에서 돌려 KPI 를 비교한다.
//
//	go run ./cmd/absim            # 표 출력
//	go run ./cmd/absim -json      # JSON
//	go run ./cmd/absim -seeds 10  # 시나리오마다 시드 10개 평균
//	go run ./cmd/absim -sensitivity  # 병원 보고 지연·선점 위반 민감도(야간 포화)
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/goldenroute/state/internal/absim"
)

func main() {
	seeds := flag.Int("seeds", 5, "시나리오마다 돌릴 시드 수")
	asJSON := flag.Bool("json", false, "JSON 출력")
	sens := flag.Bool("sensitivity", false, "보고 지연·선점 위반 민감도 표")
	flag.Parse()
	if *sens {
		sensitivity(*seeds, *asJSON)
		return
	}

	gangnam := absim.Point{Lat: 37.4979, Lng: 127.0276}
	configs := []absim.ScenarioConfig{
		{Name: "평시 주간", Duration: 8 * time.Hour, IncidentsPerMin: 0.25, CancelRate: 0.03, WalkInScale: 1.0},
		{Name: "야간 포화", Duration: 8 * time.Hour, IncidentsPerMin: 0.35, CancelRate: 0.03, WalkInScale: 1.6},
		{Name: "출근 정체", Duration: 4 * time.Hour, IncidentsPerMin: 0.3, CancelRate: 0.03, WalkInScale: 1.2, RushHour: true},
		{Name: "강남 다중사고", Duration: 4 * time.Hour, IncidentsPerMin: 0.5, CancelRate: 0.05, WalkInScale: 1.2, Hotspot: &gangnam, HotspotShare: 0.6},
	}

	type row struct {
		Scenario string          `json:"scenario"`
		Seeds    int             `json:"seeds"`
		Baseline []absim.Metrics `json:"baseline"`
		Golden   []absim.Metrics `json:"goldenroute"`
	}
	var rows []row
	for _, c := range configs {
		r := row{Scenario: c.Name, Seeds: *seeds}
		for s := 1; s <= *seeds; s++ {
			c.Seed = uint64(s * 1000)
			sc := absim.Generate(c)
			r.Baseline = append(r.Baseline, absim.Measure(absim.RunBaseline(sc)))
			g, err := absim.RunGoldenRoute(sc)
			if err != nil {
				log.Fatalf("%s seed %d: %v", c.Name, s, err)
			}
			r.Golden = append(r.Golden, absim.Measure(g))
		}
		rows = append(rows, r)
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rows)
		return
	}
	for _, r := range rows {
		b, g := mean(r.Baseline), mean(r.Golden)
		fmt.Printf("\n## %s (시드 %d개 평균, 이송 %.0f건)\n\n", r.Scenario, r.Seeds, b.transports)
		fmt.Println("| 지표 | Baseline | GoldenRoute | 변화 |")
		fmt.Println("|---|---:|---:|---:|")
		fmt.Printf("| 재이송률 | %.1f%% | %.1f%% | %s |\n", b.redirect*100, g.redirect*100, rel(b.redirect, g.redirect))
		fmt.Printf("| 건당 재이송 횟수 | %.2f | %.2f | %s |\n", b.redirects, g.redirects, rel(b.redirects, g.redirects))
		fmt.Printf("| 골든타임 준수율(시간 민감 증상) | %.1f%% | %.1f%% | %+.1f%%p |\n", b.golden*100, g.golden*100, (g.golden-b.golden)*100)
		fmt.Printf("| 처치까지 p50 | %.1f분 | %.1f분 | %s |\n", b.p50, g.p50, rel(b.p50, g.p50))
		fmt.Printf("| 처치까지 p90 | %.1f분 | %.1f분 | %s |\n", b.p90, g.p90, rel(b.p90, g.p90))
		fmt.Printf("| 병원 문 앞 평균 대기 | %.1f분 | %.1f분 | %s |\n", b.door, g.door, rel(b.door, g.door))
		fmt.Printf("| 거절된 내원 환자 | %.1f | %.1f | %s |\n", b.walkins, g.walkins, rel(b.walkins, g.walkins))
		fmt.Printf("| 취소 → 같은 호출 대기열 승계 | – | %.1f / %.1f | |\n", g.handovers, g.releases)
	}
}

type avg struct{ transports, redirect, redirects, golden, p50, p90, door, walkins, releases, handovers float64 }

func mean(ms []absim.Metrics) avg {
	var a avg
	for _, m := range ms {
		a.transports += float64(m.Transports)
		a.redirect += m.RedirectRate
		a.redirects += m.RedirectsMean
		a.golden += m.GoldenAll
		a.p50 += m.ToTreatP50.Minutes()
		a.p90 += m.ToTreatP90.Minutes()
		a.door += m.DoorWaitMean.Minutes()
		a.walkins += float64(m.WalkInsRefused)
		a.releases += float64(m.CancelReleases)
		a.handovers += float64(m.CancelHandovers)
	}
	n := float64(len(ms))
	return avg{a.transports / n, a.redirect / n, a.redirects / n, a.golden / n, a.p50 / n, a.p90 / n, a.door / n, a.walkins / n, a.releases / n, a.handovers / n}
}

func rel(base, v float64) string {
	if base == 0 {
		return "–"
	}
	return fmt.Sprintf("%+.0f%%", (v-base)/base*100)
}

// sensitivity 는 GoldenRoute 의 전제(병원이 즉시 정확히 보고하고 선점을 지킨다)를 깨뜨려 본다.
func sensitivity(seeds int, asJSON bool) {
	type sensitivityRow struct {
		ReportLagMinutes float64         `json:"reportLagMinutes"`
		ViolationRate    float64         `json:"violationRate"`
		Golden           []absim.Metrics `json:"goldenroute"`
	}
	cfg := absim.ScenarioConfig{Name: "야간 포화", Duration: 8 * time.Hour, IncidentsPerMin: 0.35, CancelRate: 0.03, WalkInScale: 1.6}
	var scs []absim.Scenario
	var base []absim.Metrics
	for s := 1; s <= seeds; s++ {
		cfg.Seed = uint64(s * 1000)
		sc := absim.Generate(cfg)
		scs = append(scs, sc)
		base = append(base, absim.Measure(absim.RunBaseline(sc)))
	}
	b := mean(base)
	if !asJSON {
		fmt.Printf("\n## 민감도: %s (시드 %d개 평균)\n\n", cfg.Name, seeds)
		fmt.Println("| 보고 지연 | 선점 위반 | 재이송률 | 건당 재이송 | 골든타임 준수율 | 처치까지 p90 |")
		fmt.Println("|---:|---:|---:|---:|---:|---:|")
		fmt.Printf("| Baseline | | %.1f%% | %.2f | %.1f%% | %.1f분 |\n", b.redirect*100, b.redirects, b.golden*100, b.p90)
	}
	var rows []sensitivityRow
	for _, lag := range []time.Duration{0, 5 * time.Minute, 15 * time.Minute, 30 * time.Minute} {
		for _, v := range []float64{0, 0.1, 0.3} {
			var ms []absim.Metrics
			for i, sc := range scs {
				g, err := absim.RunGoldenRouteWith(sc, absim.GoldenOptions{ReportLag: lag, ViolationRate: v, Seed: uint64(i + 1)})
				if err != nil {
					log.Fatal(err)
				}
				ms = append(ms, absim.Measure(g))
			}
			if asJSON {
				rows = append(rows, sensitivityRow{ReportLagMinutes: lag.Minutes(), ViolationRate: v, Golden: ms})
			} else {
				g := mean(ms)
				fmt.Printf("| %.0f분 | %.0f%% | %.1f%% | %.2f | %.1f%% | %.1f분 |\n", lag.Minutes(), v*100, g.redirect*100, g.redirects, g.golden*100, g.p90)
			}
		}
	}
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(struct {
			Scenario string           `json:"scenario"`
			Seeds    int              `json:"seeds"`
			Baseline []absim.Metrics  `json:"baseline"`
			Results  []sensitivityRow `json:"results"`
		}{cfg.Name, seeds, base, rows}); err != nil {
			log.Fatal(err)
		}
	}
}
