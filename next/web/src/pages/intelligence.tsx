import { useState } from "react";
import { api, type MigrationKind, type MigrationMapping, type MigrationPlan, type MigrationRequest } from "../api";
import { ErrorNote, humanize, Link, Loading, message, PageHead, useLoad } from "../ui";
import { useOperator } from "../layout/operator";

export function InsightsPage() {
  const { data, error, reload } = useLoad(api.insights);
  return (
    <div className="stack">
      <PageHead title="Library insights" lead="Read-only collections based on catalog records and recorded availability evidence." />
      {error ? <ErrorNote error={error} retry={reload} /> : !data ? <Loading what="library insights" /> : <>
        <div className="card card-body">
          <p>{data.movies} movies · {data.series} series · {data.episodes_available} of {data.episodes_aired} aired episodes confirmed available</p>
          <dl>{([
            ["Movie status", data.movie_status],
            ["Recorded movie quality", data.quality],
            ["Library roots", data.roots],
            ["Quality profiles", data.profiles],
          ] as const).map(([label, buckets]) => (
            <div key={label}><dt>{label}</dt><dd>{buckets.map((b) => `${humanize(b.key || "not set")}: ${b.count}`).join(" · ") || "None recorded"}</dd></div>
          ))}</dl>
        </div>
        {data.findings.length === 0 && <p className="muted">No findings in the current catalog.</p>}
        {data.findings.map((f) => (
          <section key={f.key} className="card">
            <div className="card-head"><h2>{f.title} ({f.count})</h2></div>
            <div className="card-body">
              <p>{f.detail} {f.action}</p>
              <ul>{f.items.map((item) => (
                <li key={`${item.media}:${item.tmdb_id}`}>
                  <Link to={`/${item.media === "movie" ? "movies" : "series"}/${item.tmdb_id}`}>{item.title}</Link>
                  {item.detail && ` — ${item.detail}`}
                </li>
              ))}</ul>
              {f.items.length < f.count && <p className="muted">Showing {f.items.length} of {f.count} titles.</p>}
            </div>
          </section>
        ))}
      </>}
    </div>
  );
}

const emptyMapping: MigrationMapping = { profiles: {}, roots: {} };
const pageSize = 25;

export function MigrationPage() {
  const profiles = useLoad(api.profiles);
  const [kind, setKind] = useState<MigrationKind>("radarr");
  const [file, setFile] = useState<File>();
  const [mapping, setMapping] = useState(emptyMapping);
  const { options } = useOperator();
  const [plan, setPlan] = useState<MigrationPlan>();
  const [reviewed, setReviewed] = useState<MigrationRequest>();
  const [page, setPage] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const updateMapping = (group: keyof MigrationMapping, key: string, value: string) => {
    setMapping({ ...mapping, [group]: { ...mapping[group], [key]: value } });
    setReviewed(undefined);
  };
  const reset = () => {
    setMapping(emptyMapping);
    setPlan(undefined);
    setReviewed(undefined);
    setError(undefined);
  };
  const preview = async () => {
    setBusy(true);
    setReviewed(undefined);
    setError(undefined);
    try {
      if (!file || file.size >= 32 * 1024 * 1024) throw new Error("Choose a JSON file under 32 MiB.");
      const data: unknown = JSON.parse(await file.text());
      if (!Array.isArray(data)) throw new Error("The export must be a JSON array of titles.");
      const input = { kind, export: data, mapping };
      const result = await api.migrationPlan(input);
      if (!result.review_digest) throw new Error("The server did not return a review digest.");
      setPlan(result);
      setReviewed({ ...input, review_digest: result.review_digest });
      setPage(0);
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  };
  const apply = async () => {
    if (!reviewed || !window.confirm("Stage the eligible records as unmonitored? No media will be moved or adopted.")) return;
    setBusy(true);
    setReviewed(undefined);
    setError(undefined);
    try {
      setPlan(await api.migrationApply(reviewed));
      setPage(0);
    } catch (err) {
      setError(`${message(err)}. Preview again to check which rows, if any, were staged.`);
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="stack">
      <PageHead title="Radarr / Sonarr migration" lead="Preview a local JSON title export. Cineforgarr does not contact the source instance or open media paths." />
      <p><Link to="/settings">Back to Settings</Link></p>
      <section className="card card-body stack">
        <p>Choose the movie-list or series-list export, not a database or a settings backup. Applying adds only unmonitored records; existing file claims are not verified or adopted.</p>
        <label className="field">Source
          <select className="input" value={kind} disabled={busy} onChange={(e) => { setKind(e.target.value as MigrationKind); reset(); }}>
            <option value="radarr">Radarr movies</option>
            <option value="sonarr">Sonarr series</option>
          </select>
        </label>
        <label className="field">JSON export
          <input className="input" type="file" accept=".json,application/json" disabled={busy} onChange={(e) => { setFile(e.target.files?.[0]); reset(); }} />
        </label>
        {profiles.error && <ErrorNote error={profiles.error} retry={profiles.reload} />}
        {plan && !plan.applied && <div className="form-grid">
          {plan.profiles.map((p) => (
            <label key={p.key} className="field">Source profile {p.key} ({p.count})
              <select className="input" value={mapping.profiles[p.key] ?? ""} disabled={busy || profiles.loading} onChange={(e) => updateMapping("profiles", p.key, e.target.value)}>
                <option value="">Do not map</option>
                {profiles.data?.map((target) => <option key={target.key} value={target.key}>{target.label}</option>)}
              </select>
            </label>
          ))}
          {plan.roots.map((r) => (
            <label key={r.key} className="field">Target logical root for {r.key} ({r.count})
              <select className="input" value={mapping.roots[r.key] ?? ""} disabled={busy} onChange={(e) => updateMapping("roots", r.key, e.target.value)}>
                <option value="">Do not map</option>
                {(options.data?.library_roots ?? []).map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
              </select>
            </label>
          ))}
        </div>}
        <div className="row">
          <button type="button" className="btn primary" disabled={busy || !file} onClick={preview}>Preview migration</button>
          <button type="button" className="btn" disabled={busy || !reviewed || !plan?.counts.would_add} onClick={apply}>Stage eligible records</button>
        </div>
        {busy && <p role="status">Working…</p>}
        {error && <p role="alert" className="error-text">{error}</p>}
        {plan && !plan.applied && !reviewed && !busy && <p className="muted">Run a new preview before applying.</p>}
      </section>
      {plan && <section className="card card-body stack">
        <h2>{plan.applied ? "Migration results" : "Migration preview"}</h2>
        <p>{Object.entries(plan.counts).map(([status, count]) => `${humanize(status)}: ${count}`).join(" · ") || "No titles found."}</p>
        <ol start={page * pageSize + 1}>
          {plan.rows.slice(page * pageSize, (page + 1) * pageSize).map((row, i) => (
            <li key={page * pageSize + i}>
              <strong>{row.title || "Untitled"}</strong> — {humanize(row.outcome)}: {row.reason}
              {row.existing_file && <div>Source reports: {row.existing_file}</div>}
            </li>
          ))}
        </ol>
        {plan.rows.length > pageSize && <div className="row">
          <button type="button" className="btn small" disabled={page === 0} onClick={() => setPage(page - 1)}>Previous</button>
          <span>Page {page + 1} of {Math.ceil(plan.rows.length / pageSize)}</span>
          <button type="button" className="btn small" disabled={(page + 1) * pageSize >= plan.rows.length} onClick={() => setPage(page + 1)}>Next</button>
        </div>}
      </section>}
    </div>
  );
}
