//! 다중 목적 비용 함수
//!
//! Cost(v, h) = w1 · T_drive(v, h) + w2 · T_wait(h, KTAS) + P_resource(h, symptom)
//!
//! 단위는 모두 초. P_resource 는 필수 자원이 없으면 무한대라서 그 병원은 후보에서 빠진다.

use petgraph::graph::NodeIndex;
use serde::{Deserialize, Serialize};
use std::collections::HashSet;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum Capability {
    Ct,
    Mri,
    Angiography,
    Ecmo,
    Ventilator,
    TraumaSurgeon,
    Neurosurgeon,
    Cardiologist,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Symptom {
    CardiacArrest,
    Stroke,
    MajorTrauma,
    Stemi,
    General,
}

impl Symptom {
    /// 증상별 필수 자원(국립중앙의료원 중증응급질환 수용 가능 정보와 매핑할 자리).
    pub fn required(self) -> &'static [Capability] {
        use Capability::*;
        match self {
            Symptom::CardiacArrest => &[Ventilator],
            Symptom::Stroke => &[Ct, Neurosurgeon],
            Symptom::MajorTrauma => &[Ct, TraumaSurgeon],
            Symptom::Stemi => &[Angiography, Cardiologist],
            Symptom::General => &[],
        }
    }

    /// 골든타임(초): 심정지·뇌졸중 30분, 중증 외상 60분.
    pub fn golden_time_s(self) -> Option<f64> {
        match self {
            Symptom::CardiacArrest | Symptom::Stroke | Symptom::Stemi => Some(30.0 * 60.0),
            Symptom::MajorTrauma => Some(60.0 * 60.0),
            Symptom::General => None,
        }
    }
}

#[derive(Debug, Clone)]
pub struct Hospital {
    pub id: String,
    pub node: NodeIndex,
    pub available_beds: u32,
    /// 현재 응급실 대기 환자 수
    pub waiting: u32,
    /// 환자 1명당 평균 초기 처치 시간(초)
    pub mean_service_s: f64,
    /// 동시에 처치 가능한 의료진 수
    pub servers: u32,
    pub capabilities: HashSet<Capability>,
}

#[derive(Debug, Clone, Copy)]
pub struct Patient {
    pub ktas: u8, // 1(소생) ~ 5(비응급)
    pub symptom: Symptom,
}

#[derive(Debug, Clone, Copy)]
pub struct Weights {
    pub drive: f64,
    pub wait: f64,
}

impl Default for Weights {
    fn default() -> Self {
        Self {
            drive: 1.0,
            wait: 1.0,
        }
    }
}

/// KTAS 별로 앞선 대기자 중 실제로 먼저 처치받는 비율. KTAS 1 은 즉시 처치(선점).
const AHEAD_FRACTION: [f64; 5] = [0.0, 0.2, 0.5, 0.8, 1.0];

/// T_wait: 대기열을 M/M/c 대신 단순 근사한다. 앞선 대기자 수 × 평균 처치 시간 / 의료진 수.
/// 10주차 시뮬레이터에서 실측 대기시간 분포로 보정한다.
pub fn t_wait(h: &Hospital, ktas: u8) -> f64 {
    let k = ktas.clamp(1, 5) as usize - 1;
    let ahead = h.waiting as f64 * AHEAD_FRACTION[k];
    ahead * h.mean_service_s / h.servers.max(1) as f64
}

/// P_resource: 필수 자원 하나라도 없거나 병상이 없으면 무한대.
pub fn p_resource(h: &Hospital, p: &Patient) -> f64 {
    if h.available_beds == 0
        || !p
            .symptom
            .required()
            .iter()
            .all(|c| h.capabilities.contains(c))
    {
        f64::INFINITY
    } else {
        0.0
    }
}

pub fn cost(w: Weights, t_drive: f64, h: &Hospital, p: &Patient) -> f64 {
    w.drive * t_drive + w.wait * t_wait(h, p.ktas) + p_resource(h, p)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn hosp(waiting: u32, caps: &[Capability]) -> Hospital {
        Hospital {
            id: "H".into(),
            node: NodeIndex::new(0),
            available_beds: 3,
            waiting,
            mean_service_s: 600.0,
            servers: 2,
            capabilities: caps.iter().copied().collect(),
        }
    }

    #[test]
    fn ktas1_skips_queue() {
        let h = hosp(20, &[]);
        assert_eq!(t_wait(&h, 1), 0.0);
        assert!(t_wait(&h, 5) > t_wait(&h, 3));
    }

    #[test]
    fn missing_resource_is_infinite() {
        let p = Patient {
            ktas: 2,
            symptom: Symptom::Stroke,
        };
        assert!(p_resource(&hosp(0, &[Capability::Ct]), &p).is_infinite());
        assert_eq!(
            p_resource(&hosp(0, &[Capability::Ct, Capability::Neurosurgeon]), &p),
            0.0
        );
    }

    #[test]
    fn full_hospital_is_infinite() {
        let mut h = hosp(0, &[]);
        h.available_beds = 0;
        let p = Patient {
            ktas: 3,
            symptom: Symptom::General,
        };
        assert!(cost(Weights::default(), 100.0, &h, &p).is_infinite());
    }

    #[test]
    fn capability_names_use_screaming_snake_case() {
        let expected = [
            (Capability::Ct, "CT"),
            (Capability::Mri, "MRI"),
            (Capability::Angiography, "ANGIOGRAPHY"),
            (Capability::Ecmo, "ECMO"),
            (Capability::Ventilator, "VENTILATOR"),
            (Capability::TraumaSurgeon, "TRAUMA_SURGEON"),
            (Capability::Neurosurgeon, "NEUROSURGEON"),
            (Capability::Cardiologist, "CARDIOLOGIST"),
        ];
        for (capability, name) in expected {
            assert_eq!(
                serde_json::to_string(&capability).unwrap(),
                format!("\"{name}\"")
            );
            assert_eq!(
                serde_json::from_str::<Capability>(&format!("\"{name}\"")).unwrap(),
                capability
            );
        }
    }
}
