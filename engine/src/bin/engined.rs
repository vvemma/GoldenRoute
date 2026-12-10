use axum::{
    extract::{rejection::JsonRejection, State},
    http::StatusCode,
    routing::{get, post},
    Json, Router,
};
use goldenroute_engine::{
    cost::{Capability, Hospital, Patient, Symptom, Weights},
    dispatch::{baseline_nearest, rank},
    graph::{LatLng, RoadGraph},
    osm,
};
use serde::{Deserialize, Serialize};
use std::{collections::HashSet, sync::Arc, time::Instant};

#[derive(Deserialize)]
struct Point {
    lat: f64,
    lng: f64,
}

impl Point {
    fn location(&self) -> Result<LatLng, (StatusCode, String)> {
        if !(-90.0..=90.0).contains(&self.lat) || !(-180.0..=180.0).contains(&self.lng) {
            return Err((StatusCode::BAD_REQUEST, "잘못된 좌표".into()));
        }
        Ok(LatLng {
            lat: self.lat,
            lng: self.lng,
        })
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct HospitalInput {
    id: String,
    lat: f64,
    lng: f64,
    available_beds: u32,
    waiting: u32,
    mean_service_s: f64,
    servers: u32,
    capabilities: HashSet<Capability>,
}

#[derive(Deserialize)]
struct WeightInput {
    drive: f64,
    wait: f64,
}

#[derive(Deserialize)]
struct RankRequest {
    from: Point,
    ktas: u8,
    symptom: Symptom,
    hospitals: Vec<HospitalInput>,
    weights: Option<WeightInput>,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct CandidateResponse {
    hospital_id: String,
    drive_s: f64,
    wait_s: f64,
    cost: f64,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct BaselineResponse {
    hospital_id: String,
    drive_s: f64,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct RankResponse {
    candidates: Vec<CandidateResponse>,
    baseline: Option<BaselineResponse>,
    elapsed_ms: f64,
}

fn router(graph: RoadGraph) -> Router {
    Router::new()
        .route("/healthz", get(|| async { StatusCode::OK }))
        .route("/rank", post(rank_handler))
        .with_state(Arc::new(graph))
}

async fn rank_handler(
    State(graph): State<Arc<RoadGraph>>,
    request: Result<Json<RankRequest>, JsonRejection>,
) -> Result<Json<RankResponse>, (StatusCode, String)> {
    let started = Instant::now();
    let Json(request) = request.map_err(|e| (StatusCode::BAD_REQUEST, e.body_text()))?;
    if !(1..=5).contains(&request.ktas) {
        return Err((
            StatusCode::BAD_REQUEST,
            "KTAS는 1부터 5까지여야 한다".into(),
        ));
    }
    let from = request.from.location()?;
    let weights = match request.weights {
        Some(w) if w.drive.is_finite() && w.wait.is_finite() && w.drive >= 0.0 && w.wait >= 0.0 => {
            Weights {
                drive: w.drive,
                wait: w.wait,
            }
        }
        Some(_) => return Err((StatusCode::BAD_REQUEST, "잘못된 가중치".into())),
        None => Weights::default(),
    };
    for hospital in &request.hospitals {
        Point {
            lat: hospital.lat,
            lng: hospital.lng,
        }
        .location()?;
        if !hospital.mean_service_s.is_finite() || hospital.mean_service_s < 0.0 {
            return Err((StatusCode::BAD_REQUEST, "잘못된 평균 처치 시간".into()));
        }
    }

    tokio::task::spawn_blocking(move || {
        let from = graph.nearest_node(from).ok_or((
            StatusCode::SERVICE_UNAVAILABLE,
            "도로망에 노드가 없다".to_string(),
        ))?;
        let mut hospitals = Vec::with_capacity(request.hospitals.len());
        for h in request.hospitals {
            let node = graph
                .nearest_node(LatLng {
                    lat: h.lat,
                    lng: h.lng,
                })
                .ok_or((
                    StatusCode::SERVICE_UNAVAILABLE,
                    "도로망에 노드가 없다".into(),
                ))?;
            hospitals.push(Hospital {
                id: h.id,
                node,
                available_beds: h.available_beds,
                waiting: h.waiting,
                mean_service_s: h.mean_service_s,
                servers: h.servers,
                capabilities: h.capabilities,
            });
        }
        let patient = Patient {
            ktas: request.ktas,
            symptom: request.symptom,
        };
        let (candidates, baseline) = if hospitals.is_empty() {
            (Vec::new(), None)
        } else {
            let candidates = rank(&graph, from, &patient, &hospitals, weights)
                .into_iter()
                .map(|c| CandidateResponse {
                    hospital_id: c.hospital_id,
                    drive_s: c.drive_s,
                    wait_s: c.wait_s,
                    cost: c.cost,
                })
                .collect();
            let baseline =
                baseline_nearest(&graph, from, &hospitals).map(|(hospital_id, drive_s)| {
                    BaselineResponse {
                        hospital_id,
                        drive_s,
                    }
                });
            (candidates, baseline)
        };
        Ok(Json(RankResponse {
            candidates,
            baseline,
            elapsed_ms: started.elapsed().as_secs_f64() * 1000.0,
        }))
    })
    .await
    .map_err(|_| (StatusCode::INTERNAL_SERVER_ERROR, "순위 산정 실패".into()))?
}

#[tokio::main]
async fn main() {
    let graph = match std::env::var_os("OSM_PBF") {
        Some(path) => osm::load(path).expect("OSM PBF 읽기 실패"),
        None => {
            RoadGraph::synthetic_grid(
                LatLng {
                    lat: 37.45,
                    lng: 126.95,
                },
                150,
                100.0,
            )
            .0
        }
    };
    assert!(graph.node_count() > 0, "도로망에 노드가 없다");
    let listener = tokio::net::TcpListener::bind("0.0.0.0:8090")
        .await
        .expect("HTTP 포트 열기 실패");
    axum::serve(listener, router(graph))
        .await
        .expect("HTTP 서버 실행 실패");
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::{body::Body, http::Request};
    use serde_json::{json, Value};
    use tower::ServiceExt;

    fn app() -> Router {
        router(
            RoadGraph::synthetic_grid(
                LatLng {
                    lat: 37.5,
                    lng: 127.0,
                },
                3,
                100.0,
            )
            .0,
        )
    }

    fn request() -> Value {
        json!({
            "from": {"lat": 37.5, "lng": 127.0},
            "ktas": 2,
            "symptom": "stroke",
            "hospitals": [
                {"id": "near", "lat": 37.5, "lng": 127.0, "availableBeds": 1,
                 "waiting": 0, "meanServiceS": 600, "servers": 1, "capabilities": ["CT"]},
                {"id": "ready", "lat": 37.501, "lng": 127.0, "availableBeds": 1,
                 "waiting": 10, "meanServiceS": 600, "servers": 2,
                 "capabilities": ["CT", "Neurosurgeon"]}
            ]
        })
    }

    async fn post_json(app: Router, body: Value) -> (StatusCode, String) {
        let response = app
            .oneshot(
                Request::post("/rank")
                    .header("content-type", "application/json")
                    .body(Body::from(body.to_string()))
                    .unwrap(),
            )
            .await
            .unwrap();
        let status = response.status();
        let bytes = axum::body::to_bytes(response.into_body(), usize::MAX)
            .await
            .unwrap();
        (status, String::from_utf8(bytes.to_vec()).unwrap())
    }

    #[tokio::test]
    async fn stroke_filters_missing_neurosurgeon_but_baseline_does_not() {
        let (status, body) = post_json(app(), request()).await;
        assert_eq!(status, StatusCode::OK);
        let result: Value = serde_json::from_str(&body).unwrap();
        assert_eq!(result["candidates"].as_array().unwrap().len(), 1);
        assert_eq!(result["candidates"][0]["hospitalId"], "ready");
        assert_eq!(result["candidates"][0]["waitS"], 600.0);
        assert!(result["candidates"][0]["driveS"].as_f64().unwrap() > 0.0);
        assert_eq!(result["baseline"]["hospitalId"], "near");
        assert_eq!(result["baseline"]["driveS"], 0.0);
        assert!(result["elapsedMs"].as_f64().unwrap() >= 0.0);
    }

    #[tokio::test]
    async fn invalid_requests_return_bad_request_with_reason() {
        for (field, value) in [
            ("ktas", json!(0)),
            ("ktas", json!(6)),
            ("ktas", json!(-1)),
            ("symptom", json!("unknown")),
        ] {
            let mut body = request();
            body[field] = value;
            let (status, reason) = post_json(app(), body).await;
            assert_eq!(status, StatusCode::BAD_REQUEST);
            assert!(!reason.is_empty());
        }
        let mut body = request();
        body["hospitals"][0]["capabilities"] = json!(["unknown"]);
        assert_eq!(post_json(app(), body).await.0, StatusCode::BAD_REQUEST);
    }

    #[tokio::test]
    async fn empty_hospitals_and_weights() {
        let mut body = request();
        body["hospitals"] = json!([]);
        body["weights"] = json!({"drive": 2, "wait": 0});
        let (status, result) = post_json(app(), body).await;
        assert_eq!(status, StatusCode::OK);
        let result: Value = serde_json::from_str(&result).unwrap();
        assert_eq!(result["candidates"], json!([]));
        assert_eq!(result["baseline"], Value::Null);

        let mut body = request();
        body["weights"] = json!({"drive": 0, "wait": 2});
        let (_, result) = post_json(app(), body).await;
        let result: Value = serde_json::from_str(&result).unwrap();
        assert_eq!(result["candidates"][0]["cost"], 1200.0);
    }

    #[tokio::test]
    async fn health_endpoint() {
        let response = app()
            .oneshot(Request::get("/healthz").body(Body::empty()).unwrap())
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::OK);
    }
}
