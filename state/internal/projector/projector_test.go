package projector

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/goldenroute/state/internal/stream"
	"github.com/twmb/franz-go/pkg/kgo"
)

type fakeStore struct {
	events []Event
	rows   map[string]bool
	err    error
}

func (s *fakeStore) WriteBatch(_ context.Context, events []Event) error {
	if s.err != nil {
		return s.err
	}
	s.events = append(s.events, events...)
	for _, event := range events {
		if t := event.Transition; t != nil {
			s.rows[t.ReservationID+"|"+t.To+"|"+stringKey(t.At)] = true
		}
	}
	return nil
}

func stringKey(n int64) string {
	return time.UnixMilli(n).UTC().Format(time.RFC3339Nano)
}

func TestProjectBatchAndReplay(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	store := &fakeStore{rows: make(map[string]bool)}
	records := []*kgo.Record{
		{Topic: stream.TopicBed, Value: []byte(`{"reservationId":"r1","hospitalId":"h1","from":"QUEUED","to":"SOFT_LOCKED","reason":"promoted","atMs":1700000000123}`)},
		{Topic: stream.TopicHospital, Value: []byte(`{"hospitalId":"h1","name":"병원","lat":37.5,"lng":127.1,"atMs":1700000000000}`)},
		{Topic: stream.TopicBed, Value: []byte(`not json`)},
	}
	commits := 0
	commit := func(_ context.Context, got ...*kgo.Record) error {
		if len(store.events) == 0 || len(got) != len(records) {
			t.Fatal("commit before storing or missing records")
		}
		commits++
		return nil
	}
	for range 2 {
		if err := Project(context.Background(), store, records, commit, log); err != nil {
			t.Fatal(err)
		}
	}
	if commits != 2 || len(store.rows) != 1 || len(store.events) != 4 {
		t.Fatalf("commits=%d rows=%d events=%d", commits, len(store.rows), len(store.events))
	}
	transition := store.events[0].Transition
	if transition.ReservationID != "r1" || transition.HospitalID != "h1" || transition.From != "QUEUED" || transition.To != "SOFT_LOCKED" || transition.Reason != "promoted" || transition.At != 1700000000123 {
		t.Fatalf("unexpected transition: %+v", transition)
	}
	if h := store.events[1].Hospital; h.HospitalID != "h1" || h.Name != "병원" || h.Lat != 37.5 || h.Lng != 127.1 {
		t.Fatalf("unexpected hospital: %+v", h)
	}
}

func TestProjectFailureDoesNotCommit(t *testing.T) {
	want := errors.New("database unavailable")
	store := &fakeStore{err: want}
	called := false
	err := Project(context.Background(), store, []*kgo.Record{
		{Topic: stream.TopicBed, Value: []byte(`{"reservationId":"r","hospitalId":"h","to":"RELEASED","atMs":1}`)},
	}, func(context.Context, ...*kgo.Record) error {
		called = true
		return nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if !errors.Is(err, want) || called {
		t.Fatalf("err=%v committed=%v", err, called)
	}
}

func TestDecodeInvalid(t *testing.T) {
	for _, r := range []*kgo.Record{
		{Topic: stream.TopicBed, Value: []byte(`{}`)},
		{Topic: stream.TopicHospital, Value: []byte(`{"hospitalId":"h","lat":91}`)},
		{Topic: "unknown", Value: []byte(`{}`)},
	} {
		if _, err := decode(r); err == nil {
			t.Errorf("accepted invalid record: %+v", r)
		}
	}
}

func TestProjectCommitError(t *testing.T) {
	want := errors.New("commit failed")
	store := &fakeStore{rows: make(map[string]bool)}
	err := Project(context.Background(), store, []*kgo.Record{
		{Topic: stream.TopicBed, Value: []byte(`{"reservationId":"r","hospitalId":"h","to":"RELEASED","atMs":1}`)},
	}, func(context.Context, ...*kgo.Record) error {
		return want
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if !errors.Is(err, want) || len(store.rows) != 1 {
		t.Fatalf("err=%v rows=%d", err, len(store.rows))
	}
}
