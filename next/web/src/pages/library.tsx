import { useEffect, useMemo, useState } from 'react';
import { CheckSquare, LayoutGrid, List, Plus, Search, X } from 'lucide-react';
import { api } from '../api';
import { ErrorNote, Link, Loading, useAction, useLoad, useRoute } from '../ui';
import { Dialog } from '../components/Dialog';
import { Segmented, Tag } from '../components/primitives';
import { TitleCard } from '../components/TitleCard';
import { useOperator } from '../layout/operator';
import { activeKeys, movieItem, plainLabel, seriesItem, type Item, type Plain } from '../layout/library-model';

type Kind = 'all' | 'movie' | 'series';
type Filter = 'all' | 'ready' | 'downloading' | 'missing' | 'upcoming' | 'unmonitored';
type Sort = 'title' | 'title-desc' | 'newest' | 'oldest' | 'status';

const filters: { value: Filter; label: string; match: (p: Plain) => boolean }[] = [
  { value: 'all', label: 'All', match: () => true },
  { value: 'ready', label: 'Ready', match: (p) => p === 'ready' },
  { value: 'downloading', label: 'Downloading', match: (p) => p === 'downloading' },
  { value: 'missing', label: 'Missing', match: (p) => p === 'missing' || p === 'partial' },
  { value: 'upcoming', label: 'Coming soon', match: (p) => p === 'upcoming' },
  { value: 'unmonitored', label: 'Not monitored', match: (p) => p === 'unmonitored' },
];

const statusOrder: Record<Plain, number> = { missing: 0, partial: 1, downloading: 2, upcoming: 3, ready: 4, unmonitored: 5 };

function pick<T extends string>(value: string | null, allowed: readonly T[], fallback: T): T {
  return allowed.includes(value as T) ? (value as T) : fallback;
}

