package stream

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/goldenroute/state/internal/bed"
	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"
)

func relaySetup(t *testing.T) (*bed.Store, *redis.Client, *Relay, *[]*kgo.Record, *error) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	store, err := bed.NewStore(rdb)
	if err != nil {
		t.Fatal(err)
	}
	store.Now = func() time.Time { return t0 }
	var sent []*kgo.Record
	var fail error
	r := &Relay{Redis: rdb, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Batch: 3,
		Produce: func(_ context.Context, recs ...*kgo.Record) error {
			if fail != nil {
				return fail
			}
			sent = append(sent, recs...)
			return nil
		}}
	return store, rdb, r, &sent, &fail
}

// 상태 머신이 돌려준 전이와 아웃박스에서 릴레이가 내보낸 전이가 같은 순서·내용이어야 한다.
func TestRelayMatchesTransitions(t *testing.T) {
	store, rdb, relay, sent, _ := relaySetup(t)
	ctx := context.Background()
	must := func(r bed.Result, err error) []bed.Transition {
		if err != nil {
			t.Fatal(err)
		}
		return r.Transitions
	}
	if err := store.SetCapacity(ctx, "H", 1); err != nil {
		t.Fatal(err)
	}
	var want []bed.Transition
	want = append(want, must(store.Reserve(ctx, bed.ReserveRequest{HospitalID: "H", ReservationID: "a", KTAS: 2, ETA: time.Minute}))...)
	want = append(want, must(store.Reserve(ctx, bed.ReserveRequest{HospitalID: "H", ReservationID: "b", KTAS: 1, ETA: time.Minute, Enqueue: true}))...)
	want = append(want, must(store.Release(ctx, "H", "a", "cancel"))...) // b 승계
	want = append(want, must(store.Confirm(ctx, "H", "b"))...)
	want = append(want, must(store.Handover(ctx, "H", "b"))...)
	if len(want) != 6 {
		t.Fatalf("setup produced %d transitions", len(want))
	}

	n, err := relay.Drain(ctx) // Batch=3 이라 두 번에 나뉜다
	if err != nil || n != 6 {
		t.Fatalf("drain n=%d err=%v", n, err)
	}
	for i, r := range *sent {
		var got bed.Transition
		if err := json.Unmarshal(r.Value, &got); err != nil {
			t.Fatal(err)
		}
		if r.Topic != TopicBed || string(r.Key) != "H" || got != want[i] {
			t.Fatalf("#%d got %+v (%s/%s), want %+v", i, got, r.Topic, r.Key, want[i])
		}
	}
	if l, _ := rdb.XLen(ctx, outboxKey("H")).Result(); l != 0 {
		t.Fatalf("outbox not emptied: %d", l)
	}
	if n, _ := relay.Drain(ctx); n != 0 {
		t.Fatalf("second drain sent %d", n)
	}
}

// 발행이 실패하면 아웃박스에 남아 다음 Drain 에서 다시 나간다(유실 없음).
func TestRelayKeepsOnProduceFailure(t *testing.T) {
	store, _, relay, sent, fail := relaySetup(t)
	ctx := context.Background()
	_ = store.SetCapacity(ctx, "H", 2)
	if _, err := store.Reserve(ctx, bed.ReserveRequest{HospitalID: "H", ReservationID: "a", KTAS: 3, ETA: time.Minute}); err != nil {
		t.Fatal(err)
	}
	*fail = errors.New("broker down")
	if _, err := relay.Drain(ctx); err == nil {
		t.Fatal("expected error")
	}
	*fail = nil
	if n, err := relay.Drain(ctx); err != nil || n != 1 || len(*sent) != 1 {
		t.Fatalf("retry n=%d err=%v sent=%d", n, err, len(*sent))
	}
}
