import { useMemo, useState, type ReactNode } from 'react';
import { ChevronLeft, Search, Trash2 } from 'lucide-react';
import { api, type EpisodeView, type MonitorMode, type Monitoring, type MovieDetail, type SeriesDetail } from '../api';
import { ErrorNote, Link, Loading, humanize, useAction, useLoad, useRoute, when } from '../ui';
import { Dialog } from '../components/Dialog';
import { Panel, SectionTitle, StatusRune, Switch } from '../components/primitives';
import { CardArt } from '../components/TitleCard';
import { useOperator } from '../layout/operator';
import { posterFor } from '../layout/artwork';
import { activeKeys, jobWords, movieItem, plainLabel, plainTone, seriesItem, shortDate, type Item } from '../layout/library-model';
import { ReleaseSearch } from './release-search';
import { QualityLabel } from './movies';

function Backdrop({ item, kicker, children, actions }: { item: Item; kicker: string; children?: ReactNode; actions?: ReactNode }) {
  const { navigate } = useRoute();
  return (
    <section className="cf-hero fg-detailhero" aria-labelledby="title-heading">
      <div className={`cf-hero__art fg-detailhero__art${item.poster ? ' is-poster' : ''}`} aria-hidden="true" />
      <div className="cf-hero__veil" aria-hidden="true" />
      <div className="cf-hero__inner fg-detailhero__inner">
        <button type="button" className="fg-back" onClick={() => (window.history.length > 1 ? window.history.back() : navigate('/library'))}>
          <ChevronLeft size={18} aria-hidden="true" /> Back
        </button>
        <div className="fg-detailhero__body">
          <div className="cf-poster fg-detailhero__poster"><div className="cf-poster__hit" aria-hidden="true"><CardArt title={item.title} year={item.year} poster={item.poster} /></div></div>
          <div className="fg-detailhero__text">
            <span className="cf-kicker">{kicker}</span>
            <h1 id="title-heading" className="cf-display fg-detailhero__title">{item.title}</h1>
            <div className="fg-detailhero__meta">
              <StatusRune tone={plainTone[item.plain] === 'gold' ? 'gold' : plainTone[item.plain]} label={plainLabel[item.plain]} pulse={item.plain === 'downloading'} />
              {item.year && <span>{item.year}</span>}
              {item.detail && <span>{item.detail}</span>}
              {item.quality && <QualityLabel quality={item.quality} />}
            </div>
            {children}
            {actions && <div className="row fg-detailhero__actions">{actions}</div>}
          </div>
        </div>
      </div>
    </section>
  );
}

const historyWords: Record<string, string> = {
  added: 'Added to the library', requested: 'Requested', admitted: 'Queued for search', searching: 'Searched for a release', release_selected: 'Chose a release',
  submitting: 'Sent to the downloader', accepted: 'Download started', acquiring: 'Downloading', backend_ready: 'Download finished', published: 'Added to the library folder',
  media_server_notified: 'Media server told', indexed: 'Media server found it', accessible: 'Ready to watch', sampled_playable: 'Checked playable',
  failed: 'Failed', canceled: 'Cancelled', requires_intervention: 'Needs review', removed: 'Removed from the library', monitored: 'Monitoring turned on', unmonitored: 'Monitoring turned off',
  materialized: 'Download finished', imported: 'Added to your library', edited: 'Settings changed',
};

