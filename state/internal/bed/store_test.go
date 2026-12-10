package bed

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newTestStore(t *testing.T) (*Store, *clock) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { rdb.Close() })
	s, err := NewStore(rdb)
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)}
	s.Now = c.now
	return s, c
}

// must 는 테스트 끝에서 오류를 확인하지 않고 결과만 쓰는 호출용이다.
func must(r Result, err error) Result {
	if err != nil {
		panic(err)
	}
	return r
}

func req(id string, ktas int, eta time.Duration) ReserveRequest {
	return ReserveRequest{HospitalID: "H1", ReservationID: id, AmbulanceID: "amb-" + id, KTAS: ktas, ETA: eta, Enqueue: true}
}

func TestFullLifecycle(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	if err := s.SetCapacity(ctx, "H1", 1); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		name string
		call func() (Result, error)
		want string
	}{
		{"reserve", func() (Result, error) { return s.Reserve(ctx, req("r1", 2, 8*time.Minute)) }, SoftLocked},
		{"confirm", func() (Result, error) { return s.Confirm(ctx, "H1", "r1") }, HardLocked},
		{"handover", func() (Result, error) { return s.Handover(ctx, "H1", "r1") }, Occupied},
		{"discharge", func() (Result, error) { return s.Discharge(ctx, "H1", "r1") }, Completed},
	}
	for _, st := range steps {
		r, err := st.call()
		if err != nil {
			t.Fatal(err)
		}
		if !r.OK || r.State != st.want {
			t.Fatalf("%s: got ok=%v state=%s, want %s", st.name, r.OK, r.State, st.want)
		}
	}
	avail, _, err := s.Tick(ctx, "H1")
	if err != nil || avail != 1 {
		t.Fatalf("after discharge available=%d err=%v, want 1", avail, err)
	}
}

// 잔여 병상 1개에 구급차 100대가 동시에 달려들어도 선점은 정확히 1건이어야 한다.
func TestConcurrentReserveSingleWinner(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	_ = s.SetCapacity(ctx, "H1", 1)

	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := ReserveRequest{HospitalID: "H1", ReservationID: fmt.Sprintf("r%d", i), AmbulanceID: "a", KTAS: 3, ETA: time.Minute}
			res, err := s.Reserve(ctx, r)
			if err != nil {
				t.Error(err)
				return
			}
			if res.State == SoftLocked {
				wins.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("winners = %d, want 1", wins.Load())
	}
}

// TTL(ETA+버퍼)이 지나면 선점이 풀리고 대기열 차순위가 승계한다.
func TestTTLExpiryPromotesQueue(t *testing.T) {
	s, c := newTestStore(t)
	ctx := context.Background()
	_ = s.SetCapacity(ctx, "H1", 1)

	must(s.Reserve(ctx, req("r1", 3, 10*time.Minute)))
	if r := must(s.Reserve(ctx, req("r2", 3, 10*time.Minute))); r.State != Queued {
		t.Fatalf("r2 state = %s, want QUEUED", r.State)
	}

	c.advance(10*time.Minute + s.Buffer + time.Millisecond)
	_, res, err := s.Tick(ctx, "H1")
	if err != nil {
		t.Fatal(err)
	}
	want := []Transition{
		{ReservationID: "r1", From: SoftLocked, To: Released, Reason: "ttl_expired"},
		{ReservationID: "r2", From: Queued, To: SoftLocked, Reason: "promoted"},
	}
	if len(res.Transitions) != len(want) {
		t.Fatalf("transitions = %+v", res.Transitions)
	}
	for i, w := range want {
		g := res.Transitions[i]
		if g.ReservationID != w.ReservationID || g.From != w.From || g.To != w.To || g.Reason != w.Reason {
			t.Fatalf("transition %d = %+v, want %+v", i, g, w)
		}
	}
}

// 노쇼(취소) 해제는 같은 스크립트 호출 안에서 대기열에 승계된다 → 유휴 시간 0.
func TestReleaseHandsOverToMostUrgent(t *testing.T) {
	s, c := newTestStore(t)
	ctx := context.Background()
	_ = s.SetCapacity(ctx, "H1", 1)

	must(s.Reserve(ctx, req("r1", 3, 5*time.Minute)))
	must(s.Reserve(ctx, req("mild", 4, 5*time.Minute)))
	c.advance(time.Second)
	must(s.Reserve(ctx, req("severe", 1, 5*time.Minute))) // 늦게 왔지만 KTAS 1

	r := must(s.Release(ctx, "H1", "r1", "reroute"))
	if !r.OK || len(r.Transitions) != 2 {
		t.Fatalf("release result = %+v", r)
	}
	if got := r.Transitions[1]; got.ReservationID != "severe" || got.To != SoftLocked {
		t.Fatalf("promoted = %+v, want severe → SOFT_LOCKED", got)
	}
}

func TestRefreshExtendsTTL(t *testing.T) {
	s, c := newTestStore(t)
	ctx := context.Background()
	_ = s.SetCapacity(ctx, "H1", 1)

	must(s.Reserve(ctx, req("r1", 2, 5*time.Minute)))
	c.advance(4 * time.Minute)
	must(s.RefreshETA(ctx, "H1", "r1", 8*time.Minute)) // 정체로 ETA 증가
	c.advance(7 * time.Minute)                            // 원래 TTL(10분)은 지났다
	if r := must(s.Confirm(ctx, "H1", "r1")); r.State != HardLocked {
		t.Fatalf("confirm after refresh = %s, want HARD_LOCKED", r.State)
	}
}

func TestReserveIsIdempotent(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	_ = s.SetCapacity(ctx, "H1", 2)

	must(s.Reserve(ctx, req("r1", 2, time.Minute)))
	r := must(s.Reserve(ctx, req("r1", 2, time.Minute)))
	if r.State != SoftLocked || len(r.Transitions) != 0 {
		t.Fatalf("retry = %+v, want SOFT_LOCKED with no transitions", r)
	}
	if avail, _, _ := s.Tick(ctx, "H1"); avail != 1 {
		t.Fatalf("available = %d, want 1", avail)
	}
}
