# GoldenRoute

실시간 응급실 수용력 기반 동적 배차 및 병상 선점 관제 시스템.

| 디렉터리 | 언어 | 역할 |
| --- | --- | --- |
| [`engine/`](engine) | Rust | 도로망 그래프, 다중 목적 비용 함수, 병원 순위·Baseline, 레이턴시 벤치마크 |
| [`state/`](state) | Go + Redis Lua | 병상 선점 상태 머신(`AVAILABLE → SOFT_LOCKED → HARD_LOCKED → OCCUPIED`), 노쇼 판단 정책, HTTP API |
| [`dashboard/`](dashboard) | TypeScript, React, Deck.gl | 관제 지도. stated 의 `/hospitals`·`/stream`(SSE) 실데이터, `?mode=mock` 이면 브라우저 목업 |
| [`infra/`](infra) | SQL | PostGIS 이력 스키마 |
| [`docs/`](docs/architecture.md) | | 설계 노트: 상태 머신, Redis 키 설계, 이벤트 토픽, 기획서 보완점 |

## 빠른 시작

인프라(Redpanda · Redis · PostGIS):

```powershell
docker compose up -d
```

상태 서비스와 엔진 HTTP 서비스까지 함께:

```powershell
docker compose --profile app up -d --build
```

Go 테스트(로컬에 Go 가 없으면 컨테이너로):

```powershell
docker run --rm -v "${PWD}/state:/src" -w /src golang:1.26-alpine go test ./...
```

Rust 테스트와 배차 레이턴시 벤치마크:

```powershell
docker run --rm -v "${PWD}/engine:/src" -w /src rust:1-slim sh -c "cargo test --release && cargo run --release"
```

Redpanda 를 거치는 종단 간 시나리오(배차 → 경로 이탈 해제·승계 → 지오펜스 확정 → ETA 지연 해제 → 단말 취소):

```powershell
docker compose --profile app --profile sim run --rm telemsim
```

관제 화면 실데이터 보기(인프라 + stated + 실시간 부하 생성기 fleetsim → 대시보드):

```powershell
docker compose --profile app --profile fleet up -d --build
```

```powershell
cd dashboard; npm install; npm run dev
```

http://localhost:5173 을 연다. 백엔드 없이 화면만 볼 때는 http://localhost:5173/?mode=mock

서울 응급의료기관 공공데이터 수집기는 공공데이터포털에서 발급한 **디코딩(Decoding) 키**를 환경 변수 `NEMC_SERVICE_KEY` 에 설정한 뒤 `docker compose --profile app --profile nemc up -d --build` 로 실행한다. 인코딩(Encoding) 키를 지정하면 `%` 인코딩을 한 번 디코딩한다. `SYNC_INTERVAL` 은 Go 시간 형식(예: `60s`, 기본 60초)이며 기본정보는 시작 시 한 번 조회하고 가용병상은 매 주기 조회한다. API 의 가용 병상(`hvec`)은 `hospital.events` 의 `availableBeds` 로 보내고, stated 는 `capacity = availableBeds + 우리가 입원시킨 환자 수` 로 맞춘다. 그래서 가용 병상 = 보고된 가용 − 오는 중인 구급차(선점)이며 이중 차감이 없다. 공공 API 갱신 주기(분 단위) 만큼은 늦다(지연의 영향은 `docs/ab-simulation.md` 민감도 절). 실제 이송 판단에는 사용하지 말고 병원에 직접 확인한다. `fleetsim` 과 동시에 실행하면 같은 토픽에 서로 다른 병원 정보가 발행된다.

## 상태 서비스 API

