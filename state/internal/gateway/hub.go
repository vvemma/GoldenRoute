// Package gateway 는 Redpanda 토픽을 관제 화면에 Server-Sent Events 로 흘려보낸다.
//
// 소비자 그룹 없이 각 토픽의 끝에서부터 읽는다. stated 인스턴스마다 자기 화면 접속자에게
// 같은 스트림을 보내야 하므로 그룹으로 파티션을 나누면 안 된다.
package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
)

type message struct {
	topic string
	data  []byte
}

// Hub 는 접속한 화면들에 레코드를 나눠 준다. 느린 접속자는 기다리지 않고 그 레코드를 버린다
// (화면은 다음 GPS 표본과 병원 현황 폴링으로 곧 따라잡는다).
type Hub struct {
	mu      sync.Mutex
	clients map[chan message]struct{}
	Dropped uint64
	Log     *slog.Logger
}

func NewHub(log *slog.Logger) *Hub {
	return &Hub{clients: map[chan message]struct{}{}, Log: log}
}

func (h *Hub) broadcast(m message) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.clients {
		select {
		case c <- m:
		default:
			h.Dropped++
		}
	}
}

// Run 은 topics 를 끝에서부터 읽어 접속자에게 전달한다.
func (h *Hub) Run(ctx context.Context, brokers []string, topics ...string) error {
	cl, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ConsumeTopics(topics...),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()),
	)
	if err != nil {
		return err
	}
	go func() {
		defer cl.Close()
		for {
			f := cl.PollFetches(ctx)
			if ctx.Err() != nil || f.IsClientClosed() {
				return
			}
			f.EachError(func(t string, p int32, err error) { h.Log.Warn("gateway fetch", "topic", t, "err", err) })
			f.EachRecord(func(r *kgo.Record) { h.broadcast(message{topic: r.Topic, data: r.Value}) })
		}
	}()
	return nil
}

// ServeHTTP 는 SSE 스트림이다. 이벤트 이름이 토픽 이름(bed.events 등)이다.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")

	c := make(chan message, 1024)
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.clients, c)
		h.mu.Unlock()
	}()

	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	// 50ms 마다 모아서 flush — 구급차 수백 대의 1Hz 텔레메트리를 레코드마다 flush 하지 않기 위함.
	batch := time.NewTicker(50 * time.Millisecond)
	defer batch.Stop()
	dirty := false
	for {
		select {
		case <-r.Context().Done():
			return
		case m := <-c:
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", m.topic, m.data)
			dirty = true
		case <-batch.C:
			if dirty {
				flusher.Flush()
				dirty = false
			}
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}
