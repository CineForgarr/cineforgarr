import { useState, type FormEvent } from "react";
import { ArrowRight, Compass, Search } from "lucide-react";
import { api, type CatalogResult, type Media } from "../api";
import { Dialog } from "../components/Dialog";
import { modeMeta } from "../components/ModeSelector";
import { CardArt } from "../components/TitleCard";
import { Panel, SectionTitle } from "../components/primitives";
import { posterFor } from "../layout/artwork";
import { useOperator } from "../layout/operator";
import { ErrorNote, Link, Loading, useLoad } from "../ui";
import { AddForm } from "./add-media";

export function DiscoverPage() {
  const { options, mode, status, pendingApprovals: pending } = useOperator();
  const [media, setMedia] = useState<Media>("movie");
  const [input, setInput] = useState("");
  const [query, setQuery] = useState("");
  const [picked, setPicked] = useState<CatalogResult>();
  const catalog = options.data?.catalog;
  const supported = media === "movie" ? catalog?.movie_search : catalog?.series_search;
  const results = useLoad(() => query && supported ? api.catalogSearch(media, query) : Promise.resolve(undefined), [media, query, supported]);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!input.trim() || !supported) return;
    if (input.trim() === query) results.reload();
    else setQuery(input.trim());
  };
  return (
    <div className="fg-page fg-discover">
      <section className="cf-hero cf-hero--band cf-hero--disc fg-band" aria-labelledby="discover-heading">
        <div className="cf-hero__art" aria-hidden="true" />
        <div className="cf-hero__veil" aria-hidden="true" />
        <div className="cf-hero__inner fg-band__inner">
          <div><span className="cf-kicker"><Compass size={13} /> Discover</span><h1 id="discover-heading" className="cf-display">Find what to watch next</h1>
            <p className="cf-lede">Search for a movie or series, then choose whether to add and monitor it.</p></div>
        </div>
      </section>
      <Panel aria-label="Search the catalog">
        <div className="cf-segment" role="group" aria-label="Media type">
          {(["movie", "series"] as const).map((m) => <button key={m} type="button" aria-pressed={media === m} onClick={() => { if (m !== media) { setQuery(""); setMedia(m); } }}>{m === "movie" ? "Movies" : "Series"}</button>)}
        </div>
        <form role="search" className="fg-discover-search" onSubmit={submit}>
          <label className="field"><span>{media === "movie" ? "Movie title or TMDB ID" : "Series title or TMDB ID"}</span><input className="input" type="search" value={input} maxLength={100} onChange={(e) => setInput(e.target.value)} placeholder={media === "movie" ? "Find a movie…" : "Find a series…"} /></label>
          <button className="btn primary" disabled={!input.trim() || !supported || (!!query && results.loading)}><Search size={16} /> Search</button>
        </form>
        {options.error ? <ErrorNote error={options.error} retry={options.reload} /> : catalog?.source === "synthetic" ? <p className="help">Search is limited to fictional demo titles. Acquisition is simulated.</p> : catalog && !supported ? <p className="help">{catalog.reason ?? "Search is not available for this media type."}</p> : null}
      </Panel>
      {query && <section aria-labelledby="results-heading">
        <SectionTitle id="results-heading" title="Search results" />
        {results.error ? <ErrorNote error={results.error} retry={results.reload} /> : results.loading ? <Loading what="search results" /> : !results.data?.results.length ? <p>No matches for “{query}”. Try another title or an exact TMDB ID.</p> :
          <div className="fg-manual-results">{results.data.results.map((r) => (
            <article className="fg-card fg-manual-card" key={r.tmdb_id}>
              <div className="cf-poster"><div className="cf-poster__hit" aria-hidden="true"><CardArt title={r.title} year={r.year} poster={posterFor(r.media, r.tmdb_id, status.fixture_acquisition)} /></div></div>
              <div className="fg-card__caption"><strong>{r.title}</strong><small>{r.year ?? (r.media === "movie" ? "Movie" : "Series")}</small>
                {r.in_library ? <Link className="btn small" to={`/${r.media === "movie" ? "movies" : "series"}/${r.tmdb_id}`}>In library · Open</Link>
                  : <button className="btn small" disabled={r.media === "series" && !catalog?.series_add} type="button" onClick={() => setPicked(r)} aria-label={`Add ${r.title}`}>Add &amp; monitor…</button>}
              </div>
            </article>
          ))}</div>}
      </section>}
      <Panel><div className="row fg-discover-suggestions"><div><h2>Pending suggestions</h2>
        <p>{pending === undefined ? "Review suggestions from your saved rules." : pending ? `${pending} waiting for your review.` : "Nothing is waiting for review."}</p></div>
        <Link className="btn" to="/autopilot#approvals">Review in Autopilot <ArrowRight size={15} /></Link></div>
      </Panel>
      <Panel><h2>Browse collections</h2>
        <p className="muted">Trending, Popular, Upcoming and Top Rated need a read-only catalog feed. They are not available on this server.</p>
      </Panel>
      {picked && <Dialog open title={`Add ${picked.title}`} onClose={() => setPicked(undefined)}>
        <AddForm media={picked.media} title={picked} modeLabel={mode ? modeMeta[mode].label : "unknown"} onAdded={results.reload} onDone={() => setPicked(undefined)} />
      </Dialog>}
    </div>
  );
}
