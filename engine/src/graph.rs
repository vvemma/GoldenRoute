use petgraph::algo::kosaraju_scc;
use petgraph::graph::{DiGraph, EdgeIndex, NodeIndex};
use petgraph::visit::EdgeRef;
use std::cmp::Ordering;
use std::collections::{BinaryHeap, HashMap};
use std::ops::{Deref, DerefMut};

use crate::spatial::SpatialIndex;

#[derive(Debug, Clone, Copy, PartialEq)]
pub struct LatLng {
    pub lat: f64,
    pub lng: f64,
}

#[derive(Debug, Clone, Copy)]
pub struct Road {
    pub length_m: f64,
    pub speed_kmh: f64,
}

/// 도로망. 노드 = 교차점, 간선 = 방향 있는 도로 구간.
#[derive(Default)]
pub struct RoadGraph {
    pub g: IndexedGraph,
    /// 간선별 실시간 정체 계수(1.0 = 자유 흐름, 2.0 = 두 배 느림). 비어 있으면 1.0.
    pub congestion: HashMap<EdgeIndex, f64>,
    /// 긴급차량 우선신호·양보로 얻는 속도 배율.
    pub siren_factor: f64,
}

/// 공개 그래프가 변경되면 공간 인덱스를 무효화한다.
#[derive(Default)]
pub struct IndexedGraph {
    graph: DiGraph<LatLng, Road>,
    spatial: Option<SpatialIndex>,
    snap_nodes: Option<Vec<NodeIndex>>,
}

impl Deref for IndexedGraph {
    type Target = DiGraph<LatLng, Road>;

    fn deref(&self) -> &Self::Target {
        &self.graph
    }
}

impl DerefMut for IndexedGraph {
    fn deref_mut(&mut self) -> &mut Self::Target {
        self.spatial = None;
        self.snap_nodes = None;
        &mut self.graph
    }
}

impl RoadGraph {
    pub fn new() -> Self {
        Self {
            siren_factor: 1.15,
            ..Default::default()
        }
    }

    pub fn add_node(&mut self, p: LatLng) -> NodeIndex {
        self.g.add_node(p)
    }

    /// 노드 추가 또는 공개 그래프의 좌표 변경이 끝난 뒤 공간 인덱스를 다시 만든다.
    pub fn build_index(&mut self) {
        let snap_nodes = kosaraju_scc(&self.g.graph)
            .into_iter()
            .max_by_key(Vec::len)
            .unwrap_or_default();
        self.g.spatial = SpatialIndex::build(&self.g.graph, &snap_nodes);
        self.g.snap_nodes = Some(snap_nodes);
    }

    pub fn add_road(&mut self, a: NodeIndex, b: NodeIndex, speed_kmh: f64, oneway: bool) {
        let length_m = haversine(self.g[a], self.g[b]);
        self.add_road_with_length(a, b, speed_kmh, length_m, oneway);
    }

    pub(crate) fn add_road_with_length(
        &mut self,
        a: NodeIndex,
        b: NodeIndex,
        speed_kmh: f64,
        length_m: f64,
        oneway: bool,
    ) {
        self.g.add_edge(
            a,
            b,
            Road {
                length_m,
                speed_kmh,
            },
        );
        if !oneway {
            self.g.add_edge(
                b,
                a,
                Road {
                    length_m,
                    speed_kmh,
                },
            );
        }
    }

    pub fn node_count(&self) -> usize {
        self.g.node_count()
    }

    pub fn edge_count(&self) -> usize {
        self.g.edge_count()
    }

    /// 간선 통과 시간(초).
    pub fn edge_seconds(&self, e: EdgeIndex, r: &Road) -> f64 {
        let jam = self.congestion.get(&e).copied().unwrap_or(1.0);
        r.length_m / (r.speed_kmh / 3.6 * self.siren_factor) * jam
    }

    /// 가장 가까운 노드. 인덱스가 없으면 선형 탐색한다.
    pub fn nearest_node(&self, p: LatLng) -> Option<NodeIndex> {
        if let Some(index) = &self.g.spatial {
            if let Some(result) = index.nearest(&self.g, p) {
                return result;
            }
        }
        self.g
            .snap_nodes
            .as_deref()
            .map(|nodes| nodes.iter().copied().collect::<Vec<_>>())
            .unwrap_or_else(|| self.g.node_indices().collect())
            .into_iter()
            .min_by(|&a, &b| haversine(self.g[a], p).total_cmp(&haversine(self.g[b], p)))
    }

