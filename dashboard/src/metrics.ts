export const BUCKET_MS = 10_000;
export const BUCKETS = 90;

export type Category = 'reserved' | 'confirmed' | 'handover' | 'released' | 'rerouted';
export const CATEGORIES: Category[] = ['reserved', 'confirmed', 'handover', 'released', 'rerouted'];

export interface Transition {
  reservationId: string;
  hospitalId: string;
  from: string;
  to: string;
  reason: string;
  atMs: number;
}

interface Snapshot {
  at: number;
  beds: Record<string, number>;
}

interface Count {
  at: number;
  hospitalId: string;
  category: Category;
}

interface Delay {
  at: number;
  ms: number;
}

export interface Metrics {
  snapshots: Snapshot[];
  counts: Count[];
  delays: Delay[];
  pending: { hospitalId: string; at: number }[];
}

export interface MetricBucket {
  at: number;
  beds: number | null;
  rates: Record<Category, number>;
  delaySeconds: number | null;
}

export const emptyMetrics = (): Metrics => ({ snapshots: [], counts: [], delays: [], pending: [] });
const bucketAt = (at: number) => Math.floor(at / BUCKET_MS) * BUCKET_MS;
const isNoShow = (reason: string) => ['route_deviation', 'eta_delay', 'ttl_expired', 'cancel'].includes(reason);

function prune(metrics: Metrics, now: number): Metrics {
  const start = bucketAt(now) - (BUCKETS - 1) * BUCKET_MS;
  return {
    snapshots: metrics.snapshots.filter((s) => s.at >= start),
    counts: metrics.counts.filter((c) => c.at >= start),
    delays: metrics.delays.filter((d) => d.at >= start),
    pending: metrics.pending.filter((p) => p.at >= start),
  };
}

export function recordSnapshot(metrics: Metrics, beds: Record<string, number>, now: number): Metrics {
  const current = prune(metrics, now);
  const at = bucketAt(now);
  return { ...current, snapshots: [...current.snapshots.filter((s) => s.at !== at), { at, beds }] };
}

export function recordTransition(metrics: Metrics, event: Transition, now: number): Metrics {
  const current = prune(metrics, now);
  if (!Number.isFinite(event.atMs) || event.atMs > now || bucketAt(event.atMs) < bucketAt(now) - (BUCKETS - 1) * BUCKET_MS) return current;

  let category: Category | undefined;
  if (event.to === 'SOFT_LOCKED' && (event.reason === 'reserved' || event.reason === 'promoted')) category = 'reserved';
  else if (event.to === 'HARD_LOCKED' && event.reason === 'geofence') category = 'confirmed';
  else if (event.to === 'OCCUPIED' && event.reason === 'handover') category = 'handover';
  else if (event.to === 'RELEASED' && isNoShow(event.reason)) category = 'released';
  else if (event.to === 'RELEASED' && event.reason === 'no_bed_on_arrival') category = 'rerouted';

  const counts = category ? [...current.counts, { at: event.atMs, hospitalId: event.hospitalId, category }] : current.counts;
  let { pending, delays } = current;
  if (category === 'released') {
    pending = [...pending, { hospitalId: event.hospitalId, at: event.atMs }];
  } else if (event.to === 'SOFT_LOCKED' && event.reason === 'promoted') {
    const index = pending.findIndex((p) => p.hospitalId === event.hospitalId && p.at <= event.atMs);
    if (index !== -1) {
      delays = [...delays, { at: event.atMs, ms: event.atMs - pending[index].at }];
      pending = pending.filter((_, i) => i !== index);
    }
  }
  return { ...current, counts, pending, delays };
}

export function series(metrics: Metrics, now: number, hospitalId?: string): MetricBucket[] {
  const end = bucketAt(now);
  const result: MetricBucket[] = Array.from({ length: BUCKETS }, (_, i) => ({
    at: end - (BUCKETS - 1 - i) * BUCKET_MS,
    beds: null,
    rates: { reserved: 0, confirmed: 0, handover: 0, released: 0, rerouted: 0 },
    delaySeconds: null,
  }));
  const index = (at: number) => (bucketAt(at) - result[0].at) / BUCKET_MS;
  for (const snapshot of metrics.snapshots) {
    const bucket = result[index(snapshot.at)];
    if (!bucket) continue;
    bucket.beds = hospitalId ? (snapshot.beds[hospitalId] ?? null) : Object.values(snapshot.beds).reduce((a, b) => a + b, 0);
  }
  for (const count of metrics.counts) {
    const bucket = result[index(count.at)];
    if (bucket && (!hospitalId || count.hospitalId === hospitalId)) bucket.rates[count.category] += 6;
  }
  const delayCounts = Array<number>(BUCKETS).fill(0);
  for (const delay of metrics.delays) {
    const i = index(delay.at);
    const bucket = result[i];
    if (!bucket) continue;
    bucket.delaySeconds = (bucket.delaySeconds ?? 0) + delay.ms / 1000;
    delayCounts[i]++;
  }
  result.forEach((bucket, i) => {
    if (bucket.delaySeconds !== null) bucket.delaySeconds /= delayCounts[i];
  });
  return result;
}
