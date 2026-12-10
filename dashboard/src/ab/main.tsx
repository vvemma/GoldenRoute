import { createRoot } from 'react-dom/client';
import { useEffect, useState } from 'react';
import { metricStats, redirectSummary } from './aggregate';
import type { MetricKey, Scenario, Sensitivity } from './aggregate';
import './style.css';

const metrics: { key: MetricKey; label: string; unit: string }[] = [
  { key: 'redirectRate', label: '재이송률', unit: '%' },
  { key: 'goldenAll', label: '골든타임 준수율', unit: '%' },
  { key: 'toTreatP50', label: '처치까지 p50', unit: '분' },
  { key: 'toTreatP90', label: '처치까지 p90', unit: '분' },
];

function Bars({ scenario, metric }: { scenario: Scenario; metric: typeof metrics[number] }) {
  const baseline = metricStats(scenario.baseline, metric.key);
  const golden = metricStats(scenario.goldenroute, metric.key);
  const max = Math.max(baseline.max, golden.max, 1);
  const x = (n: number) => 105 + n / max * 150;
  return <div className="metric">
    <h3>{metric.label}</h3>
    <svg viewBox="0 0 310 98" role="img" aria-label={`${scenario.scenario} ${metric.label}. Baseline 평균 ${baseline.mean.toFixed(1)}${metric.unit}, 범위 ${baseline.min.toFixed(1)}~${baseline.max.toFixed(1)}. GoldenRoute 평균 ${golden.mean.toFixed(1)}${metric.unit}, 범위 ${golden.min.toFixed(1)}~${golden.max.toFixed(1)}.`}>
      {[baseline, golden].map((item, i) => {
        const y = 14 + i * 42;
        return <g key={i}>
          <text x="0" y={y + 13} className="chart-label">{i === 0 ? 'Baseline' : 'GoldenRoute'}</text>
          <rect x="105" y={y} width={x(item.mean) - 105} height="18" className={i === 0 ? 'bar-base' : 'bar-golden'} />
          <path d={`M ${x(item.min)} ${y + 9} H ${x(item.max)} M ${x(item.min)} ${y + 3} V ${y + 15} M ${x(item.max)} ${y + 3} V ${y + 15}`} className="whisker-outline" />
          <path d={`M ${x(item.min)} ${y + 9} H ${x(item.max)} M ${x(item.min)} ${y + 3} V ${y + 15} M ${x(item.max)} ${y + 3} V ${y + 15}`} className="whisker" />
          <text x="260" y={y + 13} className="chart-value">{item.mean.toFixed(1)}{metric.unit}</text>
        </g>;
      })}
    </svg>
  </div>;
}

function SensitivityChart({ data }: { data: Sensitivity }) {
  const baseline = metricStats(data.baseline, 'redirectRate').mean;
  const target = baseline * 0.3;
  const rates = [...new Set(data.results.map((row) => row.violationRate))].sort((a, b) => a - b);
  const lags = [...new Set(data.results.map((row) => row.reportLagMinutes))].sort((a, b) => a - b);
  const series = rates.map((rate) => data.results.filter((row) => row.violationRate === rate)
    .sort((a, b) => a.reportLagMinutes - b.reportLagMinutes)
    .map((row) => ({ lag: row.reportLagMinutes, value: metricStats(row.goldenroute, 'redirectRate').mean })));
  const maxY = Math.max(baseline, ...series.flat().map((point) => point.value), 1) * 1.1;
  const maxX = Math.max(...lags, 1);
  const x = (value: number) => 66 + value / maxX * 620;
  const y = (value: number) => 270 - value / maxY * 220;
  const dashes = ['', '8 5', '2 5'];
  return <>
    <div className="legend" aria-label="차트 범례">
      {rates.map((rate, i) => <span key={rate}><i className={`legend-line line-${i}`} />선점 위반 {(rate * 100).toFixed(0)}%</span>)}
      <span><i className="legend-line base-line" />Baseline</span>
      <span><i className="legend-line target-line" />KPI (Baseline 대비 −70%)</span>
    </div>
    <div className="chart-scroll">
      <svg className="sensitivity" viewBox="0 0 760 330" role="img" aria-label={`보고 지연과 선점 위반에 따른 재이송률. Baseline ${baseline.toFixed(1)}%, KPI 기준 ${target.toFixed(1)}%. 상세값은 아래 표에 있습니다.`}>
        {[0, 0.25, 0.5, 0.75, 1].map((fraction) => <g key={fraction}>
          <line x1="66" x2="686" y1={y(maxY * fraction)} y2={y(maxY * fraction)} className="grid" />
          <text x="56" y={y(maxY * fraction) + 4} textAnchor="end" className="axis">{(maxY * fraction).toFixed(0)}%</text>
        </g>)}
        {lags.map((lag) => <text key={lag} x={x(lag)} y="292" textAnchor="middle" className="axis">{lag}분</text>)}
        <text x="376" y="320" textAnchor="middle" className="axis">병원 보고 지연</text>
        <line x1="66" x2="686" y1={y(baseline)} y2={y(baseline)} className="reference base-ref" />
        <line x1="66" x2="686" y1={y(target)} y2={y(target)} className="reference target-ref" />
        {series.map((points, i) => <g key={rates[i]} className={`series series-${i}`}>
          <polyline points={points.map((point) => `${x(point.lag)},${y(point.value)}`).join(' ')} strokeDasharray={dashes[i]} />
          {points.map((point) => <g key={point.lag}>
            {i === 0 ? <circle cx={x(point.lag)} cy={y(point.value)} r="5" /> : i === 1
              ? <rect x={x(point.lag) - 5} y={y(point.value) - 5} width="10" height="10" />
              : <path d={`M ${x(point.lag)} ${y(point.value) - 6} l 6 11 h -12 Z`} />}
          </g>)}
        </g>)}
      </svg>
    </div>
    <details>
      <summary>민감도 상세값 보기</summary>
      <div className="table-scroll"><table>
        <thead><tr><th>보고 지연</th>{rates.map((rate) => <th key={rate}>선점 위반 {(rate * 100).toFixed(0)}%</th>)}</tr></thead>
        <tbody>{lags.map((lag) => <tr key={lag}><th>{lag}분</th>{series.map((points, i) => <td key={rates[i]}>{points.find((point) => point.lag === lag)?.value.toFixed(1) ?? '–'}%</td>)}</tr>)}</tbody>
      </table></div>
    </details>
  </>;
}