    /// `src` 에서 `targets` 까지의 주행 시간(초). 모든 목표가 확정되면 조기 종료한다.
    /// 닿지 못한 목표는 `f64::INFINITY`.
    pub fn travel_times(&self, src: NodeIndex, targets: &[NodeIndex]) -> Vec<f64> {
        let n = self.g.node_count();
        let mut dist = vec![f64::INFINITY; n];
        let mut want: HashMap<NodeIndex, usize> = HashMap::new();
        for &t in targets {
            *want.entry(t).or_default() += 1;
        }
        let mut remaining = want.len();
        let mut heap = BinaryHeap::new();
        dist[src.index()] = 0.0;
        heap.push(State {
            cost: 0.0,
            node: src,
        });

        while let Some(State { cost, node }) = heap.pop() {
            if cost > dist[node.index()] {
                continue;
            }
            if want.remove(&node).is_some() {
                remaining -= 1;
                if remaining == 0 {
                    break;
                }
            }
            for e in self.g.edges(node) {
                let next = cost + self.edge_seconds(e.id(), e.weight());
                let t = e.target().index();
                if next < dist[t] {
                    dist[t] = next;
                    heap.push(State {
                        cost: next,
                        node: e.target(),
                    });
                }
            }
        }
        targets.iter().map(|t| dist[t.index()]).collect()
    }

    /// 서울 도심 크기의 격자 도로망(테스트·벤치마크용).
    /// `n`×`n` 교차점, 간격 `spacing_m`, 10줄마다 간선도로(60km/h), 나머지 이면도로(30km/h).
    pub fn synthetic_grid(origin: LatLng, n: usize, spacing_m: f64) -> (Self, Vec<NodeIndex>) {
        let (graph, ids, _, _) = Self::synthetic_grid_with_shape_points(origin, n, spacing_m, 0);
        (graph, ids)
    }

    /// 모양점 `k`개를 거치는 격자를 만든 뒤 교차점만 남긴다.
    /// 모양점 좌표는 압축하면서 버리며, 간선 길이는 각 구간 하버사인 거리의 합이다.
    pub fn synthetic_grid_with_shape_points(
        origin: LatLng,
        n: usize,
        spacing_m: f64,
        k: usize,
    ) -> (Self, Vec<NodeIndex>, usize, usize) {
        let (graph, ids, _, raw_nodes, raw_edges) =
            Self::synthetic_grid_pair(origin, n, spacing_m, k);
        (graph, ids, raw_nodes, raw_edges)
    }

    fn synthetic_grid_pair(
        origin: LatLng,
        n: usize,
        spacing_m: f64,
        k: usize,
    ) -> (
        Self,
        Vec<NodeIndex>,
        Option<(Self, Vec<NodeIndex>)>,
        usize,
        usize,
    ) {
        let mut rg = RoadGraph::new();
        let mut raw = (k > 0).then(RoadGraph::new);
        let dlat = spacing_m / 111_195.0;
        let dlng = spacing_m / (111_195.0 * origin.lat.to_radians().cos());
        let mut ids = Vec::with_capacity(n * n);
        let mut raw_ids = Vec::with_capacity(n * n);
        for i in 0..n {
            for j in 0..n {
                let point = LatLng {
                    lat: origin.lat + i as f64 * dlat,
                    lng: origin.lng + j as f64 * dlng,
                };
                ids.push(rg.add_node(point));
                if let Some(raw) = &mut raw {
                    raw_ids.push(raw.add_node(point));
                }
            }
        }
        for i in 0..n {
            for j in 0..n {
                let here = ids[i * n + j];
                if j + 1 < n {
                    let speed = if i % 10 == 0 { 60.0 } else { 30.0 };
                    let there = ids[i * n + j + 1];
                    let length = if let Some(raw) = &mut raw {
                        add_shape_road(raw, raw_ids[i * n + j], raw_ids[i * n + j + 1], speed, k)
                    } else {
                        shape_path_length(rg.g[here], rg.g[there], k)
                    };
                    rg.add_road_with_length(here, there, speed, length, false);
                }
                if i + 1 < n {
                    let speed = if j % 10 == 0 { 60.0 } else { 30.0 };
                    let there = ids[(i + 1) * n + j];
                    let length = if let Some(raw) = &mut raw {
                        add_shape_road(raw, raw_ids[i * n + j], raw_ids[(i + 1) * n + j], speed, k)
                    } else {
                        shape_path_length(rg.g[here], rg.g[there], k)
                    };
                    rg.add_road_with_length(here, there, speed, length, false);
                }
            }
        }
        rg.build_index();
        let raw_node_count = raw.as_ref().map_or(rg.node_count(), RoadGraph::node_count);
        let raw_edge_count = raw.as_ref().map_or(rg.edge_count(), RoadGraph::edge_count);
        let raw = raw.map(|graph| (graph, raw_ids));
        (rg, ids, raw, raw_node_count, raw_edge_count)
    }
}

