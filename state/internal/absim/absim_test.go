package absim

import (
	"testing"
	"time"
)

func small(seed uint64) Scenario {
	return Generate(ScenarioConfig{Name: "t", Seed: seed, Duration: 3 * time.Hour, IncidentsPerMin: 0.5, CancelRate: 0.05, WalkInScale: 1.3})
}

func TestDeterministic(t *testing.T) {
	a, b := small(7), small(7)
	if len(a.Incidents) != len(b.Incidents) || len(a.WalkIns) != len(b.WalkIns) {
		t.Fatal("same seed must give same scenario")
	}
	ra, rb := Measure(RunBaseline(a)), Measure(RunBaseline(b))
	if ra.RedirectRate != rb.RedirectRate || ra.ToTreatP50 != rb.ToTreatP50 {
		t.Fatalf("baseline not deterministic: %+v vs %+v", ra, rb)
	}
}

func TestEveryIncidentAccounted(t *testing.T) {
	sc := small(3)
	b := RunBaseline(sc)
	g, err := RunGoldenRoute(sc)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Result{b, g} {
		if len(r.Outcomes) != len(sc.Incidents) {
			t.Fatalf("%s: %d outcomes for %d incidents", r.Strategy, len(r.Outcomes), len(sc.Incidents))
		}
		seen := map[int]bool{}
		for _, o := range r.Outcomes {
			if seen[o.IncidentID] {
				t.Fatalf("%s: incident %d twice", r.Strategy, o.IncidentID)
			}
			seen[o.IncidentID] = true
			if !o.Cancelled && o.ToTreat <= 0 {
				t.Fatalf("%s: incident %d has no treat time", r.Strategy, o.IncidentID)
			}
		}
	}
}

// GoldenRoute 는 필수 자원이 없는 병원으로 보내지 않고, 선점한 병상으로 가므로 재이송이 없어야 한다.
func TestGoldenRouteNoCapabilityMismatch(t *testing.T) {
	sc := small(11)
	g, err := RunGoldenRoute(sc)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Hospital{}
	for _, h := range sc.Hospitals {
		byID[h.ID] = h
	}
	for _, o := range g.Outcomes {
		if o.Cancelled {
			continue
		}
		if o.Redirects != 0 {
			t.Fatalf("incident %d redirected %d times", o.IncidentID, o.Redirects)
		}
		if !byID[o.Hospital].Has(o.Symptom.Required()) {
			t.Fatalf("incident %d (%s) sent to %s without capability", o.IncidentID, o.Symptom, o.Hospital)
		}
	}
}

func TestPercentile(t *testing.T) {
	ds := []time.Duration{5, 1, 4, 2, 3}
	if Percentile(ds, 0.5) != 3 || Percentile(ds, 1) != 5 || Percentile(ds, 0) != 1 || Percentile(nil, 0.5) != 0 {
		t.Fatal("percentile")
	}
}

// 보고 지연·선점 위반이 있으면 도착 후 병상이 없는 경우가 생기고, 그래도 모든 사고가 끝까지 처리돼야 한다.
func TestGoldenRouteDegraded(t *testing.T) {
	sc := Generate(ScenarioConfig{Name: "t", Seed: 5, Duration: 4 * time.Hour, IncidentsPerMin: 0.4, WalkInScale: 1.6})
	g, err := RunGoldenRouteWith(sc, GoldenOptions{ReportLag: 20 * time.Minute, ViolationRate: 0.5, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Outcomes) != len(sc.Incidents) {
		t.Fatalf("%d outcomes for %d incidents", len(g.Outcomes), len(sc.Incidents))
	}
	if m := Measure(g); m.RedirectRate == 0 {
		t.Fatalf("expected some redirects under lag+violation, got %+v", m)
	}
}
