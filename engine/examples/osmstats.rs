//! OSM 도로망 품질 점검: 강한 연결 요소(SCC) 크기 분포와 경계 상자.
//!
//!     cargo run --release --example osmstats -- /data/seoul.osm.pbf
//!
//! 최대 SCC 가 전체 노드의 대부분이어야 한다. 작으면 일방통행 처리나 경계 자르기 때문에
//! 서로 닿지 않는 섬이 많다는 뜻이고, 배차에서 "후보 없음"이 늘어난다.
use goldenroute_engine::osm;
use petgraph::algo::kosaraju_scc;
use std::time::Instant;

fn main() {
    let path = std::env::args().nth(1).expect("PBF 경로가 필요하다");
    let t = Instant::now();
    let rg = osm::load(&path).expect("OSM PBF 읽기 실패");
    let g = &*rg.g;
    println!(
        "load: {:?}, nodes {}, edges {}",
        t.elapsed(),
        g.node_count(),
        g.edge_count()
    );

    let t = Instant::now();
    let mut sizes: Vec<usize> = kosaraju_scc(g).iter().map(|c| c.len()).collect();
    sizes.sort_unstable_by(|a, b| b.cmp(a));
    let n = g.node_count().max(1) as f64;
    println!("scc: {} components in {:?}", sizes.len(), t.elapsed());
    println!(
        "largest: {} ({:.1}% of nodes)",
        sizes[0],
        sizes[0] as f64 / n * 100.0
    );
    println!("top5: {:?}", &sizes[..sizes.len().min(5)]);
    let singletons = sizes.iter().filter(|&&s| s == 1).count();
    println!(
        "singleton components: {} ({:.1}% of nodes)",
        singletons,
        singletons as f64 / n * 100.0
    );

    let (mut lat0, mut lat1, mut lng0, mut lng1) = (f64::MAX, f64::MIN, f64::MAX, f64::MIN);
    for p in g.node_weights() {
        lat0 = lat0.min(p.lat);
        lat1 = lat1.max(p.lat);
        lng0 = lng0.min(p.lng);
        lng1 = lng1.max(p.lng);
    }
    println!("bbox: lat {lat0:.4}..{lat1:.4}, lng {lng0:.4}..{lng1:.4}");
}