| 메서드 | 경로 | 설명 |
| --- | --- | --- |
| `PUT` | `/hospitals/{h}/capacity` | `{"capacity": 6}` 총 병상 수 |
| `GET` | `/hospitals` | 모든 병원 현황(이름·좌표·선점·확정·입원·대기열·가용) |
| `GET` | `/hospitals/{h}` | 가용 병상 수 |
| `GET` | `/stream` | SSE. `bed.events`·`dispatch.events`·`telemetry.gps` 를 이벤트 이름 그대로 중계 (`KAFKA_BROKERS` 설정 시) |
| `POST` | `/hospitals/{h}/reservations` | `{"reservationId","ambulanceId","ktas","etaSeconds","enqueue"}` 임시 선점 |
| `POST` | `/hospitals/{h}/reservations/{id}/eta` | `{"etaSeconds"}` ETA 갱신(TTL 연장) |
| `POST` | `/hospitals/{h}/reservations/{id}/confirm` | 지오펜스 진입 → `HARD_LOCKED` |
| `POST` | `/hospitals/{h}/reservations/{id}/handover` | 인계 → `OCCUPIED` |
| `POST` | `/hospitals/{h}/reservations/{id}/discharge` | 퇴실 → 병상 반납 |
| `POST` | `/hospitals/{h}/reservations/{id}/release?reason=cancel` | 선점 해제, 대기열 즉시 승계 |

응답에는 그 호출에서 일어난 모든 전이(TTL 만료 회수·대기열 승계 포함)가 `transitions` 로 담긴다.

## 엔진 API

`docker compose --profile app up -d --build` 로 포트 8090 에서 실행한다.
기본 도로망은 서울 크기의 합성 격자이며, `OSM_PBF` 환경 변수에 PBF 파일 경로를 지정하면 시작할 때 적재한다(컨테이너에서는 파일을 마운트해야 한다).

| 메서드 | 경로 | 설명 |
| --- | --- | --- |
| `GET` | `/healthz` | 서비스 상태 |
| `POST` | `/rank` | 좌표와 환자·병원 현황으로 비용 순위 및 최단 주행시간 baseline 산정 |

`/rank` 요청은 `from` (`lat`, `lng`), `ktas` (1~5), `symptom` (`cardiac_arrest`, `stroke`, `major_trauma`, `stemi`, `general`), `hospitals` 배열을 받는다.
병원에는 `id`, `lat`, `lng`, `availableBeds`, `waiting`, `meanServiceS`, `servers`, `capabilities` 를 지정한다.
자원 이름은 `CT`, `MRI`, `ANGIOGRAPHY`, `ECMO`, `VENTILATOR`, `TRAUMA_SURGEON`, `NEUROSURGEON`, `CARDIOLOGIST` 이다.
선택적 `weights` 는 `drive`, `wait` 를 모두 지정하며 기본값은 각각 1이다.
응답은 비용 오름차순 `candidates` (`hospitalId`, `driveS`, `waitS`, `cost`), 병상·자원을 무시한 `baseline` (`hospitalId`, `driveS`, 도달 가능한 병원이 없으면 `null`), `elapsedMs` 를 포함한다.
잘못된 입력에는 이유와 함께 HTTP 400 을 반환한다.

## 로드맵 대비 현재 위치

- [x] 모노레포 뼈대, 로컬 인프라
- [x] 병상 선점 Lua 스크립트 + 동시성·TTL·승계 테스트 (6~8주차 핵심을 앞당김)
- [x] 비용 함수·순위 산정, 합성 격자 벤치마크 (3~5주차 일부)
- [x] OSM PBF 로더 — 서울 실데이터 18만 교차점, 배차 p99 ≈ 60–65ms (`docs/osm.md`)
- [x] 공공데이터포털 응급의료기관 API 연동 (1~2주차)
- [ ] H3 인덱싱 (1~2주차)
- [x] Redpanda 연동: `hospital.events`·`dispatch.events`·`telemetry.gps` 소비 → 노쇼 워커, `bed.events` 발행, `telemsim` 종단 간 검증
- [x] 대시보드 실데이터 연결: stated SSE 게이트웨이(`/stream`) + 병원 현황 API, 실시간 부하 생성기 `fleetsim`
- [x] `bed.events` 아웃박스(Redis Stream) — 프로세스가 죽어도 전이 유실 없음, 동시 배차 1,000건 p99 ≈ 125ms
- [x] 엔진 HTTP 서비스 `engined` (`POST /rank`)
- [ ] 엔진 gRPC 서비스화, CH/CCH
- [x] 시나리오 생성기, A/B 비교 시뮬레이터 `cmd/absim` — 실제 Lua 상태 머신으로 Baseline 과 비교, 결과는 [`docs/ab-simulation.md`](docs/ab-simulation.md)
- [x] 상태 지연·선점 위반 민감도 실험 — 보고 30분 지연·위반 30% 에서도 재이송률 40% → 14%
