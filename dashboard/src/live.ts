// 실데이터 피드: stated 의 /hospitals(1초 폴링)와 /stream(SSE, Redpanda 중계)을 합친다.
//
//   dispatch.events → 구급차 등장, 예약 ID ↔ 구급차 매핑
//   telemetry.gps   → 위치
//   bed.events      → 예약 상태(선점·확정·인계·해제)
import type { AmbState, AmbulanceView, Feed, HospitalView, LogEntry } from './feed';
import { emptyMetrics, recordSnapshot, recordTransition, type Transition } from './metrics';

interface Snapshot {
  id: string;
  name: string;
  lat: number;
  lng: number;
  capacity: number;
  soft: number;
  hard: number;
  occupied: number;
  queued: number;
}

interface Dispatch {
  type: 'assign' | 'cancel' | 'handover' | 'discharge';
  reservationId: string;
  ambulanceId: string;
  hospitalId: string;
  ktas?: number;
  route?: [number, number][];
  reason?: string;
}

interface Telemetry {
  ambulanceId: string;
  lat: number;
  lng: number;
  etaSeconds: number;
  atMs: number;
}

interface Tracked extends AmbulanceView {
  seenAt: number;
}

const REASON_KO: Record<string, string> = {
  reserved: '선점',
  full: '대기열',
  promoted: '대기열 승계',
  geofence: '지오펜스 진입',
  handover: '인계',
  discharge: '퇴실',
  route_deviation: '경로 이탈',
  eta_delay: 'ETA 지연',
  ttl_expired: 'TTL 만료',
  cancel: '단말 취소',
  reroute: '타 병원 전환',
  no_bed_on_arrival: '도착 후 병상 없음(재이송)',
};

const STALE_MS = 15_000;

export class LiveFeed implements Feed {
  hospitals: HospitalView[] = [];
  ambulances: AmbulanceView[] = [];
  log: LogEntry[] = [];
  stats = { dispatched: 0, released: 0, noBed: 0 };
  metrics = emptyMetrics();

  private tracked = new Map<string, Tracked>(); // ambulanceId →
  private byResv = new Map<string, string>(); // reservationId → ambulanceId
  private names = new Map<string, string>();
  private es: EventSource;
  private poll: number;
  private connected = false;
  private lastError = '';

  constructor(private base = '/api') {
    this.es = new EventSource(`${base}/stream`);
    this.es.onopen = () => {
      this.connected = true;
      this.lastError = '';
    };
    this.es.onerror = () => {
      this.connected = false;
      this.lastError = '스트림 재연결 중';
    };
    this.es.addEventListener('dispatch.events', (e) => this.onDispatch(JSON.parse((e as MessageEvent).data)));
    this.es.addEventListener('telemetry.gps', (e) => this.onTelemetry(JSON.parse((e as MessageEvent).data)));
    this.es.addEventListener('bed.events', (e) => this.onBed(JSON.parse((e as MessageEvent).data)));
    this.refresh();
    this.poll = window.setInterval(() => this.refresh(), 1000);
  }

  close() {
    this.es.close();
    window.clearInterval(this.poll);
  }

  status() {
    if (!this.connected) return `실데이터 · ${this.lastError || '연결 중'}`;
    return `실데이터 · Redpanda 연결됨 · 구급차 ${this.ambulances.length}대`;
  }

  connectionState() {
    if (this.connected) return '연결됨';
    if (this.es.readyState === EventSource.CLOSED) return '연결 끊김';
    return this.lastError ? '재연결 중' : '연결 중';
  }

  formatTime(t: number) {
    return new Date(t).toLocaleTimeString('ko-KR', { hour12: false });
  }

  step() {
    const now = Date.now();
    for (const [id, a] of this.tracked) {
      if (a.state !== 'OCCUPIED' && now - a.seenAt > STALE_MS) this.tracked.delete(id);
    }
    this.ambulances = [...this.tracked.values()];
  }

  private async refresh() {
    try {
      const res = await fetch(`${this.base}/hospitals`);
      if (!res.ok) throw new Error(`HTTP ${res.status}`);
      const snaps: Snapshot[] = await res.json();
      this.metrics = recordSnapshot(this.metrics, Object.fromEntries(snaps.map((s) => [s.id, s.capacity - s.soft - s.hard - s.occupied])), Date.now());
      this.hospitals = snaps
        .filter((s) => s.name && s.lat && s.lng) // 좌표 없는 병원(검증 시나리오 등)은 지도에 못 그린다
        .map((s) => ({ id: s.id, name: s.name, position: [s.lng, s.lat], capacity: s.capacity, soft: s.soft, hard: s.hard, occupied: s.occupied, queued: s.queued }));
      for (const h of this.hospitals) this.names.set(h.id, h.name);
    } catch (err) {
      this.lastError = `병원 현황 실패: ${(err as Error).message}`;
    }
  }

  private push(text: string) {
    this.log.unshift({ t: Date.now(), text });
    if (this.log.length > 60) this.log.length = 60;
  }

  private name(hospitalId: string) {
    return this.names.get(hospitalId) ?? hospitalId;
  }

  private onDispatch(d: Dispatch) {
    if (d.type !== 'assign') return;
    this.byResv.set(d.reservationId, d.ambulanceId);
    const start = d.route?.[0];
    this.tracked.set(d.ambulanceId, {
      id: d.ambulanceId,
      position: start ? [start[1], start[0]] : [0, 0],
      hospitalId: d.hospitalId,
      state: 'DISPATCHED',
      ktas: d.ktas ?? 0,
      seenAt: Date.now(),
    });
    this.stats.dispatched++;
  }

  private onTelemetry(t: Telemetry) {
    const a = this.tracked.get(t.ambulanceId);
    if (!a) return; // 화면을 연 뒤 배차된 구급차만 그린다(어느 병원으로 가는지 알아야 하므로)
    a.position = [t.lng, t.lat];
    a.seenAt = Date.now();
  }

  private onBed(t: Transition) {
    this.metrics = recordTransition(this.metrics, t, Date.now());
    const ambId = this.byResv.get(t.reservationId);
    const a = ambId ? this.tracked.get(ambId) : undefined;
    // fleetsim 의 실행 접두사(F1234-)는 화면에서 뗀다. 화면을 열기 전에 배차된 건은 예약 ID 로 보인다.
    const who = (ambId ?? t.reservationId).replace(/^F\d+-/, '');
    const why = REASON_KO[t.reason] ?? t.reason;
    this.push(`${who} ${this.name(t.hospitalId)} ${t.from || '∅'} → ${t.to} (${why})`);

    if (t.to === 'RELEASED') {
      if (t.reason === 'no_bed_on_arrival') this.stats.noBed++;
      else this.stats.released++;
    }
    if (!a || !ambId) return;
    a.seenAt = Date.now();
    if (t.to === 'RELEASED' || t.to === 'COMPLETED') {
      this.tracked.delete(ambId);
      this.byResv.delete(t.reservationId);
    } else {
      a.state = t.to as AmbState;
    }
  }
}
