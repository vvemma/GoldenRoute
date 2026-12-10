// Package projector 는 이벤트를 병원 및 병상 전이 이력으로 투영한다.
package projector

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/goldenroute/state/internal/bed"
	"github.com/goldenroute/state/internal/stream"
	"github.com/twmb/franz-go/pkg/kgo"
)

type Event struct {
	Hospital   *stream.HospitalStatus
	Transition *bed.Transition
}

type Store interface {
	WriteBatch(context.Context, []Event) error
}

// Project 는 저장이 성공한 뒤에만 처리한 레코드의 오프셋을 커밋한다.
func Project(ctx context.Context, store Store, records []*kgo.Record, commit func(context.Context, ...*kgo.Record) error, log *slog.Logger) error {
	events := make([]Event, 0, len(records))
	for _, record := range records {
		event, err := decode(record)
		if err != nil {
			log.Error("skip invalid record", "topic", record.Topic, "partition", record.Partition, "offset", record.Offset, "err", err)
			continue
		}
		events = append(events, event)
	}
	if len(events) > 0 {
		if err := store.WriteBatch(ctx, events); err != nil {
			return fmt.Errorf("write projection batch: %w", err)
		}
	}
	if err := commit(ctx, records...); err != nil {
		return fmt.Errorf("commit offsets: %w", err)
	}
	return nil
}

func decode(record *kgo.Record) (Event, error) {
	switch record.Topic {
	case stream.TopicBed:
		var t bed.Transition
		if err := json.Unmarshal(record.Value, &t); err != nil {
			return Event{}, fmt.Errorf("decode transition: %w", err)
		}
		if t.ReservationID == "" || t.HospitalID == "" || t.To == "" || t.At <= 0 {
			return Event{}, fmt.Errorf("invalid transition")
		}
		return Event{Transition: &t}, nil
	case stream.TopicHospital:
		var h stream.HospitalStatus
		if err := json.Unmarshal(record.Value, &h); err != nil {
			return Event{}, fmt.Errorf("decode hospital: %w", err)
		}
		if h.HospitalID == "" || h.Lat < -90 || h.Lat > 90 || h.Lng < -180 || h.Lng > 180 {
			return Event{}, fmt.Errorf("invalid hospital")
		}
		return Event{Hospital: &h}, nil
	default:
		return Event{}, fmt.Errorf("unexpected topic: %s", record.Topic)
	}
}

// Consume 는 최대 500건 또는 200ms 단위로 처리하며 실패 시 커밋하지 않고 종료한다.
func Consume(ctx context.Context, client *kgo.Client, store Store, log *slog.Logger) error {
	for ctx.Err() == nil {
		fetches := client.PollRecords(ctx, 500)
		if ctx.Err() != nil || fetches.IsClientClosed() {
			return ctx.Err()
		}
		fetches.EachError(func(topic string, partition int32, err error) {
			log.Warn("fetch", "topic", topic, "partition", partition, "err", err)
		})
		records := fetches.Records()
		if len(records) == 0 {
			client.AllowRebalance()
			continue
		}
		batchCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		for len(records) < 500 && batchCtx.Err() == nil {
			more := client.PollRecords(batchCtx, 500-len(records))
			more.EachError(func(topic string, partition int32, err error) {
				if batchCtx.Err() == nil {
					log.Warn("fetch", "topic", topic, "partition", partition, "err", err)
				}
			})
			records = append(records, more.Records()...)
		}
		cancel()
		if ctx.Err() != nil {
			client.AllowRebalance()
			return ctx.Err()
		}
		err := Project(ctx, store, records, client.CommitRecords, log)
		client.AllowRebalance()
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}