function MovieView({ data, item, reload }: { data: MovieDetail; item: Item; reload: () => void }) {
  const { status, advanced } = useOperator();
  const fixture = status.fixture_acquisition;
  const profiles = useLoad(api.profiles);
  const { busy, run } = useAction();
  const { navigate } = useRoute();
  const [remove, setRemove] = useState(false);
  const patch = (p: { monitored?: boolean; profile?: string }) => run(() => api.patchMovie(data.tmdb_id, p).then(reload), 'Saved');
  const canSearch = fixture && data.status === 'wanted';
  const canRetry = fixture && (data.status === 'missing' || data.job_state === 'failed');
  const profileLabel = profiles.data?.find((p) => p.key === data.profile)?.label ?? data.profile;
  return (
    <>
      <Backdrop item={item} kicker="Movie" actions={<>
        {canSearch && <button type="button" className="cf-btn cf-btn--gilt cf-btn--md" disabled={busy} onClick={() => run(() => api.searchMovie(data.tmdb_id).then(reload), 'Searching now')}><span className="cf-btn__icon" aria-hidden="true"><Search size={16} /></span><span className="cf-btn__label">Search now</span></button>}
        {canRetry && <button type="button" className="cf-btn cf-btn--gilt cf-btn--md" disabled={busy} onClick={() => run(() => api.rerequestMovie(data.tmdb_id).then(reload), 'Trying again')}><span className="cf-btn__label">Try again</span></button>}
        <Switch checked={data.monitored} onChange={(v) => patch({ monitored: v })} label="Monitored" description={data.monitored ? 'Cineforgarr looks after this movie' : 'Cineforgarr leaves this movie alone'} />
      </>}>
        <p className="cf-lede fg-detailhero__lede">{movieSentence(data)}</p>
      </Backdrop>

      <div className="fg-detail__grid">
        <Panel className="fg-panel" aria-labelledby="quality-h">
          <SectionTitle id="quality-h" title="Quality" />
          <p className="fg-kv"><span>Wanted quality</span><b>{profileLabel}</b></p>
          <label className="fg-select fg-select--block"><span>Change quality</span>
            <select value={data.profile} disabled={busy || !profiles.data} onChange={(e) => patch({ profile: e.target.value })}>
              {(profiles.data ?? [{ key: data.profile, label: data.profile }]).map((p) => <option key={p.key} value={p.key}>{p.label}</option>)}
            </select>
          </label>
          <p className="fg-kv"><span>Current file</span><b>{data.quality ? <QualityLabel quality={data.quality} proof={data.quality_proof} /> : 'None yet'}</b></p>
          <p className="fg-kv"><span>Stored in</span><b>{data.root}</b></p>
        </Panel>
        <Panel className="fg-panel" aria-labelledby="history-h">
          <SectionTitle id="history-h" title="History" />
          {data.history.length ? <ol className="fg-timeline">{[...data.history].sort((a, b) => b.at - a.at).slice(0, advanced ? 50 : 8).map((h, i) => (
            <li key={i}><time>{when(h.at)}</time><b>{historyWords[h.kind] ?? humanize(h.kind)}</b>{advanced && h.detail && <span>{h.detail}</span>}</li>
          ))}</ol> : <p className="fg-empty">Nothing has happened yet.</p>}
        </Panel>
      </div>

      {advanced && <Panel className="fg-panel" aria-labelledby="expert-h">
        <SectionTitle id="expert-h" title="Releases and files" kicker="Advanced" />
        <dl className="kv">
          <dt>TMDB ID</dt><dd className="mono">{data.tmdb_id}</dd>
          <dt>Download state</dt><dd>{data.job_state ? jobWords(data.job_state) : 'None'}</dd>
          <dt>Availability</dt><dd>{data.availability ? humanize(data.availability) : '—'}</dd>
          <dt>Asset</dt><dd className="mono">{data.asset ?? '—'}</dd>
        </dl>
        {fixture && <ReleaseSearch key={data.tmdb_id} media="movies" id={data.tmdb_id} onSelected={reload} />}
      </Panel>}

      <div className="fg-dangerzone">
        <button type="button" className="cf-btn cf-btn--ghost cf-btn--sm" onClick={() => setRemove(true)}><span className="cf-btn__icon" aria-hidden="true"><Trash2 size={15} /></span><span className="cf-btn__label">Remove from library</span></button>
      </div>
      <Dialog open={remove} onClose={() => setRemove(false)} title={`Remove ${data.title}?`}>
        <div className="stack">
          <p className="no-margin">Cineforgarr stops tracking this movie. Files are not deleted, but a removed movie can't be added again yet.</p>
          <div className="row">
            <button type="button" className="btn danger" disabled={busy} onClick={() => run(() => api.removeMovie(data.tmdb_id).then(() => navigate('/library')), 'Removed from the library')}>Remove</button>
            <button type="button" className="btn" data-autofocus onClick={() => setRemove(false)}>Cancel</button>
          </div>
        </div>
      </Dialog>
    </>
  );
}

