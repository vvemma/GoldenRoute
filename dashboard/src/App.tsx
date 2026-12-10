import { useCallback, useEffect, useState } from 'react';
import { DeckGL, LineLayer, ScatterplotLayer, TextLayer } from 'deck.gl';
import { Map as BaseMap } from 'react-map-gl/maplibre';
import 'maplibre-gl/dist/maplibre-gl.css';
import { availableBeds, type AmbState, type AmbulanceView, type Feed, type HospitalView } from './feed';
import { LiveFeed } from './live';
import { Simulator } from './sim';
import { MetricsPanel } from './MetricsPanel';
import { hospitalLabel } from './mapLabels';

type RGB = [number, number, number];
type RGBA = [number, number, number, number];

const STATE_COLOR: Record<AmbState, RGB> = {
  DISPATCHED: [154, 160, 166],
  QUEUED: [168, 112, 255],
  SOFT_LOCKED: [245, 166, 35],
  HARD_LOCKED: [220, 53, 69],
  OCCUPIED: [120, 120, 120],
};
const STATE_LABEL: Record<AmbState, string> = {
  DISPATCHED: '배차 직후',
  QUEUED: '병상 대기',
  SOFT_LOCKED: '임시 선점',
  HARD_LOCKED: '이송 확정',
  OCCUPIED: '입원 중',
};

const INITIAL_VIEW = { longitude: 126.99, latitude: 37.54, zoom: 11.2, pitch: 0, bearing: 0 };
const BASEMAP = 'https://basemaps.cartocdn.com/gl/dark-matter-gl-style/style.json';

// 기본은 실데이터. 백엔드 없이 화면만 볼 때는 ?mode=mock
const MODE = new URLSearchParams(window.location.search).get('mode') === 'mock' ? 'mock' : 'live';

function bedColor(h: HospitalView): RGB {
  const free = availableBeds(h) / Math.max(h.capacity, 1);
  if (free <= 0) return [220, 53, 69];
  if (free < 0.34) return [245, 166, 35];
  return [40, 167, 69];
}

