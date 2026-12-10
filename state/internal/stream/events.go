// Package stream 은 Redpanda(Kafka) 토픽과 상태 서비스를 잇는다.
//
//	hospital.events  → 병상 수 동기화(SetCapacity)
//	dispatch.events  → 배차 확정 시 임시 선점, 단말 취소 시 해제, 인계·퇴실
//	telemetry.gps    → 노쇼 정책 평가 → confirm / refresh / release
//	bed.events       ← 위 처리로 일어난 모든 상태 전이
package stream

const (
	TopicHospital  = "hospital.events"
	TopicDispatch  = "dispatch.events"
	TopicTelemetry = "telemetry.gps"
	TopicBed       = "bed.events"
)

// HospitalStatus 는 HIS 시뮬레이터(또는 공공데이터 동기화)가 보내는 병원 현황이다. 키: hospitalId.
type HospitalStatus struct {
	HospitalID string `json:"hospitalId"`
	Capacity   int    `json:"capacity"` // 응급실 총 병상 수. AvailableBeds 가 있으면 쓰지 않는다
	// AvailableBeds 는 외부(공공데이터 API hvec 등)가 보고한 "지금 비어 있는 병상 수"다.
	// 있으면 stated 는 이 값으로 용량을 맞춘다(bed.Store.SetAvailable). 총 병상 수와 섞지 않는다.
	AvailableBeds *int     `json:"availableBeds,omitempty"`
	Name          string   `json:"name,omitempty"`
	Lat           float64  `json:"lat,omitempty"`
	Lng           float64  `json:"lng,omitempty"`
	At            int64    `json:"atMs"`
	Capabilities  []string `json:"capabilities,omitempty"`
}

// Dispatch 는 배차 엔진·구급대원 단말이 보내는 배차 이벤트다. 키: ambulanceId.
type Dispatch struct {
	Type          string       `json:"type"` // "assign" | "cancel" | "handover" | "discharge"
	IncidentID    string       `json:"incidentId,omitempty"`
	ReservationID string       `json:"reservationId"`
	AmbulanceID   string       `json:"ambulanceId"`
	HospitalID    string       `json:"hospitalId"`
	HospitalLat   float64      `json:"hospitalLat,omitempty"`
	HospitalLng   float64      `json:"hospitalLng,omitempty"`
	KTAS          int          `json:"ktas,omitempty"`
	ETASeconds    int          `json:"etaSeconds,omitempty"`
	Route         [][2]float64 `json:"route,omitempty"`  // [[lat, lng], ...]
	Reason        string       `json:"reason,omitempty"` // cancel 사유(cancel, reroute ...)
	At            int64        `json:"atMs"`
}

// Telemetry 는 구급차 단말이 1초 안팎 주기로 보내는 위치 표본이다. 키: ambulanceId.
// ETA 는 단말(내비게이션) 또는 엔진이 계산해 실어 보낸다.
type Telemetry struct {
	AmbulanceID string  `json:"ambulanceId"`
	Lat         float64 `json:"lat"`
	Lng         float64 `json:"lng"`
	ETASeconds  int     `json:"etaSeconds"`
	At          int64   `json:"atMs"`
}
