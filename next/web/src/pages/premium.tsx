import { useState, type ReactNode } from 'react';
import { Flame, LayoutGrid, List, PauseCircle, Search } from 'lucide-react';
import { api, type MovieSummary, type SeriesSummary } from '../api';
import { ErrorNote, Link, Loading, humanize, useAction, useLoad, useRoute, when } from '../ui';
import { AutopilotDial } from '../components/AutopilotDial';
import { EmberField } from '../components/EmberField';
import { ModeSelector, modeMeta } from '../components/ModeSelector';
import { Poster } from '../components/Poster';
import { Button, Panel, SectionTitle, Segmented, StatusBadge, StatusRune } from '../components/primitives';
import { useOperator } from '../layout/operator';
import { openSearch } from '../layout/Shell';
import type { PosterRecord } from '../layout/presentation';
import { MovieDrawer, QualityLabel } from './movies';
import { SeriesDrawer } from './series';

function moviePoster(m: MovieSummary, fixture: boolean): PosterRecord {
  const id = `movies/${m.tmdb_id}`;
  void fixture;
  return {
    id, title: m.title || `TMDB ${m.tmdb_id}`, year: m.year ? String(m.year) : undefined, kind: 'movie',
    poster: undefined,
    status: m.status, quality: m.quality ? m.quality + (m.quality_proof === 'advertised' ? ' (claimed)' : '') : undefined,
    note: 'Movie', monitored: m.monitored,
  };
}

function seriesPoster(s: SeriesSummary, fixture: boolean): PosterRecord {
  const id = `series/${s.tmdb_id}`;
  void fixture;
  return {
    id, title: s.title || `TMDB ${s.tmdb_id}`, kind: 'series',
    poster: undefined,
    status: !s.aired || !s.aired_available ? 'unobserved' : s.aired_available === s.aired ? 'available' : 'partial',
    note: `TV · ${s.aired_available}/${s.aired} aired episodes`, monitored: s.monitoring.mode !== 'none',
  };
}

export function ImageHeader({ title, description, art, children }: { title: string; description: ReactNode; art: 'vault' | 'expedition' | 'forgemaster' | 'forge'; children?: ReactNode }) {
  void art;
  return <section className="cf-hero cf-hero--band">
    <div className="cf-hero__art" aria-hidden="true" />
    <div className="cf-hero__veil" aria-hidden="true" />
    <div className="cf-hero__inner cf-library__heroinner">
      <div><h1 className="cf-display">{title}</h1><p className="cf-lede">{description}</p></div>
      {children}
    </div>
  </section>;
}