export default function App() {
  const [feed, setFeed] = useState<Feed | null>(null);
  const [selectedHospital, setSelectedHospital] = useState<string>();
  const resetHospital = useCallback(() => setSelectedHospital(undefined), []);
  const [panelVersion, setPanelVersion] = useState(0);

  useEffect(() => {
    const f: Feed = MODE === 'mock' ? new Simulator(30) : new LiveFeed('/api');
    setFeed(f);
    const timer = window.setInterval(() => setPanelVersion((n) => n + 1), 250);
    return () => {
      window.clearInterval(timer);
      f.close();
    };
  }, []);

  if (!feed) return null;

  const hospitals = feed.hospitals;
  const selected = hospitals.find((h) => h.id === selectedHospital);
  const count = (s: AmbState) => feed.ambulances.filter((a) => a.state === s).length;
  const beds = hospitals.reduce(
    (acc, h) => ({ soft: acc.soft + h.soft, hard: acc.hard + h.hard, occupied: acc.occupied + h.occupied, queued: acc.queued + h.queued }),
    { soft: 0, hard: 0, occupied: 0, queued: 0 },
  );
  const connection = feed instanceof LiveFeed ? feed.connectionState() : undefined;
  const logOccurrences = new Map<string, number>();

  return (
    <div className="shell">
      <MapView feed={feed} selectedHospital={selectedHospital} onSelect={setSelectedHospital} panelVersion={panelVersion} />
      <aside className="panel" aria-label="관제 현황">
        <h1>GoldenRoute 관제</h1>
        {connection && <span className={`connection ${connection === '연결됨' ? 'connected' : 'disconnected'}`} role="status">실데이터 · {connection}</span>}
        <p className="muted">{feed.status()}</p>
        <label className="hospital-select">
          병원 선택
          <select value={selectedHospital ?? ''} onChange={(e) => setSelectedHospital(e.target.value || undefined)}>
            <option value="">전체 병원</option>
            {hospitals.map((h) => <option key={h.id} value={h.id}>{h.name}</option>)}
          </select>
        </label>
        {selected && (
          <section className="selected-hospital" aria-label="선택 병원 요약">
            <h2>{selected.name}</h2>
            <p>가용 / 전체 병상 <strong>{availableBeds(selected)} / {selected.capacity}</strong></p>
            <p>선점 {selected.soft} · 확정 {selected.hard} · 입원 {selected.occupied} · 대기 {selected.queued}</p>
            <button type="button" onClick={resetHospital}>전체 보기</button>
          </section>
        )}
        <h2>병상 (전체 병원 합계)</h2>
        <div className="tiles">
          <Tile label="임시 선점" value={MODE === 'live' ? beds.soft : count('SOFT_LOCKED')} color={STATE_COLOR.SOFT_LOCKED} />
          <Tile label="이송 확정" value={MODE === 'live' ? beds.hard : count('HARD_LOCKED')} color={STATE_COLOR.HARD_LOCKED} />
          <Tile label="입원 중" value={MODE === 'live' ? beds.occupied : count('OCCUPIED')} color={STATE_COLOR.OCCUPIED} />
        </div>
        <h2>{MODE === 'live' ? '이 화면을 연 뒤' : '누적'}</h2>
        <div className="tiles">
          <Tile label="배차" value={feed.stats.dispatched} />
          <Tile label="노쇼 해제" value={feed.stats.released} />
          <Tile label={MODE === 'live' ? '재이송' : '병상 없음'} value={feed.stats.noBed} />
        </div>
        {MODE === 'live' && beds.queued > 0 && <p className="muted">병상 대기열 {beds.queued}대</p>}
        {feed instanceof LiveFeed && (
          <MetricsPanel
            metrics={feed.metrics}
            now={Math.floor(Date.now() / 10_000) * 10_000}
            hospitalId={selectedHospital}
            hospitalName={selected?.name ?? selectedHospital}
            onReset={resetHospital}
          />
        )}
        <h2>상태 전이</h2>
        <ol className="log" aria-live="polite" aria-relevant="additions text">
          {feed.log.map((l) => {
            const entry = `${l.t}-${l.text}`;
            const occurrence = logOccurrences.get(entry) ?? 0;
            logOccurrences.set(entry, occurrence + 1);
            return (
              <li key={`${entry}-${occurrence}`}>
                <span className="muted">{feed.formatTime(l.t)}</span> {l.text}
              </li>
            );
          })}
        </ol>
      </aside>
    </div>
  );
}

