// Package api 는 병상 상태 머신을 HTTP 로 노출한다.
// 구급대원 단말·배차 엔진·시뮬레이터가 호출한다.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/goldenroute/state/internal/bed"
)

// Sink 는 상태 전이를 내보낼 곳이다(초기: 로그, 6~8주차: Redpanda bed.events).
type Sink interface {
	Publish(ctx context.Context, ts []bed.Transition)
}

type LogSink struct{ Log *slog.Logger }

func (l LogSink) Publish(_ context.Context, ts []bed.Transition) {
	for _, t := range ts {
		l.Log.Info("bed transition", "resv", t.ReservationID, "hospital", t.HospitalID, "from", t.From, "to", t.To, "reason", t.Reason)
	}
}

type Server struct {
	Store *bed.Store
	Sink  Sink
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("GET /hospitals", s.hospitals)
	mux.HandleFunc("PUT /hospitals/{h}/capacity", s.setCapacity)
	mux.HandleFunc("GET /hospitals/{h}", s.hospital)
	mux.HandleFunc("POST /hospitals/{h}/reservations", s.reserve)
	mux.HandleFunc("GET /hospitals/{h}/reservations/{id}", s.reservation)
	mux.HandleFunc("POST /hospitals/{h}/reservations/{id}/eta", s.refresh)
	mux.HandleFunc("POST /hospitals/{h}/reservations/{id}/{action}", s.transition)
	return mux
}

func (s *Server) setCapacity(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Capacity int `json:"capacity"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.Store.SetCapacity(r.Context(), r.PathValue("h"), body.Capacity); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) hospitals(w http.ResponseWriter, r *http.Request) {
	snaps, err := s.Store.Snapshots(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, snaps)
}

func (s *Server) hospital(w http.ResponseWriter, r *http.Request) {
	avail, res, err := s.Store.Tick(r.Context(), r.PathValue("h"))
	if err != nil {
		fail(w, err)
		return
	}
	s.Sink.Publish(r.Context(), res.Transitions)
	writeJSON(w, http.StatusOK, map[string]any{"hospitalId": r.PathValue("h"), "available": avail})
}

func (s *Server) reserve(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ReservationID string `json:"reservationId"`
		AmbulanceID   string `json:"ambulanceId"`
		KTAS          int    `json:"ktas"`
		ETASeconds    int    `json:"etaSeconds"`
		Enqueue       bool   `json:"enqueue"`
	}
	if !decode(w, r, &body) {
		return
	}
	if body.ReservationID == "" || body.AmbulanceID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "reservationId and ambulanceId are required"})
		return
	}
	res, err := s.Store.Reserve(r.Context(), bed.ReserveRequest{
		HospitalID: r.PathValue("h"), ReservationID: body.ReservationID, AmbulanceID: body.AmbulanceID,
		KTAS: body.KTAS, ETA: time.Duration(body.ETASeconds) * time.Second, Enqueue: body.Enqueue,
	})
	s.respond(w, r, res, err, http.StatusConflict)
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ETASeconds int `json:"etaSeconds"`
	}
	if !decode(w, r, &body) {
		return
	}
	res, err := s.Store.RefreshETA(r.Context(), r.PathValue("h"), r.PathValue("id"), time.Duration(body.ETASeconds)*time.Second)
	s.respond(w, r, res, err, http.StatusConflict)
}

func (s *Server) transition(w http.ResponseWriter, r *http.Request) {
	h, id := r.PathValue("h"), r.PathValue("id")
	var (
		res bed.Result
		err error
	)
	switch a := r.PathValue("action"); a {
	case "confirm":
		res, err = s.Store.Confirm(r.Context(), h, id)
	case "handover":
		res, err = s.Store.Handover(r.Context(), h, id)
	case "discharge":
		res, err = s.Store.Discharge(r.Context(), h, id)
	case "release":
		reason := r.URL.Query().Get("reason")
		if reason == "" {
			reason = "cancel"
		}
		res, err = s.Store.Release(r.Context(), h, id, reason)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown action " + a})
		return
	}
	s.respond(w, r, res, err, http.StatusConflict)
}

func (s *Server) reservation(w http.ResponseWriter, r *http.Request) {
	m, err := s.Store.Reservation(r.Context(), r.PathValue("h"), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if len(m) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *Server) respond(w http.ResponseWriter, r *http.Request, res bed.Result, err error, notOK int) {
	if err != nil {
		fail(w, err)
		return
	}
	s.Sink.Publish(r.Context(), res.Transitions)
	code := http.StatusOK
	if !res.OK {
		code = notOK
	}
	writeJSON(w, code, map[string]any{"ok": res.OK, "state": res.State, "transitions": res.Transitions})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return false
	}
	return true
}

func fail(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	if errors.Is(err, context.DeadlineExceeded) {
		code = http.StatusGatewayTimeout
	}
	writeJSON(w, code, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}
