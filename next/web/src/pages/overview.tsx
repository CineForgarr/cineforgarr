import { AlertTriangle, PauseCircle, ShieldAlert } from "lucide-react";
import { api } from "../api";
import { ErrorNote, Link, Loading, PageHead, humanize, relative, useLoad } from "../ui";

export function OverviewPage() {
  const { data, error, reload } = useLoad(api.overview, [], 15000);
  if (error) return <ErrorNote error={error} retry={reload} />;
  if (!data) return <Loading what="overview" />;
  const m = data.movies;
  const movieTotal = Object.values(m).reduce((a, b) => a + (b ?? 0), 0);
  const pauses = Object.entries(data.pauses);
  const coverage = data.episodes.aired ? Math.round((data.episodes.available / data.episodes.aired) * 100) : 0;
  return (
    <div className="stack">
      <PageHead title="The Forge" lead="Command Center · Library, acquisition and automation at a glance." />
      <AutomationPanel />
      <div><Link className="btn" to="/insights">Library insights</Link></div>
      {data.open_incident && (
        <div className="banner danger" role="alert">
          <ShieldAlert aria-hidden="true" />
          <div>
            <div className="title">Storage incident open since {relative(data.open_incident.opened_at)}</div>
            <div className="muted">
              {data.open_incident.reason}. Acquisition is suspended and nothing is being marked missing until storage recovers.
            </div>
          </div>
        </div>
      )}
      {pauses.length > 0 && (
        <div className="banner warn">
          <PauseCircle aria-hidden="true" />
          <div>
            <div className="title">Paused</div>
            <div className="muted">
              {pauses.map(([scope, reason]) => `${scope.replace(":", " ")} — ${reason}`).join(" · ")}
            </div>
          </div>
          <Link to="/queue" className="btn small">Manage</Link>
        </div>
      )}
      {data.interventions > 0 && (
        <div className="banner warn">
          <AlertTriangle aria-hidden="true" />
          <div>
            <div className="title">{data.interventions} task{data.interventions === 1 ? "" : "s"} need your decision</div>
            <div className="muted">These were stopped because an outside action may or may not have happened. They are never retried automatically.</div>
          </div>
          <Link to="/queue" className="btn small">Review</Link>
        </div>
      )}
      {!data.credentials_encrypted && data.indexers_total > 0 && (
        <div className="banner info">
          <div>
            <div className="title">Credentials are protected by file permissions only</div>
            <div className="muted">Set CF_SECRET_KEY_FILE to a key stored outside the data directory to seal them.</div>
          </div>
        </div>
      )}
      <div className="grid stats">
        <div className="card stat">
          <div className="label">Movies</div>
          <div className="value">{movieTotal}</div>
          <div className="hint">
            {m.available ?? 0} available · {m.wanted ?? 0} wanted · {m.acquiring ?? 0} acquiring
          </div>
        </div>
        <div className="card stat">
          <div className="label">Series</div>
          <div className="value">{data.series}</div>
          <div className="hint">
            {data.episodes.available}/{data.episodes.aired} aired episodes ({coverage}%)
          </div>
        </div>
        <div className="card stat">
          <div className="label">Queue</div>
          <div className="value">{data.queue.queued ?? 0}</div>
          <div className="hint">{data.queue.leased ?? 0} running now</div>
        </div>
        <div className="card stat">
          <div className="label">Indexers</div>
          <div className="value">
            {data.indexers_enabled}
            <span className="faint stat-unit"> / {data.indexers_total}</span>
          </div>
          <div className="hint">enabled</div>
        </div>
      </div>
      {(m.missing ?? 0) > 0 && (
        <div className="banner warn">
          <div>
            <div className="title">{m.missing} movie{m.missing === 1 ? "" : "s"} confirmed missing from storage</div>
            <div className="muted">Each was checked individually while storage was healthy.</div>
          </div>
          <Link to="/movies" className="btn small">Open movies</Link>
        </div>
      )}
    </div>
  );
}

function AutomationPanel() {
  const autopilot = useLoad(api.autopilot, [], 15_000);
  const indexers = useLoad(api.indexers, [], 30_000);
  const policy = useLoad(api.policy, [], 30_000);
  const st = autopilot.data;
  const p = st?.progress;
  return (
    <section className="card stack automation-panel" aria-labelledby="automation-heading">
      <div className="automation-copy stack">
        <div className="eyebrow">The Forgemaster · Autopilot</div>
        <h2 id="automation-heading">{st ? humanize(st.mode) : "Automation"}</h2>
        {autopilot.error ? <ErrorNote error={autopilot.error} retry={autopilot.reload} /> : st ? <>
          <p className="no-margin">{st.explanation}</p>
          <p className="muted no-margin">Background work: {st.automation ? "on" : "off on this server"}. Live external connections are not active in this build.</p>
          {st.last && <p className="no-margin">Latest decision: {st.last.actions[0]?.summary ?? "No action recorded"} · {relative(st.last.at)}</p>}
          {p && <p className="muted no-margin">Library goals: {p.movies}{p.max_movies > 0 ? ` / ${p.max_movies}` : ""} movies · {p.series}{p.max_series > 0 ? ` / ${p.max_series}` : ""} series · {p.admitted_today}{p.max_admissions_per_day > 0 ? ` / ${p.max_admissions_per_day}` : ""} added by discovery today</p>}
        </> : <Loading what="automation state" />}
        <div className="row"><Link className="btn primary" to="/autopilot">Manage Autopilot</Link><Link className="btn" to="/activity">Recent decisions</Link></div>
      </div>
      <div className="grid two operational-details">
        <section>
          <h3>Work limits</h3>
          {policy.error ? <ErrorNote error={policy.error} retry={policy.reload} /> : policy.data ?
            <p>Up to {policy.data.max_concurrent} tasks at once · {policy.data.budgets?.length ?? 0} {policy.data.budgets?.length === 1 ? "limit" : "limits"} set. <Link to="/settings">Review</Link></p> : <Loading what="work limits" />}
        </section>
        <section>
          <h3>Indexer usage</h3>
          {indexers.error ? <ErrorNote error={indexers.error} retry={indexers.reload} /> : indexers.data ?
            <p>{indexers.data.reduce((sum, idx) => sum + idx.stats.requests_today, 0)} requests recorded today · {indexers.data.filter((idx) => (idx.cooldown_until_unix_ms ?? 0) > Date.now()).length} in cooldown. <Link to="/indexers">View indexers</Link></p> :
            <Loading what="indexer usage" />}
        </section>
      </div>
    </section>
  );
}
