import { useEffect, useRef, useState, type FormEvent } from "react";
import { api, type CatalogResult, type CatalogSearch } from "../api";
import { AdvancedOnly } from "../components/forms";
import { useOperator } from "../layout/operator";
import { modeMeta } from "../components/ModeSelector";
import { Badge, ErrorNote, Link, Loading, PageHead, message, useLoad, useRoute } from "../ui";

type Media = "movie" | "series";
const noun = { movie: "movie", series: "series" } as const;
const today = () => new Date().toISOString().slice(0, 10);

export function AddMediaPage() {
  const { path, navigate } = useRoute();
  const media: Media = path.startsWith("/add/series") ? "series" : "movie";
  const { options, mode } = useOperator();
  const catalog = options.data?.catalog;
  const canSearch = media === "movie" ? catalog?.movie_search : catalog?.series_search;
  const [query, setQuery] = useState("");
  const [found, setFound] = useState<CatalogSearch>();
  const [searching, setSearching] = useState(false);
  const [error, setError] = useState<string>();
  const [picked, setPicked] = useState<CatalogResult>();
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => { setFound(undefined); setPicked(undefined); setError(undefined); }, [media]);

  const search = async (e: FormEvent) => {
    e.preventDefault();
    if (!query.trim()) return;
    setSearching(true); setError(undefined); setPicked(undefined);
    try { setFound(await api.catalogSearch(media, query.trim())); } catch (err) { setError(message(err)); } finally { setSearching(false); }
  };
  return (
    <div className="stack">
      <PageHead title="Add movie or series" lead="Find a title, choose how it should be handled, and add it to your library. Works in every operating mode." />
      <div className="cf-segment" role="group" aria-label="What to add">
        {(["movie", "series"] as const).map((m) => (
          <button key={m} type="button" aria-pressed={media === m} onClick={() => navigate(`/add/${m}`)}>{m === "movie" ? "Movie" : "Series"}</button>
        ))}
      </div>
      {options.error ? <ErrorNote error={options.error} retry={options.reload} /> : !catalog ? <Loading what="catalog" /> : <>
        {catalog.source === "synthetic" && (
          <p className="banner info" role="note">Synthetic catalog: searches cover fixture titles on this server only. No live metadata provider is contacted.</p>
        )}
        {!canSearch && (
          <div className="banner warn" role="status">
            <div><div className="title">Title search is unavailable</div><div className="muted">{catalog.reason ?? "This server cannot search for titles."}</div></div>
          </div>
        )}
        {media === "series" && !catalog.series_add && (
          <p className="banner warn" role="status">Series cannot be added here: no virtual television library is configured.</p>
        )}
        <form className="row" onSubmit={search} role="search">
          <label className="field" style={{ flex: "1 1 260px" }}>
            <span>Title or TMDB ID</span>
            <input ref={input} className="input" type="search" enterKeyHint="search" autoComplete="off" value={query} maxLength={100}
              disabled={!canSearch} onChange={(e) => setQuery(e.target.value)} placeholder={media === "movie" ? "e.g. Lantern" : "e.g. Harbor"} />
          </label>
          <button className="btn primary" style={{ alignSelf: "end" }} disabled={!canSearch || searching || !query.trim()}>{searching ? "Searching…" : "Search"}</button>
        </form>
        {error && <p className="error-text" role="alert">{error}</p>}
        <div aria-live="polite">
          {found && (found.results.length === 0
            ? <p>No {noun[media]} matches “{query.trim()}”. Try fewer words, or the TMDB ID.</p>
            : <div className="cf-add-results">
              <p className="muted no-margin">{found.results.length} result{found.results.length === 1 ? "" : "s"}</p>
              {found.results.map((r) => (
                <div key={r.tmdb_id} className={`cf-add-result${picked?.tmdb_id === r.tmdb_id ? " is-picked" : ""}`}>
                  <div className="cf-add-result__id">
                    <strong>{r.title}</strong>{r.year ? ` (${r.year})` : ""}
                    <div className="muted small-text">TMDB {r.tmdb_id}{r.status ? ` · ${r.status}` : ""}</div>
                  </div>
                  {r.in_library
                    ? <span className="row"><Badge tone="ok">In library</Badge><Link className="btn small" to={`/${media === "movie" ? "movies" : "series"}/${r.tmdb_id}`}>Open</Link></span>
                    : <button type="button" className="btn" aria-pressed={picked?.tmdb_id === r.tmdb_id} disabled={media === "series" && !catalog.series_add}
                      onClick={() => setPicked(r)}>{picked?.tmdb_id === r.tmdb_id ? "Selected" : "Choose"}</button>}
                </div>
              ))}
            </div>)}
        </div>
        {picked && <AddForm key={`${media}:${picked.tmdb_id}`} media={media} title={picked} modeLabel={mode ? modeMeta[mode].label : "unknown"}
          onDone={() => { setFound(undefined); setPicked(undefined); setQuery(""); input.current?.focus(); }} />}
      </>}
    </div>
  );
}

