import { test } from 'node:test';
import assert from 'node:assert/strict';
import { BUCKET_MS, BUCKETS, emptyMetrics, recordSnapshot, recordTransition, series } from './src/metrics.ts';
import { hospitalLabel } from './src/mapLabels.ts';

const now = 1_000_000;
const event = (overrides = {}) => ({
  reservationId: 'r1', hospitalId: 'h1', from: 'SOFT_LOCKED', to: 'RELEASED',
  reason: 'cancel', atMs: now, ...overrides,
});

test('병원 라벨은 줌에 따라 이름과 대기 수를 줄인다', () => {
  assert.equal(hospitalLabel('병원', 4, 10, 2, 10.99), '4/10');
  assert.equal(hospitalLabel('병원', 4, 10, 2, 11), '병원 4/10 대기 2');
  assert.equal(hospitalLabel('병원', 4, 10, 0, 12), '병원 4/10');
});

test('병상 표본은 버킷별 마지막 폴링을 쓰고 누락과 병원을 구분한다', () => {
  let m = recordSnapshot(emptyMetrics(), { h1: 2, h2: 3 }, now);
  m = recordSnapshot(m, { h1: 4, h2: 1 }, now + 1000);
  assert.equal(series(m, now).at(-1).beds, 5);
  assert.equal(series(m, now, 'h1').at(-1).beds, 4);
  assert.equal(series(m, now, 'absent').at(-1).beds, null);
  assert.equal(series(m, now + BUCKET_MS).at(-1).beds, null);
});

test('전이 종류와 병원별 분당 환산량을 집계한다', () => {
  let m = emptyMetrics();
  for (const e of [
    event({ to: 'SOFT_LOCKED', reason: 'reserved' }),
    event({ to: 'SOFT_LOCKED', reason: 'promoted' }),
    event({ to: 'HARD_LOCKED', reason: 'geofence' }),
    event({ to: 'OCCUPIED', reason: 'handover' }),
    ...['route_deviation', 'eta_delay', 'ttl_expired', 'cancel'].map((reason) => event({ reason })),
    event({ reason: 'no_bed_on_arrival', hospitalId: 'h2' }),
    event({ reason: 'reroute' }),
    event({ to: 'COMPLETED', reason: 'discharge' }),
  ]) m = recordTransition(m, e, now);
  assert.deepEqual(series(m, now).at(-1).rates, { reserved: 12, confirmed: 6, handover: 6, released: 24, rerouted: 6 });
  assert.equal(series(m, now, 'h1').at(-1).rates.rerouted, 0);
});

test('같은 병원의 노쇼 해제만 승계와 일대일로 연결하고 지연을 평균한다', () => {
  let m = recordTransition(emptyMetrics(), event(), now);
  m = recordTransition(m, event({ hospitalId: 'h2', to: 'SOFT_LOCKED', reason: 'promoted', atMs: now + 1000 }), now + 1000);
  assert.equal(series(m, now + 1000).at(-1).delaySeconds, null);
  m = recordTransition(m, event({ to: 'SOFT_LOCKED', reason: 'promoted', atMs: now + 2000 }), now + 2000);
  m = recordTransition(m, event({ atMs: now + 3000 }), now + 3000);
  m = recordTransition(m, event({ to: 'SOFT_LOCKED', reason: 'promoted', atMs: now + 4000 }), now + 4000);
  assert.equal(series(m, now + 4000).at(-1).delaySeconds, 1.5);
  assert.equal(m.pending.length, 0);
});

test('오래된 자료와 미래 이벤트는 제외하고 최근 90개 버킷만 표시한다', () => {
  let m = recordSnapshot(emptyMetrics(), { h1: 5 }, now);
  m = recordTransition(m, event({ atMs: now + 1 }), now);
  assert.equal(m.counts.length, 0);
  m = recordTransition(m, event(), now + BUCKET_MS * BUCKETS);
  const result = series(m, now + BUCKET_MS * BUCKETS);
  assert.equal(result.length, BUCKETS);
  assert.ok(result.every((b) => b.beds === null && b.rates.released === 0));
  assert.equal(m.pending.length, 0);
});
