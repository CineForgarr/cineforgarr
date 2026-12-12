export type Mode = 'manual' | 'shadow' | 'assisted' | 'autopilot';
export type Status = 'available' | 'acquiring' | 'wanted' | 'missing' | 'unmonitored' | 'unreleased' | 'partial' | 'unobserved';
export type Quality = string;

export interface PosterRecord {
  id: string;
  title: string;
  year?: string;
  kind: 'movie' | 'series';
  poster?: string;
  note: string;
  quality?: string;
  status: Status;
  monitored: boolean;
}