export function Dashboard() {
  const { automation, paused, mode, busy, pauseAvailable, togglePause, setMode, notices, health } = useOperator();
  const overview = useLoad(api.overview, [], 12000);
  const acquisitions = useLoad(api.acquisitions, [], 12000);
  const infrastructure = useLoad(api.infrastructure, [], 30000);
  const data = overview.data;
  const observed = infrastructure.data?.resources;
  const stats = data ? [
    ['Movies', Object.values(data.movies ?? {}).reduce((total, n) => total + (n ?? 0), 0), `${data.movies?.available ?? 0} available`],
    ['Series', data.series, 'In library'],
    ['Episodes', data.episodes.aired, `${data.episodes.available} confirmed available`],
    ['Scheduler', (data.queue?.queued ?? 0), `${data.queue?.leased ?? 0} leased`],
    ['Indexers', data.indexers_enabled, `of ${data.indexers_total} enabled`],
  ] : [];
  return <div className="cf-page cf-dash">
    <section className={`cf-hero cf-hero--dash${paused ? ' is-paused' : ''}`} aria-labelledby="dashboard-heading">
      <div className="cf-hero__art" aria-hidden="true" />
      <div className="cf-hero__veil" aria-hidden="true" />
      <EmberField density={30} paused={paused} />
      <div className="cf-hero__inner cf-dash__heroinner">
        <div className="cf-dash__greeting">
          <span className="cf-kicker"><Flame size={13} aria-hidden="true" /> Dashboard</span>
          <h1 id="dashboard-heading" className="cf-display">Your library.<br/><em>On autopilot.</em></h1>
          <p className="cf-lede">{paused ? 'New scheduler dispatch is paused. In-flight work may still finish.' :
            automation.error ? 'Automation status is unavailable.' : !mode ? 'Loading automation status…' :
            !automation.data?.automation ? `${modeMeta[mode].label} selected. The server automation loop is disabled.` : automation.data.explanation}</p>
          <div className="cf-dash__heroctl">
            {mode && <ModeSelector value={mode} onChange={setMode} paused={paused} disabled={busy || !!automation.error} />}
            <Button variant={paused ? 'molten' : 'ghost'} icon={<PauseCircle size={16} />} onClick={togglePause} aria-pressed={paused} disabled={busy || !pauseAvailable}>
              {paused ? 'Resume dispatch' : 'Pause dispatch'}
            </Button>
          </div>
        </div>
        {mode && !automation.error && <div className="cf-dash__dialwrap"><AutopilotDial mode={mode} paused={paused} size={220} /></div>}
      </div>
    </section>
    {overview.error ? <ErrorNote error={overview.error} retry={overview.reload} /> : !data ? <Loading what="library overview" /> :
      <section className="cf-ledger" aria-label="Library statistics">{stats.map(([label, value, hint]) =>
        <div className="cf-ledger__item" key={label}><span className="cf-ledger__label">{label}</span><span className="cf-ledger__value">{value}</span><span className="cf-ledger__delta">{hint}</span></div>)}</section>}
    {data?.open_incident && <p className="banner danger" role="alert">Storage incident: {data.open_incident.reason}. <Link to="/doctor">Review findings</Link></p>}
    {!!data?.interventions && <p className="banner warn"><Link to="/queue">{data.interventions} scheduler tasks need review</Link></p>}
    <div className="premium-dashboard-grid">
      <Panel className="premium-panel">
        <SectionTitle title="Acquisition activity" action={<Link to="/queue">View acquisition</Link>} />
        {acquisitions.error ? <ErrorNote error={acquisitions.error} retry={acquisitions.reload} /> : !acquisitions.data ? <Loading what="acquisitions" /> :
          acquisitions.data.length ? <ul className="list">{acquisitions.data.slice(0, 5).map((job) => <li key={`${job.media}:${job.id}`}>
            <Link to={`/${job.media === 'movie' ? 'movies' : 'series'}/${job.subject}`}>{job.media === 'movie' ? 'Movie' : 'TV'} {job.subject}{job.season ? ` · Season ${job.season}` : ''}</Link>
            <span>{humanize(job.state)}</span>
          </li>)}</ul> : <p>No acquisitions recorded yet.</p>}
      </Panel>
      <Panel className="premium-panel">
        <SectionTitle title="Infrastructure" action={<Link to="/infrastructure">View infrastructure</Link>} />
        {infrastructure.error ? <ErrorNote error={infrastructure.error} retry={infrastructure.reload} /> : !infrastructure.data ? <Loading what="infrastructure" /> :
          observed ? <p><StatusRune tone={observed.conditions.pressure > 0 ? 'warn' : 'ok'} label={['Normal pressure', 'Elevated pressure', 'Critical pressure'][observed.conditions.pressure] ?? 'Pressure unavailable'} /> {observed.data_disk_free_gib != null && `· ${observed.data_disk_free_gib} GiB free on the application volume`}</p> : <p>No resource observations recorded.</p>}
      </Panel>
      <Panel className="premium-panel">
        <SectionTitle title="Attention" action={<Link to="/doctor">Open Health</Link>} />
        {health.error ? <ErrorNote error={health.error} retry={health.reload} /> : health.data ?
          <p><StatusRune tone={health.data.active.some((i) => i.severity === 'critical') ? 'danger' : health.data.active.length ? 'warn' : 'ok'} label={health.data.active.length ? `${health.data.active.length} warnings need attention` : 'No active warnings'} />{health.data.acknowledged.length ? ` · ${health.data.acknowledged.length} acknowledged` : ''}</p> : <Loading what="health" />}
        {automation.error ? <ErrorNote error={automation.error} retry={automation.reload} /> : automation.data ?
          <p>{automation.data.progress.proposals} pending proposals{automation.data.last ? ` · Last decision ${when(automation.data.last.at)}` : ''}</p> : <Loading what="automation" />}
        {notices.data && <Link to="/activity/notifications">{notices.data.filter((notice) => !notice.read_at).length} unread notifications</Link>}
      </Panel>
      <Panel className="premium-panel">
        <SectionTitle title="Library trends" action={<Link to="/activity/reports">Reports</Link>} />
        <p>Recent additions and historical growth are not recorded across both libraries in this build.</p>
      </Panel>
    </div>
  </div>;
}

