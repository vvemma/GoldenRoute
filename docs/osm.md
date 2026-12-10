# 서울 OSM 도로망 측정

## 데이터 준비

저장소 루트에서 Linux는 `./scripts/osm/fetch-seoul.sh`, Windows PowerShell은
`.\scripts\osm\fetch-seoul.ps1`을 실행한다. 두 스크립트는 Geofabrik 대한민국 추출본과
MD5를 내려받아 검증한 다음 공식 `debian:bookworm-slim` 이미지를 이용해 데비안 패키지
`osmium-tool`을 설치하고 bbox
`126.76,37.41,127.19,37.72`를 잘라 `data/osm/seoul.osm.pbf`를 만든다.
Docker가 필요하며 osmium을 호스트에 설치할 필요는 없다. 서드파티 osmium 이미지를 받거나
다이제스트를 직접 관리하지 않으므로, 공급망 위험을 줄이고 공식 데비안 패키지의
보안 업데이트를 사용한다.

서울 추출본이 이미 있으면 다운로드와 추출을 건너뛴다. 서울 추출본이 없으면 기존
`data/osm/south-korea-latest.osm.pbf`를 재사용하되 현재 Geofabrik MD5로 다시 검증한다.
체크섬이 다르면 중단하므로, 다운로드가 불완전하거나 Geofabrik 데이터가 갱신된 경우
대한민국 추출본을 삭제하고 다시 실행한다. 새 데이터를 받으려면 두 PBF 파일을 모두 삭제한다.

## 측정 방법

저장소 루트에서 실행한다.

```sh
docker run --rm -v "$PWD/engine:/src" -v "$PWD/data/osm:/data" -w /src rust:1-slim cargo run --release -- /data/seoul.osm.pbf
```

출력의 `graph` 행은 노드·방향 간선 수와 그래프 로딩 시간, `dispatch` 행은 배차
1,000회의 p50·p95·p99·최대 지연과 후보가 없는 횟수다. 병원·환자·출발지는 고정
시드로 생성한 가상 시나리오이며, 로딩 시간은 배차 지연에 포함되지 않는다.
메모리를 측정하려면 실행 중 `docker stats`의 해당 컨테이너 메모리 사용량을 관찰한다.

## 측정 결과

2026-12-10 작업 환경에서는 `download.geofabrik.de`의 DNS 조회가 실패해 PBF와
체크섬을 받지 못했다(`curl: (6) Could not resolve host`). 따라서 서울 실데이터의
노드·간선 수, 로딩 시간, 메모리 사용량, 배차 p50/p99는 모두 **미측정**이다.
위 명령을 네트워크가 허용된 환경에서 실행해 결과를 기록해야 한다. 로더의 실데이터
오류나 연결성도 아직 판정하지 못했다.
