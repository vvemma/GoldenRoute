package absim

import (
	"context"
	"fmt"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/goldenroute/state/internal/bed"
	"github.com/redis/go-redis/v9"
)

// GoldenOptions 는 현실의 불완전함을 넣는 손잡이다. 영값이면 이상적인 조건이다.
type GoldenOptions struct {
	// ReportLag 는 병원이 내원 환자 입·퇴실을 가용 병상 보고에 반영하기까지 걸리는 시간이다.
	// 그동안 상태 저장소는 실제보다 병상이 많다고(입실) 또는 적다고(퇴실) 믿는다.
	ReportLag time.Duration
	// ViolationRate 는 선점 병상밖에 남지 않았는데 병원이 내원 환자를 그 자리에 받는 확률이다.
	ViolationRate float64
	Seed          uint64
}

// RunGoldenRoute 는 이상적인 조건(보고 지연·선점 위반 없음)의 GoldenRoute 다.
func RunGoldenRoute(sc Scenario) (Result, error) {
	return RunGoldenRouteWith(sc, GoldenOptions{})
}

// RunGoldenRouteWith 는 비용 함수 배차 + 병상 임시 선점이다. 병상 상태는 실제 Lua 상태 머신이
// 관리한다(miniredis, 시뮬레이션 시계).
//
// 물리 병상과 상태 저장소가 아는 병상을 나눠서 다룬다.
//   - 구급차 환자는 상태 머신을 거친다(SOFT_LOCK → confirm → handover → discharge).
//   - 내원 환자는 병원이 직접 받고, ReportLag 뒤에 용량 보고(SetCapacity)로만 저장소에 반영된다.
//     병원은 선점된 병상을 비워 두지만 ViolationRate 확률로 어긴다.
//   - 현장 출발 시 저장소 현황으로 비용(예측 주행 + 예상 대기, 필수 자원 없으면 제외)이 낮은 순으로
//     SOFT_LOCK 을 시도한다. 전부 만석이면 비용 1순위 병원 대기열에 넣는다.
//   - 도착했는데 물리 병상이 없으면(보고 지연·선점 위반) 해제하고 그 자리에서 다시 고른다. 재이송으로 센다.
//   - 이송 취소는 release → 같은 호출에서 대기열 승계.
func RunGoldenRouteWith(sc Scenario, opt GoldenOptions) (Result, error) {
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
	rng := rand.New(rand.NewPCG(opt.Seed, 0x5EED))

	byID := map[string]Hospital{}
	walkIn := map[string]int{}   // 물리적으로 누워 있는 내원 환자
	reported := map[string]int{} // 저장소에 보고된 내원 환자
	ambIn := map[string]int{}    // 물리적으로 누워 있는 구급차 환자
	for _, h := range sc.Hospitals {
		byID[h.ID] = h
		if err := store.SetCapacity(ctx, h.ID, h.Capacity); err != nil {
			return Result{}, err
		}
	}
	physFree := func(h string) int { return byID[h].Capacity - walkIn[h] - ambIn[h] }

	var fail error
	setFail := func(err error) {
		if err != nil && fail == nil {
			fail = err
		}
	}
	snapshots := func() map[string]bed.Snapshot {
		snaps, err := store.Snapshots(ctx)
		setFail(err)
		m := make(map[string]bed.Snapshot, len(snaps))
		for _, s := range snaps {
			m[s.ID] = s
		}
		return m
	}

	// 문 앞 대기: 예약 ID → 승계되면 실행할 입원 시도
	atDoor := map[string]func(){}
	must := func(r bed.Result, err error) bed.Result {
		setFail(err)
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
	report := func(h string, delta int) {
		c.at(c.now+opt.ReportLag, func() {
			reported[h] += delta
			setFail(store.SetCapacity(ctx, h, byID[h].Capacity-reported[h]))
			_, r, err := store.Tick(ctx, h) // 용량이 늘면 대기열 승계
			must(r, err)
		})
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

	for _, w := range sc.WalkIns {
		w := w
		c.at(w.At, func() {
			h := w.Hospital
			s := snapshots()[h]
			free := physFree(h)
			// 선점(SOFT/HARD)된 병상은 비워 둔다. 단 ViolationRate 확률로 어긴다.
			if free-(s.Soft+s.Hard) <= 0 && !(free > 0 && rng.Float64() < opt.ViolationRate) {
				res.WalkInsRefused++
				return
			}
			walkIn[h]++
			report(h, +1)
			c.at(c.now+w.LOS, func() {
				walkIn[h]--
				report(h, -1)
			})
		})
	}

	for _, inc := range sc.Incidents {
		inc := inc
		out := &Outcome{IncidentID: inc.ID, At: inc.At, Symptom: inc.Symptom, KTAS: inc.KTAS}
		req := inc.Symptom.Required()
		losD := patientLOS(sc.LOSSeed, inc.ID)
		resv := fmt.Sprintf("i%d", inc.ID)

		var dispatch func(from Point, first bool)
		dispatch = func(from Point, first bool) {
			depart := c.now
			snap := snapshots()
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
				pred := predictedDrive(from, h.Pos, sc.RushHour)
				cands = append(cands, cand{h, pred, pred + expectedWait(snap[h.ID], inc.KTAS)})
			}
			sort.Slice(cands, func(i, j int) bool { return cands[i].cost < cands[j].cost })

			var chosen cand
			locked := false
			for _, cd := range cands {
				if snap[cd.h.ID].Available <= 0 {
					continue
				}
				r := must(store.Reserve(ctx, bed.ReserveRequest{HospitalID: cd.h.ID, ReservationID: resv, AmbulanceID: resv, KTAS: inc.KTAS, ETA: cd.pred}))
				if r.State == bed.SoftLocked {
					chosen, locked = cd, true
					break
				}
			}
			if !locked { // 전부 만석: 비용 1순위 병원 대기열
				chosen = cands[0]
				must(store.Reserve(ctx, bed.ReserveRequest{HospitalID: chosen.h.ID, ReservationID: resv, AmbulanceID: resv, KTAS: inc.KTAS, ETA: chosen.pred, Enqueue: true}))
			}
			h := chosen.h
			drive := actualDrive(chosen.pred, inc.DriveNoise)

			if first && inc.CancelAt > 0 {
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
				var admit func()
				admit = func() {
					if physFree(h.ID) <= 0 {
						if out.Redirects < maxRedirects {
							// 선점했는데 실제 병상이 없다: 해제하고 이 자리에서 다시 고른다
							must(store.Release(ctx, h.ID, resv, "no_bed_on_arrival"))
							out.Redirects++
							c.at(c.now+redirectHandling, func() { dispatch(h.Pos, false) })
							return
						}
						// 재이송 상한: 선점을 쥔 채 문 앞에서 물리 병상이 날 때까지 기다린다
						must(store.RefreshETA(ctx, h.ID, resv, 5*time.Minute))
						c.at(c.now+time.Minute, admit)
						return
					}
					must(store.Confirm(ctx, h.ID, resv))
					must(store.Handover(ctx, h.ID, resv))
					ambIn[h.ID]++
					out.ToTreat, out.DoorWait, out.Hospital = c.now-inc.At, c.now-arrived, h.ID
					res.Outcomes = append(res.Outcomes, *out)
					c.at(c.now+losD, func() {
						ambIn[h.ID]--
						must(store.Discharge(ctx, h.ID, resv))
					})
				}
				m, err := store.Reservation(ctx, h.ID, resv)
				if err != nil {
					setFail(err)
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
		}

		c.at(inc.At+inc.SceneTime, func() { dispatch(inc.Pos, true) })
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
