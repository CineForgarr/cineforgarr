import type { AcquisitionEntry, MovieSummary, SeriesSummary } from '../api';
import { posterFor, type MediaKind } from './artwork';

/** What a title's state means to a person, not to the scheduler. */
export type Plain = 'ready' | 'downloading' | 'missing' | 'partial' | 'upcoming' | 'unmonitored';

export const plainLabel: Record<Plain, string> = {
  ready: 'Ready',
  downloading: 'Downloading',
  missing: 'Missing',
  partial: 'Some episodes',
  upcoming: 'Coming soon',
  unmonitored: 'Not monitored',
};

export const plainTone: Record<Plain, 'ok' | 'ember' | 'danger' | 'gold' | 'frost' | 'muted'> = {
  ready: 'ok', downloading: 'ember', missing: 'danger', partial: 'gold', upcoming: 'frost', unmonitored: 'muted',
};

export interface Item {
  kind: MediaKind;
  id: number;
  key: string;
  title: string;
  year?: number;
  plain: Plain;
  monitored: boolean;
  profile: string;
  root: string;
  quality?: string;
  episodesReady?: { count: number; total: number };
  poster?: string;
  /** Short line under the title, e.g. "6 of 8 episodes". */
  detail?: string;
  href: string;
}

const ACTIVE = new Set(['requested', 'admitted', 'searching', 'release_selected', 'submitting', 'submission_uncertain', 'accepted', 'acquiring', 'backend_ready']);

export const isActive = (state: string) => ACTIVE.has(state);

export function activeKeys(jobs: AcquisitionEntry[] | undefined) {
  const out = new Set<string>();
  for (const j of jobs ?? []) if (isActive(j.state)) out.add(`${j.media}/${j.subject}`);
  return out;
}

export function movieItem(m: MovieSummary, demo: boolean, active: Set<string>): Item {
  const key = `movie/${m.tmdb_id}`;
  let plain: Plain;
  switch (m.status) {
    case 'available': plain = 'ready'; break;
    case 'acquiring': plain = 'downloading'; break;
    case 'unreleased': plain = 'upcoming'; break;
    case 'unmonitored': plain = 'unmonitored'; break;
    default: plain = active.has(key) ? 'downloading' : 'missing';
  }
  return {
    kind: 'movie', id: m.tmdb_id, key, title: m.title || `Movie ${m.tmdb_id}`, year: m.year || undefined, plain,
    monitored: m.monitored, profile: m.profile, root: m.root, quality: m.quality, poster: posterFor('movie', m.tmdb_id, demo),
    detail: m.status === 'unreleased' && m.release_date ? `Out ${shortDate(m.release_date)}` : undefined, href: `/movies/${m.tmdb_id}`,
  };
}

export function seriesItem(s: SeriesSummary, demo: boolean, active: Set<string>): Item {
  const key = `series/${s.tmdb_id}`;
  const monitored = s.monitoring.mode !== 'none';
  let plain: Plain;
  if (active.has(key)) plain = 'downloading';
  else if (!monitored) plain = 'unmonitored';
  else if (s.aired === 0) plain = 'upcoming';
  else if (s.aired_available >= s.aired) plain = 'ready';
  else if (s.aired_available > 0) plain = 'partial';
  else plain = 'missing';
  const upcoming = s.episodes - s.aired;
  const detail = s.aired ? `${s.aired_available} of ${s.aired} episodes${upcoming > 0 ? ` · ${upcoming} upcoming` : ''}` : `${s.episodes} episodes announced`;
  return {
    kind: 'series', id: s.tmdb_id, key, title: s.title || `Series ${s.tmdb_id}`, plain, monitored, profile: s.profile, root: s.root,
    poster: posterFor('series', s.tmdb_id, demo), detail, episodesReady: s.aired > 0 ? { count: s.aired_available, total: s.aired } : undefined, href: `/series/${s.tmdb_id}`,
  };
}

export function shortDate(iso: string) {
  const d = new Date(iso.length === 10 ? iso + 'T12:00:00' : iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: d.getFullYear() === new Date().getFullYear() ? undefined : 'numeric' });
}

/** A readable acquisition state. */
export function jobWords(state: string): string {
  switch (state) {
    case 'requested': case 'admitted': return 'Waiting to search';
    case 'searching': return 'Searching';
    case 'release_selected': case 'submitting': case 'submission_uncertain': return 'Sending to the downloader';
    case 'accepted': case 'acquiring': return 'Downloading';
    case 'backend_ready': return 'Finishing';
    case 'published': case 'media_server_notified': case 'indexed': return 'Added to the library';
    case 'accessible': case 'sampled_playable': return 'Ready to watch';
    case 'failed': return 'Failed';
    case 'canceled': return 'Cancelled';
    case 'requires_intervention': return 'Needs your review';
    default: return state.replaceAll('_', ' ');
  }
}
