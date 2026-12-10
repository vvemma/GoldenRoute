import { useEffect, useMemo, useRef, useState } from 'react';
import { DeckGL, LineLayer, ScatterplotLayer, TextLayer } from 'deck.gl';
import { Map as BaseMap } from 'react-map-gl/maplibre';
import 'maplibre-gl/dist/maplibre-gl.css';
import { Ambulance, Hospital, Simulator, available } from './sim';

type RGBA = [number, number, number, number];

const STATE_COLOR: Record<Ambulance['state'], [number, number, number]> = {
  SOFT_LOCKED: [245, 166, 35],
  HARD_LOCKED: [220, 53, 69],
  OCCUPIED: [120, 120, 120],
};

const INITIAL_VIEW = { longitude: 126.99, latitude: 37.54, zoom: 11.2, pitch: 0, bearing: 0 };
const BASEMAP = 'https://basemaps.cartocdn.com/gl/dark-matter-gl-style/style.json';

function bedColor(h: Hospital): [number, number, number] {
  const free = available(h) / h.capacity;
  if (free <= 0) return [220, 53, 69];
  if (free < 0.34) return [245, 166, 35];
  return [40, 167, 69];
}

export default function App() {
  const sim = useMemo(() => new Simulator(30), []);
  const [, setFrame] = useState(0);
  const last = useRef(performance.now());

  useEffect(() => {
    let raf = 0;
    const loop = (now: number) => {
      sim.step(Math.min((now - last.current) / 1000, 0.1));
      last.current = now;
      setFrame((f) => f + 1);
      raf = requestAnimationFrame(loop);
    };
    raf = requestAnimationFrame(loop);
    return () => cancelAnimationFrame(raf);
  }, [sim]);

  const hospitals = sim.hospitals;
  const moving = sim.ambulances.filter((a) => a.state !== 'OCCUPIED');
  const byId = Object.fromEntries(hospitals.map((h) => [h.id, h]));

  const layers = [
    new LineLayer<Ambulance>({
      id: 'routes',
      data: moving,
      getSourcePosition: (a) => a.position,
      getTargetPosition: (a) => byId[a.hospitalId].position,
      getColor: (a) => [...STATE_COLOR[a.state], 110] as RGBA,
      getWidth: 2,
      updateTriggers: { getSourcePosition: sim.clock, getColor: sim.clock },
    }),
    new ScatterplotLayer<Hospital>({
      id: 'hospitals',
      data: hospitals,
      getPosition: (h) => h.position,
      getRadius: (h) => 250 + h.capacity * 40,
      getFillColor: (h) => [...bedColor(h), 200] as RGBA,
      stroked: true,
      getLineColor: [255, 255, 255],
      lineWidthMinPixels: 1,
      updateTriggers: { getFillColor: sim.clock },
    }),
    new TextLayer<Hospital>({
      id: 'hospital-labels',
      data: hospitals,
      getPosition: (h) => h.position,
      getText: (h) => `${h.name} ${available(h)}/${h.capacity}`,
      getSize: 13,
      getColor: [255, 255, 255],
      getPixelOffset: [0, -22],
      characterSet: 'auto',
      fontFamily: 'Pretendard, "Noto Sans KR", sans-serif',
      updateTriggers: { getText: sim.clock },
    }),
    new ScatterplotLayer<Ambulance>({
      id: 'ambulances',
      data: moving,
      getPosition: (a) => a.position,
      getRadius: 120,
      radiusMinPixels: 4,
      getFillColor: (a) => STATE_COLOR[a.state],
      updateTriggers: { getPosition: sim.clock, getFillColor: sim.clock },
    }),
  ];

  const count = (s: Ambulance['state']) => sim.ambulances.filter((a) => a.state === s).length;
  const minutes = Math.floor(sim.clock / 60);

  return (
    <div className="shell">
      <div className="map">
        <DeckGL initialViewState={INITIAL_VIEW} controller layers={layers}>
          <BaseMap mapStyle={BASEMAP} />
        </DeckGL>
      </div>
      <aside className="panel">
        <h1>GoldenRoute 관제</h1>
        <p className="muted">
          목업 시뮬레이션 · 시뮬레이션 시각 +{Math.floor(minutes / 60)}시간 {minutes % 60}분 (×{sim.speedup})
        </p>
        <div className="tiles">
          <Tile label="임시 선점" value={count('SOFT_LOCKED')} color={STATE_COLOR.SOFT_LOCKED} />
          <Tile label="이송 확정" value={count('HARD_LOCKED')} color={STATE_COLOR.HARD_LOCKED} />
          <Tile label="입원 중" value={count('OCCUPIED')} color={STATE_COLOR.OCCUPIED} />
        </div>
        <div className="tiles">
          <Tile label="배차" value={sim.stats.dispatched} />
          <Tile label="노쇼 해제" value={sim.stats.released} />
          <Tile label="병상 없음" value={sim.stats.noBed} />
        </div>
        <h2>상태 전이</h2>
        <ol className="log">
          {sim.log.map((l, i) => (
            <li key={i}>
              <span className="muted">{Math.floor(l.t / 60)}m</span> {l.text}
            </li>
          ))}
        </ol>
      </aside>
    </div>
  );
}

function Tile({ label, value, color }: { label: string; value: number; color?: [number, number, number] }) {
  return (
    <div className="tile">
      {color && <span className="dot" style={{ background: `rgb(${color.join(',')})` }} />}
      <div className="value">{value}</div>
      <div className="muted">{label}</div>
    </div>
  );
}
