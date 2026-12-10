// loadgen 은 Redpanda 를 거치는 동시 배차와 위치 표본의 지연을 측정한다.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goldenroute/state/internal/bed"
	"github.com/goldenroute/state/internal/stream"
	"github.com/twmb/franz-go/pkg/kgo"
)

type config struct {
	hospitals, beds, ambulances int
	deviate                     float64
	duration                    time.Duration
	brokers                     []string
	statedURL                   string
}

func readConfig() (config, error) {
	c := config{brokers: strings.Split(env("KAFKA_BROKERS", "localhost:19092"), ","), statedURL: strings.TrimRight(env("STATED_URL", "http://localhost:8080"), "/")}
	var err error
	for _, v := range []struct {
		name string
		dst  *int
		def  string
	}{{"HOSPITALS", &c.hospitals, "50"}, {"BEDS", &c.beds, "20"}, {"AMBULANCES", &c.ambulances, "1000"}} {
		*v.dst, err = strconv.Atoi(env(v.name, v.def))
		if err != nil || *v.dst <= 0 {
			return c, fmt.Errorf("%s: 양의 정수가 필요하다", v.name)
		}
	}
	c.deviate, err = strconv.ParseFloat(env("DEVIATE_PCT", "5"), 64)
	if err != nil || math.IsNaN(c.deviate) || c.deviate < 0 || c.deviate > 100 {
		return c, errors.New("DEVIATE_PCT: 0~100의 숫자가 필요하다")
	}
	c.duration, err = time.ParseDuration(env("DURATION", "60s"))
	if err != nil || c.duration < time.Second {
		return c, errors.New("DURATION: 1초 이상의 시간이 필요하다")
	}
	return c, nil
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// percentile 은 최근접 순위법을 사용하며 입력 순서를 바꾸지 않는다.
func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := append([]float64(nil), values...)
	sort.Float64s(sorted)
	i := int(math.Ceil(p*float64(len(sorted)))) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}

func missing(expected, observed map[string]time.Time) int {
	n := 0
	for id := range expected {
		if _, ok := observed[id]; !ok {
			n++
		}
	}
	return n
}

type distribution struct {
	Count int     `json:"count"`
	P50   float64 `json:"p50_ms"`
	P95   float64 `json:"p95_ms"`
	P99   float64 `json:"p99_ms"`
	Max   float64 `json:"max_ms"`
}

func latency(expected, observed map[string]time.Time) distribution {
	values := make([]float64, 0, len(expected))
	for id, start := range expected {
		if end, ok := observed[id]; ok && !end.Before(start) {
			values = append(values, float64(end.Sub(start))/float64(time.Millisecond))
		}
	}
	return distribution{len(values), percentile(values, .50), percentile(values, .95), percentile(values, .99), percentile(values, 1)}
}

type result struct {
	Run               string       `json:"run"`
	Assign            distribution `json:"assign"`
	Deviation         distribution `json:"deviation"`
	AssignExpected    int          `json:"assign_expected"`
	AssignMissing     int          `json:"assign_missing"`
	DeviationExpected int          `json:"deviation_expected"`
	DeviationMissing  int          `json:"deviation_missing"`
	Transitions       int          `json:"transitions"`
	FetchErrors       int          `json:"fetch_errors"`
	ObservationSecs   float64      `json:"observation_seconds"`
	Throughput        float64      `json:"transitions_per_second"`
}

type measurements struct {
	mu             sync.Mutex
	assign, first  map[string]time.Time
	deviate, freed map[string]time.Time
	transitions    int
	fetchErrors    int
	handover       map[string]stream.Dispatch
}

func newMeasurements() *measurements {
	return &measurements{assign: map[string]time.Time{}, first: map[string]time.Time{}, deviate: map[string]time.Time{}, freed: map[string]time.Time{}, handover: map[string]stream.Dispatch{}}
}

func (m *measurements) observe(t bed.Transition, at time.Time) (stream.Dispatch, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.assign[t.ReservationID]; !ok {
		return stream.Dispatch{}, false
	}
	m.transitions++
	if t.To == bed.SoftLocked || t.To == bed.Queued {
		if _, exists := m.first[t.ReservationID]; !exists {
			m.first[t.ReservationID] = at
		}
	}
	if t.To == bed.Released && t.Reason == "route_deviation" {
		if _, expected := m.deviate[t.ReservationID]; expected {
			if _, exists := m.freed[t.ReservationID]; !exists {
				m.freed[t.ReservationID] = at
			}
		}
	}
	if t.To == bed.HardLocked {
		d, ok := m.handover[t.ReservationID]
		delete(m.handover, t.ReservationID)
		return d, ok
	}
	return stream.Dispatch{}, false
}

