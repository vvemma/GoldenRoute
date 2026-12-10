//! 배차 연산 레이턴시 벤치마크
//!
//!   cargo run --release                      # 합성 격자(서울 도심 크기)
//!   cargo run --release -- seoul.osm.pbf     # 실제 OSM 도로망
//!
//! KPI 4 "배차 연산 레이턴시 p99 < 100ms" 를 측정하는 출발점이다.

use goldenroute_engine::cost::{Capability, Hospital, Patient, Symptom, Weights};
use goldenroute_engine::dispatch::rank;
use goldenroute_engine::graph::{LatLng, RoadGraph};
use goldenroute_engine::osm;
use std::time::Instant;

/// 재현 가능한 의사난수(xorshift64*). 외부 크레이트 없이 시나리오를 고정한다.
struct Rng(u64);
impl Rng {
    fn next(&mut self) -> u64 {
        self.0 ^= self.0 >> 12;
        self.0 ^= self.0 << 25;
        self.0 ^= self.0 >> 27;
        self.0.wrapping_mul(0x2545_F491_4F6C_DD1D)
    }
    fn below(&mut self, n: usize) -> usize {
        (self.next() % n as u64) as usize
    }
}

fn main() {
    let t0 = Instant::now();
    let mut path = None;
    let mut shape_points = 0;
    let mut args = std::env::args().skip(1);
    while let Some(arg) = args.next() {
        if arg == "--shape-points" {
            shape_points = args
                .next()
                .expect("--shape-points 뒤에 k 값이 필요합니다")
                .parse()
                .expect("k 값은 0 이상의 정수여야 합니다");
        } else {
            path = Some(arg);
        }
    }
    let rg = match path {
        Some(path) => osm::load(&path).expect("OSM PBF 읽기 실패"),
        // 강남·서초 일대 크기: 150×150 교차점, 간격 100m ≈ 15km × 15km
        None => {
            let n = 150;
            let (rg, _, raw_nodes, raw_edges) = RoadGraph::synthetic_grid_with_shape_points(
                LatLng {
                    lat: 37.45,
                    lng: 126.95,
                },
                n,
                100.0,
                shape_points,
            );
            if shape_points > 0 {
                println!(
                    "shape-point input: {raw_nodes} nodes, {raw_edges} edges; compressed: {} nodes, {} edges",
                    rg.node_count(),
                    rg.edge_count()
                );
            }
            rg
        }
    };
    println!(
        "graph: {} nodes, {} edges, loaded in {:?}",
        rg.node_count(),
        rg.edge_count(),
        t0.elapsed()
    );

    let nodes: Vec<_> = rg.g.node_indices().collect();
    if nodes.is_empty() {
        println!("graph has no nodes; benchmarks skipped");
        return;
    }
    let mut snap_rng = Rng(0x1234_5678_9ABC_DEF0);
    let mut snap_ns = Vec::with_capacity(10_000);
    for _ in 0..10_000 {
        let mut p = rg.g[nodes[snap_rng.below(nodes.len())]];
        p.lat += (snap_rng.below(1000) as f64 / 1000.0 - 0.5) * 0.001;
        p.lng += (snap_rng.below(1000) as f64 / 1000.0 - 0.5) * 0.001;
        let t = Instant::now();
        std::hint::black_box(rg.nearest_node(std::hint::black_box(p)));
        snap_ns.push(t.elapsed().as_nanos());
    }
    snap_ns.sort_unstable();
    println!(
        "nearest_node x{}: p50 {:.2}us  p99 {:.2}us",
        snap_ns.len(),
        snap_ns[4999] as f64 / 1000.0,
        snap_ns[9899] as f64 / 1000.0,
    );

    let mut rng = Rng(0x9E37_79B9_7F4A_7C15);
    use Capability::*;
    let all = [
        Ct,
        Mri,
        Angiography,
        Ecmo,
        Ventilator,
        TraumaSurgeon,
        Neurosurgeon,
        Cardiologist,
    ];
    // engined 와 같이 좌표를 스냅해서 쓴다(최대 강한 연결 요소 안의 노드). 스냅 시간은 배차 지연에서 뺀다.
    let snap = |i: usize| {
        rg.nearest_node(rg.g[nodes[i]])
            .expect("스냅 대상 노드가 없다")
    };
    let hospitals: Vec<Hospital> = (0..40)
        .map(|i| Hospital {
            id: format!("H{i:02}"),
            node: snap(rng.below(nodes.len())),
            available_beds: rng.below(6) as u32,
            waiting: rng.below(25) as u32,
            mean_service_s: 600.0,
            servers: 1 + rng.below(4) as u32,
            capabilities: all.iter().copied().filter(|_| rng.below(3) > 0).collect(),
        })
        .collect();

    let symptoms = [
        Symptom::CardiacArrest,
        Symptom::Stroke,
        Symptom::MajorTrauma,
        Symptom::Stemi,
        Symptom::General,
    ];
    let mut lat_us = Vec::with_capacity(1000);
    let mut no_candidate = 0;
    for _ in 0..1000 {
        let from = snap(rng.below(nodes.len()));
        let p = Patient {
            ktas: 1 + rng.below(5) as u8,
            symptom: symptoms[rng.below(symptoms.len())],
        };
        let t = Instant::now();
        let r = rank(&rg, from, &p, &hospitals, Weights::default());
        lat_us.push(t.elapsed().as_micros() as u64);
        if r.is_empty() {
            no_candidate += 1;
        }
    }
    lat_us.sort_unstable();
    let pct = |q: f64| lat_us[((lat_us.len() as f64 - 1.0) * q).round() as usize] as f64 / 1000.0;
    println!(
        "dispatch x{}: p50 {:.2}ms  p95 {:.2}ms  p99 {:.2}ms  max {:.2}ms  (후보 없음 {})",
        lat_us.len(),
        pct(0.50),
        pct(0.95),
        pct(0.99),
        pct(1.0),
        no_candidate
    );
}
