// stated: 병상 선점 상태 서비스.
//
//	REDIS_ADDR  (기본 localhost:6379)
//	HTTP_ADDR   (기본 :8080)
//	SWEEP_MS    TTL 회수 주기 (기본 500ms — KPI "노쇼 해제 3초 이내"의 상한을 정한다)
//	KAFKA_BROKERS  쉼표 구분 브로커 목록. 비우면 Redpanda 없이 HTTP 전용·로그 출력으로 돈다.
//	KAFKA_GROUP    소비자 그룹 (기본 stated)
//	KAFKA_INSTANCE_ID  그룹 내 고유하고 재시작 후에도 유지되는 ID (기본 호스트명)
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/goldenroute/state/internal/api"
	"github.com/goldenroute/state/internal/bed"
	"github.com/goldenroute/state/internal/gateway"
	"github.com/goldenroute/state/internal/noshow"
	"github.com/goldenroute/state/internal/stream"
	"github.com/redis/go-redis/v9"
	"github.com/twmb/franz-go/pkg/kgo"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rdb := redis.NewClient(&redis.Options{Addr: env("REDIS_ADDR", "localhost:6379")})
	store, err := bed.NewStore(rdb)
	if err != nil {
		log.Error("store", "err", err)
		os.Exit(1)
	}
	var sink api.Sink = api.LogSink{Log: log}
	mux := http.NewServeMux()

	if b := os.Getenv("KAFKA_BROKERS"); b != "" {
		brokers := strings.Split(b, ",")
		prod, err := stream.NewProducerClient(brokers)
		if err != nil {
			log.Error("kafka producer", "err", err)
			os.Exit(1)
		}
		defer prod.Close()
		// bed.events 는 Lua 가 쌓은 아웃박스를 릴레이가 옮긴다. 종료 시 마지막으로 비운 뒤 프로듀서를 닫는다.
		relay := &stream.Relay{Redis: rdb, Log: log, Produce: func(ctx context.Context, recs ...*kgo.Record) error {
			return prod.ProduceSync(ctx, recs...).FirstErr()
		}}
		relayDone := make(chan struct{})
		go func() { defer close(relayDone); relay.Run(ctx, 200*time.Millisecond) }()
		defer func() { <-relayDone }()
		sink = stream.OutboxSink{Relay: relay}

		cons, err := stream.NewConsumerClient(brokers, env("KAFKA_GROUP", "stated"))
		if err != nil {
			log.Error("kafka consumer", "err", err)
			os.Exit(1)
		}
		w := &stream.Worker{Store: store, Redis: rdb, Policy: noshow.DefaultPolicy(), Sink: sink, Log: log}
		consumerDone := make(chan struct{})
		go func() {
			defer close(consumerDone)
			stream.Consume(ctx, cons, w, log)
		}()
		defer func() {
			<-consumerDone
			// 정적 멤버는 보통 탈퇴 요청 없이 닫혀 재시작 시 기존 할당을 유지한다.
			cons.CloseAllowingRebalance()
		}()
		hub := gateway.NewHub(log)
		if err := hub.Run(ctx, brokers, stream.TopicBed, stream.TopicDispatch, stream.TopicTelemetry); err != nil {
			log.Error("gateway", "err", err)
			os.Exit(1)
		}
		mux.Handle("GET /stream", hub)
		log.Info("redpanda connected", "brokers", brokers)
	}

	sweep, _ := strconv.Atoi(env("SWEEP_MS", "500"))
	go sweeper(ctx, store, sink, time.Duration(sweep)*time.Millisecond, log)

	mux.Handle("/", (&api.Server{Store: store, Sink: sink}).Routes())
	srv := &http.Server{Addr: env("HTTP_ADDR", ":8080"), Handler: mux}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	log.Info("stated listening", "addr", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("http", "err", err)
		os.Exit(1)
	}
}

// sweeper 는 요청이 없는 병원도 TTL 만료를 제때 회수하도록 주기적으로 tick 한다.
func sweeper(ctx context.Context, store *bed.Store, sink api.Sink, every time.Duration, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			hs, err := store.Hospitals(ctx)
			if err != nil {
				log.Warn("sweep", "err", err)
				continue
			}
			for _, h := range hs {
				if _, res, err := store.Tick(ctx, h); err == nil {
					sink.Publish(ctx, res.Transitions)
				}
			}
		}
	}
}
