import { useEffect, useMemo, useState } from 'react';
import { api, type AcquisitionEntry, type MovieDetail } from '../api';
import { ErrorNote, Link, Loading, useAction, useLoad, useRoute } from '../ui';
import { Panel, SectionTitle, StatusRune, Tabs } from '../components/primitives';
import { CardArt } from '../components/TitleCard';
import { Crest } from '../components/Brand';
import { useOperator } from '../layout/operator';
import { activeKeys, isActive, jobWords, movieItem, seriesItem, type Item } from '../layout/library-model';

type Tab = 'downloads' | 'history' | 'problems';
const DONE = new Set(['published', 'media_server_notified', 'indexed', 'accessible', 'sampled_playable']);
const PROBLEM = new Set(['failed', 'requires_intervention']);

function Thumb({ item }: { item?: Item }) {
  return <span className="fg-thumb" aria-hidden="true">{item ? <CardArt title={item.title} year={item.year} poster={item.poster} /> : <Crest size={22} lit={false} />}</span>;
}

function useTitles() {
  const { status } = useOperator();
  const demo = status.fixture_acquisition;
  const movies = useLoad(api.movies, [], 20000);
  const series = useLoad(api.series, [], 20000);
  const jobs = useLoad(api.acquisitions, [], 6000);
  const active = useMemo(() => activeKeys(jobs.data), [jobs.data]);
  const byKey = useMemo(() => {
    const m = new Map<string, Item>();
    for (const x of movies.data ?? []) { const it = movieItem(x, demo, active); m.set(it.key, it); }
    for (const x of series.data ?? []) { const it = seriesItem(x, demo, active); m.set(it.key, it); }
    return m;
  }, [movies.data, series.data, demo, active]);
  return { movies, series, jobs, byKey };
}

function jobTitle(j: AcquisitionEntry, byKey: Map<string, Item>) {
  return byKey.get(`${j.media}/${j.subject}`)?.title ?? `${j.media === 'movie' ? 'Movie' : 'Series'} ${j.subject}`;
}

export function ActivityPage() {
  const { query, navigate } = useRoute();
  const { health, advanced } = useOperator();
  const initial = (['downloads', 'history', 'problems'] as const).find((t) => t === query.get('tab')) ?? 'downloads';
  const [tab, setTab] = useState<Tab>(initial);
  useEffect(() => { navigate(`/activity${tab === 'downloads' ? '' : `?tab=${tab}`}`, { replace: true }); }, [tab, navigate]);
  const t = useTitles();
  const jobs = t.jobs.data ?? [];
  const active = jobs.filter((j) => isActive(j.state));
  const problems = jobs.filter((j) => PROBLEM.has(j.state));
  const problemCount = problems.length + (health.data?.active.length ?? 0);

  return (
    <div className="fg-page fg-activity">
      <header className="fg-pagehead">
        <h1 className="cf-display cf-display--md">Activity</h1>
        <p className="cf-lede">What Cineforgarr is doing now, and what it did.</p>
      </header>
      <Tabs idBase="activity" label="Activity" value={tab} onChange={setTab} tabs={[
        { id: 'downloads', label: 'Downloads', count: active.length },
        { id: 'history', label: 'History' },
        { id: 'problems', label: 'Problems', count: problemCount },
      ]} />
      <div role="tabpanel" id={`activity-${tab}-panel`} aria-labelledby={`activity-${tab}-tab`} className="fg-tabpanel">
        {t.jobs.error && <ErrorNote error={t.jobs.error} retry={t.jobs.reload} />}
        {tab === 'downloads' && <Downloads jobs={jobs} byKey={t.byKey} loading={!t.jobs.data} />}
        {tab === 'history' && <History byKey={t.byKey} movieIds={(t.movies.data ?? []).map((m) => m.tmdb_id)} />}
        {tab === 'problems' && <Problems problems={problems} byKey={t.byKey} reload={t.jobs.reload} />}
      </div>
      <p className="fg-footlinks">
        <Link to="/activity/notifications">Notifications</Link>
        {advanced && <> · <Link to="/queue">Download queue</Link> · <Link to="/doctor">Health</Link> · <Link to="/activity/journal">Automation journal</Link></>}
      </p>
    </div>
  );
}

