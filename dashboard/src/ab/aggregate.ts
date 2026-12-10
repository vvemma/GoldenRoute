export type Metric = {
  redirectRate: number;
  goldenAll: number;
  toTreatP50: number;
  toTreatP90: number;
};

export type Scenario = {
  scenario: string;
  seeds: number;
  baseline: Metric[];
  goldenroute: Metric[];
};

export type Sensitivity = {
  scenario: string;
  seeds: number;
  baseline: Metric[];
  results: { reportLagMinutes: number; violationRate: number; goldenroute: Metric[] }[];
};

export type MetricKey = keyof Metric;

export function stats(values: number[]) {
  if (values.length === 0 || values.some((value) => !Number.isFinite(value))) {
    throw new Error('집계할 유효한 시드 값이 없습니다.');
  }
  return {
    min: Math.min(...values),
    max: Math.max(...values),
    mean: values.reduce((sum, value) => sum + value, 0) / values.length,
  };
}

export function metricStats(metrics: Metric[], key: MetricKey) {
  const scale = key === 'redirectRate' || key === 'goldenAll' ? 100 : 1 / 60_000_000_000;
  return stats(metrics.map((metric) => metric[key] * scale));
}

export function redirectSummary(scenarios: Scenario[]) {
  const baseline = stats(scenarios.map((scenario) => metricStats(scenario.baseline, 'redirectRate').mean)).mean;
  const golden = stats(scenarios.map((scenario) => metricStats(scenario.goldenroute, 'redirectRate').mean)).mean;
  return { baseline, golden, reduction: baseline === 0 ? null : (baseline - golden) / baseline * 100 };
}
