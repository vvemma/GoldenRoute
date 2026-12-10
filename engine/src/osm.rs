//! OSM PBF → [`RoadGraph`]
//!
//! 두 번 읽는다. 1차: 차량 통행 가능한 way 와 그 노드 ID 수집. 2차: 필요한 노드 좌표만 적재.
//! 수도권 추출본(수백 MB)도 전체 노드 좌표를 메모리에 올리지 않고 처리하기 위함이다.

use crate::graph::{LatLng, RoadGraph};
use osmpbf::{Element, ElementReader};
use std::collections::HashMap;
use std::path::Path;

struct Way {
    refs: Vec<i64>,
    speed_kmh: f64,
    oneway: Oneway,
}

#[derive(Clone, Copy)]
enum Oneway {
    No,
    Forward,
    Reverse,
}

/// highway 등급별 기본 속도(km/h). maxspeed 태그가 있으면 그것을 쓴다.
fn default_speed(highway: &str) -> Option<f64> {
    Some(match highway {
        "motorway" => 100.0,
        "trunk" => 80.0,
        "primary" => 60.0,
        "secondary" => 50.0,
        "tertiary" => 40.0,
        "motorway_link" | "trunk_link" | "primary_link" | "secondary_link" | "tertiary_link" => {
            40.0
        }
        "unclassified" | "residential" => 30.0,
        "living_street" | "service" => 15.0,
        _ => return None, // footway, cycleway 등 차량 불가
    })
}

pub fn load(path: impl AsRef<Path>) -> Result<RoadGraph, osmpbf::Error> {
    let path = path.as_ref();
    let mut ways = Vec::new();
    ElementReader::from_path(path)?.for_each(|el| {
        if let Element::Way(w) = el {
            let mut highway = None;
            let mut maxspeed = None;
            let mut oneway = Oneway::No;
            for (k, v) in w.tags() {
                match k {
                    "highway" => highway = default_speed(v),
                    "maxspeed" => {
                        maxspeed = v
                            .split_whitespace()
                            .next()
                            .and_then(|s| s.parse::<f64>().ok())
                    }
                    "oneway" => {
                        oneway = match v {
                            "yes" | "true" | "1" => Oneway::Forward,
                            "-1" | "reverse" => Oneway::Reverse,
                            _ => Oneway::No,
                        }
                    }
                    "junction" if v == "roundabout" => oneway = Oneway::Forward,
                    _ => {}
                }
            }
            if let Some(speed) = highway {
                ways.push(Way {
                    refs: w.refs().collect(),
                    speed_kmh: maxspeed.unwrap_or(speed),
                    oneway,
                });
            }
        }
    })?;

    let mut coords: HashMap<i64, Option<LatLng>> = HashMap::new();
    for w in &ways {
        for &r in &w.refs {
            coords.insert(r, None);
        }
    }
    ElementReader::from_path(path)?.for_each(|el| {
        let (id, lat, lng) = match el {
            Element::Node(n) => (n.id(), n.lat(), n.lon()),
            Element::DenseNode(n) => (n.id(), n.lat(), n.lon()),
            _ => return,
        };
        if let Some(slot) = coords.get_mut(&id) {
            *slot = Some(LatLng { lat, lng });
        }
    })?;

    let mut rg = RoadGraph::new();
    let mut index = HashMap::new();
    for w in &ways {
        let nodes: Vec<_> = w
            .refs
            .iter()
            .filter_map(|r| {
                let p = coords.get(r).copied().flatten()?;
                Some(*index.entry(*r).or_insert_with(|| rg.add_node(p)))
            })
            .collect();
        for pair in nodes.windows(2) {
            match w.oneway {
                Oneway::No => rg.add_road(pair[0], pair[1], w.speed_kmh, false),
                Oneway::Forward => rg.add_road(pair[0], pair[1], w.speed_kmh, true),
                Oneway::Reverse => rg.add_road(pair[1], pair[0], w.speed_kmh, true),
            }
        }
    }
    rg.build_index();
    Ok(rg)
}
