import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { Check, Search } from 'lucide-react';
import { api, type CatalogResult } from '../api';
import { ErrorNote, Link, Loading, message, useLoad, useRoute, useToast } from '../ui';
import { Panel } from '../components/primitives';
import { CardArt } from '../components/TitleCard';
import { useOperator } from '../layout/operator';
import { posterFor } from '../layout/artwork';

type Media = 'movie' | 'series';
const today = () => new Date().toISOString().slice(0, 10);

interface Found { results: CatalogResult[]; note?: string }

export function AddPage() {
  const { query, navigate } = useRoute();
  const { options, status } = useOperator();
  const demo = status.fixture_acquisition;
  const catalog = options.data?.catalog;
  const [q, setQ] = useState(query.get('q') ?? '');
  const [found, setFound] = useState<Found>();
  const [searching, setSearching] = useState(false);
  const [error, setError] = useState<string>();
  const [picked, setPicked] = useState<CatalogResult>();
  const input = useRef<HTMLInputElement>(null);

  const run = async (text: string) => {
    if (!text.trim()) return;
    setSearching(true); setError(undefined); setPicked(undefined);
    try {
      const [movies, series] = await Promise.allSettled([
        catalog?.movie_search === false ? Promise.reject(new Error(catalog.reason ?? 'Movie search is off')) : api.catalogSearch('movie', text.trim()),
        catalog?.series_search === false ? Promise.reject(new Error(catalog.reason ?? 'Series search is off')) : api.catalogSearch('series', text.trim()),
      ]);
      const results = [movies, series].flatMap((r) => (r.status === 'fulfilled' ? r.value.results : []));
      const failures = [movies, series].filter((r): r is PromiseRejectedResult => r.status === 'rejected');
      if (!results.length && failures.length === 2) throw failures[0].reason;
      setFound({ results, note: failures.length ? message(failures[0].reason) : undefined });
      navigate(`/add?q=${encodeURIComponent(text.trim())}`, { replace: true });
    } catch (err) {
      setError(message(err));
    } finally {
      setSearching(false);
    }
  };
  useEffect(() => { if (q.trim() && options.data) void run(q); else input.current?.focus(); }, [options.data]); // eslint-disable-line react-hooks/exhaustive-deps

  const submit = (e: FormEvent) => { e.preventDefault(); void run(q); };
  const source = catalog?.source === 'synthetic' ? (demo ? 'Searching the demo catalog of fictional titles. No movie database is contacted.' : 'Searching the built-in synthetic catalog.') :
    catalog?.source === 'none' ? 'No movie database is connected yet, so search is unavailable.' : undefined;

  return (
    <div className="fg-page fg-add">
      <header className="fg-pagehead">
        <h1 className="cf-display cf-display--md">Add a title</h1>
        <p className="cf-lede">Search by name. Cineforgarr does the rest with your usual settings.</p>
      </header>
      <form className="fg-addsearch" onSubmit={submit} role="search">
        <label className="cf-input cf-input--lg fg-addsearch__input">
          <Search size={19} aria-hidden="true" />
          <input ref={input} type="search" value={q} onChange={(e) => setQ(e.target.value)} placeholder="Movie or series name" aria-label="Movie or series name" autoComplete="off" enterKeyHint="search" />
        </label>
        <button type="submit" className="cf-btn cf-btn--gilt cf-btn--lg" disabled={searching || !q.trim()}><span className="cf-btn__label">{searching ? 'Searching…' : 'Search'}</span></button>
      </form>
      {source && <p className="fg-note">{source}</p>}
      {error && <ErrorNote error={error} />}
      {found?.note && <p className="fg-note">{found.note}</p>}
      {found && !found.results.length && <p className="fg-emptystate">Nothing matches “{q.trim()}”. Try fewer words.</p>}
      {found && found.results.length > 0 && (
        <div className="cf-postergrid fg-grid fg-grid--results" role="list" aria-label="Search results">
          {found.results.map((r) => {
            const key = `${r.media}/${r.tmdb_id}`;
            const on = picked && `${picked.media}/${picked.tmdb_id}` === key;
            return (
              <article key={key} role="listitem" className={`cf-poster fg-card${on ? ' is-selected' : ''}`}>
                <button type="button" className="cf-poster__hit" aria-pressed={!!on} disabled={r.in_library}
                  aria-label={r.in_library ? `${r.title} is already in your library` : `Choose ${r.title}${r.year ? `, ${r.year}` : ''}, ${r.media === 'movie' ? 'movie' : 'series'}`}
                  onClick={() => { setPicked(r); setTimeout(() => document.getElementById('add-confirm')?.scrollIntoView({ block: 'nearest', behavior: 'smooth' }), 30); }}>
                  <CardArt title={r.title} year={r.year} poster={posterFor(r.media, r.tmdb_id, demo)} />
                  <span className="cf-poster__shade" aria-hidden="true" />
                  {r.in_library && <span className="cf-poster__ribbon cf-poster__ribbon--ok" aria-hidden="true">In library</span>}
                  {on && <span className="fg-card__check" aria-hidden="true"><Check size={16} strokeWidth={3} /></span>}
                </button>
                <div className="fg-card__caption">
                  <span className="fg-card__title">{r.title}</span>
                  <span className="fg-card__sub">{[r.year, r.media === 'movie' ? 'Movie' : 'Series'].filter(Boolean).join(' · ')}</span>
                  {r.in_library && <Link to={`/${r.media === 'movie' ? 'movies' : 'series'}/${r.tmdb_id}`} className="fg-card__link">Open</Link>}
                </div>
              </article>
            );
          })}
        </div>
      )}
      {picked && <Confirm key={`${picked.media}/${picked.tmdb_id}`} title={picked} poster={posterFor(picked.media, picked.tmdb_id, demo)} onCancel={() => setPicked(undefined)} />}
    </div>
  );
}

