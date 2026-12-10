//! GoldenRoute 코어 엔진
//!
//! - [`graph`]   : 도로망 그래프와 주행 시간 탐색(다익스트라, 조기 종료)
//! - [`osm`]     : OSM PBF → 도로 그래프 적재
//! - [`cost`]    : 다중 목적 비용 함수 Cost(v,h) = w1·T_drive + w2·T_wait + P_resource
//! - [`dispatch`]: 병원 순위 산정(GoldenRoute)과 비교군(Baseline: 최단 거리 선착순)

pub mod cost;
pub mod dispatch;
pub mod graph;
pub mod osm;
mod spatial;
