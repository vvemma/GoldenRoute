// 브라우저 내 목업 시뮬레이터.
// 9~10주차에 Redpanda → WebSocket 게이트웨이가 생기면 이 모듈을 실제 이벤트 구독으로 바꾼다.
// 상태 이름과 전이 규칙은 state/internal/bed 의 Lua 스크립트와 같다.

export type ResvState = 'SOFT_LOCKED' | 'HARD_LOCKED' | 'OCCUPIED';

export interface Hospital {
  id: string;
  name: string;
  position: [number, number]; // [lng, lat]
  capacity: number;
  soft: number;
  hard: number;
  occupied: number;
}

export interface Ambulance {
  id: string;
  position: [number, number];
  origin: [number, number];
  hospitalId: string;
  state: ResvState;
  ktas: number;
  progress: number; // 0~1
  speedMps: number;
  dischargeAt?: number;
}

export interface LogEntry {
  t: number;
  text: string;
}

// 주요 권역·지역 응급의료센터(좌표는 데모용 근사치)
const HOSPITALS: Omit<Hospital, 'soft' | 'hard' | 'occupied'>[] = [
  { id: 'snuh', name: '서울대병원', position: [126.999, 37.5796], capacity: 6 },
  { id: 'sev', name: '세브란스', position: [126.9408, 37.5622], capacity: 6 },
  { id: 'amc', name: '서울아산', position: [127.108, 37.5267], capacity: 8 },
  { id: 'smc', name: '삼성서울', position: [127.0856, 37.4881], capacity: 6 },
  { id: 'cmc', name: '서울성모', position: [127.005, 37.5016], capacity: 5 },
  { id: 'kuah', name: '고대안암', position: [127.0265, 37.5871], capacity: 4 },
  { id: 'kbsmc', name: '강북삼성', position: [126.9677, 37.5683], capacity: 3 },
  { id: 'hyumc', name: '한양대', position: [127.0447, 37.5596], capacity: 4 },
  { id: 'eumc', name: '이대목동', position: [126.8863, 37.5363], capacity: 3 },
  { id: 'brmc', name: '보라매', position: [126.9244, 37.4932], capacity: 4 },
];

const GEOFENCE_M = 1000;

export function distanceM(a: [number, number], b: [number, number]): number {
  const R = 6371008.8;
  const rad = Math.PI / 180;
  const dLat = (b[1] - a[1]) * rad;
  const dLng = (b[0] - a[0]) * rad;
  const h = Math.sin(dLat / 2) ** 2 + Math.cos(a[1] * rad) * Math.cos(b[1] * rad) * Math.sin(dLng / 2) ** 2;
  return 2 * R * Math.asin(Math.sqrt(h));
}

const available = (h: Hospital) => h.capacity - h.soft - h.hard - h.occupied;

export class Simulator {
  hospitals: Hospital[] = HOSPITALS.map((h) => ({ ...h, soft: 0, hard: 0, occupied: 0 }));
  ambulances: Ambulance[] = [];
  log: LogEntry[] = [];
  clock = 0; // 시뮬레이션 초
  stats = { dispatched: 0, noBed: 0, released: 0 };
  private seq = 0;

  constructor(public speedup = 30) {}

  private hosp(id: string) {
    return this.hospitals.find((h) => h.id === id)!;
  }

  private push(text: string) {
    this.log.unshift({ t: this.clock, text });
    this.log.length = Math.min(this.log.length, 40);
  }

  /** 사고 발생 → 비용 최소 병원에 SOFT_LOCK. 비용은 엔진의 단순화판(직선거리 주행시간 + 혼잡 가중). */
  private incident() {
    const origin: [number, number] = [126.88 + Math.random() * 0.24, 37.47 + Math.random() * 0.13];
    const ktas = 1 + Math.floor(Math.random() * 5);
    const speedMps = 40 / 3.6;
    const ranked = this.hospitals
      .filter((h) => available(h) > 0)
      .map((h) => {
        const drive = distanceM(origin, h.position) / speedMps;
        const load = (h.hard + h.occupied) / h.capacity;
        const wait = ktas === 1 ? 0 : load * 900 * (ktas / 5);
        return { h, cost: drive + wait };
      })
      .sort((a, b) => a.cost - b.cost);
    if (ranked.length === 0) {
      this.stats.noBed++;
      this.push(`⚠ 가용 병상 없음 (KTAS ${ktas})`);
      return;
    }
    const h = ranked[0].h;
    h.soft++;
    const id = `A${++this.seq}`;
    this.ambulances.push({ id, position: origin, origin, hospitalId: h.id, state: 'SOFT_LOCKED', ktas, progress: 0, speedMps });
    this.stats.dispatched++;
    this.push(`${id} KTAS${ktas} → ${h.name} SOFT_LOCKED`);
  }

  step(dtReal: number) {
    const dt = dtReal * this.speedup;
    this.clock += dt;

    // 포아송 도착: 시뮬레이션 1분에 평균 1.2건
    if (Math.random() < 1 - Math.exp((-1.2 / 60) * dt)) this.incident();

    for (const a of this.ambulances) {
      const h = this.hosp(a.hospitalId);
      if (a.state === 'OCCUPIED') {
        if (this.clock >= (a.dischargeAt ?? 0)) {
          h.occupied--;
          a.dischargeAt = -1;
          this.push(`${a.id} ${h.name} 병상 반납`);
        }
        continue;
      }
      // 이송 중 3%/분 확률로 취소·전원 → 즉시 해제(노쇼 방어)
      if (a.state === 'SOFT_LOCKED' && Math.random() < 1 - Math.exp((-0.03 / 60) * dt)) {
        h.soft--;
        a.dischargeAt = -1;
        this.stats.released++;
        this.push(`${a.id} 이송 취소 → ${h.name} 선점 해제`);
        continue;
      }
      const total = distanceM(a.origin, h.position);
      a.progress = Math.min(1, a.progress + (a.speedMps * dt) / Math.max(total, 1));
      a.position = [a.origin[0] + (h.position[0] - a.origin[0]) * a.progress, a.origin[1] + (h.position[1] - a.origin[1]) * a.progress];
      const left = total * (1 - a.progress);
      if (a.state === 'SOFT_LOCKED' && left <= GEOFENCE_M) {
        h.soft--;
        h.hard++;
        a.state = 'HARD_LOCKED';
        this.push(`${a.id} 지오펜스 진입 → HARD_LOCKED`);
      }
      if (a.state === 'HARD_LOCKED' && a.progress >= 1) {
        h.hard--;
        h.occupied++;
        a.state = 'OCCUPIED';
        a.dischargeAt = this.clock + 1800 + Math.random() * 3600;
        this.push(`${a.id} ${h.name} 인계 → OCCUPIED`);
      }
    }
    this.ambulances = this.ambulances.filter((a) => a.dischargeAt !== -1);
  }
}

export { available };