function movieSentence(m: MovieDetail) {
  switch (m.status) {
    case 'available': return 'In your library and ready to watch.';
    case 'acquiring': return 'Downloading now. It appears in your library when it is ready.';
    case 'unreleased': return m.release_date ? `Not released yet. Cineforgarr starts looking on ${shortDate(m.release_date)}.` : 'Not released yet.';
    case 'unmonitored': return 'Not monitored. Turn monitoring on and Cineforgarr will look after it.';
    case 'missing': return 'The file went missing. Cineforgarr can look for it again.';
    default: return 'Not found yet. Cineforgarr keeps looking on a schedule, or you can search now.';
  }
}

type EpisodeState = 'ready' | 'downloading' | 'missing' | 'unaired' | 'unmonitored' | 'lost';

function episodeState(e: EpisodeView, today: string): EpisodeState {
  if (e.asset) return e.availability === 'missing' ? 'lost' : 'ready';
  if (e.claimed) return 'downloading';
  if (!e.air_date || e.air_date > today) return 'unaired';
  if (!e.monitored) return 'unmonitored';
  return 'missing';
}

const episodeWords: Record<EpisodeState, [string, 'ok' | 'ember' | 'danger' | 'frost' | 'muted']> = {
  ready: ['Ready', 'ok'], downloading: ['Downloading', 'ember'], missing: ['Missing', 'danger'], unaired: ['Not aired yet', 'frost'], unmonitored: ['Not monitored', 'muted'], lost: ['File missing', 'danger'],
};

const simpleModes: { mode: MonitorMode; label: string }[] = [
  { mode: 'all', label: 'All episodes' },
  { mode: 'future', label: 'New episodes only' },
  { mode: 'seasons', label: 'Chosen seasons' },
  { mode: 'episodes', label: 'Chosen episodes' },
  { mode: 'none', label: 'Not monitored' },
];
const expertModes: { mode: MonitorMode; label: string }[] = [
  { mode: 'missing', label: 'Missing only' },
  { mode: 'existing', label: 'Existing only (for upgrades)' },
];

