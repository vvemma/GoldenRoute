package absim

import (
	"container/heap"
	"math/rand/v2"
	"time"
)

// Outcome 은 사고 한 건의 결과다.
type Outcome struct {
	IncidentID int
	At         time.Duration // 접수 시각(예열 구간 판별용)
	Symptom    Symptom
	KTAS       int
	Cancelled  bool
	Redirects  int           // 도착 후 수용 불가로 다른 병원에 다시 간 횟수(뺑뺑이)
	ToTreat    time.Duration // 사고 접수 → 병상 배정(처치 시작)
	DoorWait   time.Duration // 최종 병원 도착 → 병상 배정
	Hospital   string
}

// Result 는 한 전략·한 시나리오 실행 결과다.
type Result struct {
	Strategy       string
	WarmUp         time.Duration
	Outcomes       []Outcome
	WalkInsRefused int
	// GoldenRoute 전용: 이송 취소로 풀린 선점 중 같은 호출에서 대기열에 승계된 수
	CancelReleases  int
	CancelHandovers int
	TTLExpired      int
}

// 공용 이산 사건 큐 ------------------------------------------------------------

type event struct {
	at  time.Duration
	seq int
	fn  func()
}

type eventHeap []event

func (h eventHeap) Len() int { return len(h) }
func (h eventHeap) Less(i, j int) bool {
	if h[i].at != h[j].at {
		return h[i].at < h[j].at
	}
	return h[i].seq < h[j].seq
}
func (h eventHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *eventHeap) Push(x any)   { *h = append(*h, x.(event)) }
func (h *eventHeap) Pop() any {
	old := *h
	e := old[len(old)-1]
	*h = old[:len(old)-1]
	return e
}

type clock struct {
	now time.Duration
	q   eventHeap
	seq int
}

func (c *clock) at(t time.Duration, fn func()) {
	if t < c.now {
		t = c.now
	}
	c.seq++
	heap.Push(&c.q, event{at: t, seq: c.seq, fn: fn})
}

func (c *clock) run() {
	for c.q.Len() > 0 {
		e := heap.Pop(&c.q).(event)
		c.now = e.at
		e.fn()
	}
}

// patientLOS 는 구급차 환자의 응급실 병상 점유 시간이다. 사고 ID 로 정해져 두 전략이 같다.
func patientLOS(seed uint64, id int) time.Duration {
	r := rand.New(rand.NewPCG(seed, uint64(id)))
	return los(r, 3*time.Hour)
}

func actualDrive(pred time.Duration, noise float64) time.Duration {
	return time.Duration(float64(pred) * noise)
}

// 재이송 시 다음 병원에 전화·인계 협의로 드는 시간
const redirectHandling = 5 * time.Minute

// 재이송 상한. 넘으면 가장 가까운 수용 가능 병원 문 앞에서 병상을 기다린다.
const maxRedirects = 4