fn add_shape_road(
    graph: &mut RoadGraph,
    a: NodeIndex,
    b: NodeIndex,
    speed_kmh: f64,
    k: usize,
) -> f64 {
    let start = graph.g[a];
    let end = graph.g[b];
    let mut previous_node = a;
    let mut previous = start;
    let mut length = 0.0;
    for i in 1..=k + 1 {
        let fraction = i as f64 / (k + 1) as f64;
        let point = LatLng {
            lat: start.lat + (end.lat - start.lat) * fraction,
            lng: start.lng + (end.lng - start.lng) * fraction,
        };
        let next_node = if i == k + 1 { b } else { graph.add_node(point) };
        graph.add_road(previous_node, next_node, speed_kmh, false);
        length += haversine(previous, point);
        previous_node = next_node;
        previous = point;
    }
    length
}

fn shape_path_length(a: LatLng, b: LatLng, k: usize) -> f64 {
    let mut length = 0.0;
    let mut previous = a;
    for i in 1..=k + 1 {
        let fraction = i as f64 / (k + 1) as f64;
        let next = LatLng {
            lat: a.lat + (b.lat - a.lat) * fraction,
            lng: a.lng + (b.lng - a.lng) * fraction,
        };
        length += haversine(previous, next);
        previous = next;
    }
    length
}

#[derive(Copy, Clone)]
struct State {
    cost: f64,
    node: NodeIndex,
}

impl PartialEq for State {
    fn eq(&self, o: &Self) -> bool {
        self.cost == o.cost
    }
}
impl Eq for State {}
impl Ord for State {
    fn cmp(&self, o: &Self) -> Ordering {
        o.cost.total_cmp(&self.cost) // 최소 힙
    }
}
impl PartialOrd for State {
    fn partial_cmp(&self, o: &Self) -> Option<Ordering> {
        Some(self.cmp(o))
    }
}

pub fn haversine(a: LatLng, b: LatLng) -> f64 {
    const R: f64 = 6_371_008.8;
    let (dlat, dlng) = ((b.lat - a.lat).to_radians(), (b.lng - a.lng).to_radians());
    let h = (dlat / 2.0).sin().powi(2)
        + a.lat.to_radians().cos() * b.lat.to_radians().cos() * (dlng / 2.0).sin().powi(2);
    2.0 * R * h.sqrt().asin()
}

#[cfg(test)]
mod tests {
    use super::*;

    fn linear_nearest(rg: &RoadGraph, p: LatLng) -> Option<NodeIndex> {
        rg.g.snap_nodes
            .as_deref()
            .map(|nodes| nodes.iter().copied().collect::<Vec<_>>())
            .unwrap_or_else(|| rg.g.node_indices().collect())
            .into_iter()
            .min_by(|&a, &b| haversine(rg.g[a], p).total_cmp(&haversine(rg.g[b], p)))
    }