function SeriesView({ data, item, reload }: { data: SeriesDetail; item: Item; reload: () => void }) {
  const { status, advanced } = useOperator();
  const fixture = status.fixture_acquisition;
  const { busy, run } = useAction();
  const today = new Date().toISOString().slice(0, 10);
  const seasons = useMemo(() => {
    const map = new Map<number, EpisodeView[]>();
    for (const e of data.episode_list) map.set(e.season, [...(map.get(e.season) ?? []), e]);
    return [...map.entries()].sort((a, b) => a[0] - b[0]).filter(([s]) => s > 0 || advanced || data.monitoring.include_specials);
  }, [data, advanced]);
  const [open, setOpen] = useState<Set<number>>(() => {
    const firstIncomplete = seasons.find(([, eps]) => eps.some((e) => episodeState(e, today) !== 'ready'))?.[0];
    return new Set(firstIncomplete != null ? [firstIncomplete] : seasons.length ? [seasons[seasons.length - 1][0]] : []);
  });
  const save = (m: Monitoring, done = 'Monitoring saved') => run(() => api.setMonitoring(data.tmdb_id, m).then(reload), done);
  const monitoredIds = () => data.episode_list.filter((e) => e.monitored).map((e) => e.id);
  const seasonMonitored = (s: number, eps: EpisodeView[]) =>
    data.monitoring.mode === 'seasons' ? (data.monitoring.seasons ?? []).includes(s) : eps.length > 0 && eps.every((e) => e.monitored);
  const toggleSeason = (s: number, eps: EpisodeView[]) => {
    const on = !seasonMonitored(s, eps);
    const current = new Set(data.monitoring.mode === 'seasons' ? data.monitoring.seasons ?? [] : seasons.filter(([n, list]) => seasonMonitored(n, list)).map(([n]) => n));
    if (on) current.add(s); else current.delete(s);
    save({ mode: 'seasons', seasons: [...current].sort((a, b) => a - b), include_specials: data.monitoring.include_specials }, `Season ${s} ${on ? 'monitored' : 'no longer monitored'}`);
  };
  const toggleEpisode = (e: EpisodeView) => {
    const ids = new Set(monitoredIds());
    if (ids.has(e.id)) ids.delete(e.id); else ids.add(e.id);
    save({ mode: 'episodes', episode_ids: [...ids], include_specials: data.monitoring.include_specials }, `Episode ${e.episode} ${ids.has(e.id) ? 'monitored' : 'no longer monitored'}`);
  };
  const setMode = (mode: MonitorMode) => {
    const m: Monitoring = { mode, include_specials: data.monitoring.include_specials };
    if (mode === 'seasons') m.seasons = seasons.filter(([n, list]) => seasonMonitored(n, list)).map(([n]) => n).filter((n) => n > 0);
    if (mode === 'seasons' && !m.seasons?.length) m.seasons = seasons.map(([n]) => n).filter((n) => n > 0);
    if (mode === 'episodes') m.episode_ids = monitoredIds();
    if (mode === 'future') m.started_on = today;
    save(m);
  };
  const missing = data.episode_list.filter((e) => episodeState(e, today) === 'missing').length;
  const modes = advanced ? [...simpleModes, ...expertModes] : simpleModes;
  return (
    <>
      <Backdrop item={item} kicker={`Series · ${data.status === 'continuing' ? 'Continuing' : 'Ended'}`} actions={<>
        {fixture && missing > 0 && <button type="button" className="cf-btn cf-btn--gilt cf-btn--md" disabled={busy} onClick={() => run(() => api.searchSeries(data.tmdb_id).then(reload), 'Searching for missing episodes')}>
          <span className="cf-btn__icon" aria-hidden="true"><Search size={16} /></span><span className="cf-btn__label">Search {missing} missing</span></button>}
        <label className="fg-select"><span>Monitor</span>
          <select value={data.monitoring.mode} disabled={busy} onChange={(e) => setMode(e.target.value as MonitorMode)} aria-label="Which episodes to monitor">
            {modes.some((m) => m.mode === data.monitoring.mode) ? null : <option value={data.monitoring.mode}>{humanize(data.monitoring.mode)}</option>}
            {modes.map((m) => <option key={m.mode} value={m.mode}>{m.label}</option>)}
          </select>
        </label>
      </>}>
        <p className="cf-lede fg-detailhero__lede">{data.available} of {data.episodes} episodes in your library · {seasons.filter(([n]) => n > 0).length} season{seasons.filter(([n]) => n > 0).length === 1 ? '' : 's'}{missing ? ` · ${missing} missing` : ''}.</p>
      </Backdrop>

      <section className="fg-seasons" aria-label="Seasons">
        {seasons.map(([s, eps]) => {
          const have = eps.filter((e) => e.asset).length;
          const aired = eps.filter((e) => e.air_date && e.air_date <= today).length;
          const isOpen = open.has(s);
          const monitored = seasonMonitored(s, eps);
          return (
            <article key={s} className={`fg-season${isOpen ? ' is-open' : ''}`}>
              <header className="fg-season__head">
                <button type="button" className="fg-season__toggle" aria-expanded={isOpen} aria-controls={`season-${s}`} onClick={() => setOpen((prev) => { const n = new Set(prev); if (n.has(s)) n.delete(s); else n.add(s); return n; })}>
                  <span className="fg-season__name">{s === 0 ? 'Specials' : `Season ${s}`}</span>
                  <span className="fg-season__count">{have} of {eps.length}{aired < eps.length ? ` · ${eps.length - aired} not aired` : ''}</span>
                  <span className="fg-season__bar" aria-hidden="true"><i style={{ width: `${eps.length ? (have / eps.length) * 100 : 0}%` }} /></span>
                </button>
                <Switch size="sm" checked={monitored} onChange={() => toggleSeason(s, eps)} label={`Monitor ${s === 0 ? 'specials' : `season ${s}`}`} hideLabel />
              </header>
              {isOpen && <ol id={`season-${s}`} className="fg-episodes">
                {eps.map((e) => {
                  const st = episodeState(e, today);
                  const [label, tone] = episodeWords[st];
                  return (
                    <li key={e.id} className={`fg-episode fg-episode--${st}`}>
                      <span className="fg-episode__n">{e.episode}</span>
                      <span className="fg-episode__title"><b>{e.title || `Episode ${e.episode}`}</b><small>{e.air_date ? shortDate(e.air_date) : 'Air date not announced'}{e.quality ? ` · ${e.quality}` : ''}</small></span>
                      <StatusRune tone={tone} label={label} pulse={st === 'downloading'} />
                      <Switch size="sm" checked={e.monitored} onChange={() => toggleEpisode(e)} label={`Monitor episode ${e.episode}`} hideLabel />
                    </li>
                  );
                })}
              </ol>}
            </article>
          );
        })}
      </section>

      {advanced && <Panel className="fg-panel" aria-labelledby="expert-h">
        <SectionTitle id="expert-h" title="Releases and files" kicker="Advanced" />
        <Switch checked={data.monitoring.include_specials} onChange={(v) => save({ ...data.monitoring, include_specials: v })} label="Include specials (season 0)" />
        <dl className="kv"><dt>TMDB ID</dt><dd className="mono">{data.tmdb_id}</dd><dt>Quality profile</dt><dd className="mono">{data.profile}</dd><dt>Stored in</dt><dd className="mono">{data.root}</dd></dl>
        {fixture && <ReleaseSearch key={data.tmdb_id} media="series" id={data.tmdb_id} onSelected={reload} />}
      </Panel>}
    </>
  );
}

