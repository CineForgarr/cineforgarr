import { useState } from "react";
import { api } from "../api";
import { ErrorNote, Link, Loading, PageHead, humanize, useLoad, when } from "../ui";

export function ChroniclePage() {
  const { data, error, reload } = useLoad(() => api.autopilotJournal(50));
  const [query, setQuery] = useState("");
  const [mode, setMode] = useState("");
  const rows = data?.filter((row) => (!mode || mode === row.mode) && row.actions.some((a) =>
    `${a.summary} ${a.reason ?? ""}`.toLowerCase().includes(query.trim().toLowerCase())));
  return (
    <div className="stack">
      <PageHead title="Activity" lead="Recorded automation decisions. Acquisition history is available on each movie." />
      <div className="row"><input className="input" type="search" placeholder="Search decisions" aria-label="Search decisions" value={query} onChange={(e) => setQuery(e.target.value)} />
        <select className="input" aria-label="Filter by operating mode" value={mode} onChange={(e) => setMode(e.target.value)}><option value="">All modes</option><option value="off">Manual</option><option value="shadow">Shadow</option><option value="assisted">Assisted</option><option value="autonomous">Autopilot</option></select>
        <Link className="btn" to="/queue">Acquisition queue</Link><button className="btn" type="button" onClick={reload}>Refresh</button></div>
      {error ? <ErrorNote error={error} retry={reload} /> : !data ? <Loading what="activity" /> : data.length === 0 ?
        <p className="muted">No automation decisions have been recorded.</p> :
        !rows?.length ? <p>No decisions match these filters.</p> : <ol className="list stack chronicle-list">{rows.map((entry) => (
          <li className="card card-body stack chronicle-entry" key={entry.id}>
            <h2>{humanize(entry.mode)} · {when(entry.at)}</h2>
            {entry.repeats > 0 && <p className="no-margin muted">Observed {entry.repeats + 1} times; most recently {when(entry.until)}.</p>}
            <ul>{entry.actions.map((action, index) => <li key={index}>
              {action.summary}{action.reason ? ` — ${action.reason}` : ""}
            </li>)}</ul>
          </li>
        ))}</ol>}
    </div>
  );
}
