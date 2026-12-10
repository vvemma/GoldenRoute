use crate::graph::{haversine, LatLng, Road};
use h3o::{CellIndex, LatLng as H3LatLng, Resolution};
use petgraph::graph::{DiGraph, NodeIndex};
use std::collections::HashMap;

const RESOLUTION: Resolution = Resolution::Nine;
const LEAF_SIZE: usize = 16;

#[derive(Clone, Copy)]
struct Point {
    node: NodeIndex,
    xyz: [f64; 3],
}

struct Bounds {
    min: [f64; 3],
    max: [f64; 3],
    start: usize,
    end: usize,
    children: Option<(usize, usize)>,
}

pub(crate) struct SpatialIndex {
    buckets: HashMap<CellIndex, Vec<NodeIndex>>,
    points: Vec<Point>,
    bounds: Vec<Bounds>,
}

fn valid(p: LatLng) -> bool {
    p.lat.is_finite()
        && p.lng.is_finite()
        && (-90.0..=90.0).contains(&p.lat)
        && (-180.0..=180.0).contains(&p.lng)
}

fn cell(p: LatLng) -> Option<CellIndex> {
    valid(p)
        .then(|| {
            H3LatLng::new(p.lat, p.lng)
                .ok()
                .map(|p| p.to_cell(RESOLUTION))
        })
        .flatten()
}

fn xyz(p: LatLng) -> [f64; 3] {
    let (sin_lat, cos_lat) = p.lat.to_radians().sin_cos();
    let (sin_lng, cos_lng) = p.lng.to_radians().sin_cos();
    [cos_lat * cos_lng, cos_lat * sin_lng, sin_lat]
}

impl SpatialIndex {
    pub(crate) fn build(graph: &DiGraph<LatLng, Road>) -> Option<Self> {
        let mut index = Self {
            buckets: HashMap::new(),
            points: Vec::with_capacity(graph.node_count()),
            bounds: Vec::new(),
        };
        for node in graph.node_indices() {
            let p = graph[node];
            index.buckets.entry(cell(p)?).or_default().push(node);
            index.points.push(Point { node, xyz: xyz(p) });
        }
        if !index.points.is_empty() {
            index.build_bounds(0, index.points.len());
        }
        Some(index)
    }

    pub(crate) fn node_count(&self) -> usize {
        self.points.len()
    }

    fn build_bounds(&mut self, start: usize, end: usize) -> usize {
        let mut min = [f64::INFINITY; 3];
        let mut max = [f64::NEG_INFINITY; 3];
        for point in &self.points[start..end] {
            for axis in 0..3 {
                min[axis] = min[axis].min(point.xyz[axis]);
                max[axis] = max[axis].max(point.xyz[axis]);
            }
        }
        let id = self.bounds.len();
        self.bounds.push(Bounds {
            min,
            max,
            start,
            end,
            children: None,
        });
        if end - start > LEAF_SIZE {
            let axis = (0..3)
                .max_by(|&a, &b| (max[a] - min[a]).total_cmp(&(max[b] - min[b])))
                .unwrap_or(0);
            let mid = (start + end) / 2;
            self.points[start..end]
                .select_nth_unstable_by(mid - start, |a, b| a.xyz[axis].total_cmp(&b.xyz[axis]));
            let left = self.build_bounds(start, mid);
            let right = self.build_bounds(mid, end);
            self.bounds[id].children = Some((left, right));
        }
        id
    }

    // None 은 유효하지 않은 좌표로 인덱스를 사용할 수 없다는 뜻이다.
    pub(crate) fn nearest(
        &self,
        graph: &DiGraph<LatLng, Road>,
        p: LatLng,
    ) -> Option<Option<NodeIndex>> {
        let origin = cell(p)?;
        let mut best: Option<(NodeIndex, f64)> = None;
        let mut found_at = None;
        for k in 0..=3 {
            for (bucket, distance) in origin.grid_disk_distances::<Vec<_>>(k) {
                if distance != k {
                    continue;
                }
                if let Some(nodes) = self.buckets.get(&bucket) {
                    for &node in nodes {
                        update_best(graph, p, node, &mut best);
                    }
                    found_at.get_or_insert(k);
                }
            }
            // 셀 경계에서는 인접 링의 노드가 더 가까울 수 있으므로 한 링을 더 확인한다.
            if found_at.is_some_and(|first| k > first) {
                break;
            }
            if k == 2 && found_at.is_none() {
                break;
            }
        }
        if !self.bounds.is_empty() {
            // 한 링만으로는 희소한 그래프의 전역 최솟값을 보장하지 못한다.
            // 실제 노드의 단위구 좌표 경계로 나머지 후보를 안전하게 가지치기한다.
            self.search_bounds(graph, p, xyz(p), 0, &mut best);
        }
        Some(best.map(|(node, _)| node))
    }

    fn search_bounds(
        &self,
        graph: &DiGraph<LatLng, Road>,
        p: LatLng,
        query: [f64; 3],
        id: usize,
        best: &mut Option<(NodeIndex, f64)>,
    ) {
        let bounds = &self.bounds[id];
        let lower: f64 = (0..3)
            .map(|axis| {
                let delta = (bounds.min[axis] - query[axis])
                    .max(0.0)
                    .max(query[axis] - bounds.max[axis]);
                delta * delta
            })
            .sum();
        if let Some((_, distance)) = best {
            let chord = 2.0 * (*distance / (2.0 * 6_371_008.8)).sin();
            if lower > chord * chord + 1e-14 {
                return;
            }
        }
        if let Some((left, right)) = bounds.children {
            self.search_bounds(graph, p, query, left, best);
            self.search_bounds(graph, p, query, right, best);
        } else {
            for point in &self.points[bounds.start..bounds.end] {
                update_best(graph, p, point.node, best);
            }
        }
    }
}

fn update_best(
    graph: &DiGraph<LatLng, Road>,
    p: LatLng,
    node: NodeIndex,
    best: &mut Option<(NodeIndex, f64)>,
) {
    let distance = haversine(graph[node], p);
    if best.is_none_or(|(old_node, old_distance)| {
        distance.total_cmp(&old_distance).is_lt()
            || (distance.total_cmp(&old_distance).is_eq() && node.index() < old_node.index())
    }) {
        *best = Some((node, distance));
    }
}
