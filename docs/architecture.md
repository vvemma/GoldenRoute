# GoldenRoute 아키텍처 설계 노트

기획서(§2~§4)를 코드로 옮기면서 정한 것과, 기획서와 달라진 점을 기록한다.

## 1. 병상 선점 상태 머신

기획서는 "4단계 상태 머신"이라 하면서 세 상태(`AVAILABLE`, `SOFT_LOCKED`, `HARD_LOCKED`)만 적고 있다.
네 번째를 **`OCCUPIED`(환자 인계 완료)** 로 정했다. `HARD_LOCKED` 는 "도착 직전, 이 병상은 확정"이고
`OCCUPIED` 는 "실제 환자가 누워 있음"이라 퇴실 시점과 재이송 판단이 다르기 때문이다.

```mermaid
stateDiagram-v2
    [*] --> AVAILABLE
    AVAILABLE --> SOFT_LOCKED: reserve (배차 확정, TTL = ETA + 5분)
    SOFT_LOCKED --> HARD_LOCKED: confirm (지오펜스 1km 진입)
    HARD_LOCKED --> OCCUPIED: handover (환자 인계)
    OCCUPIED --> AVAILABLE: discharge (퇴실·전동)
    SOFT_LOCKED --> AVAILABLE: release (취소·전원·경로 이탈·ETA 10분 지연) / TTL 만료
    HARD_LOCKED --> AVAILABLE: release (도착 직전 취소)
```

예약 단위로는 `QUEUED → SOFT_LOCKED → HARD_LOCKED → OCCUPIED → COMPLETED` 이고, 중간 어디서든 `RELEASED` 로 끝날 수 있다.
병상이 `AVAILABLE` 로 돌아오는 순간 **같은 Lua 호출 안에서** 대기열 최우선 예약이 `SOFT_LOCKED` 로 승계된다.

### Redis 키 설계 (`state/internal/bed/scripts/common.lua`)

| 키 | 타입 | 내용 |
| --- | --- | --- |
| `gr:{h}:meta` | HASH | `capacity`, `hard`, `occupied` |
| `gr:{h}:soft` | ZSET | 예약 ID → 만료 시각(ms) |
| `gr:{h}:queue` | ZSET | 예약 ID → `KTAS × 10^13 + 도착 시각(ms)` (작을수록 우선) |
| `gr:{h}:resv:<id>` | HASH | 상태, 구급차, KTAS, TTL, 사유. 종료 후 1시간 보존 |

- 가용 병상 = `capacity − hard − occupied − |soft|`. 카운터를 따로 두지 않아 어긋날 일이 없다.
- **TTL 을 Redis 키 만료로 하지 않은 이유**: 키 만료 이벤트(keyspace notification)는 유실될 수 있고,
  만료 순간에 대기열 승계를 원자적으로 실행할 방법이 없다. 대신 만료 시각을 ZSET 점수로 두고
  모든 스크립트 첫머리(`reap`)와 500ms 주기 sweeper 가 회수한다 → 노쇼 해제 지연 상한 ≈ sweep 주기.
- `{h}` 해시 태그로 한 병원의 키를 같은 클러스터 슬롯에 묶는다. 스크립트는 `KEYS[1]` 접두사로 키를 조합한다.
- 현재 시각은 Go 가 `ARGV` 로 넘긴다(테스트 결정성). 여러 인스턴스 간 시계 차가 문제되면
  `redis.call('TIME')` 으로 바꾼다(Redis 7 은 스크립트 효과 복제라 허용됨).

### 외부 가용 병상 보고 (`set_available.lua`)

공공데이터 API(`hvec`)처럼 "지금 비어 있는 병상 수"만 주는 출처는 총 병상(`capacity`)으로 넣으면 안 된다.
그 수에는 우리가 입원시킨 환자(OCCUPIED)가 이미 빠져 있어 한 번 더 빼게 된다. 그래서 `hospital.events` 의
`availableBeds` 로 받아 원자적으로 `capacity = availableBeds + occupied` 로 맞춘다. 그러면
가용 = 보고된 가용 − (오는 중인 SOFT + HARD) 이다. 보고가 선점보다 적으면 가용이 음수(초과 약속)가 될 수 있고,
그 구급차는 도착 시 재이송 위험이 있다(민감도 실험의 "보고 지연"). 병상이 늘면 같은 호출에서 대기열을 승계한다.

### 노쇼 판단 정책 (`state/internal/noshow`)

| 조건 | 동작 |
| --- | --- |
| 병원 반경 1km 진입 | `confirm` |
| 예정 경로 폴리라인에서 500m 이상 이탈이 **연속 3표본** | `release(route_deviation)` |
| (경과 시간 + 현재 ETA) − 최초 ETA ≥ 10분 | `release(eta_delay)` |
| 그 외 | `refresh` (TTL 을 새 ETA + 5분으로) |