func (m *measurements) result(run string, elapsed time.Duration) result {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := result{Run: run, Assign: latency(m.assign, m.first), Deviation: latency(m.deviate, m.freed),
		AssignExpected: len(m.assign), AssignMissing: missing(m.assign, m.first),
		DeviationExpected: len(m.deviate), DeviationMissing: missing(m.deviate, m.freed),
		Transitions: m.transitions, FetchErrors: m.fetchErrors, ObservationSecs: elapsed.Seconds()}
	if r.ObservationSecs > 0 {
		r.Throughput = float64(r.Transitions) / r.ObservationSecs
	}
	return r
}

func record(topic, key string, value any) (*kgo.Record, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", topic, err)
	}
	return &kgo.Record{Topic: topic, Key: []byte(key), Value: b}, nil
}

func send(ctx context.Context, client *kgo.Client, records []*kgo.Record) error {
	if err := client.ProduceSync(ctx, records...).FirstErr(); err != nil {
		return fmt.Errorf("produce: %w", err)
	}
	return nil
}

func waitHospitals(ctx context.Context, c config, prefix string) error {
	client := &http.Client{Timeout: 2 * time.Second}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.statedURL+"/hospitals", nil)
		if err != nil {
			return fmt.Errorf("hospital request: %w", err)
		}
		resp, err := client.Do(req)
		if err == nil {
			var snapshots []bed.Snapshot
			decodeErr := json.NewDecoder(resp.Body).Decode(&snapshots)
			resp.Body.Close()
			found := map[string]bool{}
			if resp.StatusCode == http.StatusOK && decodeErr == nil {
				for _, s := range snapshots {
					if strings.HasPrefix(s.ID, prefix+"-H") && s.Capacity == c.beds {
						found[s.ID] = true
					}
				}
				if len(found) == c.hospitals {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("병원 등록 확인 실패: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func run(ctx context.Context, c config) (result, error) {
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return result{}, fmt.Errorf("run ID: %w", err)
	}
	prefix := "LOAD-" + hex.EncodeToString(random[:])
	prod, err := stream.NewProducerClient(c.brokers)
	if err != nil {
		return result{}, fmt.Errorf("producer: %w", err)
	}
	defer prod.Close()
	cons, err := kgo.NewClient(kgo.SeedBrokers(c.brokers...), kgo.ConsumeTopics(stream.TopicBed),
		kgo.ConsumeResetOffset(kgo.NewOffset().AfterMilli(time.Now().Add(-time.Minute).UnixMilli())))
	if err != nil {
		return result{}, fmt.Errorf("consumer: %w", err)
	}
	defer cons.Close()

	m := newMeasurements()
	workerCtx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	handover := make(chan stream.Dispatch, c.ambulances)
	errs := make(chan error, 1)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for {
			fetches := cons.PollFetches(workerCtx)
			if workerCtx.Err() != nil {
				return
			}
			fetches.EachError(func(topic string, partition int32, err error) {
				m.mu.Lock()
				m.fetchErrors++
				m.mu.Unlock()
				slog.Warn("fetch", "topic", topic, "partition", partition, "error", err)
			})
			fetches.EachRecord(func(r *kgo.Record) {
				if !strings.HasPrefix(string(r.Key), prefix+"-H") {
					return
				}
				var t bed.Transition
				if json.Unmarshal(r.Value, &t) == nil {
					if d, ok := m.observe(t, time.Now()); ok {
						select {
						case handover <- d:
						case <-workerCtx.Done():
						}
					}
				}
			})
		}
	}()
	go func() {
		defer wg.Done()
		for {
			select {
			case <-workerCtx.Done():
				return
			case d := <-handover:
				d.At = time.Now().UnixMilli()
				rec, err := record(stream.TopicDispatch, d.AmbulanceID, d)
				if err == nil {
					err = send(workerCtx, prod, []*kgo.Record{rec})
				}
				if err != nil && workerCtx.Err() == nil {
					select {
					case errs <- err:
					default:
					}
					return
				}
			}
		}
	}()
	defer func() { stop(); wg.Wait() }()

	hospitals := make([]*kgo.Record, 0, c.hospitals)
	for i := 0; i < c.hospitals; i++ {
		id := fmt.Sprintf("%s-H%d", prefix, i)
		rec, err := record(stream.TopicHospital, id, stream.HospitalStatus{HospitalID: id, Capacity: c.beds, At: time.Now().UnixMilli()})
		if err != nil {
			return result{}, err
		}
		hospitals = append(hospitals, rec)
	}
	setup, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if err := send(setup, prod, hospitals); err != nil {
		return result{}, err
	}
	if err := waitHospitals(setup, c, prefix); err != nil {
		return result{}, err
	}

	assigns := make([]*kgo.Record, 0, c.ambulances)
	preparedAt := time.Now()
	for i := 0; i < c.ambulances; i++ {
		id := fmt.Sprintf("%s-A%d", prefix, i)
		hospital := fmt.Sprintf("%s-H%d", prefix, i%c.hospitals)
		d := stream.Dispatch{Type: "assign", ReservationID: id, AmbulanceID: id, HospitalID: hospital,
			HospitalLat: 37.5796, HospitalLng: 126.999, KTAS: 3, ETASeconds: 720,
			Route: [][2]float64{{37.5547, 126.9707}, {37.5796, 126.999}}, At: preparedAt.UnixMilli()}
		rec, err := record(stream.TopicDispatch, id, d)
		if err != nil {
			return result{}, err
		}
		assigns = append(assigns, rec)
		m.mu.Lock()
		if i >= int(float64(c.ambulances)*c.deviate/100) {
			d.Type = "handover"
			m.handover[id] = d
		}
		m.mu.Unlock()
	}
	start := time.Now()
	m.mu.Lock()
	for _, rec := range assigns {
		m.assign[string(rec.Key)] = start
	}
	m.mu.Unlock()
	if err := send(ctx, prod, assigns); err != nil {
		return result{}, err
	}
	// 첫 전이 이후 트랙 저장이 완료될 여유를 주고 GPS 를 시작한다.
	deadline := time.NewTimer(30 * time.Second)
	poll := time.NewTicker(100 * time.Millisecond)
waitFirst:
	for {
		m.mu.Lock()
		done := len(m.first) == len(m.assign)
		m.mu.Unlock()
		if done {
			break
		}
		select {
		case <-ctx.Done():
			poll.Stop()
			deadline.Stop()
			return result{}, ctx.Err()
		case <-deadline.C:
			slog.Warn("최초 전이 대기 시간 초과")
			break waitFirst
		case err := <-errs:
			poll.Stop()
			deadline.Stop()
			return result{}, err
		case <-poll.C:
		}
	}
	poll.Stop()
	deadline.Stop()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for sample := 1; time.Duration(sample)*time.Second <= c.duration; sample++ {
		select {
		case <-ctx.Done():
			return result{}, ctx.Err()
		case err := <-errs:
			return result{}, err
		case <-ticker.C:
		}
		recs := make([]*kgo.Record, 0, c.ambulances)
		now := time.Now()
		for i := 0; i < c.ambulances; i++ {
			id := fmt.Sprintf("%s-A%d", prefix, i)
			lat, lng := 37.5547, 126.9707
			deviates := i < int(float64(c.ambulances)*c.deviate/100)
			if deviates {
				lat, lng = 37.5300, 126.9300
			} else if sample >= 4 {
				lat, lng = 37.5796, 126.999
			}
			if deviates && sample == 3 {
				m.mu.Lock()
				m.deviate[id] = now
				m.mu.Unlock()
			}
			gps := stream.Telemetry{AmbulanceID: id, Lat: lat, Lng: lng, ETASeconds: 720, At: now.UnixMilli()}
			rec, err := record(stream.TopicTelemetry, id, gps)
			if err != nil {
				return result{}, err
			}
			recs = append(recs, rec)
		}
		if err := send(ctx, prod, recs); err != nil {
			return result{}, err
		}
	}
	// 마지막 발행 이후 소비·전파 시간을 측정 창에 포함한다.
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return result{}, ctx.Err()
	case err := <-errs:
		return result{}, err
	case <-timer.C:
	}
	return m.result(prefix, time.Since(start)), nil
}

