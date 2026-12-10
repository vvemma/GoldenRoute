// projector: 병원과 병상 전이 이벤트를 PostGIS 에 투영한다.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/goldenroute/state/internal/projector"
	"github.com/goldenroute/state/internal/stream"
	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kgo"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	brokers, databaseURL := os.Getenv("KAFKA_BROKERS"), os.Getenv("DATABASE_URL")
	if brokers == "" || databaseURL == "" {
		log.Error("KAFKA_BROKERS and DATABASE_URL are required")
		os.Exit(1)
	}
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		log.Error("connect database", "err", err)
		os.Exit(1)
	}
	defer conn.Close(context.Background())

	client, err := kgo.NewClient(
		kgo.SeedBrokers(strings.Split(brokers, ",")...),
		kgo.ConsumerGroup("projector"),
		kgo.ConsumeTopics(stream.TopicBed, stream.TopicHospital),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
	)
	if err != nil {
		log.Error("create consumer", "err", err)
		os.Exit(1)
	}
	defer client.Close()

	if err := projector.Consume(ctx, client, &projector.Postgres{Conn: conn}, log); err != nil && !errors.Is(err, context.Canceled) {
		log.Error("projector stopped", "err", err)
		os.Exit(1)
	}
}
