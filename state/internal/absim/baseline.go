package absim

import (
	"sort"
	"time"
)

// RunBaseline 은 현행 방식이다. 구급대는 병원 병상·자원·대기열을 모른 채 예측 주행 시간이
// 가장 짧은 병원으로 간다. 도착했는데 병상이 없거나 필수 자원이 없으면 아직 안 가 본
// 병원 중 가장 가까운 곳으로 다시 간다(뺑뺑이). 이송 중 병상을 잡아 두는 장치가 없으므로
// 내원 환자가 그 사이 마지막 병상을 차지할 수 있다.
func RunBaseline(sc Scenario) Result {
	c := &clock{}
	res := Result{Strategy: "baseline", WarmUp: sc.WarmUp}
	byID := map[string]Hospital{}
	occ := map[string]int{}
	door := map[string][]func(){} // 병원 문 앞에서 병상을 기다리는 환자
	for _, h := range sc.Hospitals {
		byID[h.ID] = h
	}

	var discharge func(hid string)
	admit := func(hid string, losD time.Duration) {
		occ[hid]++
		c.at(c.now+losD, func() { discharge(hid) })
	}
	discharge = func(hid string) {
		occ[hid]--
		if q := door[hid]; len(q) > 0 {
			door[hid] = q[1:]
			q[0]()
		}
	}

	for _, w := range sc.WalkIns {
		w := w
		c.at(w.At, func() {
			if occ[w.Hospital] < byID[w.Hospital].Capacity {
				admit(w.Hospital, w.LOS)
			} else {
				res.WalkInsRefused++
			}
		})
	}

	for _, inc := range sc.Incidents {
		inc := inc
		out := &Outcome{IncidentID: inc.ID, At: inc.At, Symptom: inc.Symptom, KTAS: inc.KTAS}
		req := inc.Symptom.Required()
		losD := patientLOS(sc.LOSSeed, inc.ID)
		tried := map[string]bool{}

		nearest := func(from Point, needCaps bool) (Hospital, bool) {
			cands := make([]Hospital, 0, len(sc.Hospitals))
			for _, h := range sc.Hospitals {
				if !tried[h.ID] && (!needCaps || h.Has(req)) {
					cands = append(cands, h)
				}
			}
			if len(cands) == 0 {
				return Hospital{}, false
			}
			sort.Slice(cands, func(i, j int) bool {
				return predictedDrive(from, cands[i].Pos, sc.RushHour) < predictedDrive(from, cands[j].Pos, sc.RushHour)
			})
			return cands[0], true
		}

		var goTo func(from Point, h Hospital, leaveAt time.Duration, first bool)
		goTo = func(from Point, h Hospital, leaveAt time.Duration, first bool) {
			tried[h.ID] = true
			drive := actualDrive(predictedDrive(from, h.Pos, sc.RushHour), inc.DriveNoise)
			if first && inc.CancelAt > 0 {
				c.at(leaveAt+time.Duration(float64(drive)*inc.CancelAt), func() {
					out.Cancelled = true
					res.Outcomes = append(res.Outcomes, *out)
				})
				return
			}
			c.at(leaveAt+drive, func() {
				arrived := c.now
				if h.Has(req) && occ[h.ID] < h.Capacity {
					admit(h.ID, losD)
					out.ToTreat, out.Hospital = c.now-inc.At, h.ID
					res.Outcomes = append(res.Outcomes, *out)
					return
				}
				if next, ok := nearest(h.Pos, false); ok && out.Redirects < maxRedirects {
					out.Redirects++
					goTo(h.Pos, next, c.now+redirectHandling, false)
					return
				}
				// 더 갈 곳이 없다: 가장 가까운 수용 가능 병원 문 앞에서 기다린다
				tried = map[string]bool{}
				final, _ := nearest(h.Pos, true)
				if final.ID != h.ID {
					out.Redirects++
				}
				d := actualDrive(predictedDrive(h.Pos, final.Pos, sc.RushHour), inc.DriveNoise)
				c.at(c.now+redirectHandling+d, func() {
					arrived = c.now
					take := func() {
						admit(final.ID, losD)
						out.ToTreat, out.DoorWait, out.Hospital = c.now-inc.At, c.now-arrived, final.ID
						res.Outcomes = append(res.Outcomes, *out)
					}
					if occ[final.ID] < final.Capacity {
						take()
					} else {
						door[final.ID] = append(door[final.ID], take)
					}
				})
			})
		}

		c.at(inc.At+inc.SceneTime, func() {
			h, _ := nearest(inc.Pos, false)
			goTo(inc.Pos, h, c.now, true)
		})
	}

	c.run()
	return res
}
