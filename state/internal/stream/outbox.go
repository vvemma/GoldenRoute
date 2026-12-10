package stream

import (
	"context"
	"encoding/json"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/goldenroute/state/internal/bed"
	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Relay 는 병원별 Redis Stream 아웃박스(gr:{h}:outbox)를 bed.events 로 옮긴다.
//
// 전이는 상태 변경과 같은 Lua 호출 안에서 아웃박스에 쌓이므로, 프로세스가 Redis 커밋 직후에
// 죽어도 이벤트가 사라지지 않는다. 릴레이는 브로커가 확인한 항목만 XDEL 하므로 발행과 삭제
// 사이에 죽으면 같은 이벤트가 한 번 더 나간다(at-least-once). 소비자(projector 의 유니크 키,
// 대시보드)는 중복에 안전하다.
//
// 병원 하나의 아웃박스는 순서대로 읽어 같은 키(hospitalId)로 발행하므로 파티션 안 순서가 유지된다.
type Relay struct {
	Redis redis.UniversalClient
	// Produce 는 레코드를 동기로 발행한다. 보통 kgo.Client.ProduceSync(...).FirstErr.
	Produce func(ctx context.Context, recs ...*kgo.Record) error
	Log     *slog.Logger
	Batch   int64 // 병원당 한 번에 읽을 항목 수(기본 1000)

	mu   sync.Mutex // 한 프로세스 안에서 같은 항목을 두 번 발행하지 않도록
	kick chan struct{}
	once sync.Once
}

func (r *Relay) init() {
	r.once.Do(func() {
		r.kick = make(chan struct{}, 1)
		if r.Batch == 0 {
			r.Batch = 1000
		}
	})
}

// Kick 은 기다리지 않고 릴레이를 깨운다.
func (r *Relay) Kick() {
	r.init()
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Run 은 Kick 이나 주기(every)마다 아웃박스를 비운다. ctx 가 끝나면 마지막으로 한 번 비우고 돌아온다.
func (r *Relay) Run(ctx context.Context, every time.Duration) {
	r.init()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			fctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if _, err := r.Drain(fctx); err != nil {
				r.Log.Error("outbox drain on shutdown", "err", err)
			}
			cancel()
			return
		case <-r.kick:
		case <-t.C:
		}
		if _, err := r.Drain(ctx); err != nil && ctx.Err() == nil {
			r.Log.Warn("outbox drain", "err", err)
		}
	}
}

// Drain 은 모든 병원의 아웃박스가 빌 때까지 발행·삭제를 되풀이하고 옮긴 건수를 돌려준다.
func (r *Relay) Drain(ctx context.Context) (int, error) {
	r.init()
	r.mu.Lock()
	defer r.mu.Unlock()
	total := 0
	for {
		n, more, err := r.drainOnce(ctx)
		total += n
		if err != nil || !more {
			return total, err
		}
	}
}

func (r *Relay) drainOnce(ctx context.Context) (n int, more bool, err error) {
	hs, err := r.Redis.SMembers(ctx, "gr:hospitals").Result()
	if err != nil || len(hs) == 0 {
		return 0, false, err
	}
	pipe := r.Redis.Pipeline()
	cmds := make([]*redis.XMessageSliceCmd, len(hs))
	for i, h := range hs {
		cmds[i] = pipe.XRangeN(ctx, outboxKey(h), "-", "+", r.Batch)
	}
	if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
		return 0, false, err
	}

	var recs []*kgo.Record
	ids := map[string][]string{}
	for i, h := range hs {
		msgs, _ := cmds[i].Result()
		if int64(len(msgs)) == r.Batch {
			more = true
		}
		for _, m := range msgs {
			t := toTransition(h, m.Values)
			b, _ := json.Marshal(t)
			recs = append(recs, &kgo.Record{Topic: TopicBed, Key: []byte(h), Value: b})
			ids[h] = append(ids[h], m.ID)
		}
	}
	if len(recs) == 0 {
		return 0, false, nil
	}
	if err := r.Produce(ctx, recs...); err != nil {
		return 0, false, err // 지우지 않았으니 다음 번에 다시 나간다
	}
	del := r.Redis.Pipeline()
	for h, xs := range ids {
		del.XDel(ctx, outboxKey(h), xs...)
	}
	if _, err := del.Exec(ctx); err != nil {
		return len(recs), false, err
	}
	return len(recs), more, nil
}

func outboxKey(h string) string { return "gr:{" + h + "}:outbox" }

func toTransition(h string, v map[string]any) bed.Transition {
	str := func(k string) string { s, _ := v[k].(string); return s }
	at, _ := strconv.ParseInt(str("at"), 10, 64)
	return bed.Transition{ReservationID: str("r"), HospitalID: h, From: str("f"), To: str("t"), Reason: str("why"), At: at}
}

// OutboxSink 는 api.Sink·Worker.Sink 자리에 들어간다. 이벤트는 이미 아웃박스에 있으므로
// Publish 는 릴레이를 깨우기만 하고, Flush(소비 배치 끝)는 바로 비워 지연을 줄인다.
type OutboxSink struct{ Relay *Relay }

func (s OutboxSink) Publish(context.Context, []bed.Transition) { s.Relay.Kick() }

func (s OutboxSink) Flush(ctx context.Context) error {
	_, err := s.Relay.Drain(ctx)
	return err
}
