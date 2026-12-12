import { useMemo } from 'react';
import { ArrowRight, Flame } from 'lucide-react';
import { api, type AcquisitionEntry, type CalendarEntry } from '../api';
import { ErrorNote, Link, Loading, useLoad, useRoute } from '../ui';
import { AutopilotDial } from '../components/AutopilotDial';
import { EmberField } from '../components/EmberField';
import { Crest } from '../components/Brand';
import { modeMeta } from '../components/ModeSelector';
import { Panel, SectionTitle } from '../components/primitives';
import { CardArt, TitleCard } from '../components/TitleCard';
import { useOperator } from '../layout/operator';
import { activeKeys, isActive, jobWords, movieItem, seriesItem, shortDate, type Item } from '../layout/library-model';
import { posterFor } from '../layout/artwork';

function greeting() {
  const h = new Date().getHours();
  return h < 5 ? 'Good night' : h < 12 ? 'Good morning' : h < 18 ? 'Good afternoon' : 'Good evening';
}

const modeLine: Record<string, string> = {
  manual: 'Manual: nothing starts on its own. Searches you start still run.',
  shadow: 'Shadow: Cineforgarr decides what it would do, but does not act.',
  assisted: 'Assisted: titles you add are found and downloaded for you. Suggestions wait for your OK.',
  autopilot: 'Autopilot: titles you add are found for you, and suggestions are added within your limits.',
};

function isoDay(offset: number) {
  const d = new Date();
  d.setDate(d.getDate() + offset);
  return d.toISOString().slice(0, 10);
}

/** Titles for acquisition rows, from the library lists. */
function titleIndex(items: Item[]) {
  const out = new Map<string, Item>();
  for (const it of items) out.set(it.key, it);
  return out;
}

function Thumb({ item }: { item?: Item }) {
  return <span className="fg-thumb" aria-hidden="true">{item ? <CardArt title={item.title} year={item.year} poster={item.poster} /> : <Crest size={22} lit={false} />}</span>;
}

