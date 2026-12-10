import { memo, useMemo } from 'react';
import { CATEGORIES, series, type Category, type Metrics } from './metrics';

const COLORS: Record<Category, string> = {
  reserved: '#83c9ff',
  confirmed: '#f8cc6b',
  handover: '#8de5b0',
  released: '#ff9fa4',
  rerouted: '#d8b7ff',
};
const LABELS: Record<Category, string> = {
  reserved: '선점', confirmed: '확정', handover: '인계', released: '노쇼 해제', rerouted: '재이송',
};
const WIDTH = 270;
const HEIGHT = 70;

function time(at: number) {
  return new Date(at).toLocaleTimeString('ko-KR', { hour: '2-digit', minute: '2-digit', hour12: false });
}

export const MetricsPanel = memo(function MetricsPanel({ metrics, now, hospitalId, hospitalName, onReset }: {
  metrics: Metrics;
  now: number;
  hospitalId?: string;
  hospitalName?: string;
  onReset: () => void;
}) {
  const data = useMemo(() => series(metrics, now, hospitalId), [metrics, now, hospitalId]);
  const beds = data.map((b) => b.beds);
  const delays = data.map((b) => b.delaySeconds);
  const totals = data.map((b) => CATEGORIES.reduce((sum, category) => sum + b.rates[category], 0));
  const barMax = Math.max(1, ...totals);
  const barWidth = WIDTH / data.length;

  return (
    <section className="metrics" aria-label="최근 15분 KPI">
      <h2>최근 15분 KPI</h2>
      <p className="metric-scope">
        {hospitalName ? `${hospitalName} · 병상/전이` : '전체 병원'}
        {hospitalId && <button type="button" onClick={onReset}>전체 보기</button>}
      </p>
      <MetricChart title="가용 병상" unit="병상" values={beds} start={data[0].at} end={now} />
      <div className="metric-chart">
        <h3>상태 전이 <span>건/분</span></h3>
        <div className="chart-scale"><span>{barMax}</span><span>0</span></div>
        <svg viewBox={`0 0 ${WIDTH} ${HEIGHT}`} role="img" aria-label={`상태 전이, 10초별 분당 환산, 최대 ${barMax}건`}>
          <line x1="0" x2={WIDTH} y1={HEIGHT - 0.5} y2={HEIGHT - 0.5} className="chart-axis" />
          {data.map((bucket, i) => {
            let bottom = HEIGHT;
            return CATEGORIES.map((category) => {
              const height = bucket.rates[category] / barMax * HEIGHT;
              bottom -= height;
              return height > 0 ? <rect key={`${bucket.at}-${category}`} x={i * barWidth} y={bottom} width={barWidth} height={height} fill={COLORS[category]} /> : null;
            });
          })}
        </svg>
        <div className="chart-times"><span>{time(data[0].at)}</span><span>{time(now)}</span></div>
        <div className="metric-legend">
          {CATEGORIES.map((category) => <span key={category}><i style={{ background: COLORS[category] }} />{LABELS[category]}</span>)}
        </div>
      </div>
      <MetricChart title="노쇼 해제 → 승계 지연 (전체)" unit="초" values={delays} start={data[0].at} end={now} points />
      <p className="metric-note">10초 버킷 · 전이는 분당 환산 · 승계 지연은 관측 평균</p>
    </section>
  );
});

function MetricChart({ title, unit, values, start, end, points = false }: {
  title: string; unit: string; values: (number | null)[]; start: number; end: number; points?: boolean;
}) {
  const max = Math.max(1, ...values.filter((value): value is number => value !== null));
  const x = (i: number) => i * WIDTH / (values.length - 1);
  const y = (value: number) => HEIGHT - 3 - value / max * (HEIGHT - 6);
  const paths: string[] = [];
  let path = '';
  values.forEach((value, i) => {
    if (value === null) {
      if (path) paths.push(path);
      path = '';
    } else {
      path += `${path ? ' L' : 'M'}${x(i)} ${y(value)}`;
    }
  });
  if (path) paths.push(path);
  const hasData = values.some((value) => value !== null);
  return (
    <div className="metric-chart">
      <h3>{title} <span>{unit}</span></h3>
      <div className="chart-scale"><span>{Number(max.toFixed(1))}</span><span>0</span></div>
      <svg viewBox={`0 0 ${WIDTH} ${HEIGHT}`} role="img" aria-label={`${title}, ${hasData ? `최대 ${Number(max.toFixed(1))}${unit}` : '관측값 없음'}`}>
        <line x1="0" x2={WIDTH} y1={HEIGHT - 0.5} y2={HEIGHT - 0.5} className="chart-axis" />
        {!points && paths.map((d, i) => <path key={i} d={d} fill="none" stroke="#83c9ff" strokeWidth="2" />)}
        {values.map((value, i) => value !== null ? <circle key={i} cx={x(i)} cy={y(value)} r={points ? 3 : 1.5} fill="#83c9ff" /> : null)}
        {!hasData && <text x={WIDTH / 2} y={HEIGHT / 2} textAnchor="middle" className="chart-empty">관측값 없음</text>}
      </svg>
      <div className="chart-times"><span>{time(start)}</span><span>{time(end)}</span></div>
    </div>
  );
}
