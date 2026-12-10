// 관제 화면이 그리는 데이터의 공통 모양. 목업(sim.ts)과 실데이터(live.ts)가 같이 구현한다.

export type AmbState = 'DISPATCHED' | 'QUEUED' | 'SOFT_LOCKED' | 'HARD_LOCKED' | 'OCCUPIED';

export interface HospitalView {
  id: string;
  name: string;
  position: [number, number]; // [lng, lat]
  capacity: number;
  soft: number;
  hard: number;
  occupied: number;
  queued: number;
}

export interface AmbulanceView {
  id: string;
  position: [number, number];
  hospitalId: string;
  state: AmbState;
  ktas: number;
}

export interface LogEntry {
  t: number; // epoch ms (실데이터) 또는 시뮬레이션 초(목업)
  text: string;
}

export interface Feed {
  hospitals: HospitalView[];
  ambulances: AmbulanceView[];
  log: LogEntry[];
  stats: { dispatched: number; released: number; noBed: number };
  /** 패널 머리에 띄울 한 줄 상태 */
  status(): string;
  /** 로그 시각 표기 */
  formatTime(t: number): string;
  step(dtSeconds: number): void;
  close(): void;
}

export const availableBeds = (h: HospitalView) => h.capacity - h.soft - h.hard - h.occupied;
