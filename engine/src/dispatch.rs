use crate::cost::{cost, t_wait, Hospital, Patient, Weights};
use crate::graph::RoadGraph;
use petgraph::graph::NodeIndex;

#[derive(Debug, Clone)]
pub struct Candidate {
    pub hospital_id: String,
    pub drive_s: f64,
    pub wait_s: f64,
    pub cost: f64,
}

/// GoldenRoute: 비용 함수로 모든 병원을 매기고 유한한 후보만 비용 오름차순으로 돌려준다.
/// 1순위가 선점(SOFT_LOCKED)에 실패하면 호출 측이 2순위로 넘어간다.
pub fn rank(
    rg: &RoadGraph,
    from: NodeIndex,
    patient: &Patient,
    hospitals: &[Hospital],
    w: Weights,
) -> Vec<Candidate> {
    let targets: Vec<NodeIndex> = hospitals.iter().map(|h| h.node).collect();
    let drive = rg.travel_times(from, &targets);
    let mut out: Vec<Candidate> = hospitals
        .iter()
        .zip(drive)
        .map(|(h, d)| Candidate {
            hospital_id: h.id.clone(),
            drive_s: d,
            wait_s: t_wait(h, patient.ktas),
            cost: cost(w, d, h, patient),
        })
        .filter(|c| c.cost.is_finite())
        .collect();
    out.sort_by(|a, b| a.cost.total_cmp(&b.cost));
    out
}

/// Baseline: 병상·자원·대기열을 모른 채 가장 빨리 닿는 병원으로 간다(현행 방식).
pub fn baseline_nearest(
    rg: &RoadGraph,
    from: NodeIndex,
    hospitals: &[Hospital],
) -> Option<(String, f64)> {
    let targets: Vec<NodeIndex> = hospitals.iter().map(|h| h.node).collect();
    hospitals
        .iter()
        .zip(rg.travel_times(from, &targets))
        .filter(|(_, d)| d.is_finite())
        .min_by(|a, b| a.1.total_cmp(&b.1))
        .map(|(h, d)| (h.id.clone(), d))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::cost::{Capability, Symptom};
    use crate::graph::LatLng;

    fn setup() -> (RoadGraph, Vec<NodeIndex>, Vec<Hospital>) {
        let (rg, ids) = RoadGraph::synthetic_grid(
            LatLng {
                lat: 37.5,
                lng: 127.0,
            },
            30,
            100.0,
        );
        let mk = |id: &str, node, beds, waiting, caps: &[Capability]| Hospital {
            id: id.into(),
            node,
            available_beds: beds,
            waiting,
            mean_service_s: 600.0,
            servers: 2,
            capabilities: caps.iter().copied().collect(),
        };
        use Capability::*;
        let hs = vec![
            mk("near-no-neuro", ids[2 * 30 + 2], 5, 0, &[Ct]),
            mk("near-crowded", ids[3 * 30 + 3], 5, 30, &[Ct, Neurosurgeon]),
            mk("far-ready", ids[25 * 30 + 25], 2, 0, &[Ct, Neurosurgeon]),
        ];
        (rg, ids, hs)
    }

    #[test]
    fn stroke_skips_hospital_without_neurosurgeon() {
        let (rg, ids, hs) = setup();
        let p = Patient {
            ktas: 2,
            symptom: Symptom::Stroke,
        };
        let r = rank(&rg, ids[0], &p, &hs, Weights::default());
        assert!(r.iter().all(|c| c.hospital_id != "near-no-neuro"));
        assert_eq!(
            baseline_nearest(&rg, ids[0], &hs).unwrap().0,
            "near-no-neuro"
        );
    }

    #[test]
    fn crowded_er_loses_to_farther_ready_one() {
        let (rg, ids, hs) = setup();
        let p = Patient {
            ktas: 3,
            symptom: Symptom::Stroke,
        };
        let r = rank(&rg, ids[0], &p, &hs, Weights::default());
        assert_eq!(r[0].hospital_id, "far-ready", "{r:?}");
    }

    #[test]
    fn ktas1_goes_to_nearest_capable_even_if_crowded() {
        let (rg, ids, hs) = setup();
        let p = Patient {
            ktas: 1,
            symptom: Symptom::Stroke,
        };
        let r = rank(&rg, ids[0], &p, &hs, Weights::default());
        assert_eq!(r[0].hospital_id, "near-crowded", "{r:?}");
    }
}
