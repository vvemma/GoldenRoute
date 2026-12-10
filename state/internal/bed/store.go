// Package bed 는 Redis Lua 스크립트로 병상 임시 선점 상태 머신을 원자적으로 다룬다.
package bed

import (
	"context"
	"embed"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

//go:embed scripts/*.lua
var scriptFS embed.FS

// 예약(Reservation) 상태. 병상 관점에서는 SOFT_LOCKED·HARD_LOCKED·OCCUPIED 가
// 점유이고, RELEASED·COMPLETED 가 되면 그 병상은 AVAILABLE 로 돌아간다.
const (
	Queued     = "QUEUED"
	SoftLocked = "SOFT_LOCKED"
	HardLocked = "HARD_LOCKED"
	Occupied   = "OCCUPIED"
	Released   = "RELEASED"
	Completed  = "COMPLETED"
	Full       = "FULL"
)

// Transition 은 스크립트가 일으킨 상태 전이 한 건이다. 이벤트 스트림(bed.events)으로 나간다.
type Transition struct {
	ReservationID string `json:"reservationId"`
	HospitalID    string `json:"hospitalId"`
	From          string `json:"from"`
	To            string `json:"to"`
	Reason        string `json:"reason"`
	At            int64  `json:"atMs"`
}

// Result 는 스크립트 한 번의 결과다. 대기열 승계·TTL 회수처럼 요청한 예약 말고도
// 같은 호출 안에서 일어난 전이가 모두 Transitions 에 담긴다.
type Result struct {
	OK          bool
	State       string
	Transitions []Transition
}

type ReserveRequest struct {
	HospitalID    string
	ReservationID string
	AmbulanceID   string
	KTAS          int           // 1(소생) ~ 5(비응급)
	ETA           time.Duration // 현재 예상 도착 시간
	Enqueue       bool          // 만석이면 대기열에 넣을지
}

// Store 는 병상 상태 머신의 Redis 구현이다.
type Store struct {
	rdb     redis.UniversalClient
	Buffer  time.Duration // TTL = ETA + Buffer
	Now     func() time.Time
	scripts map[string]*redis.Script
}

func NewStore(rdb redis.UniversalClient) (*Store, error) {
	common, err := scriptFS.ReadFile("scripts/common.lua")
	if err != nil {
		return nil, err
	}
	s := &Store{rdb: rdb, Buffer: 5 * time.Minute, Now: time.Now, scripts: map[string]*redis.Script{}}
	for _, name := range []string{"reserve", "refresh", "advance", "release", "tick"} {
		body, err := scriptFS.ReadFile("scripts/" + name + ".lua")
		if err != nil {
			return nil, err
		}
		s.scripts[name] = redis.NewScript(string(common) + "\n" + string(body))
	}
	return s, nil
}

func prefix(hospitalID string) string { return "gr:{" + hospitalID + "}" }

const hospitalsKey = "gr:hospitals"

// SetCapacity 는 병원의 총 응급 병상 수를 정한다(HIS 시뮬레이터·공공 API 동기화가 호출).
func (s *Store) SetCapacity(ctx context.Context, hospitalID string, capacity int) error {
	pipe := s.rdb.TxPipeline()
	pipe.HSet(ctx, prefix(hospitalID)+":meta", "capacity", capacity)
	pipe.SAdd(ctx, hospitalsKey, hospitalID)
	_, err := pipe.Exec(ctx)
	return err
}

func (s *Store) Hospitals(ctx context.Context) ([]string, error) {
	return s.rdb.SMembers(ctx, hospitalsKey).Result()
}

func (s *Store) nowMs() int64 { return s.Now().UnixMilli() }

// Reserve: AVAILABLE → SOFT_LOCKED. TTL = ETA + 버퍼.
func (s *Store) Reserve(ctx context.Context, r ReserveRequest) (Result, error) {
	if r.KTAS < 1 || r.KTAS > 5 {
		return Result{}, fmt.Errorf("ktas out of range: %d", r.KTAS)
	}
	now := s.nowMs()
	ttl := (r.ETA + s.Buffer).Milliseconds()
	qscore := ""
	if r.Enqueue {
		// KTAS 가 낮을수록(중증) 먼저, 같으면 먼저 온 순서.
		qscore = strconv.FormatInt(int64(r.KTAS)*1e13+now, 10)
	}
	return s.run(ctx, "reserve", r.HospitalID, now,
		r.ReservationID, now, ttl, r.AmbulanceID, r.KTAS, qscore)
}

// RefreshETA 는 새 ETA 로 SOFT_LOCKED 의 만료 시각을 옮긴다.
func (s *Store) RefreshETA(ctx context.Context, hospitalID, reservationID string, eta time.Duration) (Result, error) {
	now := s.nowMs()
	exp := now + (eta + s.Buffer).Milliseconds()
	return s.run(ctx, "refresh", hospitalID, now, reservationID, now, exp)
}

// Confirm: SOFT_LOCKED → HARD_LOCKED (지오펜스 진입).
func (s *Store) Confirm(ctx context.Context, hospitalID, reservationID string) (Result, error) {
	return s.advance(ctx, hospitalID, reservationID, "confirm")
}

// Handover: HARD_LOCKED → OCCUPIED (환자 인계).
func (s *Store) Handover(ctx context.Context, hospitalID, reservationID string) (Result, error) {
	return s.advance(ctx, hospitalID, reservationID, "handover")
}

// Discharge: OCCUPIED → COMPLETED, 병상 반납.
func (s *Store) Discharge(ctx context.Context, hospitalID, reservationID string) (Result, error) {
	return s.advance(ctx, hospitalID, reservationID, "discharge")
}

func (s *Store) advance(ctx context.Context, hospitalID, reservationID, action string) (Result, error) {
	now := s.nowMs()
	return s.run(ctx, "advance", hospitalID, now, reservationID, now, action)
}

// Release: 노쇼·취소·경로 이탈 등으로 선점을 풀고 대기열에 즉시 승계한다.
func (s *Store) Release(ctx context.Context, hospitalID, reservationID, reason string) (Result, error) {
	now := s.nowMs()
	return s.run(ctx, "release", hospitalID, now, reservationID, now, reason)
}

// Tick 은 만료 회수와 승계를 수행하고 가용 병상 수를 돌려준다.
func (s *Store) Tick(ctx context.Context, hospitalID string) (available int, res Result, err error) {
	now := s.nowMs()
	raw, err := s.scripts["tick"].Run(ctx, s.rdb, []string{prefix(hospitalID)}, now).Slice()
	if err != nil {
		return 0, Result{}, err
	}
	res, err = parse(raw, hospitalID, now)
	if len(raw) > 0 {
		n, _ := raw[0].(int64)
		available = int(n)
	}
	return available, res, err
}

// Reservation 은 예약 해시를 그대로 돌려준다(관제 UI·디버깅용).
func (s *Store) Reservation(ctx context.Context, hospitalID, reservationID string) (map[string]string, error) {
	return s.rdb.HGetAll(ctx, prefix(hospitalID)+":resv:"+reservationID).Result()
}

func (s *Store) run(ctx context.Context, name, hospitalID string, now int64, args ...any) (Result, error) {
	raw, err := s.scripts[name].Run(ctx, s.rdb, []string{prefix(hospitalID)}, args...).Slice()
	if err != nil {
		return Result{}, fmt.Errorf("%s: %w", name, err)
	}
	return parse(raw, hospitalID, now)
}

func parse(raw []any, hospitalID string, now int64) (Result, error) {
	if len(raw) < 2 || (len(raw)-2)%4 != 0 {
		return Result{}, fmt.Errorf("unexpected script reply: %v", raw)
	}
	ok, _ := raw[0].(int64)
	state, _ := raw[1].(string)
	res := Result{OK: ok > 0, State: state}
	for i := 2; i < len(raw); i += 4 {
		str := func(v any) string { s, _ := v.(string); return s }
		res.Transitions = append(res.Transitions, Transition{
			ReservationID: str(raw[i]),
			HospitalID:    hospitalID,
			From:          str(raw[i+1]),
			To:            str(raw[i+2]),
			Reason:        str(raw[i+3]),
			At:            now,
		})
	}
	return res, nil
}