연속 표본 조건은 도심 고층 빌딩 사이 GPS 튐으로 멀쩡한 선점이 풀리는 것을 막는다.

## 2. 배차 비용 함수 (`engine/src/cost.rs`)

```
Cost(v,h) = w1·T_drive + w2·T_wait(h, KTAS) + P_resource(h, symptom)
T_wait    = 대기자 수 × AHEAD_FRACTION[KTAS] × 평균 처치 시간 / 의료진 수
P_resource = ∞  (필수 자원 부재 또는 가용 병상 0)
```

- `AHEAD_FRACTION = [0, 0.2, 0.5, 0.8, 1.0]` — KTAS 1 은 대기열을 건너뛴다. 시뮬레이터 실측으로 보정할 가정값이다.
- 엔진은 순위 목록을 돌려주고, 상태 서비스에서 1순위 선점이 실패하면(경합에서 짐) 2순위로 넘어간다.
  즉 **경합 해결은 Redis 가, 최적화는 엔진이** 맡는다.
- 주행 시간은 다익스트라를 병원 노드가 모두 확정될 때 끊는다. 서울 전체 OSM(수십만 노드)에서 p99 100ms 를
  넘으면 Contraction Hierarchies(`fast_paths` 크레이트 등) 로 바꾼다. 정체 계수가 자주 바뀌므로
  CH 는 Customizable CH(CCH) 가 맞다.

## 3. 이벤트 토픽 (Redpanda) — `state/internal/stream`

| 토픽 | 키 | 파티션 | 생산자 → 소비자 |
| --- | --- | --- | --- |
| `hospital.events` | hospitalId | 6 | HIS 시뮬레이터·공공데이터 수집기 → stated(`SetCapacity`) |
| `dispatch.events` | ambulanceId | 6 | 엔진·구급대원 단말 → stated(`assign` 선점, `cancel` 해제, `handover` 인계, `discharge` 퇴실) |
| `telemetry.gps` | ambulanceId | 12 | 구급차 단말 → stated 노쇼 워커 |
| `bed.events` | hospitalId | 6 | stated(Lua 전이 결과) → 엔진 재배차, PostGIS 투영, 대시보드 |

메시지 형식은 `stream/events.go` 가 기준이다.
공공데이터 수집기는 장비 가용 시 `capabilities` 에 `CT`, `MRI`, `ANGIOGRAPHY`, `ECMO`, `VENTILATOR` 를 넣는다.
수집기의 `capacity` 는 API 가 보고한 가용 병상 수이지만 stated 는 총량으로 처리하므로 선점·입원을 다시 차감한다.

```mermaid
sequenceDiagram
    participant E as 엔진/단말
    participant R as Redpanda
    participant S as stated (노쇼 워커)
    participant D as Redis
    E->>R: dispatch.events {assign, route, eta}
    R->>S: 소비
    S->>D: reserve.lua (SOFT_LOCKED 또는 QUEUED) + 트랙 저장
    S->>R: bed.events
    loop 1초마다
        E->>R: telemetry.gps {lat, lng, eta}
        R->>S: 소비 → noshow.Policy.Evaluate
        S->>D: refresh / confirm / release(+대기열 승계)
        S->>R: bed.events (전이가 있을 때)
    end
```

**설계 결정**

- **이송 트랙은 Redis 에** (`gr:track:<ambulanceId>`, 2시간 TTL). `telemetry.gps`(12)와
  `dispatch.events`(6)는 파티션 수가 달라 같은 구급차의 레코드가 다른 인스턴스에 배정될 수 있다.
  트랙을 메모리에 두면 그 인스턴스만 알게 되므로 공유 저장소에 둔다.
- **at-least-once**: 처리 후에만 오프셋을 표시한다(`AutoCommitMarks` + `BlockRebalanceOnPoll`).
  재전달돼도 결과가 같도록, `assign` 은 예약 ID 로 멱등이고 `confirm`·`release` 는 이미 넘어간 상태면 아무 일도 하지 않는다.
  깨진 JSON 같은 독성 레코드는 건너뛰고, Redis 오류는 5회까지 지수 백오프로 재시도한다.
- **토픽 간 순서는 보장되지 않는다.** 배차 레코드보다 텔레메트리가 먼저 처리되면 트랙이 없어 무시된다.
  1초 뒤 다음 표본이 오므로 실제 피해는 없지만, 병원 등록과 첫 배차처럼 순서가 중요한 경우는 생산자가 맞춘다.