function Downloads({ jobs, byKey, loading }: { jobs: AcquisitionEntry[]; byKey: Map<string, Item>; loading: boolean }) {
  const active = jobs.filter((j) => isActive(j.state)).sort((a, b) => b.id - a.id);
  const done = jobs.filter((j) => DONE.has(j.state)).sort((a, b) => b.id - a.id).slice(0, 12);
  if (loading) return <Loading what="downloads" />;
  return (
    <>
      <Panel className="fg-panel" aria-labelledby="now-h">
        <SectionTitle id="now-h" title="In progress" />
        {active.length ? <ul className="fg-rows">{active.map((j) => {
          const it = byKey.get(`${j.media}/${j.subject}`);
          return <li key={`${j.media}${j.id}`} className="fg-row">
            <Thumb item={it} />
            <div className="fg-row__text">
              {it ? <Link to={it.href}><b>{it.title}</b></Link> : <b>{jobTitle(j, byKey)}</b>}
              <span>{j.season ? `Season ${j.season} · ` : ''}{jobWords(j.state)}</span>
              <small className="muted">Percent, speed and ETA are not reported for this job.</small>
            </div>
          </li>;
        })}</ul> : <p className="fg-empty">Nothing is downloading right now.</p>}
      </Panel>
      <Panel className="fg-panel" aria-labelledby="done-h">
        <SectionTitle id="done-h" title="Recently finished" />
        {done.length ? <ul className="fg-rows">{done.map((j) => {
          const it = byKey.get(`${j.media}/${j.subject}`);
          return <li key={`${j.media}${j.id}`} className="fg-row">
            <Thumb item={it} />
            <div className="fg-row__text">
              {it ? <Link to={it.href}><b>{it.title}</b></Link> : <b>{jobTitle(j, byKey)}</b>}
              <span>{j.season ? `Season ${j.season} · ` : ''}{j.covered ? `${j.covered} episode${j.covered === 1 ? '' : 's'} · ` : ''}{jobWords(j.state)}</span>
            </div>
            <StatusRune tone="ok" label="Done" />
          </li>;
        })}</ul> : <p className="fg-empty">Finished downloads appear here.</p>}
      </Panel>
    </>
  );
}

interface Moment { at: number; title: string; text: string; item?: Item; kind: 'library' | 'automation' | 'problem' }

const momentWords: Record<string, [string, Moment['kind']] | undefined> = {
  added: ['Added to the library', 'library'], searching: ['Searched for a release', 'library'], accepted: ['Download started', 'library'],
  published: ['Added to the library folder', 'library'], indexed: ['Found by the media server', 'library'], accessible: ['Ready to watch', 'library'],
  sampled_playable: ['Checked playable', 'library'], failed: ['Download failed', 'problem'], requires_intervention: ['Needs review', 'problem'], removed: ['Removed from the library', 'library'],
  imported: ['Added to your library', 'library'], materialized: ['Download finished', 'library'], edited: ['Settings changed', 'library'],
};

function dayLabel(ms: number) {
  const d = new Date(ms); const today = new Date();
  const diff = Math.round((new Date(today.toDateString()).getTime() - new Date(d.toDateString()).getTime()) / 86400000);
  return diff === 0 ? 'Today' : diff === 1 ? 'Yesterday' : d.toLocaleDateString(undefined, { weekday: 'long', day: 'numeric', month: 'long' });
}

/** Builds a readable history from each movie's record and the automation
 * journal. There is no single history endpoint yet (see the frontend API
 * notes), so this reads at most 60 movie records, six at a time. */
