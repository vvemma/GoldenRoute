package stream

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/goldenroute/state/internal/bed"
	"github.com/twmb/franz-go/pkg/kgo"
)

type lockedSink struct {
	mu      sync.Mutex
	got     []bed.Transition
	flushes int
}

func (s *lockedSink) Publish(_ context.Context, ts []bed.Transition) {
	s.mu.Lock()
	s.got = append(s.got, ts...)
	s.mu.Unlock()
}

func (s *lockedSink) Flush(context.Context) error {
	s.mu.Lock()
	s.flushes++
	s.mu.Unlock()
	return nil
}

func rec(t *testing.T, topic string, v any) *kgo.Record {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return &kgo.Record{Topic: topic, Value: b}
}

func keyed(r *kgo.Record, key string) *kgo.Record {
	r.Key = []byte(key)
	return r
}

// 키(구급차)별로 병렬 처리해도 병상 수를 넘겨 선점하지 않고, 같은 키(같은 구급차)의
// assign → cancel 순서가 지켜지며, 배치 끝에 Flush 가 한 번 불린다.
func TestProcessFetchesParallel(t *testing.T) {
	w, _ := setup(t)
	sink := &lockedSink{}
	w.Sink = sink
	ctx := context.Background()
	if err := w.Store.SetCapacity(ctx, "SNUH", 5); err != nil {
		t.Fatal(err)
	}

	const parts, perPart = 6, 20
	var ps []kgo.FetchPartition
	for p := 0; p < parts; p++ {
		var recs []*kgo.Record
		for i := 0; i < perPart; i++ {
			amb, resv := fmt.Sprintf("A%d-%d", p, i), fmt.Sprintf("R%d-%d", p, i)
			recs = append(recs, keyed(rec(t, TopicDispatch, assign(amb, resv, 3)), amb))
			if i%2 == 0 { // 짝수는 바로 취소: 순서가 뒤집히면 취소가 먼저 와서 no-op 이 되고 선점이 남는다
				recs = append(recs, keyed(rec(t, TopicDispatch, Dispatch{Type: "cancel", ReservationID: resv, AmbulanceID: amb, HospitalID: "SNUH"}), amb))
			}
		}
		ps = append(ps, kgo.FetchPartition{Partition: int32(p), Records: recs})
	}
	fetches := kgo.Fetches{{Topics: []kgo.FetchTopic{{Topic: TopicDispatch, Partitions: ps}}}}

	ProcessFetches(ctx, fetches, w, slog.New(slog.NewTextHandler(io.Discard, nil)))

	snaps, err := w.Store.Snapshots(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := snaps[0]
	if s.Soft+s.Hard+s.Occupied > s.Capacity {
		t.Fatalf("over-reserved: %+v", s)
	}
	// 취소되지 않은 예약(홀수) 60건 중 5건만 선점, 나머지는 대기열
	if s.Soft != 5 || s.Queued != parts*perPart/2-5 {
		t.Fatalf("want soft=5 queued=%d, got %+v", parts*perPart/2-5, s)
	}
	for p := 0; p < parts; p++ {
		for i := 0; i < perPart; i += 2 {
			m, err := w.Store.Reservation(ctx, "SNUH", fmt.Sprintf("R%d-%d", p, i))
			if err != nil {
				t.Fatal(err)
			}
			if m["state"] != bed.Released {
				t.Fatalf("R%d-%d: cancel must win after assign, state=%q", p, i, m["state"])
			}
		}
	}
	if sink.flushes != 1 {
		t.Fatalf("flushes = %d, want 1", sink.flushes)
	}
}