- **`bed.events` 는 아웃박스로 발행한다.** Lua 의 `set_state` 가 상태 변경과 같은 원자적 호출 안에서
  `gr:{h}:outbox`(Redis Stream)에 전이를 `XADD` 한다. 릴레이(`stream/outbox.go`)가 병원별로 읽어 `bed.events` 로
  동기 발행하고, 브로커가 확인한 항목만 `XDEL` 한다. 그래서 Redis 커밋 직후 프로세스가 죽어도 전이가 사라지지 않고,
  발행과 삭제 사이에 죽으면 한 번 더 나갈 뿐이다(at-least-once, 소비자는 멱등). 릴레이는 소비 배치 끝·HTTP 요청마다
  깨어나고 200ms 마다 한 번 더 돈다. 릴레이가 멈추면 아웃박스는 병원당 약 10만 건에서 잘린다(`MAXLEN ~`).
  검증: 브로커를 일시 정지한 채 전이 3건을 만들고 `stated` 를 `kill -9` → 재시작 2초 안에 3건이 순서대로 발행됐다.
- **배치 안에서 "순서 단위"별 병렬 처리.** `dispatch.events`·`hospital.events` 는 병원 ID, `telemetry.gps` 는 구급차 ID 로
  묶어 단위끼리는 병렬(동시 64개 상한), 단위 안에서는 생산 시각 순으로 직렬 처리한다. 병상 경쟁의 단위가 병원이므로 같은
  병원을 노리는 배차는 파티션이 달라도 선착순이고, 병원 등록이 뒤이은 배차보다 먼저 처리된다. 처음에는 구급차 키로 묶었는데,
  병상 1개를 두고 A1·A2 를 차례로 배차하면 A2 가 이기는 회귀를 `telemsim` 이 잡아내 병원 단위로 바꿨다.
- **발행은 배치 끝에 한 번.** 레코드마다 브로커 확인을 기다리지 않고, 배치를 다 처리한 뒤 아웃박스를 한 번에 비우고
  오프셋을 표시한다. 종료할 때도 마지막으로 비운 뒤 프로듀서를 닫는다.

**종단 간 측정** (`telemsim`, 로컬 Docker, Redpanda 1노드): 레코드를 보낸 뒤 해당 `bed.events` 를 받기까지
1~7ms. 경로 이탈로 인한 해제와 대기열 승계는 같은 Lua 호출의 결과라 같은 시각에 도착한다(KPI 3 의 재배정 지연 ≈ 0).

**동시 배차 1,000건** (`loadgen`, 로컬 Docker, Redpanda 1노드 `--smp 1`): 배차 발행 → 첫 전이 수신 p99 가
직렬 처리 + 동기 발행일 때 **713ms**, 파티션별 병렬 + 비동기 발행으로 163~211ms, 키별 병렬로 **86~141ms**
(3회, 첫 회는 예열 포함), 아웃박스 적용 후 97~107ms. 선착순을 지키려고 순서 단위를 병원으로 바꾼 뒤 **122~156ms**
(3회, 병원 50곳이라 동시 처리 단위가 50개로 준다). 남은 시간의 대부분은 부하 생성기가 1,000건을 한꺼번에 내보내는 시간과 Redis 단일 스레드의
Lua 실행이다. KPI(배차 p99 ≤ 100ms)는 이 조건에서 조금 넘는다. 단, 1,000건이 1초 안에 50개 병원에 몰리는 극단 조건이다. 다음 수단은 dispatch 파티션 확대와 Redis 파이프라이닝이다.

### PostGIS 이력 투영 (`state/cmd/projector`)

`projector` 소비자 그룹은 `hospital.events` 와 `bed.events` 를 최대 500건 또는 200ms 단위로
한 트랜잭션에 기록하고 성공한 뒤에만 오프셋을 커밋한다. `(reservation_id, to_state, at)` 유니크
인덱스와 `ON CONFLICT DO NOTHING` 으로 재전달을 중복 저장하지 않는다. DB 오류가 나면 커밋하지 않고
종료하며 Compose 가 재시작한다. 잘못된 형식의 레코드는 로그를 남기고 건너뛴다.

토픽 간 순서가 보장되지 않으므로 병상 전이가 먼저 오면 이름·좌표가 NULL 인 병원 행을 만들고,
병원 이벤트에 이름과 좌표가 있으면 UPSERT 로 채운다. 이름이 없는 병원 이벤트는 기존 정보를 덮지 않는다.
전이 이벤트에 구급차 ID 가 없으므로 `ambulance_id` 는 NULL 이다. Redis 커밋과 이벤트 발행 사이의
유실 가능성은 이 투영으로 해결되지 않는다.

