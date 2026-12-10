package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/goldenroute/state/internal/bed"
	"github.com/twmb/franz-go/pkg/kgo"
)

// KafkaSink 는 상태 전이를 bed.events 로 내보낸다. 키가 hospitalId 라서
// 한 병원의 전이는 한 파티션에 발생 순서대로 쌓인다(멱등 프로듀서가 파티션 내 순서를 지킨다).
//
// 발행은 비동기다. 레코드마다 브로커 확인을 기다리면 소비 루프가 그만큼 직렬로 막혀
// 동시 배차 1,000건에서 p99 가 수백 ms 로 늘었다(docs/loadtest.md). 소비 루프는 배치 끝에
// Flush 로 한꺼번에 기다린 뒤 오프셋을 표시한다.
//
// Redis 커밋 뒤에 발행하므로, 그 사이 프로세스가 죽으면 이벤트가 빠질 수 있다.
// (보완책: Redis Stream 아웃박스 → 릴레이. docs/architecture.md §3)
type KafkaSink struct {
	Client *kgo.Client
	Log    *slog.Logger
}

func (k KafkaSink) Publish(ctx context.Context, ts []bed.Transition) {
	// HTTP 요청 ctx 는 응답과 함께 취소되므로, 취소되면 아직 안 나간 레코드가 버려진다. 떼어 낸다.
	ctx = context.WithoutCancel(ctx)
	for _, t := range ts {
		b, _ := json.Marshal(t)
		k.Client.Produce(ctx, &kgo.Record{Topic: TopicBed, Key: []byte(t.HospitalID), Value: b}, func(r *kgo.Record, err error) {
			if err != nil {
				k.Log.Error("publish bed.events", "err", err, "hospitalId", string(r.Key))
			}
		})
	}
}

// Flush 는 지금까지 Publish 한 레코드가 브로커에 확인될 때까지 기다린다.
func (k KafkaSink) Flush(ctx context.Context) error { return k.Client.Flush(ctx) }

// flusher 는 비동기 Sink 가 배치 경계에서 발행 완료를 기다릴 수 있게 한다.
type flusher interface{ Flush(context.Context) error }

// Consume 는 hospital.events · dispatch.events · telemetry.gps 를 읽어 Worker 에 넘긴다.
// 처리 후에만 오프셋을 표시(at-least-once)하므로 Worker 의 처리는 멱등이어야 한다
// (Reserve 는 예약 ID 로 멱등, Confirm·Release 는 이미 넘어간 상태면 no-op).
//
// 한 번 가져온 배치 안에서 레코드 키(구급차·병원 ID)별로 병렬 처리한다. 같은 키의 레코드는
// 같은 파티션에 들어오고 여기서도 순서대로 처리되므로 키 단위 순서는 그대로다. 서로 다른 키
// 사이(예: 같은 병원의 마지막 병상을 노리는 두 구급차)의 처리 순서는 오프셋 순서와 다를 수 있다.
// 선점은 Lua 로 원자적이라 병상 수를 넘지 않고, 대기열은 KTAS 우선이라 결과의 공정성은 유지된다.
// 서로 다른 토픽 사이의 순서는 원래도 보장하지 않았다(트랙이 아직 없는 텔레메트리는 무시된다).
func Consume(ctx context.Context, cl *kgo.Client, w *Worker, log *slog.Logger) {
	for {
		fetches := cl.PollFetches(ctx)
		if fetches.IsClientClosed() || ctx.Err() != nil {
			return
		}
		fetches.EachError(func(topic string, p int32, err error) {
			log.Warn("fetch", "topic", topic, "partition", p, "err", err)
		})
		ProcessFetches(ctx, fetches, w, log)
		cl.MarkCommitRecords(fetches.Records()...)
		cl.AllowRebalance() // 처리 중인 배치를 끝낸 뒤에만 파티션을 넘긴다
	}
}

// MaxParallel 은 한 배치에서 동시에 처리할 키 그룹 수의 상한이다(Redis 연결 풀 기본 크기 이하).
var MaxParallel = 64

// ProcessFetches 는 배치를 키별로 병렬 처리하고, 비동기 Sink 면 발행 완료까지 기다린다.
func ProcessFetches(ctx context.Context, fetches kgo.Fetches, w *Worker, log *slog.Logger) {
	var groups [][]*kgo.Record
	fetches.EachPartition(func(p kgo.FetchTopicPartition) {
		idx := map[string]int{}
		for _, r := range p.Records {
			k := string(r.Key)
			i, ok := idx[k]
			if !ok {
				i = len(groups)
				idx[k] = i
				groups = append(groups, nil)
			}
			groups[i] = append(groups[i], r)
		}
	})
	sem := make(chan struct{}, MaxParallel)
	var wg sync.WaitGroup
	for _, g := range groups {
		wg.Add(1)
		sem <- struct{}{}
		go func(recs []*kgo.Record) {
			defer func() { <-sem; wg.Done() }()
			for _, r := range recs {
				handleWithRetry(ctx, w, r, log)
			}
		}(g)
	}
	wg.Wait()
	if f, ok := w.Sink.(flusher); ok {
		if err := f.Flush(ctx); err != nil {
			log.Error("flush bed.events", "err", err)
		}
	}
}

func handleWithRetry(ctx context.Context, w *Worker, r *kgo.Record, log *slog.Logger) {
	backoff := 50 * time.Millisecond
	for attempt := 1; ; attempt++ {
		err := w.Handle(ctx, r.Topic, r.Value)
		switch {
		case err == nil:
			return
		case errors.Is(err, ErrPoison):
			log.Error("skip poison record", "topic", r.Topic, "offset", r.Offset, "err", err)
			return
		case attempt >= 5 || ctx.Err() != nil:
			log.Error("give up record", "topic", r.Topic, "offset", r.Offset, "err", err)
			return
		}
		log.Warn("retry record", "topic", r.Topic, "offset", r.Offset, "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
			backoff *= 2
		}
	}
}

// NewConsumerClient 는 소비자 그룹 클라이언트를 만든다.
func NewConsumerClient(brokers []string, group string) (*kgo.Client, error) {
	instanceID := os.Getenv("KAFKA_INSTANCE_ID")
	if instanceID == "" {
		var err error
		instanceID, err = os.Hostname()
		if err != nil {
			return nil, fmt.Errorf("kafka instance hostname: %w", err)
		}
		if instanceID == "" {
			return nil, errors.New("kafka instance hostname is empty")
		}
	}
	return kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumerGroup(group),
		kgo.InstanceID(instanceID),
		// 재시작에 시간을 주면서 장애 시 파티션 재할당 대기를 제한한다.
		kgo.SessionTimeout(10*time.Second),
		kgo.ConsumeTopics(TopicHospital, TopicDispatch, TopicTelemetry),
		kgo.AutoCommitMarks(),
		kgo.BlockRebalanceOnPoll(),
	)
}

// NewProducerClient 는 멱등 프로듀서(franz-go 기본값) 클라이언트를 만든다.
func NewProducerClient(brokers []string) (*kgo.Client, error) {
	return kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ProducerLinger(0),
	)
}
