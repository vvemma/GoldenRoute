//! OSM PBF → [`RoadGraph`]
//!
//! 두 번 읽는다. 1차: 차량 통행 가능한 way 와 그 노드 ID 수집. 2차: 필요한 노드 좌표만 적재.
//! 수도권 추출본(수백 MB)도 전체 노드 좌표를 메모리에 올리지 않고 처리하기 위함이다.

use crate::graph::{LatLng, RoadGraph};
use osmpbf::{Element, ElementReader};
use std::collections::{HashMap, HashSet};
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

    let coords: HashMap<_, _> = coords
        .into_iter()
        .filter_map(|(id, point)| point.map(|point| (id, point)))
        .collect();
    Ok(build_graph(&ways, &coords))
}

fn build_graph(ways: &[Way], coords: &HashMap<i64, LatLng>) -> RoadGraph {
    let mut owners = HashMap::<i64, usize>::new();
    for way in ways {
        let mut seen = HashSet::new();
        for &id in &way.refs {
            if seen.insert(id) {
                *owners.entry(id).or_default() += 1;
            }
        }
    }

    let mut rg = RoadGraph::new();
    let mut index = HashMap::new();
    for way in ways {
        let mut retained = Vec::new();
        for (i, &id) in way.refs.iter().enumerate() {
            if (i == 0 || i + 1 == way.refs.len() || owners.get(&id).copied().unwrap_or(0) > 1)
                && coords.contains_key(&id)
            {
                let node = *index.entry(id).or_insert_with(|| rg.add_node(coords[&id]));
                retained.push((i, node));
            }
        }
        for pair in retained.windows(2) {
            let (start, from) = pair[0];
            let (end, to) = pair[1];
            let Some(length_m) = way.refs[start..=end]
                .windows(2)
                .map(|ids| {
                    Some(crate::graph::haversine(
                        *coords.get(&ids[0])?,
                        *coords.get(&ids[1])?,
                    ))
                })
                .sum::<Option<f64>>()
            else {
                continue;
            };
            match way.oneway {
                Oneway::No => rg.add_road_with_length(from, to, way.speed_kmh, length_m, false),
                Oneway::Forward => rg.add_road_with_length(from, to, way.speed_kmh, length_m, true),
                Oneway::Reverse => rg.add_road_with_length(to, from, way.speed_kmh, length_m, true),
            }
        }
    }
    rg.build_index();
    rg
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::graph::haversine;

    fn coords() -> HashMap<i64, LatLng> {
        [
            (
                1,
                LatLng {
                    lat: 37.5,
                    lng: 127.0,
                },
            ),
            (
                2,
                LatLng {
                    lat: 37.5,
                    lng: 127.001,
                },
            ),
            (
                3,
                LatLng {
                    lat: 37.5,
                    lng: 127.002,
                },
            ),
            (
                4,
                LatLng {
                    lat: 37.501,
                    lng: 127.001,
                },
            ),
            (
                5,
                LatLng {
                    lat: 37.502,
                    lng: 127.001,
                },
            ),
        ]
        .into_iter()
        .collect()
    }

    #[test]
    fn compresses_way_shape_points_and_preserves_forward_oneway() {
        let way = Way {
            refs: vec![1, 2, 3],
            speed_kmh: 30.0,
            oneway: Oneway::Forward,
        };
        let rg = build_graph(&[way], &coords());
        let nodes: Vec<_> = rg.g.node_indices().collect();
        assert_eq!(rg.node_count(), 2);
        assert_eq!(rg.edge_count(), 1);
        assert_eq!(
            rg.travel_times(nodes[0], &[nodes[1]])[0],
            (haversine(coords()[&1], coords()[&2]) + haversine(coords()[&2], coords()[&3]))
                / (30.0 / 3.6 * rg.siren_factor)
        );
        assert!(rg.travel_times(nodes[1], &[nodes[0]])[0].is_infinite());
    }

    #[test]
    fn compresses_reverse_oneway_without_changing_direction() {
        let way = Way {
            refs: vec![1, 2, 3],
            speed_kmh: 30.0,
            oneway: Oneway::Reverse,
        };
        let rg = build_graph(&[way], &coords());
        let nodes: Vec<_> = rg.g.node_indices().collect();
        assert_eq!(rg.edge_count(), 1);
        assert!(rg.travel_times(nodes[0], &[nodes[1]])[0].is_infinite());
        assert!(rg.travel_times(nodes[1], &[nodes[0]])[0].is_finite());
    }

    #[test]
    fn keeps_shape_point_shared_by_distinct_ways() {
        let ways = [
            Way {
                refs: vec![1, 2, 3],
                speed_kmh: 30.0,
                oneway: Oneway::No,
            },
            Way {
                refs: vec![4, 2, 5],
                speed_kmh: 30.0,
                oneway: Oneway::No,
            },
        ];
        let rg = build_graph(&ways, &coords());
        assert_eq!(rg.node_count(), 5);
        assert_eq!(rg.edge_count(), 8);
    }
}