function App() {
  const [data, setData] = useState<{ scenarios: Scenario[]; sensitivity: Sensitivity }>();
  const [error, setError] = useState('');
  useEffect(() => {
    const load = async () => {
      const responses = await Promise.all(['ab-results.json', 'ab-sensitivity.json'].map((file) => fetch(`${import.meta.env.BASE_URL}${file}`)));
      if (responses.some((response) => !response.ok)) throw new Error('결과 파일을 불러오지 못했습니다.');
      const [scenarios, sensitivity] = await Promise.all(responses.map((response) => response.json()));
      setData({ scenarios, sensitivity });
    };
    load().catch(() => setError('결과 데이터를 불러오지 못했습니다. 잠시 후 다시 시도해 주세요.'));
  }, []);

  if (error) return <main><p role="alert">{error}</p></main>;
  if (!data) return <main><p>시뮬레이션 결과를 불러오는 중입니다.</p></main>;
  const summary = redirectSummary(data.scenarios);
  return <main>
    <header>
      <p className="eyebrow">GOLDENROUTE / SIMULATION REPORT</p>
      <h1>더 빠른 이송, <span>더 나은 연결.</span></h1>
      <p className="intro">동일한 사고 기록으로 비교한 Baseline과 GoldenRoute</p>
      <p className="summary">{data.scenarios.length}개 시나리오의 재이송률 평균은 {summary.baseline.toFixed(1)}%에서 {summary.golden.toFixed(1)}%로{summary.reduction === null ? ' 변화했습니다.' : `, ${Math.abs(summary.reduction).toFixed(1)}% ${summary.reduction < 0 ? '증가' : '감소'}했습니다.`}</p>
    </header>
    <section>
      <div className="section-heading"><div><p className="eyebrow">01 / SCENARIO COMPARISON</p><h2>시나리오별 성과</h2></div><p>막대는 시드 평균 · 오차 막대는 최솟값–최댓값</p></div>
      <p className="note">처치 시간은 각 시드의 p50/p90을 집계한 값입니다. 골든타임은 시간 민감 증상 기준입니다.</p>
      <div className="scenarios">{data.scenarios.map((scenario, i) => <article className="scenario" key={scenario.scenario}>
        <div className="scenario-title"><span>0{i + 1}</span><h2>{scenario.scenario}</h2><small>시드 {scenario.seeds}개</small></div>
        <div className="metrics">{metrics.map((metric) => <Bars key={metric.key} scenario={scenario} metric={metric} />)}</div>
      </article>)}</div>
    </section>
    <section className="sensitivity-section">
      <div className="section-heading"><div><p className="eyebrow">02 / SENSITIVITY ANALYSIS</p><h2>현실의 변수를 더하면</h2></div><p>{data.sensitivity.scenario} · 시드 {data.sensitivity.seeds}개 평균</p></div>
      <p className="note">병원 보고 지연과 선점 위반에 따른 재이송률입니다. KPI 기준선 이하는 Baseline 대비 70% 이상 감소를 뜻합니다.</p>
      <SensitivityChart data={data.sensitivity} />
    </section>
    <footer>시뮬레이션은 가정에 기반한 비교 실험이며 실제 응급의료 통계가 아닙니다.</footer>
  </main>;
}

createRoot(document.getElementById('root')!).render(<App />);
