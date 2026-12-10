import { useCallback, useEffect, useRef, useState } from 'react';
import { DeckGL, LineLayer, ScatterplotLayer, TextLayer } from 'deck.gl';
import { Map as BaseMap } from 'react-map-gl/maplibre';
import 'maplibre-gl/dist/maplibre-gl.css';
import { availableBeds, type AmbState, type AmbulanceView, type Feed, type HospitalView } from './feed';
import { LiveFeed } from './live';
import { Simulator } from './sim';
import { MetricsPanel } from './MetricsPanel';

type RGB = [number, number, number];
type RGBA = [number, number, number, number];

const STATE_COLOR: Record<AmbState, RGB> = {
  DISPATCHED: [154, 160, 166],
  QUEUED: [168, 112, 255],
  SOFT_LOCKED: [245, 166, 35],
  HARD_LOCKED: [220, 53, 69],
  OCCUPIED: [120, 120, 120],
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
  const [, setFrame] = useState(0);
  const last = useRef(performance.now());

  useEffect(() => {
    const f: Feed = MODE === 'mock' ? new Simulator(30) : new LiveFeed('/api');
    setFeed(f);
    let raf = 0;
    const loop = (now: number) => {
      f.step(Math.min((now - last.current) / 1000, 0.1));
      last.current = now;
      setFrame((n) => n + 1);
      raf = requestAnimationFrame(loop);
    };
    raf = requestAnimationFrame(loop);
    return () => {
      cancelAnimationFrame(raf);
      f.close();
    };
  }, []);

  if (!feed) return null;

  const hospitals = feed.hospitals;
  const byId = Object.fromEntries(hospitals.map((h) => [h.id, h]));
  const moving = feed.ambulances.filter((a) => a.state !== 'OCCUPIED' && a.position[0] !== 0);
  const routed = moving.filter((a) => byId[a.hospitalId]);
  const tick = performance.now();

  const layers = [
    new LineLayer<AmbulanceView>({
      id: 'routes',
      data: routed,
      getSourcePosition: (a) => a.position,
      getTargetPosition: (a) => byId[a.hospitalId].position,
      getColor: (a) => [...STATE_COLOR[a.state], 110] as RGBA,
      getWidth: 2,
      updateTriggers: { getSourcePosition: tick, getTargetPosition: tick, getColor: tick },
    }),
    new ScatterplotLayer<HospitalView>({
      id: 'hospitals',
      data: hospitals,
      pickable: true,
      getPosition: (h) => h.position,
      getRadius: (h) => 250 + h.capacity * 40,
      getFillColor: (h) => [...bedColor(h), 200] as RGBA,
      stroked: true,
      getLineColor: [255, 255, 255],
      lineWidthMinPixels: 1,
      updateTriggers: { getFillColor: tick, getRadius: tick },
    }),
    new TextLayer<HospitalView>({
      id: 'hospital-labels',
      data: hospitals,
      getPosition: (h) => h.position,
      getText: (h) => `${h.name} ${availableBeds(h)}/${h.capacity}${h.queued ? ` 대기 ${h.queued}` : ''}`,
      getSize: 13,
      getColor: [255, 255, 255],
      getPixelOffset: [0, -22],
      characterSet: 'auto',
      fontFamily: 'Pretendard, "Noto Sans KR", sans-serif',
      updateTriggers: { getText: tick },
    }),
    new ScatterplotLayer<AmbulanceView>({
      id: 'ambulances',
      data: moving,
      getPosition: (a) => a.position,
      getRadius: 120,
      radiusMinPixels: 4,
      getFillColor: (a) => STATE_COLOR[a.state],
      updateTriggers: { getPosition: tick, getFillColor: tick },
    }),
  ];

  const count = (s: AmbState) => feed.ambulances.filter((a) => a.state === s).length;
  const beds = hospitals.reduce(
    (acc, h) => ({ soft: acc.soft + h.soft, hard: acc.hard + h.hard, occupied: acc.occupied + h.occupied, queued: acc.queued + h.queued }),
    { soft: 0, hard: 0, occupied: 0, queued: 0 },
  );

  return (
    <div className="shell">
      <div className="map">
        <DeckGL initialViewState={INITIAL_VIEW} controller layers={layers} onClick={(info) => setSelectedHospital(info.layer?.id === 'hospitals' ? (info.object as HospitalView).id : undefined)}>
          <BaseMap mapStyle={BASEMAP} />
        </DeckGL>
        <Legend />
      </div>
      <aside className="panel">
        <h1>GoldenRoute 관제</h1>
        <p className="muted">{feed.status()}</p>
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
            hospitalName={selectedHospital ? byId[selectedHospital]?.name ?? selectedHospital : undefined}
            onReset={resetHospital}
          />
        )}
        <h2>상태 전이</h2>
        <ol className="log">
          {feed.log.map((l, i) => (
            <li key={i}>
              <span className="muted">{feed.formatTime(l.t)}</span> {l.text}
            </li>
          ))}
        </ol>
      </aside>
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
          <i style={{ background: `rgb(${STATE_COLOR[s].join(',')})` }} />
          {label}
        </span>
      ))}
    </div>
  );
}

function Tile({ label, value, color }: { label: string; value: number; color?: RGB }) {
  return (
    <div className="tile">
      {color && <span className="dot" style={{ background: `rgb(${color.join(',')})` }} />}
      <div className="value">{value}</div>
      <div className="muted">{label}</div>
    </div>
  );
}
