import { test } from 'node:test';
import assert from 'node:assert/strict';
import { metricStats, redirectSummary, stats } from './aggregate.ts';

test('시드별 최솟값, 최댓값, 평균을 계산한다', () => {
  assert.deepEqual(stats([4, 0, 2]), { min: 0, max: 4, mean: 2 });
  assert.throws(() => stats([]));
  assert.throws(() => stats([NaN]));
});

test('비율은 퍼센트, 시간은 분으로 변환한다', () => {
  const metrics = [
    { redirectRate: 0.1, goldenAll: 0.8, toTreatP50: 60e9, toTreatP90: 120e9 },
    { redirectRate: 0.3, goldenAll: 1, toTreatP50: 180e9, toTreatP90: 240e9 },
  ];
  assert.deepEqual(metricStats(metrics, 'redirectRate'), { min: 10, max: 30, mean: 20 });
  assert.deepEqual(metricStats(metrics, 'goldenAll'), { min: 80, max: 100, mean: 90 });
  assert.deepEqual(metricStats(metrics, 'toTreatP50'), { min: 1, max: 3, mean: 2 });
  assert.deepEqual(metricStats(metrics, 'toTreatP90'), { min: 2, max: 4, mean: 3 });
});

test('요약은 시나리오별 평균을 동일 가중하고 0 기준을 안전하게 처리한다', () => {
  const metric = (redirectRate) => ({ redirectRate });
  const rows = [
    { baseline: [metric(0.2), metric(0.4)], goldenroute: [metric(0.1), metric(0.1)] },
    { baseline: [metric(0.5)], goldenroute: [metric(0.3)] },
  ];
  assert.deepEqual(redirectSummary(rows), { baseline: 40, golden: 20, reduction: 50 });
  assert.equal(redirectSummary([{ baseline: [metric(0)], goldenroute: [metric(0)] }]).reduction, null);
});
