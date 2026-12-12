import { useMemo, useState } from "react";
import { Search } from "lucide-react";
import { api, type MovieStatus, type MovieSummary } from "../api";
import { Badge, Drawer, ErrorNote, Link, Loading, PageHead, humanize, useAction, useLoad, useRoute, when } from "../ui";
import { ReleaseSearch } from "./release-search";

const STATUS_TONE: Record<MovieStatus, "ok" | "warn" | "danger" | "info" | ""> = {
  available: "ok",
  acquiring: "info",
  wanted: "warn",
  missing: "danger",
  unmonitored: "",
  unreleased: "",
};

const FILTERS: Array<MovieStatus | "all"> = ["all", "wanted", "acquiring", "available", "missing", "unmonitored", "unreleased"];

export function MovieStatusBadge({ status }: { status: MovieStatus }) {
  return <Badge tone={STATUS_TONE[status]}>{status}</Badge>;
}

export function QualityLabel({ quality, proof }: { quality?: string; proof?: string }) {
  if (!quality) return <span className="faint">—</span>;
  return (
    <span title={proof === "verified" ? "Measured from the file" : "Claimed by the release name, not yet verified"}>
      {quality}
      {proof === "advertised" && <span className="faint"> (claimed)</span>}
    </span>
  );
}

export function MoviesPage({ fixture }: { fixture: boolean }) {
  const { path, navigate } = useRoute();
  const { data, error, reload } = useLoad(api.movies);
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState<MovieStatus | "all">("all");
  const [pending, setPending] = useState<number[]>([]);
  const [profile, setProfile] = useState("");
  const [monitoring, setMonitoring] = useState("");
  const profiles = useLoad(api.profiles);
  const { busy, run } = useAction();
  const selected = Number(path.split("/")[2]) || undefined;
  const rows = useMemo(() => {
    const q = query.trim().toLowerCase();
    return (data ?? []).filter(
      (m) => (filter === "all" || m.status === filter) && (!q || m.title.toLowerCase().includes(q) || String(m.tmdb_id) === q),
    );
  }, [data, query, filter]);

  return (
    <div>
      <PageHead title="Movies" lead="Monitoring, availability and quality evidence for each movie." actions={<Link className="btn primary" to="/add/movie">Add movie</Link>} />
      <form className="card card-body stack" onSubmit={(event) => {
        event.preventDefault();
        if (!pending.length || (!profile && !monitoring)) return;
        if (!window.confirm(`Update catalog settings for ${pending.length} selected movies? Existing files will not be moved or removed.`)) return;
        void run(async () => {
          await api.updateMovies(pending, { monitored: monitoring ? monitoring === "on" : undefined, profile: profile || undefined });
          setPending([]);
          reload();
        }, "Movie settings saved");
      }}>
        <h2>Bulk movie settings</h2>
        <p>{pending.length} selected across all filters. Changes affect catalog intent and do not move existing media.</p>
        <div className="row">
          <label className="field">Monitoring<select className="input" value={monitoring} onChange={(e) => setMonitoring(e.target.value)}>
            <option value="">No change</option><option value="on">Monitored</option><option value="off">Unmonitored</option>
          </select></label>
          <label className="field">Quality profile<select className="input" value={profile} onChange={(e) => setProfile(e.target.value)}>
            <option value="">No change</option>{profiles.data?.map((p) => <option value={p.key} key={p.key}>{p.label}</option>)}
          </select></label>
          <button className="btn primary" disabled={busy || !pending.length || (!profile && !monitoring)}>Review changes</button>
          <button className="btn" type="button" disabled={busy || !pending.length} onClick={() => setPending([])}>Clear selection</button>
        </div>
        {profiles.error && <ErrorNote error={profiles.error} retry={profiles.reload} />}
      </form>
      <div className="toolbar">
        <input className="input" type="search" placeholder="Filter by title or TMDB id" aria-label="Filter movies" value={query} onChange={(e) => setQuery(e.target.value)} />
        <div className="segmented" role="group" aria-label="Status filter">
          {FILTERS.map((f) => (
            <button key={f} aria-pressed={filter === f} onClick={() => setFilter(f)}>
              {f}
            </button>
          ))}
        </div>
      </div>
      {error && <ErrorNote error={error} retry={reload} />}
      {!data && !error && <Loading what="movies" />}
      {data && (
        <div className="card">
          {rows.length === 0 ? (
            <div className="empty">{data.length === 0 ? "No movies yet." : "Nothing matches this filter."}</div>
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th>Title</th>
                  <th>Status</th>
                  <th>Quality</th>
                  <th>Profile</th>
                  <th>Root</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((m) => (
                  <tr key={m.tmdb_id}>
                    <td data-label="Title">
                      <input type="checkbox" aria-label={`Select ${m.title || m.tmdb_id}`} checked={pending.includes(m.tmdb_id)}
                        disabled={busy || (pending.length >= 100 && !pending.includes(m.tmdb_id))}
                        onChange={(event) => setPending(event.target.checked ? [...pending, m.tmdb_id] : pending.filter((id) => id !== m.tmdb_id))} />{" "}
                      <Link to={`/movies/${m.tmdb_id}`}>
                        {m.title || `TMDB ${m.tmdb_id}`}
                      </Link>{" "}
                      {m.year > 0 && <span className="faint">({m.year})</span>}
                    </td>
                    <td data-label="Status">
                      <MovieStatusBadge status={m.status} />
                    </td>
                    <td data-label="Quality">
                      <QualityLabel quality={m.quality} proof={m.quality_proof} />
                    </td>
                    <td data-label="Profile">{m.profile}</td>
                    <td data-label="Root">{m.root}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}
      {selected && (
        <MovieDrawer
          id={selected}
          fixture={fixture}
          onClose={() => navigate("/movies")}
          onChanged={reload}
        />
      )}
    </div>
  );
}

export function MovieDrawer({ id, fixture, onClose, onChanged }: { id: number; fixture: boolean; onClose: () => void; onChanged: () => void }) {
  const { data, error, reload } = useLoad(() => api.movie(id), [id]);
  const profiles = useLoad(api.profiles);
  const { busy, run } = useAction();
  const [confirmRemove, setConfirmRemove] = useState(false);
  const refresh = () => {
    reload();
    onChanged();
  };
  const patch = (p: Partial<Pick<MovieSummary, "monitored" | "profile">>) =>
    run(() => api.patchMovie(id, p).then(refresh), "Saved");

  return (
    <Drawer title={data ? data.title || `TMDB ${id}` : "Movie"} onClose={onClose}>
      {error && <ErrorNote error={error} retry={reload} />}
      {!data && !error && <Loading what="movie" />}
      {data && (
        <>
          <div className="row">
            <MovieStatusBadge status={data.status} />
            {data.year > 0 && <span className="muted">{data.year}</span>}
            <span className="faint mono">tmdb:{data.tmdb_id}</span>
          </div>
          <dl className="kv">
            <dt>Quality</dt>
            <dd>
              <QualityLabel quality={data.quality} proof={data.quality_proof} />
            </dd>
            <dt>Availability</dt>
            <dd>{data.availability ? humanize(data.availability) : "—"}</dd>
            <dt>Acquisition</dt>
            <dd>{data.job_state ? humanize(data.job_state) : "none"}</dd>
            <dt>Asset</dt>
            <dd className="mono">{data.asset ?? "—"}</dd>
          </dl>
          <div className="form-grid">
            <label className="check">
              <input type="checkbox" checked={data.monitored} disabled={busy} onChange={(e) => patch({ monitored: e.target.checked })} />
              Monitored
            </label>
            <div className="field">
              <label htmlFor="profile">Quality profile</label>
              <select id="profile" className="input" value={data.profile} disabled={busy || !profiles.data} onChange={(e) => patch({ profile: e.target.value })}>
                {(profiles.data ?? [{ key: data.profile, label: data.profile }]).map((p) => (
                  <option key={p.key} value={p.key}>
                    {p.label}
                  </option>
                ))}
              </select>
            </div>
          </div>
          <div className="row">
            <button className="btn primary" disabled={!fixture || busy || data.status !== "wanted"} onClick={() => run(() => api.searchMovie(id), "Search queued")}>
              <Search size={16} aria-hidden="true" /> Search now
            </button>
            {fixture && (data.status === "missing" || data.job_state === "failed") && <button className="btn" type="button" disabled={busy} onClick={() => {
              if (window.confirm("Request another synthetic acquisition for this title?")) run(() => api.rerequestMovie(id).then(refresh),"Re-request recorded");
            }}>Re-request</button>}
            {!confirmRemove ? (
              <button className="btn danger" onClick={() => setConfirmRemove(true)}>
                Remove from library
              </button>
            ) : (
              <button
                className="btn danger"
                disabled={busy}
                onClick={() => run(() => api.removeMovie(id).then(() => { onChanged(); onClose(); }), "Removed. Files and links were kept.")}
              >
                Confirm removal (files are kept)
              </button>
            )}
          </div>
          {fixture && <ReleaseSearch key={id} media="movies" id={id} onSelected={refresh} />}
          <section>
            <h3>History</h3>
            {data.history.length === 0 ? (
              <p className="muted">No history yet.</p>
            ) : (
              <ul className="list">
                {data.history.map((h, i) => (
                  <li key={i}>
                    <span className="faint" style={{ minWidth: 150 }}>{when(h.at)}</span>
                    <strong>{humanize(h.kind)}</strong>
                    {h.detail && <span className="muted">{h.detail}</span>}
                  </li>
                ))}
              </ul>
            )}
          </section>
        </>
      )}
    </Drawer>
  );
}