export function LibraryPage() {
  const { status, advanced } = useOperator();
  const { query, navigate } = useRoute();
  const demo = status.fixture_acquisition;
  const movies = useLoad(api.movies, [], 20000);
  const series = useLoad(api.series, [], 20000);
  const jobs = useLoad(api.acquisitions, [], 10000);
  const [kind, setKind] = useState<Kind>(pick(query.get('type'), ['all', 'movie', 'series'] as const, 'all'));
  const [filter, setFilter] = useState<Filter>(pick(query.get('status'), filters.map((f) => f.value), 'all'));
  const [sort, setSort] = useState<Sort>('title');
  const [q, setQ] = useState(query.get('q') ?? '');
  const [view, setView] = useState<'grid' | 'table'>('grid');
  const [selecting, setSelecting] = useState(false);
  const [picked, setPicked] = useState<Set<string>>(new Set());

  // Keep the address in step so Back and shared links restore the view.
  useEffect(() => {
    const p = new URLSearchParams();
    if (kind !== 'all') p.set('type', kind);
    if (filter !== 'all') p.set('status', filter);
    if (q.trim()) p.set('q', q.trim());
    const s = p.toString();
    navigate(`/library${s ? '?' + s : ''}`, { replace: true });
  }, [kind, filter, q, navigate]);
  useEffect(() => { if (!advanced) setView('grid'); }, [advanced]);

  const active = useMemo(() => activeKeys(jobs.data), [jobs.data]);
  const all = useMemo(() => [
    ...(movies.data ?? []).map((m) => movieItem(m, demo, active)),
    ...(series.data ?? []).map((s) => seriesItem(s, demo, active)),
  ], [movies.data, series.data, demo, active]);
  const ofKind = all.filter((i) => kind === 'all' || i.kind === kind);
  const needle = q.trim().toLowerCase();
  const rule = filters.find((f) => f.value === filter)!;
  const rows = ofKind
    .filter((i) => rule.match(i.plain) && (!needle || i.title.toLowerCase().includes(needle) || String(i.id) === needle))
    .sort((a, b) => {
      switch (sort) {
        case 'title-desc': return b.title.localeCompare(a.title);
        case 'newest': return (b.year ?? 0) - (a.year ?? 0) || a.title.localeCompare(b.title);
        case 'oldest': return (a.year ?? 9999) - (b.year ?? 9999) || a.title.localeCompare(b.title);
        case 'status': return statusOrder[a.plain] - statusOrder[b.plain] || a.title.localeCompare(b.title);
        default: return a.title.localeCompare(b.title);
      }
    });
  const counts = Object.fromEntries(filters.map((f) => [f.value, ofKind.filter((i) => f.match(i.plain)).length]));
  const reload = () => { movies.reload(); series.reload(); jobs.reload(); };
  const toggle = (it: Item) => setPicked((prev) => {
    const next = new Set(prev);
    if (next.has(it.key)) next.delete(it.key); else next.add(it.key);
    return next;
  });
  const stopSelecting = () => { setSelecting(false); setPicked(new Set()); };
  const loading = (!movies.data && !movies.error) || (!series.data && !series.error);
  const nMovies = movies.data?.length ?? 0;
  const nSeries = series.data?.length ?? 0;

  return (
    <div className={`fg-page fg-library${selecting ? ' is-selecting' : ''}`}>
      <section className="cf-hero cf-hero--band fg-band" aria-labelledby="library-heading">
        <div className="cf-hero__art" aria-hidden="true" />
        <div className="cf-hero__veil" aria-hidden="true" />
        <div className="cf-hero__inner fg-band__inner">
          <div>
            <h1 id="library-heading" className="cf-display">Library</h1>
            <p className="cf-lede">{loading ? 'Loading your library…' : `${nMovies} movie${nMovies === 1 ? '' : 's'} · ${nSeries} series`}</p>
          </div>
          <div className="row fg-band__actions">
            <button type="button" className={`cf-btn cf-btn--${selecting ? 'gilt' : 'iron'} cf-btn--md`} aria-pressed={selecting} onClick={() => (selecting ? stopSelecting() : setSelecting(true))}>
              <span className="cf-btn__icon" aria-hidden="true">{selecting ? <X size={16} /> : <CheckSquare size={16} />}</span><span className="cf-btn__label">{selecting ? 'Done' : 'Select'}</span>
            </button>
            <Link to="/add" className="cf-btn cf-btn--gilt cf-btn--md"><span className="cf-btn__icon" aria-hidden="true"><Plus size={16} /></span><span className="cf-btn__label">Add</span></Link>
          </div>
        </div>
      </section>

      <div className="fg-toolbar" role="search">
        <Segmented label="Show" value={kind} onChange={(v) => { setKind(v); setPicked(new Set()); }} options={[{ value: 'all', label: 'All' }, { value: 'movie', label: 'Movies' }, { value: 'series', label: 'TV' }]} />
        <label className="cf-input fg-toolbar__search">
          <Search size={17} aria-hidden="true" />
          <input type="search" aria-label="Search your library" placeholder="Search your library" value={q} onChange={(e) => setQ(e.target.value)} />
        </label>
        <label className="fg-select"><span>Sort</span>
          <select value={sort} onChange={(e) => setSort(e.target.value as Sort)} aria-label="Sort">
            <option value="title">Title A–Z</option>
            <option value="title-desc">Title Z–A</option>
            <option value="newest">Newest first</option>
            <option value="oldest">Oldest first</option>
            <option value="status">Needs attention first</option>
          </select>
        </label>
        {advanced && <Segmented label="View" value={view} onChange={setView} options={[{ value: 'grid', label: 'Posters', icon: <LayoutGrid size={14} /> }, { value: 'table', label: 'Table', icon: <List size={14} /> }]} />}
      </div>
      <div className="fg-chips" role="group" aria-label="Filter by status">
        {filters.map((f) => (
          <button key={f.value} type="button" className={`fg-chip${filter === f.value ? ' is-on' : ''}`} aria-pressed={filter === f.value} onClick={() => setFilter(f.value)}>
            {f.label}<span className="fg-chip__n">{counts[f.value]}</span>
          </button>
        ))}
      </div>

      {movies.error && <ErrorNote error={movies.error} retry={movies.reload} />}
      {series.error && <ErrorNote error={series.error} retry={series.reload} />}
      {loading ? <Loading what="library" /> : !all.length ? (
        <div className="fg-emptystate"><p>Your library is empty.</p><Link to="/add" className="cf-btn cf-btn--gilt cf-btn--md"><span className="cf-btn__label">Add your first title</span></Link></div>
      ) : !rows.length ? (
        <div className="fg-emptystate"><p>No titles match.</p><button type="button" className="cf-btn cf-btn--iron cf-btn--md" onClick={() => { setFilter('all'); setQ(''); }}><span className="cf-btn__label">Clear filters</span></button></div>
      ) : view === 'grid' ? (
        <div className="cf-postergrid fg-grid">{rows.map((it) => <TitleCard key={it.key} item={it} onOpen={(i) => navigate(i.href)} selecting={selecting} selected={picked.has(it.key)} onToggle={toggle} />)}</div>
      ) : (
        <LibraryTable rows={rows} selecting={selecting} picked={picked} toggle={toggle} />
      )}

      {selecting && <BulkBar rows={rows} all={all} picked={picked} setPicked={setPicked} onDone={() => { reload(); }} onClose={stopSelecting} />}
    </div>
  );
}