func main() {
	jsonOutput := flag.Bool("json", false, "JSON 출력")
	flag.Parse()
	c, err := readConfig()
	if err == nil {
		var r result
		r, err = run(context.Background(), c)
		if err == nil {
			if *jsonOutput {
				err = json.NewEncoder(os.Stdout).Encode(r)
			} else {
				fmt.Printf("run: %s\n", r.Run)
				fmt.Printf("%-18s %8s %10s %10s %10s %10s\n", "측정(ms)", "건수", "p50", "p95", "p99", "max")
				fmt.Printf("%-18s %8d %10.3f %10.3f %10.3f %10.3f\n", "assign", r.Assign.Count, r.Assign.P50, r.Assign.P95, r.Assign.P99, r.Assign.Max)
				fmt.Printf("%-18s %8d %10.3f %10.3f %10.3f %10.3f\n", "deviation", r.Deviation.Count, r.Deviation.P50, r.Deviation.P95, r.Deviation.P99, r.Deviation.Max)
				fmt.Printf("전이: %d, 관측: %.2fs, 처리량: %.2f/s, fetch 오류: %d\n유실: assign %d/%d, deviation %d/%d\n",
					r.Transitions, r.ObservationSecs, r.Throughput, r.FetchErrors, r.AssignMissing, r.AssignExpected, r.DeviationMissing, r.DeviationExpected)
			}
		}
	}
	if err != nil {
		slog.Error("loadgen", "error", err)
		os.Exit(1)
	}
}
