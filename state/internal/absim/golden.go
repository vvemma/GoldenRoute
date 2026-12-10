package absim

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/goldenroute/state/internal/bed"
	"github.com/redis/go-redis/v9"
)

// RunGoldenRoute 는 비용 함수 배차 + 병상 임시 선점이다. 병상 상태는 실제 Lua 상태 머신이
// 관리한다(miniredis, 시뮬레이션 시계).
//
//   - 현장 출발 시 모든 병원의 현황을 보고 비용(예측 주행 + 예상 대기, 필수 자원 없으면 제외)이
//     낮은 순으로 SOFT_LOCK 을 시도한다. 전부 만석이면 비용 1순위 병원 대기열에 넣는다.
//   - 이송 중간에 실제 남은 시간으로 ETA 를 갱신한다(단말 텔레메트리의 refresh 에 해당).
//   - 도착하면 confirm → handover. 대기열에 있으면 문 앞에서 기다리다 승계되는 순간 입원.
//   - 이송 취소는 release → 같은 호출에서 대기열 승계.
//   - 내원 환자는 선점되지 않은 병상만 쓸 수 있다(이것이 Baseline 과의 핵심 차이).
func RunGoldenRoute(sc Scenario) (Result, error) {
	mr, err := miniredis.Run()
	if err != nil {
		return Result{}, err
	}
	defer mr.Close()
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	store, err := bed.NewStore(rdb)
	if err != nil {
		return Result{}, err
	}

	c := &clock{}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return base.Add(c.now) }
	ctx := context.Background()
	res := Result{Strategy: "goldenroute", WarmUp: sc.WarmUp}

	byID := map[string]Hospital{}
	for _, h := range sc.Hospitals {
		byID[h.ID] = h
		if err := store.SetCapacity(ctx, h.ID, h.Capacity); err != nil {
			return Result{}, err
		}
	}

	// 문 앞 대기: 예약 ID → 승계되면 실행할 입원 처리
	atDoor := map[string]func(){}
	var fail error
	must := func(r bed.Result, err error) bed.Result {
		if err != nil && fail == nil {
			fail = err
		}
		// 승계된 예약이 문 앞에 있으면 지금 입원시킨다
		for _, t := range r.Transitions {
			if t.To == bed.SoftLocked && t.Reason == "promoted" {
				if admit, ok := atDoor[t.ReservationID]; ok {
					delete(atDoor, t.ReservationID)
					c.at(c.now, admit)
				}
			}
			if t.To == bed.Released && t.Reason == "ttl_expired" {
				res.TTLExpired++
			}
		}
		return r
	}

	// TTL 회수 sweeper (stated 의 500ms sweeper 에 해당, 시뮬레이션에서는 30초)
	var sweep func()
	sweep = func() {
		for _, h := range sc.Hospitals {
			_, r, err := store.Tick(ctx, h.ID)
			must(r, err)
		}
		if c.now < sc.Duration+12*time.Hour {
			c.at(c.now+30*time.Second, sweep)
		}
	}
	c.at(0, sweep)

	for i, w := range sc.WalkIns {
		w, id := w, fmt.Sprintf("w%d", i)
		c.at(w.At, func() {
			r := must(store.Reserve(ctx, bed.ReserveRequest{HospitalID: w.Hospital, ReservationID: id, AmbulanceID: "walkin", KTAS: 4}))
			if r.State != bed.SoftLocked {
				res.WalkInsRefused++
				return
			}
			must(store.Confirm(ctx, w.Hospital, id))
			must(store.Handover(ctx, w.Hospital, id))
			c.at(c.now+w.LOS, func() { must(store.Discharge(ctx, w.Hospital, id)) })
		})
	}

	for _, inc := range sc.Incidents {
		inc := inc
		out := &Outcome{IncidentID: inc.ID, At: inc.At, Symptom: inc.Symptom, KTAS: inc.KTAS}
		req := inc.Symptom.Required()
		losD := patientLOS(sc.LOSSeed, inc.ID)
		resv := fmt.Sprintf("i%d", inc.ID)

		c.at(inc.At+inc.SceneTime, func() {
			depart := c.now
			snaps, err := store.Snapshots(ctx)
			if err != nil {
				fail = err
				return
			}
			snap := map[string]bed.Snapshot{}
			for _, s := range snaps {
				snap[s.ID] = s
			}
			type cand struct {
				h    Hospital
				pred time.Duration
				cost time.Duration
			}
			var cands []cand
			for _, h := range sc.Hospitals {
				if !h.Has(req) {
					continue // P_resource = ∞
				}
				s := snap[h.ID]
				pred := predictedDrive(inc.Pos, h.Pos, sc.RushHour)
				cands = append(cands, cand{h, pred, pred + expectedWait(s, inc.KTAS)})
			}
			sort.Slice(cands, func(i, j int) bool { return cands[i].cost < cands[j].cost })

			var chosen cand
			var state string
			for _, cd := range cands {
				if snap[cd.h.ID].Available <= 0 {
					continue
				}
				r := must(store.Reserve(ctx, bed.ReserveRequest{HospitalID: cd.h.ID, ReservationID: resv, AmbulanceID: resv, KTAS: inc.KTAS, ETA: cd.pred}))
				if r.State == bed.SoftLocked {
					chosen, state = cd, r.State
					break
				}
			}
			if state == "" { // 전부 만석: 비용 1순위 병원 대기열
				chosen = cands[0]
				r := must(store.Reserve(ctx, bed.ReserveRequest{HospitalID: chosen.h.ID, ReservationID: resv, AmbulanceID: resv, KTAS: inc.KTAS, ETA: chosen.pred, Enqueue: true}))
				state = r.State
			}
			h := chosen.h
			drive := actualDrive(chosen.pred, inc.DriveNoise)

			if inc.CancelAt > 0 {
				c.at(depart+time.Duration(float64(drive)*inc.CancelAt), func() {
					r := must(store.Release(ctx, h.ID, resv, "cancel"))
					if r.OK {
						res.CancelReleases++
						for _, t := range r.Transitions {
							if t.Reason == "promoted" {
								res.CancelHandovers++
							}
						}
					}
					out.Cancelled = true
					res.Outcomes = append(res.Outcomes, *out)
				})
				return
			}

			// 중간 지점 ETA 갱신(텔레메트리 refresh)
			c.at(depart+drive/2, func() { must(store.RefreshETA(ctx, h.ID, resv, drive/2)) })

			c.at(depart+drive, func() {
				arrived := c.now
				admit := func() {
					must(store.Confirm(ctx, h.ID, resv))
					must(store.Handover(ctx, h.ID, resv))
					out.ToTreat, out.DoorWait, out.Hospital = c.now-inc.At, c.now-arrived, h.ID
					res.Outcomes = append(res.Outcomes, *out)
					c.at(c.now+losD, func() { must(store.Discharge(ctx, h.ID, resv)) })
				}
				m, err := store.Reservation(ctx, h.ID, resv)
				if err != nil {
					fail = err
					return
				}
				switch m["state"] {
				case bed.SoftLocked, bed.HardLocked:
					admit()
				case bed.Queued:
					atDoor[resv] = admit
				default: // TTL 만료 등으로 풀렸다 → 같은 병원 대기열에 다시
					r := must(store.Reserve(ctx, bed.ReserveRequest{HospitalID: h.ID, ReservationID: resv, AmbulanceID: resv, KTAS: inc.KTAS, Enqueue: true}))
					if r.State == bed.SoftLocked {
						admit()
					} else {
						atDoor[resv] = admit
					}
				}
			})
		})
	}

	c.run()
	return res, fail
}

// expectedWait 는 엔진의 T_wait 근사다: 점유율 × 기준 대기 × KTAS 계수. KTAS 1 은 0.
func expectedWait(s bed.Snapshot, ktas int) time.Duration {
	if s.Capacity == 0 {
		return 24 * time.Hour
	}
	ahead := [...]float64{0, 0, 0.2, 0.5, 0.8, 1.0}[ktas]
	load := float64(s.Hard+s.Occupied+s.Queued) / float64(s.Capacity)
	return time.Duration(load * ahead * float64(15*time.Minute))
}