export function HomePage() {
  const { status, automation, mode, paused, health, pendingApprovals } = useOperator();
  const { navigate } = useRoute();
  const demo = status.fixture_acquisition;
  const movies = useLoad(api.movies, [], 15000);
  const series = useLoad(api.series, [], 15000);
  const jobs = useLoad(api.acquisitions, [], 8000);
  const calendar = useLoad(() => api.calendar(isoDay(0), isoDay(30)), [], 60000);

  const active = useMemo(() => activeKeys(jobs.data), [jobs.data]);
  const items = useMemo(() => [
    ...(movies.data ?? []).map((m) => movieItem(m, demo, active)),
    ...(series.data ?? []).map((s) => seriesItem(s, demo, active)),
  ], [movies.data, series.data, demo, active]);
  const byKey = useMemo(() => titleIndex(items), [items]);

  const proposals = pendingApprovals ?? 0;
  const problems = health.data?.active ?? [];
  const failed = (jobs.data ?? []).filter((j) => j.state === 'failed' || j.state === 'requires_intervention');
  const missing = items.filter((i) => i.monitored && (i.plain === 'missing' || i.plain === 'partial'));
  const downloading = (jobs.data ?? []).filter((j) => isActive(j.state));
  const recent = recentlyAdded(jobs.data ?? [], byKey, items);
  const upcoming = (calendar.data?.entries ?? []).filter((e) => e.date >= isoDay(0) && e.status !== 'available').slice(0, 6);
  const loading = !movies.data && !movies.error;
  const ready = items.filter((i) => i.plain === 'ready').length;

  return (
    <div className="cf-page fg-page fg-home">
      <section className={`cf-hero cf-hero--dash fg-hero fg-hero--home${paused ? ' is-paused' : ''}`} aria-labelledby="home-heading">
        <div className="cf-hero__art" aria-hidden="true" />
        <div className="cf-hero__veil" aria-hidden="true" />
        <EmberField density={24} paused={paused} />
        <div className="cf-hero__inner fg-hero__inner">
          <div className="fg-hero__text">
            <span className="cf-kicker"><Flame size={13} aria-hidden="true" /> Cineforgarr</span>
            <h1 id="home-heading" className="cf-display">{greeting()}.</h1>
            <p className="cf-lede">{paused ? 'Paused: new searches and downloads are on hold. Anything already running finishes.' :
              automation.error ? 'The automation status is unavailable right now.' : mode ? modeLine[mode] : 'Loading…'}</p>
            {movies.data && series.data && <nav className="fg-home-stats" aria-label="Library at a glance">
              <Link to="/library"><strong>{items.length}</strong><span>Titles</span></Link>
              <Link to="/library?status=ready"><strong>{ready}</strong><span>Ready</span></Link>
              <Link to="/activity"><strong>{downloading.length}</strong><span>Downloading</span></Link>
              <Link to="/library?status=missing"><strong>{missing.length}</strong><span>Missing</span></Link>
            </nav>}
            <div className="row fg-hero__actions">
              <Link to="/add" className="cf-btn cf-btn--gilt cf-btn--md"><span className="cf-btn__label">Add a title</span></Link>
              <Link to="/library" className="cf-btn cf-btn--ghost cf-btn--md"><span className="cf-btn__label">Open library</span></Link>
            </div>
          </div>
          {mode && !automation.error && (
            <Link to="/autopilot" className="fg-hero__dial" aria-label={`Operating mode ${paused ? 'paused' : modeMeta[mode].label}. Open Autopilot`}>
              <AutopilotDial mode={mode} paused={paused} size={168} />
            </Link>
          )}
        </div>
      </section>

      {movies.error && <ErrorNote error={movies.error} retry={movies.reload} />}
      {series.error && <ErrorNote error={series.error} retry={series.reload} />}

      <div className="fg-home__grid">
        <Panel className="fg-panel" aria-labelledby="needs-you">
          <SectionTitle id="needs-you" title="Needs you" />
          {loading ? <Loading what="your library" /> : (
            <ul className="fg-rows">
              {proposals > 0 && <li className="fg-row">
                <span className="fg-thumb fg-thumb--glyph" aria-hidden="true"><Crest size={24} /></span>
                <div className="fg-row__text"><b>{proposals} suggestion{proposals === 1 ? ' is' : 's are'} waiting for your OK</b><span>From your lists and rules.</span></div>
                <Link to="/autopilot#approvals" className="cf-btn cf-btn--gilt cf-btn--sm"><span className="cf-btn__label">Review</span></Link>
              </li>}
              {missing.slice(0, 4).map((it) => <li className="fg-row" key={it.key}>
                <Thumb item={it} />
                <div className="fg-row__text"><b>{it.title}</b><span>{it.plain === 'partial' ? `${it.detail}. Cineforgarr keeps looking for the rest.` : 'Not found yet. Cineforgarr keeps looking.'}</span></div>
                <Link to={it.href} className="cf-btn cf-btn--iron cf-btn--sm"><span className="cf-btn__label">Open</span></Link>
              </li>)}
              {missing.length > 4 && <li className="fg-row fg-row--more"><Link to="/library?status=missing">See all {missing.length} missing titles <ArrowRight size={14} aria-hidden="true" /></Link></li>}
              {failed.slice(0, 2).map((j) => {
                const it = byKey.get(`${j.media}/${j.subject}`);
                return <li className="fg-row" key={`f${j.media}${j.id}`}>
                  <Thumb item={it} />
                  <div className="fg-row__text"><b>{it?.title ?? `${j.media === 'movie' ? 'Movie' : 'Series'} ${j.subject}`}</b><span>{jobWords(j.state)}{j.failure ? `: ${j.failure}` : ''}</span></div>
                  <Link to="/activity?tab=problems" className="cf-btn cf-btn--iron cf-btn--sm"><span className="cf-btn__label">Details</span></Link>
                </li>;
              })}
              {problems.length > 0 && <li className="fg-row">
                <span className="fg-thumb fg-thumb--glyph fg-thumb--warn" aria-hidden="true">!</span>
                <div className="fg-row__text"><b>{problems.length} system warning{problems.length === 1 ? '' : 's'}</b><span>{problems[0].title ?? 'Something needs a look.'}</span></div>
                <Link to="/activity?tab=problems" className="cf-btn cf-btn--iron cf-btn--sm"><span className="cf-btn__label">Review</span></Link>
              </li>}
              {!proposals && !missing.length && !failed.length && !problems.length && <li className="fg-calm"><Crest size={30} /><span>All caught up. Nothing needs you right now.</span></li>}
            </ul>
          )}
        </Panel>

        <Panel className="fg-panel" aria-labelledby="downloading">
          <SectionTitle id="downloading" title="Downloading now" action={<Link to="/activity">All activity</Link>} />
          {jobs.error ? <ErrorNote error={jobs.error} retry={jobs.reload} /> : !jobs.data ? <Loading what="downloads" /> : downloading.length ? (
            <ul className="fg-rows">{downloading.slice(0, 5).map((j) => <DownloadRow key={`${j.media}${j.id}`} job={j} item={byKey.get(`${j.media}/${j.subject}`)} />)}</ul>
          ) : <p className="fg-empty">Nothing is downloading.</p>}
        </Panel>
      </div>

      <section aria-labelledby="recent" className="fg-shelf">
        <SectionTitle id="recent" title="Recently added" action={<Link to="/library">Library</Link>} />
        {loading ? <Loading what="titles" /> : recent.length ? (
          <div className="fg-rail" role="list">{recent.map((it) => <div role="listitem" key={it.key}><TitleCard item={it} size="sm" onOpen={(i) => navigate(i.href)} /></div>)}</div>
        ) : <p className="fg-empty">Titles you add appear here once they are ready.</p>}
      </section>

      <Panel className="fg-panel" aria-labelledby="coming-up">
        <SectionTitle id="coming-up" title="Coming up" action={<Link to="/calendar">Calendar</Link>} />
        {calendar.error ? <ErrorNote error={calendar.error} retry={calendar.reload} /> : !calendar.data ? <Loading what="upcoming releases" /> : upcoming.length ? (
          <ul className="fg-agenda">{upcoming.map((e) => <Upcoming key={`${e.media}${e.tmdb_id}${e.season ?? ''}${e.episode ?? ''}`} e={e} demo={demo} />)}</ul>
        ) : <p className="fg-empty">Nothing scheduled in the next 30 days.</p>}
      </Panel>
    </div>
  );
}