export function AddForm({ media, title, modeLabel, onDone, onAdded }: { media: Media; title: CatalogResult; modeLabel: string; onDone: () => void; onAdded?: () => void }) {
  const { options, setup } = useOperator();
  const profiles = useLoad(api.profiles);
  const [profile, setProfile] = useState("");
  // Defaults chosen in Getting Started, when they still exist.
  const plannedProfile = setup.plan[media === "movie" ? "movie_profile" : "series_profile"];
  const destinations = (options.data?.storage_destinations ?? []).filter((d) => d.media.includes(media));
  const preferred = destinations.find((d) => d.available && d.default_for.includes(media)) ?? destinations.find((d) => d.available && d.key === setup.plan.destination) ?? destinations.find((d) => d.available);
  const [root, setRoot] = useState(preferred?.key ?? "");
  const [monitored, setMonitored] = useState(true);
  const [monitorMode, setMonitorMode] = useState(setup.plan.series_monitor || "all");
  const [specials, setSpecials] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<{ ok: boolean; text: string }>();
  useEffect(() => {
    if (!profile && profiles.data?.length) setProfile(profiles.data.find((p) => p.key === plannedProfile)?.key ?? profiles.data[0].key);
  }, [profiles.data, profile, plannedProfile]);
  useEffect(() => {
    if (!root && preferred) setRoot(preferred.key);
  }, [preferred, root]);
  const chosen = destinations.find((d) => d.key === root);
  const monitorLabel = media === "movie"
    ? (monitored ? "Monitored" : "Not monitored")
    : options.data?.series_monitoring.find((o) => o.value === monitorMode)?.label ?? monitorMode;
  const willSearch = media === "movie" ? monitored : monitorMode !== "none";
  const link = `/${media === "movie" ? "movies" : "series"}/${title.tmdb_id}`;

  const add = async () => {
    setBusy(true); setResult(undefined);
    try {
      if (media === "movie") await api.addMovie(title.tmdb_id, profile, monitored, root);
      else await api.addSeries(title.tmdb_id, profile, { mode: monitorMode, include_specials: specials, ...(monitorMode === "future" ? { started_on: today() } : {}) }, root);
      setResult({ ok: true, text: `${title.title} was added to your library.` });
      onAdded?.();
    } catch (err) {
      setResult({ ok: false, text: message(err) });
    } finally { setBusy(false); setConfirming(false); }
  };

  if (result?.ok) return (
    <section className="card card-body stack" role="status" aria-label="Added">
      <h2 className="no-margin">Added</h2>
      <p className="no-margin">{result.text}</p>
      <div className="row"><Link className="btn primary" to={link}>Open {title.title}</Link><button type="button" className="btn" onClick={onDone}>Add another</button></div>
    </section>
  );
  return (
    <section className="card card-body stack" aria-label={`Add ${title.title}`}>
      <h2 className="no-margin">Add {title.title}{title.year ? ` (${title.year})` : ""}</h2>
      {profiles.error ? <ErrorNote error={profiles.error} retry={profiles.reload} /> : !profiles.data ? <Loading what="quality profiles" /> :
        profiles.data.length === 0 ? <p>Create a quality profile first in <Link to="/settings">Settings</Link>; built-in presets make this one click.</p> : <>
          <div className="form-grid">
            <label className="field"><span>Quality profile</span>
              <select className="input" value={profile} onChange={(e) => { setProfile(e.target.value); setConfirming(false); }}>
                {profiles.data.map((p) => <option key={p.key} value={p.key}>{p.label}</option>)}
              </select>
            </label>
            <label className="field"><span>Storage</span>
              <select className="input" value={root} onChange={(e) => { setRoot(e.target.value); setConfirming(false); }}>
                {destinations.length === 0 && <option value="">No storage is set up</option>}
                {destinations.map((d) => <option key={d.key} value={d.key} disabled={!d.available}>
                  {d.label}{d.default_for.includes(media) ? " (default)" : ""}{d.available ? "" : " (not available)"}</option>)}
              </select>
              <span className="help">{destinations.length === 0
                ? "Finish Getting Started to set up storage before adding titles."
                : chosen?.description || "Where this title's files are kept. You can add more destinations in Settings → Storage."}</span>
            </label>
            {media === "movie"
              ? <label className="field"><span>Monitoring</span>
                <select className="input" value={monitored ? "yes" : "no"} onChange={(e) => { setMonitored(e.target.value === "yes"); setConfirming(false); }}>
                  <option value="yes">Monitored: find and keep it</option><option value="no">Not monitored: add only</option>
                </select>
              </label>
              : <label className="field"><span>Episodes to monitor</span>
                <select className="input" value={monitorMode} onChange={(e) => { setMonitorMode(e.target.value); setConfirming(false); }}>
                  {options.data?.series_monitoring.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
                </select>
              </label>}
          </div>
          {media === "series" && <AdvancedOnly>
            <label className="check"><input type="checkbox" checked={specials} onChange={(e) => { setSpecials(e.target.checked); setConfirming(false); }} /> Include specials (season 0)</label>
          </AdvancedOnly>}
          <p className="muted no-margin">
            {willSearch
              ? `Monitored titles are searched when background work runs. Current mode: ${modeLabel}. In Manual mode nothing is searched until you press Search now on the title page.`
              : "Nothing will be searched for this title until you turn monitoring on."}
          </p>
          {!confirming
            ? <div className="row"><button type="button" className="btn primary" disabled={!profile || !root} onClick={() => setConfirming(true)}>Review and add</button></div>
            : <div className="banner info stack" role="group" aria-label="Confirm add">
              <div className="title">Add this {noun[media]}?</div>
              <dl className="kv no-margin">
                <dt>Title</dt><dd>{title.title}{title.year ? ` (${title.year})` : ""} · TMDB {title.tmdb_id}</dd>
                <dt>Quality profile</dt><dd>{profiles.data.find((p) => p.key === profile)?.label}</dd>
                <dt>Storage</dt><dd>{chosen?.label ?? root}</dd>
                <dt>Monitoring</dt><dd>{monitorLabel}</dd>
              </dl>
              <div className="row">
                <button type="button" className="btn primary" disabled={busy} onClick={add}>{busy ? "Adding…" : "Add to library"}</button>
                <button type="button" className="btn" disabled={busy} onClick={() => setConfirming(false)}>Change</button>
              </div>
            </div>}
          {result && !result.ok && <p className="error-text" role="alert">{result.text} {result.text.includes("already") && <Link to={link}>Open it</Link>}</p>}
        </>}
    </section>
  );
}