export function TitlePage({ kind, id }: { kind: 'movie' | 'series'; id: number }) {
  const { status } = useOperator();
  const demo = status.fixture_acquisition;
  const movie = useLoad(() => (kind === 'movie' ? api.movie(id) : Promise.resolve(undefined)), [kind, id], 15000);
  const series = useLoad(() => (kind === 'series' ? api.seriesDetail(id) : Promise.resolve(undefined)), [kind, id], 15000);
  const jobs = useLoad(api.acquisitions, [], 10000);
  const active = activeKeys(jobs.data);
  const loaded = kind === 'movie' ? movie : series;
  if (loaded.error) return <div className="fg-page"><Link to="/library">← Library</Link><ErrorNote error={loaded.error} retry={loaded.reload} /></div>;
  if (!loaded.data) return <div className="fg-page"><Loading what={kind === 'movie' ? 'movie' : 'series'} /></div>;
  if (kind === 'movie' && movie.data) return <div className="fg-page fg-detail"><MovieView data={movie.data} item={movieItem(movie.data, demo, active)} reload={movie.reload} /></div>;
  if (series.data) return <div className="fg-page fg-detail"><SeriesView data={series.data} item={{ ...seriesItem(series.data, demo, active), poster: posterFor('series', id, demo) }} reload={series.reload} /></div>;
  return null;
}