    #[test]
    fn indexed_nearest_matches_linear_on_random_grid_points() {
        let origin = LatLng {
            lat: 37.45,
            lng: 126.95,
        };
        let (rg, _) = RoadGraph::synthetic_grid(origin, 100, 100.0);
        let mut seed = 0x9E37_79B9_7F4A_7C15_u64;
        let mut random = || {
            seed ^= seed >> 12;
            seed ^= seed << 25;
            seed ^= seed >> 27;
            (seed.wrapping_mul(0x2545_F491_4F6C_DD1D) >> 11) as f64 / (1_u64 << 53) as f64
        };
        for _ in 0..1000 {
            let p = LatLng {
                lat: origin.lat + (random() * 1.4 - 0.2) * 0.09,
                lng: origin.lng + (random() * 1.4 - 0.2) * 0.115,
            };
            assert_eq!(rg.nearest_node(p), linear_nearest(&rg, p), "{p:?}");
        }
    }

    #[test]
    fn nearest_handles_empty_distant_ties_and_rebuilds() {
        let mut rg = RoadGraph::new();
        let p = LatLng {
            lat: 37.5,
            lng: 127.0,
        };
        rg.build_index();
        assert_eq!(rg.nearest_node(p), None);
        let first = rg.add_node(p);
        let second = rg.add_node(p);
        rg.add_road(first, second, 30.0, false);
        rg.build_index();
        assert_eq!(rg.nearest_node(p), Some(first));
        for far in [
            LatLng { lat: 0.0, lng: 0.0 },
            LatLng {
                lat: -37.5,
                lng: -53.0,
            },
            LatLng {
                lat: 90.0,
                lng: 180.0,
            },
        ] {
            assert_eq!(rg.nearest_node(far), linear_nearest(&rg, far));
        }
        let new = rg.add_node(LatLng { lat: 0.0, lng: 0.0 });
        rg.add_road(first, new, 30.0, false);
        assert_eq!(rg.nearest_node(LatLng { lat: 0.0, lng: 0.0 }), Some(new));
        rg.build_index();
        assert_eq!(rg.nearest_node(LatLng { lat: 0.0, lng: 0.0 }), Some(new));
    }

    #[test]
    fn nearest_handles_invalid_coordinates_and_direct_node_addition() {
        let mut rg = RoadGraph::new();
        let p = LatLng { lat: 0.0, lng: 0.0 };
        rg.add_node(p);
        rg.build_index();
        let added = rg.g.add_node(LatLng { lat: 1.0, lng: 1.0 });
        assert_eq!(rg.nearest_node(rg.g[added]), Some(added));
        rg.build_index();
        let invalid = LatLng {
            lat: f64::NAN,
            lng: 0.0,
        };
        assert_eq!(rg.nearest_node(invalid), linear_nearest(&rg, invalid));
        rg.add_node(invalid);
        rg.build_index();
        assert_eq!(rg.nearest_node(p), linear_nearest(&rg, p));
    }

    #[test]
    fn direct_coordinate_change_invalidates_index() {
        let mut rg = RoadGraph::new();
        let p = LatLng { lat: 0.0, lng: 0.0 };
        let first = rg.add_node(p);
        for i in 0..30 {
            let node = rg.add_node(LatLng {
                lat: 60.0,
                lng: i as f64,
            });
            rg.add_road(first, node, 30.0, false);
        }
        let moved = rg.add_node(LatLng {
            lat: 80.0,
            lng: 180.0,
        });
        rg.add_road(first, moved, 30.0, false);
        rg.build_index();
        rg.g[first] = LatLng {
            lat: 10.0,
            lng: 0.0,
        };
        rg.g[moved] = p;
        assert_eq!(rg.nearest_node(p), Some(moved));
        rg.build_index();
        assert_eq!(rg.nearest_node(p), Some(moved));
    }

    #[test]
    fn indexed_nearest_matches_linear_on_sparse_global_graph() {
        let mut seed = 0xD1B5_4A32_D192_ED03_u64;
        let mut random = || {
            seed ^= seed >> 12;
            seed ^= seed << 25;
            seed ^= seed >> 27;
            (seed.wrapping_mul(0x2545_F491_4F6C_DD1D) >> 11) as f64 / (1_u64 << 53) as f64
        };
        let mut rg = RoadGraph::new();
        for _ in 0..2000 {
            rg.add_node(LatLng {
                lat: random() * 180.0 - 90.0,
                lng: random() * 360.0 - 180.0,
            });
        }
        let nodes: Vec<_> = rg.g.node_indices().collect();
        for pair in nodes.windows(2) {
            rg.add_road(pair[0], pair[1], 30.0, false);
        }
        rg.add_road(*nodes.last().unwrap(), nodes[0], 30.0, false);
        rg.build_index();
        for _ in 0..300 {
            let p = LatLng {
                lat: random() * 180.0 - 90.0,
                lng: random() * 360.0 - 180.0,
            };
            assert_eq!(rg.nearest_node(p), linear_nearest(&rg, p), "{p:?}");
        }
    }