설정은 `KAFKA_BROKERS` 와 `DATABASE_URL` 이다. `init.sql` 은 새 PostGIS 데이터 디렉터리에서만
자동 실행된다. 기존 DB 에 적용할 때는 `hospital.name`, `hospital.location`, `bed_transition.ambulance_id` 의
NOT NULL 을 해제하고 중복 전이를 정리한 뒤 `bed_transition_event_uidx` 를 생성해야 한다.

## 4. 관제 화면 연결

```
Redpanda ──(그룹 없이, 끝에서부터)──▶ stated gateway.Hub ──SSE /stream──▶ 브라우저(EventSource)
Redis    ◀──────────────────────────── stated GET /hospitals ◀──1초 폴링── 브라우저
```

- **SSE 를 고른 이유**: 화면은 받기만 한다. SSE 는 HTTP 그대로라 Vite 프록시·리버스 프록시를 그냥 지나가고
  끊기면 브라우저가 알아서 다시 붙는다. 관제사가 화면에서 명령을 보내는 단계가 오면 WebSocket 을 검토한다.
- **게이트웨이는 소비자 그룹을 쓰지 않는다.** 그룹으로 파티션을 나누면 stated 인스턴스마다 일부 구급차만 보게 된다.
  인스턴스마다 전체 스트림을 읽어 자기 접속자에게 뿌린다.
- **느린 접속자는 기다리지 않는다.** 접속자별 버퍼(1024)가 차면 그 레코드를 버린다. 위치는 1초 뒤 다음 표본이,
  병상 수는 1초 폴링이 바로잡으므로 화면 하나 때문에 중계 전체가 밀리는 것보다 낫다. 50ms 단위로 모아 flush 한다.
- **병상 수는 이벤트로 누적하지 않고 폴링한다.** 화면을 연 시점 이전의 상태를 이벤트만으로는 알 수 없고,
  버린 레코드가 있어도 어긋나지 않는다. 이벤트는 구급차 위치·상태와 로그에만 쓴다.
- 구급차는 화면을 연 뒤 `assign` 을 본 것만 그린다. 그 전에 배차된 구급차는 어느 병원으로 가는지 모르기 때문이다.

`fleetsim` 은 엔진·단말·HIS 를 흉내 내는 부하 생성기다. 사고(포아송) → `/hospitals` 현황으로 비용 최소 병원 선택 →
배차, 1초 간격 GPS, 일부 경로 이탈(4%)·정체(4%)·단말 취소(분당 1%), 도착 시 인계, 20~60분 뒤 퇴실.
도착했는데 대기열에 남아 있으면 `no_bed_on_arrival` 로 취소해 재이송으로 센다.

**알려진 점**: stated 소비자 그룹은 정적 멤버십을 사용한다. `KAFKA_INSTANCE_ID` 를 지정하지 않으면 호스트명을 쓰므로,
재시작 전후 ID 는 같고 동시에 실행 중인 인스턴스 간 ID 는 달라야 한다. 컨테이너 재생성 등으로 호스트명이 바뀐다면
안정적인 ID 를 지정한다. 정상 종료 시 소비 루프가 끝난 뒤 클라이언트를 닫으며, 정적 멤버는 보통 그룹 탈퇴 요청을
보내지 않아 같은 ID 로 세션 만료 전에 재합류하면 기존 할당을 유지할 수 있다. 협력적 리밸런스 중 종료에는 예외가 있다.
세션 타임아웃은 10초로, 재시작에 걸리는 시간과 실제 장애 시 재할당 대기 사이의 절충이다. 재시작이 세션 만료보다
늦거나 ID 가 바뀌면 재할당이 발생하며, 처리 재개와 밀린 레코드 소진까지의 시간은 보장되지 않는다.

## 5. 기획서 표현 중 다듬을 곳 (면접 대비)

- **"H3 반경 탐색 O(1)"**: H3 셀 조회는 O(1) 이지만 반경 탐색은 `gridDisk(k)` 로 O(k²) 셀을 본다.
  "고정 해상도에서 상수 개 셀만 보는 근사 반경 탐색"이라고 말하는 편이 안전하다.
- **"1초 이내 재라우팅"과 "p99 100ms"**: 두 목표가 공존한다. 엔진 연산은 100ms, 이벤트 수신부터 단말 반영까지의
  종단 간 지연이 1초로 정리하면 모순이 없다.
- **노쇼 해제 "3초 이내"**: 명시적 취소는 같은 Lua 호출에서 승계되므로 사실상 0초. TTL 만료·이탈 감지는
  sweep 주기(500ms) + GPS 표본 주기 × 3 에 좌우되므로 GPS 주기를 1초 이하로 가정해야 3초가 성립한다.