function History({ byKey, movieIds }: { byKey: Map<string, Item>; movieIds: number[] }) {
  const [filter, setFilter] = useState<'all' | Moment['kind']>('all');
  const ids = movieIds.slice(0, 60).join(',');
  const details = useLoad(async () => {
    const list = ids ? ids.split(',').map(Number) : [];
    const out: MovieDetail[] = [];
    for (let i = 0; i < list.length; i += 6) out.push(...(await Promise.all(list.slice(i, i + 6).map((id) => api.movie(id).catch(() => undefined)))).filter((x): x is MovieDetail => !!x));
    return out;
  }, [ids]);
  const journal = useLoad(() => api.autopilotJournal(60), []);
  const moments = useMemo(() => {
    const out: Moment[] = [];
    for (const m of details.data ?? []) {
      const item = byKey.get(`movie/${m.tmdb_id}`);
      for (const h of m.history) {
        const w = momentWords[h.kind];
        if (w) out.push({ at: h.at, title: m.title, text: w[0], item, kind: w[1] });
      }
    }
    for (const tick of journal.data ?? []) {
      // Skip passes that changed nothing ("queued 0 new searches, kept 11").
      for (const a of tick.actions.filter((x) => x.applied && !/^queued 0 new searches, kept \d+$/.test(x.summary))) out.push({ at: tick.until || tick.at, title: 'Automation', text: a.summary, kind: 'automation' });
    }
    return out.sort((a, b) => b.at - a.at);
  }, [details.data, journal.data, byKey]);
  const shown = moments.filter((m) => filter === 'all' || m.kind === filter).slice(0, 120);
  const days = new Map<string, Moment[]>();
  for (const m of shown) days.set(dayLabel(m.at), [...(days.get(dayLabel(m.at)) ?? []), m]);
  if (details.error) return <ErrorNote error={details.error} retry={details.reload} />;
  if (!details.data) return <Loading what="history" />;
  return (
    <>
      <div className="fg-chips" role="group" aria-label="Show">
        {([['all', 'Everything'], ['library', 'Library'], ['automation', 'Automation'], ['problem', 'Problems']] as const).map(([v, l]) =>
          <button key={v} type="button" className={`fg-chip${filter === v ? ' is-on' : ''}`} aria-pressed={filter === v} onClick={() => setFilter(v)}>{l}</button>)}
      </div>
      {!shown.length ? <p className="fg-empty">Nothing recorded yet.</p> : [...days.entries()].map(([day, list]) => (
        <section key={day} className="fg-day" aria-label={day}>
          <h2 className="fg-day__label">{day}</h2>
          <ul className="fg-rows">{list.map((m, i) => (
            <li key={i} className={`fg-row fg-row--${m.kind}`}>
              {m.kind === 'automation' ? <span className="fg-thumb fg-thumb--glyph" aria-hidden="true"><Crest size={22} /></span> : <Thumb item={m.item} />}
              <div className="fg-row__text">
                {m.item ? <Link to={m.item.href}><b>{m.title}</b></Link> : <b>{m.title}</b>}
                <span>{m.text}</span>
              </div>
              <time className="fg-row__time">{new Date(m.at).toLocaleTimeString(undefined, { hour: 'numeric', minute: '2-digit' })}</time>
            </li>
          ))}</ul>
        </section>
      ))}
    </>
  );
}

function Problems({ problems, byKey, reload }: { problems: AcquisitionEntry[]; byKey: Map<string, Item>; reload: () => void }) {
  const { health, status, advanced } = useOperator();
  const { busy, run } = useAction();
  const issues = health.data?.active ?? [];
  return (
    <>
      <Panel className="fg-panel" aria-labelledby="dl-problems">
        <SectionTitle id="dl-problems" title="Downloads that need you" />
        {problems.length ? <ul className="fg-rows">{problems.map((j) => {
          const it = byKey.get(`${j.media}/${j.subject}`);
          return <li key={`${j.media}${j.id}`} className="fg-row">
            <Thumb item={it} />
            <div className="fg-row__text">
              <b>{jobTitle(j, byKey)}</b>
              <span>{jobWords(j.state)}{j.failure ? `: ${j.failure.replaceAll('_', ' ')}` : ''}</span>
            </div>
            <div className="row">
              {status.fixture_acquisition && j.media === 'movie' && j.state === 'failed' && <button type="button" className="cf-btn cf-btn--gilt cf-btn--sm" disabled={busy} onClick={() => run(() => api.rerequestMovie(j.subject).then(reload), 'Trying again')}><span className="cf-btn__label">Try again</span></button>}
              {it && <Link to={it.href} className="cf-btn cf-btn--iron cf-btn--sm"><span className="cf-btn__label">Open</span></Link>}
            </div>
          </li>;
        })}</ul> : <p className="fg-empty">No failed downloads.</p>}
      </Panel>
      <Panel className="fg-panel" aria-labelledby="sys-problems">
        <SectionTitle id="sys-problems" title="System warnings" />
        {health.error ? <ErrorNote error={health.error} retry={health.reload} /> : !health.data ? <Loading what="warnings" /> : issues.length ? (
          <ul className="fg-rows">{issues.map((i) => (
            <li key={i.key} className="fg-row">
              <span className={`fg-thumb fg-thumb--glyph fg-thumb--${i.severity === 'critical' ? 'danger' : 'warn'}`} aria-hidden="true">!</span>
              <div className="fg-row__text"><b>{i.title}</b>{i.detail && <span>{i.detail}</span>}</div>
              {advanced && <Link to="/doctor" className="cf-btn cf-btn--iron cf-btn--sm"><span className="cf-btn__label">Details</span></Link>}
            </li>
          ))}</ul>
        ) : <p className="fg-empty">No warnings. Everything is running normally.</p>}
      </Panel>
    </>
  );
}