export function LibraryPage({ fixture }: { fixture: boolean }) {
  const movies = useLoad(api.movies);
  const series = useLoad(api.series);
  const goals = useLoad(api.goals);
  const { busy, run } = useAction();
  const { navigate } = useRoute();
  const [q, setQ] = useState('');
  const [type, setType] = useState<'all' | 'movie' | 'series'>('all');
  const [view, setView] = useState<'grid' | 'list'>('grid');
  const [filter, setFilter] = useState('all');
  const [sort, setSort] = useState('title');
  const [detail, setDetail] = useState<string>();
  const rawMovies = movies.data ?? [];
  const rawSeries = series.data ?? [];
  const all = [...rawMovies.map((m) => moviePoster(m, fixture)), ...rawSeries.map((s) => seriesPoster(s, fixture))];
  const rows = all.filter((t) => (type === 'all' || t.kind === type) &&
    (filter === 'all' || (filter === 'monitored' ? t.monitored : filter === t.status)) &&
    (t.title.toLowerCase().includes(q.trim().toLowerCase()) || t.id.split('/')[1] === q.trim()))
    .sort((a, b) => (sort === 'year' ? (Number(b.year) || 0) - (Number(a.year) || 0) : 0) ||
      (sort === 'reverse' ? b.title.localeCompare(a.title) : a.title.localeCompare(b.title)));
  const toggle = (id: string) => {
    const m = rawMovies.find((row) => id === `movies/${row.tmdb_id}`);
    if (m && !busy) void run(() => api.patchMovie(m.tmdb_id, { monitored: !m.monitored }).then(movies.reload), 'Monitoring saved');
  };
  return <div className="cf-page">
    <ImageHeader title="Library" art="vault" description={movies.data && series.data ? `${rawMovies.length} movies · ${rawSeries.length} series` : 'Manage your movies and television.'}>
      {goals.data && !goals.error && <div className="premium-goals"><span className="cf-kicker">Library goals</span><p>
        {goals.data.max_movies ? `${goals.data.max_movies} movies` : 'No movie cap'} · {goals.data.max_series ? `${goals.data.max_series} series` : 'No series cap'}
      </p><Link to="/discovery">Manage goals →</Link></div>}
    </ImageHeader>
    <div className="row subnav">
      <Link className="btn" to="/insights">Collections</Link>
      <Link className="btn" to="/calendar">Calendar</Link>
      <button type="button" className="btn" onClick={openSearch}><Search size={15} aria-hidden="true" /> Search titles and pages</button>
      <Link className="btn" to="/settings/migration">Review catalog adoption</Link>
      <Link className="btn primary" to="/add/movie">Add movie or series</Link>
    </div>
    <Panel className="premium-panel premium-library-toolbar">
      <Segmented label="Media type" value={type} onChange={setType} options={[{value:'all',label:'All'}, {value:'movie',label:'Movies'}, {value:'series',label:'TV'}]} />
      <label className="cf-input"><Search size={16} aria-hidden="true"/><input type="search" aria-label="Search library" placeholder="Title or TMDB ID" value={q} onChange={(e) => setQ(e.target.value)} /></label>
      <label>Filter <select className="input" value={filter} onChange={(e) => setFilter(e.target.value)}><option value="all">All statuses</option><option value="monitored">Monitored</option><option value="available">Available</option><option value="acquiring">Acquiring</option><option value="missing">Missing</option></select></label>
      <label>Sort <select className="input" value={sort} onChange={(e) => setSort(e.target.value)}><option value="title">Title A–Z</option><option value="reverse">Title Z–A</option><option value="year">Newest release year</option></select></label>
      <Segmented label="Library view" value={view} onChange={setView} options={[{value:'grid',label:'Grid',icon:<LayoutGrid size={14}/>}, {value:'list',label:'List',icon:<List size={14}/>}]} />
    </Panel>
    {movies.error && <ErrorNote error={movies.error} retry={movies.reload} />}
    {series.error && <ErrorNote error={series.error} retry={series.reload} />}
    {((!movies.data && !movies.error) || (!series.data && !series.error)) && <Loading what="library" />}
    {movies.data && series.data && !rows.length && <p className="empty">{all.length ? 'No titles match these filters.' : 'Your library is empty.'}</p>}
    {view === 'grid' ? <div className="cf-postergrid">{rows.map((t) => <Poster key={t.id} t={t} onOpen={setDetail} onToggleMonitor={t.kind === 'movie' && !busy ? toggle : undefined} />)}</div> :
      <Panel className="premium-panel"><ul className="list">{rows.map((t) => <li key={t.id}><button className="btn small" onClick={() => setDetail(t.id)}>{t.title}</button><span>{t.note}</span><StatusBadge status={t.status} />{t.quality && <QualityLabel quality={t.quality} />}</li>)}</ul></Panel>}
    {detail?.startsWith('movies/') && <MovieDrawer key={detail} id={Number(detail.split('/')[1])} fixture={fixture} onClose={() => setDetail(undefined)} onChanged={movies.reload} />}
    {detail?.startsWith('series/') && <SeriesDrawer key={detail} id={Number(detail.split('/')[1])} fixture={fixture} onClose={() => setDetail(undefined)} onChanged={series.reload} />}
    <p className="premium-library-footer"><button className="btn small" onClick={() => navigate('/movies')}>Manage movies</button> <button className="btn small" onClick={() => navigate('/series')}>Manage series</button></p>
  </div>;
}