function recentlyAdded(jobs: AcquisitionEntry[], byKey: Map<string, Item>, items: Item[]) {
  const seen = new Set<string>();
  const out: Item[] = [];
  for (const j of [...jobs].sort((a, b) => b.id - a.id)) {
    const key = `${j.media}/${j.subject}`;
    const it = byKey.get(key);
    if (!it || seen.has(key) || (it.plain !== 'ready' && it.plain !== 'partial')) continue;
    seen.add(key);
    out.push(it);
    if (out.length >= 12) break;
  }
  return out.length ? out : items.filter((i) => i.plain === 'ready').slice(0, 12);
}

function DownloadRow({ job, item }: { job: AcquisitionEntry; item?: Item }) {
  return (
    <li className="fg-row">
      <Thumb item={item} />
      <div className="fg-row__text">
        {item ? <Link to={item.href}><b>{item.title}</b></Link> : <b>{job.media === 'movie' ? 'Movie' : 'Series'} {job.subject}</b>}
        <span>{job.season ? `Season ${job.season} · ` : ''}{jobWords(job.state)}</span>
      </div>
    </li>
  );
}

function Upcoming({ e, demo }: { e: CalendarEntry; demo: boolean }) {
  const poster = posterFor(e.media === 'movie' ? 'movie' : 'series', e.tmdb_id, demo);
  const to = e.media === 'movie' ? `/movies/${e.tmdb_id}` : `/series/${e.tmdb_id}`;
  return (
    <li>
      <Link to={to} className="fg-agenda__item">
        <span className="fg-agenda__date"><b>{new Date(e.date + 'T12:00:00').getDate()}</b><span>{new Date(e.date + 'T12:00:00').toLocaleDateString(undefined, { month: 'short' })}</span></span>
        <span className="fg-thumb" aria-hidden="true"><CardArt title={e.title} poster={poster} /></span>
        <span className="fg-agenda__text"><b>{e.title}</b><span>{e.media === 'movie' ? `Movie · out ${shortDate(e.date)}` : `S${e.season} E${e.episode}${e.episode_title ? ` · ${e.episode_title}` : ''}`}</span></span>
      </Link>
    </li>
  );
}