function Confirm({ title, poster, onCancel }: { title: CatalogResult; poster?: string; onCancel: () => void }) {
  const media: Media = title.media;
  const { options, setup, mode } = useOperator();
  const { navigate } = useRoute();
  const toast = useToast();
  const profiles = useLoad(api.profiles);
  const planned = setup.plan[media === 'movie' ? 'movie_profile' : 'series_profile'];
  const destinations = (options.data?.storage_destinations ?? []).filter((d) => d.media.includes(media));
  const preferred = destinations.find((d) => d.available && d.default_for.includes(media)) ?? destinations.find((d) => d.available);
  const [profile, setProfile] = useState('');
  const [root, setRoot] = useState(preferred?.key ?? '');
  const [monitorMode, setMonitorMode] = useState(setup.plan.series_monitor || 'all');
  const [search, setSearch] = useState(true);
  const [more, setMore] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  useEffect(() => { if (!profile && profiles.data?.length) setProfile(profiles.data.find((p) => p.key === planned)?.key ?? profiles.data[0].key); }, [profiles.data, profile, planned]);
  useEffect(() => { if (!root && preferred) setRoot(preferred.key); }, [preferred, root]);
  const profileLabel = profiles.data?.find((p) => p.key === profile)?.label ?? '…';
  const rootLabel = destinations.find((d) => d.key === root)?.label ?? 'your library';
  const monitorOptions = options.data?.series_monitoring ?? [];
  const willSearch = media === 'movie' ? search : search && monitorMode !== 'none';
  const actsAlone = mode === 'assisted' || mode === 'autopilot';
  const summary = useMemo(() => {
    const parts = [`Quality ${profileLabel}`, `stored in ${rootLabel}`];
    if (media === 'series') parts.push((monitorOptions.find((o) => o.value === monitorMode)?.label ?? monitorMode).toLowerCase());
    parts.push(willSearch ? (actsAlone ? 'search starts right away' : 'you start the search') : 'no search yet');
    return parts.join(' · ');
  }, [profileLabel, rootLabel, media, monitorOptions, monitorMode, willSearch, actsAlone]);

  const add = async () => {
    setBusy(true); setError(undefined);
    try {
      if (media === 'movie') await api.addMovie(title.tmdb_id, profile, search, root || undefined);
      else await api.addSeries(title.tmdb_id, profile, { mode: search ? monitorMode : 'none', include_specials: false, ...(monitorMode === 'future' ? { started_on: today() } : {}) }, root || undefined);
      toast(`${title.title} added${willSearch && actsAlone ? '. Searching now.' : '.'}`);
      navigate(media === 'movie' ? `/movies/${title.tmdb_id}` : `/series/${title.tmdb_id}`);
    } catch (err) {
      const text = message(err);
      setError(/already exists or was removed/.test(text)
        ? `${title.title} was removed from your library earlier, and removed titles can't be added again yet.`
        : text);
    } finally {
      setBusy(false);
    }
  };

  return (
    <Panel className="fg-panel fg-confirm" id="add-confirm" aria-labelledby="confirm-h">
      <div className="fg-confirm__head">
        <span className="fg-thumb fg-thumb--lg" aria-hidden="true"><CardArt title={title.title} year={title.year} poster={poster} /></span>
        <div>
          <h2 id="confirm-h" className="fg-confirm__title">Add {title.title}{title.year ? ` (${title.year})` : ''}</h2>
          <p className="fg-confirm__summary">{summary}.</p>
        </div>
      </div>
      {profiles.error && <ErrorNote error={profiles.error} retry={profiles.reload} />}
      {profiles.data && profiles.data.length === 0 && <p className="fg-note">There is no quality profile yet. Create one in <Link to="/settings/all">Settings</Link> first.</p>}
      <details className="fg-more" open={more} onToggle={(e) => setMore((e.target as HTMLDetailsElement).open)}>
        <summary>More options</summary>
        <div className="fg-more__body">
          <label className="fg-select fg-select--block"><span>Quality</span>
            <select value={profile} onChange={(e) => setProfile(e.target.value)}>{(profiles.data ?? []).map((p) => <option key={p.key} value={p.key}>{p.label}</option>)}</select>
          </label>
          <label className="fg-select fg-select--block"><span>Where to store it</span>
            <select value={root} onChange={(e) => setRoot(e.target.value)}>
              {destinations.length === 0 && <option value="">Default library</option>}
              {destinations.map((d) => <option key={d.key} value={d.key} disabled={!d.available}>{d.label}{d.default_for.includes(media) ? ' (default)' : ''}{d.available ? '' : ' (not available)'}</option>)}
            </select>
          </label>
          {media === 'series' && <label className="fg-select fg-select--block"><span>Episodes to monitor</span>
            <select value={monitorMode} onChange={(e) => setMonitorMode(e.target.value)}>{monitorOptions.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}</select>
          </label>}
          <label className="fg-checkrow"><input type="checkbox" checked={search} onChange={(e) => setSearch(e.target.checked)} /> <span>{media === 'movie' ? 'Monitor it and look for a release' : 'Monitor and look for episodes'}</span></label>
        </div>
      </details>
      {error && <p className="error-text" role="alert">Not added: {error}</p>}
      <div className="row fg-confirm__actions">
        <button type="button" className="cf-btn cf-btn--gilt cf-btn--lg" disabled={busy || !profile} onClick={() => void add()}><span className="cf-btn__label">{busy ? 'Adding…' : 'Add to library'}</span></button>
        <button type="button" className="cf-btn cf-btn--ghost cf-btn--lg" disabled={busy} onClick={onCancel}><span className="cf-btn__label">Cancel</span></button>
      </div>
      {!profiles.data && !profiles.error && <Loading what="your defaults" />}
    </Panel>
  );
}
