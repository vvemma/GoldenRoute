-- GoldenRoute 이력 스키마 (초안)
CREATE EXTENSION IF NOT EXISTS postgis;

CREATE TABLE IF NOT EXISTS hospital (
    id            TEXT PRIMARY KEY,           -- 응급의료기관 코드(hpid)
    name          TEXT,
    location      GEOGRAPHY(POINT, 4326),
    h3_r8         TEXT,                       -- H3 resolution 8 셀
    capabilities  TEXT[] NOT NULL DEFAULT '{}' -- CT, ANGIO, ECMO ...
);
CREATE INDEX IF NOT EXISTS hospital_location_gix ON hospital USING GIST (location);

-- 병상 상태 전이 이벤트(Event Sourcing 투영)
CREATE TABLE IF NOT EXISTS bed_transition (
    id              BIGSERIAL PRIMARY KEY,
    reservation_id  TEXT NOT NULL,
    hospital_id     TEXT NOT NULL REFERENCES hospital(id),
    ambulance_id    TEXT,
    from_state      TEXT,
    to_state        TEXT NOT NULL,
    reason          TEXT,
    at              TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS bed_transition_resv_idx ON bed_transition (reservation_id, at);
CREATE UNIQUE INDEX IF NOT EXISTS bed_transition_event_uidx ON bed_transition (reservation_id, to_state, at);

-- 이송 건(시뮬레이션 run 단위로 A/B 비교)
CREATE TABLE IF NOT EXISTS transport (
    id               TEXT PRIMARY KEY,
    sim_run_id       TEXT,
    strategy         TEXT NOT NULL CHECK (strategy IN ('baseline', 'goldenroute')),
    ktas             SMALLINT NOT NULL CHECK (ktas BETWEEN 1 AND 5),
    incident_at      TIMESTAMPTZ NOT NULL,
    handover_at      TIMESTAMPTZ,
    final_hospital   TEXT REFERENCES hospital(id),
    redirect_count   INT NOT NULL DEFAULT 0,  -- 재이송(뺑뺑이) 횟수
    incident_point   GEOGRAPHY(POINT, 4326) NOT NULL,
    trajectory       GEOGRAPHY(LINESTRING, 4326)
);
CREATE INDEX IF NOT EXISTS transport_run_idx ON transport (sim_run_id, strategy);
