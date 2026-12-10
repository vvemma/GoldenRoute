// nemcsync 는 공공데이터의 서울 응급의료기관 현황을 hospital.events 로 발행한다.
// NEMC_SERVICE_KEY 에는 공공데이터포털의 디코딩(Decoding) 키를 지정한다.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/goldenroute/state/internal/nemc"
	"github.com/goldenroute/state/internal/stream"
	"github.com/twmb/franz-go/pkg/kgo"
)

type source interface {
	Hospitals(context.Context) (map[string]nemc.Hospital, error)
	Statuses(context.Context, map[string]nemc.Hospital) ([]stream.HospitalStatus, error)
}

func recordsFor(statuses []stream.HospitalStatus) ([]*kgo.Record, error) {
	records := make([]*kgo.Record, 0, len(statuses))
	for _, s := range statuses {
		b, err := json.Marshal(s)
		if err != nil {
			return nil, fmt.Errorf("병원 현황 인코딩 실패: %w", err)
		}
		records = append(records, &kgo.Record{Topic: stream.TopicHospital, Key: []byte(s.HospitalID), Value: b})
	}
	return records, nil
}

func syncOnce(ctx context.Context, src source, hospitals *map[string]nemc.Hospital, publish func(context.Context, []stream.HospitalStatus) error, log *slog.Logger) {
	if *hospitals == nil {
		h, err := src.Hospitals(ctx)
		if err != nil {
			log.Warn("기본정보 조회 실패, 다음 주기에 재시도", "err", err)
			return
		}
		*hospitals = h
	}
	statuses, err := src.Statuses(ctx, *hospitals)
	if err != nil {
		log.Warn("가용병상 조회 실패, 다음 주기에 재시도", "err", err)
		return
	}
	if err := publish(ctx, statuses); err != nil {
		log.Warn("병원 현황 발행 실패, 다음 주기에 재시도", "err", err)
	}
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	interval := 60 * time.Second
	if v := os.Getenv("SYNC_INTERVAL"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			log.Warn("잘못된 SYNC_INTERVAL, 기본값 사용", "interval", v)
		} else {
			interval = d
		}
	}
	key := os.Getenv("NEMC_SERVICE_KEY")
	if strings.TrimSpace(key) == "" {
		log.Warn("NEMC_SERVICE_KEY 가 비어 있음")
	}
	brokers := os.Getenv("KAFKA_BROKERS")
	if brokers == "" {
		brokers = "localhost:19092"
	}
	prod, err := stream.NewProducerClient(strings.Split(brokers, ","))
	if err != nil {
		log.Error("Kafka 생산자 생성 실패", "err", err)
		return
	}
	defer prod.Close()
	src := nemc.NewClient(key, log)
	publish := func(ctx context.Context, statuses []stream.HospitalStatus) error {
		records, err := recordsFor(statuses)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return prod.ProduceSync(ctx, records...).FirstErr()
	}
	var hospitals map[string]nemc.Hospital
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		syncOnce(ctx, src, &hospitals, publish, log)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