function LibraryTable({ rows, selecting, picked, toggle }: { rows: Item[]; selecting: boolean; picked: Set<string>; toggle: (i: Item) => void }) {
  return (
    <div className="cf-tablewrap fg-tablewrap">
      <table className="cf-table">
        <thead><tr>{selecting && <th><span className="sr-only">Selected</span></th>}<th>Title</th><th>Type</th><th>Status</th><th>Quality</th><th>Profile</th><th>Storage</th></tr></thead>
        <tbody>{rows.map((it) => (
          <tr key={it.key}>
            {selecting && <td><input type="checkbox" className="fg-check" aria-label={`Select ${it.title}`} checked={picked.has(it.key)} onChange={() => toggle(it)} /></td>}
            <td><Link to={it.href}><b>{it.title}</b></Link>{it.year ? <small> · {it.year}</small> : null}</td>
            <td>{it.kind === 'movie' ? 'Movie' : 'Series'}</td>
            <td>{plainLabel[it.plain]}{it.detail ? <small> · {it.detail}</small> : null}</td>
            <td>{it.quality ?? '—'}</td>
            <td><code>{it.profile}</code></td>
            <td><code>{it.root}</code></td>
          </tr>
        ))}</tbody>
      </table>
    </div>
  );
}

function BulkBar({ rows, all, picked, setPicked, onDone, onClose }: {
  rows: Item[]; all: Item[]; picked: Set<string>; setPicked: (s: Set<string>) => void; onDone: () => void; onClose: () => void;
}) {
  const { busy, run } = useAction();
  const [dialog, setDialog] = useState<'quality' | 'remove'>();
  const chosen = all.filter((i) => picked.has(i.key));
  const movieIds = chosen.filter((i) => i.kind === 'movie').map((i) => i.id);
  const seriesIds = chosen.filter((i) => i.kind === 'series').map((i) => i.id);
  const n = chosen.length;
  const allVisible = rows.length > 0 && rows.every((r) => picked.has(r.key));

  const setMonitored = (on: boolean) => run(async () => {
    if (movieIds.length) await api.updateMovies(movieIds, { monitored: on });
    for (const id of seriesIds) await api.setMonitoring(id, { mode: on ? 'all' : 'none', include_specials: false });
    onDone();
  }, `${on ? 'Monitoring' : 'Stopped monitoring'} ${n} title${n === 1 ? '' : 's'}`);

  return (
    <>
      <div className="fg-bulkbar" role="region" aria-label="Selected titles">
        <span className="fg-bulkbar__count" aria-live="polite"><b>{n}</b> selected</span>
        <button type="button" className="fg-linkbtn" onClick={() => setPicked(allVisible ? new Set() : new Set(rows.map((r) => r.key)))}>{allVisible ? 'Clear' : `Select all ${rows.length}`}</button>
        <span className="fg-bulkbar__spacer" />
        <button type="button" className="cf-btn cf-btn--iron cf-btn--sm" disabled={!n || busy} onClick={() => setMonitored(true)}><span className="cf-btn__label">Monitor</span></button>
        <button type="button" className="cf-btn cf-btn--iron cf-btn--sm" disabled={!n || busy} onClick={() => setMonitored(false)}><span className="cf-btn__label">Stop monitoring</span></button>
        <button type="button" className="cf-btn cf-btn--iron cf-btn--sm" disabled={!movieIds.length || busy} onClick={() => setDialog('quality')} title={seriesIds.length && !movieIds.length ? 'Quality for series is set on each series' : undefined}><span className="cf-btn__label">Change quality</span></button>
        <button type="button" className="cf-btn cf-btn--danger cf-btn--sm" disabled={!movieIds.length || busy} onClick={() => setDialog('remove')}><span className="cf-btn__label">Remove…</span></button>
        <button type="button" className="fg-iconbtn cf-iconbtn" aria-label="Stop selecting" onClick={onClose}><X size={18} /></button>
      </div>
      {dialog === 'quality' && <QualityDialog ids={movieIds} skipped={seriesIds.length} onClose={() => setDialog(undefined)} onSaved={() => { setDialog(undefined); onDone(); }} />}
      {dialog === 'remove' && <RemoveDialog ids={movieIds} titles={chosen.filter((i) => i.kind === 'movie').map((i) => i.title)} skipped={seriesIds.length}
        onClose={() => setDialog(undefined)} onDone={() => { setDialog(undefined); setPicked(new Set()); onDone(); }} />}
    </>
  );
}

