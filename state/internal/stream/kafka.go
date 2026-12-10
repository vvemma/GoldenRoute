package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/goldenroute/state/internal/bed"
	"github.com/twmb/franz-go/pkg/kgo"
)

// KafkaSink 는 상태 전이를 bed.events 로 내보낸다. 키가 hospitalId 라서
// 한 병원의 전이는 한 파티션에 발생 순서대로 쌓인다.
//
// Redis 커밋 뒤에 발행하므로, 그 사이 프로세스가 죽으면 이벤트가 빠질 수 있다.
// (보완책: Redis Stream 아웃박스 → 릴레이. docs/architecture.md §3)
type KafkaSink struct {
	Client *kgo.Client
	Log    *slog.Logger
}

func (k KafkaSink) Publish(ctx context.Context, ts []bed.Transition) {
	if len(ts) == 0 {
		return
	}
	recs := make([]*kgo.Record, 0, len(ts))
	for _, t := range ts {
		b, _ := json.Marshal(t)
		recs = append(recs, &kgo.Record{Topic: TopicBed, Key: []byte(t.HospitalID), Value: b})
	}
	if err := k.Client.ProduceSync(ctx, recs...).FirstErr(); err != nil {
		k.Log.Error("publish bed.events", "err", err, "n", len(recs))
	}
}

// Consume 는 hospital.events · dispatch.events · telemetry.gps 를 읽어 Worker 에 넘긴다.
// 처리 후에만 오프셋을 표시(at-least-once)하므로 Worker 의 처리는 멱등이어야 한다
// (Reserve 는 예약 ID 로 멱등, Confirm·Release 는 이미 넘어간 상태면 no-op).
func Consume(ctx context.Context, cl *kgo.Client, w *Worker, log *slog.Logger) {
	for {
		fetches := cl.PollFetches(ctx)
		if fetches.IsClientClosed() || ctx.Err() != nil {
			return
		}
		fetches.EachError(func(topic string, p int32, err error) {
			log.Warn("fetch", "topic", topic, "partition", p, "err", err)
		})
		fetches.EachRecord(func(r *kgo.Record) {
			handleWithRetry(ctx, w, r, log)
			cl.MarkCommitRecords(r)
		})
		cl.AllowRebalance() // 처리 중인 배치를 끝낸 뒤에만 파티션을 넘긴다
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
