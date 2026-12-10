# GoldenRoute — Copilot 작업 규칙

실시간 응급실 수용력 기반 동적 배차·병상 선점 관제 시스템. 설계는 `docs/architecture.md`, 실행 방법은 `README.md` 를 먼저 읽는다.

## 구조

| 디렉터리 | 언어 | 내용 |
| --- | --- | --- |
| `engine/` | Rust (edition 2021) | 도로망 그래프, 비용 함수, 병원 순위 |
| `state/` | Go 1.26 + Redis Lua | 병상 선점 상태 머신, Redpanda 소비·발행, SSE 게이트웨이, 시뮬레이터(`cmd/telemsim`, `cmd/fleetsim`) |
| `dashboard/` | TypeScript, React, Deck.gl, Vite | 관제 지도 |
| `infra/` | SQL | PostGIS 스키마 |

## 반드시 지킬 것

- **이슈에 적힌 범위만 고친다.** 이슈가 허락하지 않은 디렉터리·파일(특히 `state/internal/bed/scripts/*.lua` 상태 머신)은 건드리지 않는다.
- **테스트를 통과시킨 뒤 PR 을 올린다.**
  - Go: `cd state && go vet ./... && go test ./...` (Redis 는 `miniredis` 로 대체, 실제 Redis·Redpanda 가 필요한 테스트를 만들지 않는다)
  - Rust: `cd engine && cargo test --release`
  - Dashboard: `cd dashboard && npm ci && npm run build`
- 새 기능에는 단위 테스트를 붙인다. 외부 API 는 저장한 응답 픽스처(`testdata/`)로 테스트하고, 테스트에서 네트워크를 타지 않는다.
- 비밀값(API 키 등)은 환경 변수로만 받는다. 코드·픽스처·문서에 실제 키를 넣지 않는다.
- 새 의존성은 꼭 필요할 때만, PR 설명에 이유를 적는다.
- 줄바꿈은 LF(`.gitattributes`).

## 스타일

- 주석과 문서는 **한국어**, 식별자는 영어. 기존 파일의 주석 말투(설명체, "~한다")를 따른다.
- Go: `gofmt`, 표준 라이브러리 우선, 로그는 `log/slog`. 에러는 감싸서(`fmt.Errorf("...: %w", err)`) 올린다.
- Rust: `cargo fmt`, `unwrap()` 은 테스트와 `main` 의 초기화에서만.
- 이벤트 메시지 형식의 기준은 `state/internal/stream/events.go`. 바꾸면 `docs/architecture.md` §3 표도 고친다.

## PR

- 브랜치에서 작업하고 `main` 으로 PR. 제목은 한국어 한 줄.
- 본문: 무엇을 왜 바꿨는지, 실행한 테스트 명령과 결과, 이슈 번호(`Closes #N`).