function QualityDialog({ ids, skipped, onClose, onSaved }: { ids: number[]; skipped: number; onClose: () => void; onSaved: () => void }) {
  const profiles = useLoad(api.profiles);
  const [value, setValue] = useState('');
  const { busy, run } = useAction();
  useEffect(() => { if (profiles.data?.length && !value) setValue(profiles.data[0].key); }, [profiles.data, value]);
  return (
    <Dialog open onClose={onClose} title={`Change quality for ${ids.length} movie${ids.length === 1 ? '' : 's'}`}>
      <div className="stack">
        {profiles.error ? <ErrorNote error={profiles.error} retry={profiles.reload} /> : !profiles.data ? <Loading what="quality profiles" /> : (
          <div className="fg-options" role="radiogroup" aria-label="Quality">
            {profiles.data.map((p) => (
              <label key={p.key} className={`fg-option${value === p.key ? ' is-on' : ''}`}>
                <input type="radio" name="bulk-quality" value={p.key} checked={value === p.key} onChange={() => setValue(p.key)} />
                <span><b>{p.label}</b><small>{p.selection.quality_fallback.join(', ')}{p.allow_upgrades ? ' · upgrades allowed' : ''}</small></span>
              </label>
            ))}
          </div>
        )}
        {skipped > 0 && <p className="muted no-margin">{skipped} selected series keep their own quality; change it on each series.</p>}
        <p className="muted no-margin">Files you already have are kept. New searches use the new quality.</p>
        <div className="row">
          <button type="button" className="btn primary" disabled={!value || busy} onClick={() => run(() => api.updateMovies(ids, { profile: value }).then(onSaved), 'Quality changed')}>Change quality</button>
          <button type="button" className="btn" onClick={onClose}>Cancel</button>
        </div>
      </div>
    </Dialog>
  );
}

function RemoveDialog({ ids, titles, skipped, onClose, onDone }: { ids: number[]; titles: string[]; skipped: number; onClose: () => void; onDone: () => void }) {
  const { busy, run } = useAction();
  return (
    <Dialog open onClose={onClose} title={`Remove ${ids.length} movie${ids.length === 1 ? '' : 's'} from the library?`}>
      <div className="stack">
        <p className="no-margin">Cineforgarr stops tracking {ids.length === 1 ? 'this movie' : 'these movies'}. Files are not deleted, but a removed movie can't be added again yet.</p>
        <ul className="fg-namelist">{titles.slice(0, 8).map((t) => <li key={t}>{t}</li>)}{titles.length > 8 && <li>and {titles.length - 8} more</li>}</ul>
        {skipped > 0 && <p className="muted no-margin"><Tag>Series</Tag> {skipped} selected series are not removed here.</p>}
        <div className="row">
          <button type="button" className="btn danger" disabled={busy} onClick={() => run(async () => { for (const id of ids) await api.removeMovie(id); onDone(); }, 'Removed from the library')}>Remove</button>
          <button type="button" className="btn" data-autofocus onClick={onClose}>Cancel</button>
        </div>
      </div>
    </Dialog>
  );
}
