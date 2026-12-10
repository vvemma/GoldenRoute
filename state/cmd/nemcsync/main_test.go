package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/goldenroute/state/internal/nemc"
	"github.com/goldenroute/state/internal/stream"
)

type fakeSource struct {
	hospitalCalls, statusCalls int
}

func TestRecordsFor(t *testing.T) {
	records, err := recordsFor([]stream.HospitalStatus{{HospitalID: "TEST001", Capacity: 2, Capabilities: []string{"CT"}}})
	if err != nil || len(records) != 1 {
		t.Fatalf("records=%v err=%v", records, err)
	}
	r := records[0]
	var status stream.HospitalStatus
	if err := json.Unmarshal(r.Value, &status); err != nil {
		t.Fatal(err)
	}
	if r.Topic != stream.TopicHospital || string(r.Key) != "TEST001" || status.HospitalID != "TEST001" || status.Capacity != 2 || len(status.Capabilities) != 1 || status.Capabilities[0] != "CT" {
		t.Fatalf("record=%+v status=%+v", r, status)
	}
}

func (s *fakeSource) Hospitals(context.Context) (map[string]nemc.Hospital, error) {
	s.hospitalCalls++
	if s.hospitalCalls == 1 {
		return nil, errors.New("temporary error")
	}
	return map[string]nemc.Hospital{"TEST001": {Name: "가상 기관"}}, nil
}

func (s *fakeSource) Statuses(_ context.Context, h map[string]nemc.Hospital) ([]stream.HospitalStatus, error) {
	s.statusCalls++
	if h["TEST001"].Name == "" {
		panic("missing cached hospitals")
	}
	if s.statusCalls == 1 {
		return nil, errors.New("temporary error")
	}
	return []stream.HospitalStatus{{HospitalID: "TEST001", Capacity: 2}}, nil
}

func TestSyncOnceRetriesAndCaches(t *testing.T) {
	src := &fakeSource{}
	var hospitals map[string]nemc.Hospital
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	published := 0
	publish := func(_ context.Context, statuses []stream.HospitalStatus) error {
		if len(statuses) != 1 || statuses[0].HospitalID != "TEST001" {
			t.Fatalf("unexpected statuses: %+v", statuses)
		}
		published++
		return nil
	}
	for range 4 {
		syncOnce(context.Background(), src, &hospitals, publish, log)
	}
	if src.hospitalCalls != 2 || src.statusCalls != 3 || published != 2 {
		t.Fatalf("hospitals=%d statuses=%d published=%d", src.hospitalCalls, src.statusCalls, published)
	}
}