    #[test]
    fn arterial_beats_side_street() {
        let origin = LatLng {
            lat: 37.50,
            lng: 127.00,
        };
        let (rg, ids) = RoadGraph::synthetic_grid(origin, 21, 100.0);
        // (1,0) → (1,20): 이면도로 직진 2km vs 간선도로(0행) 우회 2.2km
        let src = ids[21];
        let dst = ids[21 + 20];
        let t = rg.travel_times(src, &[dst])[0];
        let side_only = 2000.0 / (30.0 / 3.6 * rg.siren_factor);
        assert!(t < side_only, "t={t} side_only={side_only}");
    }

    #[test]
    fn congestion_slows_route() {
        let origin = LatLng {
            lat: 37.50,
            lng: 127.00,
        };
        let (mut rg, ids) = RoadGraph::synthetic_grid(origin, 3, 100.0);
        let before = rg.travel_times(ids[0], &[ids[2]])[0];
        let edges: Vec<_> = rg.g.edge_indices().collect();
        for e in edges {
            rg.congestion.insert(e, 3.0);
        }
        let after = rg.travel_times(ids[0], &[ids[2]])[0];
        assert!((after / before - 3.0).abs() < 1e-9);
    }

    #[test]
    fn unreachable_is_infinite() {
        let mut rg = RoadGraph::new();
        let a = rg.add_node(LatLng {
            lat: 37.5,
            lng: 127.0,
        });
        let b = rg.add_node(LatLng {
            lat: 37.6,
            lng: 127.0,
        });
        rg.add_road(b, a, 30.0, true); // b → a 일방통행만
        assert!(rg.travel_times(a, &[b])[0].is_infinite());
    }

    #[test]
    fn snapping_only_returns_nodes_in_the_largest_strong_component() {
        let mut rg = RoadGraph::new();
        let a = rg.add_node(LatLng {
            lat: 37.5,
            lng: 127.0,
        });
        let b = rg.add_node(LatLng {
            lat: 37.501,
            lng: 127.0,
        });
        let isolated = rg.add_node(LatLng {
            lat: 37.502,
            lng: 127.0,
        });
        rg.add_road(a, b, 30.0, false);
        rg.add_road(isolated, a, 30.0, true);
        rg.build_index();
        let nearest = rg.nearest_node(rg.g[isolated]).unwrap();
        assert!(nearest == a || nearest == b);
    }

    #[test]
    fn shape_point_grid_preserves_random_route_times() {
        let origin = LatLng {
            lat: 37.45,
            lng: 126.95,
        };
        let (compressed, compressed_ids, raw, raw_nodes, raw_edges) =
            RoadGraph::synthetic_grid_pair(origin, 30, 100.0, 8);
        let (raw, raw_ids) = raw.unwrap();
        assert_eq!(raw_nodes, 30 * 30 + 2 * 30 * 29 * 8);
        assert_eq!(raw_edges, 4 * 30 * 29 * 9);
        let mut seed = 0xD1B5_4A32_D192_ED03_u64;
        let mut random = || {
            seed ^= seed >> 12;
            seed ^= seed << 25;
            seed ^= seed >> 27;
            seed.wrapping_mul(0x2545_F491_4F6C_DD1D)
        };
        for _ in 0..500 {
            let from = (random() as usize) % compressed_ids.len();
            let to = (random() as usize) % compressed_ids.len();
            let before = raw.travel_times(raw_ids[from], &[raw_ids[to]])[0];
            let after = compressed.travel_times(compressed_ids[from], &[compressed_ids[to]])[0];
            assert!((before - after).abs() <= before.abs().max(1.0) * 1e-9);
        }
    }
}