function MapView({ feed, selectedHospital, onSelect, panelVersion }: {
  feed: Feed;
  selectedHospital?: string;
  onSelect: (id: string | undefined) => void;
  panelVersion: number;
}) {
  const [, setFrame] = useState(0);
  const [zoom, setZoom] = useState(INITIAL_VIEW.zoom);

  useEffect(() => {
    let last = performance.now();
    let raf = 0;
    const loop = (now: number) => {
      feed.step(Math.min((now - last) / 1000, 0.1));
      last = now;
      setFrame((n) => n + 1);
      raf = requestAnimationFrame(loop);
    };
    raf = requestAnimationFrame(loop);
    return () => cancelAnimationFrame(raf);
  }, [feed]);

  const hospitals = feed.hospitals;
  const byId = Object.fromEntries(hospitals.map((h) => [h.id, h]));
  const moving = feed.ambulances.filter((a) => a.state !== 'OCCUPIED' && a.position[0] !== 0);
  const routed = moving.filter((a) => byId[a.hospitalId]);

  const layers = [
    new LineLayer<AmbulanceView>({
      id: 'routes',
      data: routed,
      getSourcePosition: (a) => a.position,
      getTargetPosition: (a) => byId[a.hospitalId].position,
      getColor: (a) => [...STATE_COLOR[a.state], 110] as RGBA,
      getWidth: 2,
    }),
    new ScatterplotLayer<HospitalView>({
      id: 'hospitals',
      data: hospitals,
      pickable: true,
      getPosition: (h) => h.position,
      getRadius: (h) => 250 + h.capacity * 40,
      getFillColor: (h) => [...bedColor(h), 200] as RGBA,
      stroked: true,
      getLineColor: (h) => h.id === selectedHospital ? [255, 235, 120] : [255, 255, 255],
      getLineWidth: (h) => h.id === selectedHospital ? 4 : 1,
      lineWidthUnits: 'pixels',
      lineWidthMinPixels: 1,
      updateTriggers: { getFillColor: panelVersion, getRadius: panelVersion, getLineColor: selectedHospital, getLineWidth: selectedHospital },
    }),
    new TextLayer<HospitalView>({
      id: 'hospital-labels',
      data: hospitals,
      getPosition: (h) => h.position,
      getText: (h) => hospitalLabel(h.name, availableBeds(h), h.capacity, h.queued, zoom),
      getSize: 13,
      getColor: [255, 255, 255],
      getPixelOffset: [0, -22],
      characterSet: 'auto',
      fontFamily: 'Pretendard, "Noto Sans KR", sans-serif',
      updateTriggers: { getText: [panelVersion, zoom < 11] },
    }),
    new ScatterplotLayer<AmbulanceView>({
      id: 'ambulances',
      data: moving,
      pickable: true,
      getPosition: (a) => a.position,
      getRadius: 120,
      radiusMinPixels: 4,
      getFillColor: (a) => STATE_COLOR[a.state],
    }),
  ];

  return (
    <div className="map" role="region" aria-label="병원 및 구급차 지도">
      <DeckGL
        initialViewState={INITIAL_VIEW}
        controller
        layers={layers}
        onViewStateChange={({ viewState }) => {
          if ('zoom' in viewState) setZoom((previous) => (previous < 11) === (viewState.zoom < 11) ? previous : viewState.zoom);
        }}
        onClick={(info) => onSelect(info.layer?.id === 'hospitals' && info.object ? (info.object as HospitalView).id : undefined)}
        getTooltip={({ object, layer }) => {
          if (!object) return null;
          if (layer?.id === 'hospitals') {
            const h = object as HospitalView;
            return { text: `${h.name}\n가용 / 전체 ${availableBeds(h)} / ${h.capacity}\n선점 ${h.soft} · 확정 ${h.hard} · 입원 ${h.occupied} · 대기 ${h.queued}` };
          }
          if (layer?.id === 'ambulances') {
            const a = object as AmbulanceView;
            return { text: `${a.id}\n상태: ${STATE_LABEL[a.state] ?? a.state}\n목적 병원: ${byId[a.hospitalId]?.name ?? a.hospitalId}` };
          }
          return null;
        }}
      >
        <BaseMap mapStyle={BASEMAP} />
      </DeckGL>
      {hospitals.length === 0 && <p className="map-empty" role="status">표시할 병원이 없습니다. 연결 상태와 병원 정보를 확인하세요.</p>}
      <Legend />
    </div>
  );
}

function Legend() {
  const items: [AmbState, string][] = [
    ['DISPATCHED', '배차 직후'],
    ['QUEUED', '병상 대기'],
    ['SOFT_LOCKED', '임시 선점'],
    ['HARD_LOCKED', '이송 확정'],
  ];
  return (
    <div className="legend">
      {items.map(([s, label]) => (
        <span key={s}>
          <i aria-hidden="true" style={{ background: `rgb(${STATE_COLOR[s].join(',')})` }} />
          {label}
        </span>
      ))}
    </div>
  );
}

function Tile({ label, value, color }: { label: string; value: number; color?: RGB }) {
  return (
    <div className="tile">
      {color && <span className="dot" aria-hidden="true" style={{ background: `rgb(${color.join(',')})` }} />}
      <div className="value">{value}</div>
      <div className="muted">{label}</div>
    </div>
  );
}
