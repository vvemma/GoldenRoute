package stream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

// flusher 는 Sink 가 소비 배치 경계에서 발행을 마무리할 수 있게 한다(OutboxSink 는 아웃박스를 비운다).
type flusher interface{ Flush(context.Context) error }

// Consume 는 hospital.events · dispatch.events · telemetry.gps 를 읽어 Worker 에 넘긴다.
// 처리 후에만 오프셋을 표시(at-least-once)하므로 Worker 의 처리는 멱등이어야 한다
// (Reserve 는 예약 ID 로 멱등, Confirm·Release 는 이미 넘어간 상태면 no-op).
//
// 한 번 가져온 배치를 "순서 단위"로 묶어 단위끼리는 병렬로, 단위 안에서는 순서대로 처리한다.
//   - dispatch.events·hospital.events → 병원 ID. 병상 경쟁의 단위가 병원이므로, 같은 병원을 노리는
//     배차는 파티션이 달라도 생산 시각 순서(선착순)로 처리되고, 병원 등록이 그 뒤 배차보다 먼저 처리된다.
//     같은 구급차의 assign → cancel 도 같은 병원이라 순서가 지켜진다.
//   - telemetry.gps → 구급차 ID.
//
// 선점은 Lua 로 원자적이라 어떤 경우에도 병상 수를 넘지 않는다. 구급차의 배차와 텔레메트리처럼 서로 다른
// 단위 사이의 순서는 보장하지 않는다(원래도 토픽이 달라 보장되지 않았고, 트랙이 없는 텔레메트리는 무시된다).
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

// ProcessFetches 는 배치를 순서 단위별로 병렬 처리하고, Sink 가 flusher 면 배치 끝에 발행을 마무리한다.
func ProcessFetches(ctx context.Context, fetches kgo.Fetches, w *Worker, log *slog.Logger) {
	idx := map[string]int{}
	var groups [][]*kgo.Record
	fetches.EachRecord(func(r *kgo.Record) {
		k := orderKey(r)
		i, ok := idx[k]
		if !ok {
			i = len(groups)
			idx[k] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], r)
	})
	for _, g := range groups {
		// 파티션이 섞인 단위는 생산 시각 순으로. 같은 파티션 안의 순서는 안정 정렬로 보존된다.
		sort.SliceStable(g, func(i, j int) bool { return g[i].Timestamp.Before(g[j].Timestamp) })
	}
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

// orderKey 는 레코드의 순서 단위다. 병원 ID 를 못 읽으면 레코드 키로 대신한다.
func orderKey(r *kgo.Record) string {
	switch r.Topic {
	case TopicDispatch, TopicHospital:
		var v struct {
			HospitalID string `json:"hospitalId"`
		}
		if json.Unmarshal(r.Value, &v) == nil && v.HospitalID != "" {
			return "H:" + v.HospitalID
		}
	}
	return r.Topic + ":" + string(r.Key)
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
