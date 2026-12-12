import { useState } from "react";
import { Pause, Play, RefreshCw } from "lucide-react";
import { api, type AcquisitionEntry, type Task } from "../api";
import { Badge, ErrorNote, Link, Loading, PageHead, humanize, useAction, useLoad, when } from "../ui";
import { useOperator } from "../layout/operator";


function reasonText(reason: string): string {
  if (reason === "dispatches now") return "Runs next";
  if (reason.startsWith("budget_exhausted")) return `Budget used up (${reason.slice("budget_exhausted ".length)})`;
  const map: Record<string, string> = {
    concurrency_global: "Waiting for a free slot",
    concurrency_kind: "Waiting for a slot of this kind",
    outside_window: "Outside its allowed hours",
    retry_backoff: "Backing off after a failure",
    not_due: "Not due yet",
    pressure_critical: "Held: host under heavy load",
    pressure_elevated_low_priority: "Held during playback or load",
  };
  return map[reason] ?? reason;
}

export function QueuePage() {
  const queue = useLoad(api.queue, [], 10000);
  const pauses = useLoad(api.pauses, [], 10000);
  const interventions = useLoad(() => api.tasks(["requires_intervention"]), [], 30000);
  const recent = useLoad(() => api.tasks(["done", "failed", "canceled"]), [], 30000);
  const acquisitions = useLoad(api.acquisitions, [], 5000);
  const { busy, run } = useAction();
  const [pauseReason, setPauseReason] = useState("");
  const [pauseScope, setPauseScope] = useState("global");
  const [pauseLibrary, setPauseLibrary] = useState("");
  const { options } = useOperator();
  const reloadAll = () => {
    queue.reload();
    pauses.reload();
    interventions.reload();
    recent.reload();
    acquisitions.reload();
  };

  return (
    <div className="stack">
      <PageHead
        title="Acquisition"
        lead="See what is being searched for, downloaded and added to your library. Download speed and progress are not shown yet."
        actions={
          <button className="btn" disabled={busy} onClick={() => run(() => api.refreshBacklog().then(reloadAll), "Backlog refreshed")}>
            <RefreshCw size={16} aria-hidden="true" /> Refresh backlog
          </button>
        }
      />
      <div className="row"><Link className="btn" to="/indexers">Indexer health and tests</Link><Link className="btn" to="/library">Search releases by title</Link></div>

      <section className="card">
        <div className="card-head"><h2>Downloads and imports</h2></div>
        <div className="card-body">
          <p className="muted">Each title's progress from search to library. “Added to media server” means the server listed it; nobody has checked that it plays.</p>
          {acquisitions.error && <ErrorNote error={acquisitions.error} retry={acquisitions.reload} />}
          {!acquisitions.data && !acquisitions.error && <Loading what="downloads and imports" />}
          {acquisitions.data?.length === 0 && <p>No acquisitions recorded.</p>}
          <ul className="list">
            {acquisitions.data?.map((entry) => <li key={`${entry.media}-${entry.id}`}>
              <Link to={`/${entry.media === "movie" ? "movies" : "series"}/${entry.subject}`}>
                {humanize(entry.media)} {entry.subject}{entry.season ? ` · Season ${entry.season}` : ""}
              </Link>
              <Badge>{humanize(entry.state)}</Badge>
              {entry.covered ? <span>{entry.covered} imported</span> : null}
              {entry.missing ? <span>{entry.missing} not materialized</span> : null}
              {entry.failure && <span>{humanize(entry.failure)}</span>}
              {entry.playback && <span>{playbackNote(entry)}</span>}
            </li>)}
          </ul>
        </div>
      </section>
      <section className="card">
        <div className="card-head">
          <h2>Pauses</h2>
        </div>
        <div className="card-body stack">
          {pauses.error && <ErrorNote error={pauses.error} retry={pauses.reload} />}
          {pauses.data && Object.keys(pauses.data).length === 0 && <p className="muted" style={{ margin: 0 }}>Nothing is paused.</p>}
          {pauses.data &&
            Object.entries(pauses.data).map(([scope, reason]) => (
              <div className="row" key={scope}>
                <Badge tone="warn">{scope.replace(":", " ")}</Badge>
                <span className="muted">{reason}</span>
                {!reason.startsWith("system:") && (
                  <button className="btn small" disabled={busy} onClick={() => run(() => api.resume(scope).then(reloadAll), "Resumed")} style={{ marginLeft: "auto" }}>
                    <Play size={14} aria-hidden="true" /> Resume
                  </button>
                )}
              </div>
            ))}
          <form
            className="row"
            onSubmit={(e) => {
              e.preventDefault();
              run(() => api.pause(pauseScope === "library" ? `library:${pauseLibrary.trim()}` : pauseScope, pauseReason.trim()).then(() => { setPauseReason(""); reloadAll(); }), "Paused");
            }}
          >
            <select className="input" aria-label="Pause scope" value={pauseScope} onChange={(e) => setPauseScope(e.target.value)} style={{ maxWidth: 220 }}>
              <option value="global">Everything</option>
              <option value="library">A specific library</option>
              {(options.data?.task_kinds ?? []).map((k) => (
                <option key={k.value} value={`kind:${k.value}`}>{k.label}</option>
              ))}
            </select>
            {pauseScope === "library" && <select className="input" aria-label="Library" value={pauseLibrary} onChange={(e) => setPauseLibrary(e.target.value)} required style={{ maxWidth: 260 }}>
              <option value="">Choose a library…</option>
              {(options.data?.library_roots ?? []).map((r) => <option key={r.value} value={r.value}>{r.label}</option>)}
            </select>}
            <input className="input" aria-label="Pause reason" placeholder="Reason" value={pauseReason} onChange={(e) => setPauseReason(e.target.value)} required style={{ maxWidth: 280 }} />
            <button className="btn" disabled={busy}>
              <Pause size={16} aria-hidden="true" /> Pause
            </button>
          </form>
        </div>
      </section>

      {interventions.data && interventions.data.length > 0 && (
        <section className="card">
          <div className="card-head">
            <h2>Needs your decision</h2>
          </div>
          <div className="card-body">
            <p className="muted" style={{ marginTop: 0 }}>
              These stopped while an outside action may have been in progress. Check the downloader and library, then record what you found.
            </p>
            <ul className="list">
              {interventions.data.map((t) => (
                <InterventionRow key={t.id} task={t} onDone={reloadAll} />
              ))}
            </ul>
          </div>
        </section>
      )}

      <section className="card">
        <div className="card-head">
          <h2>Queued</h2>
          {queue.data && (queue.data.conditions.playback || queue.data.conditions.pressure > 0) && <Badge tone="warn">background work reduced</Badge>}
        </div>
        {queue.error && <div className="card-body"><ErrorNote error={queue.error} retry={queue.reload} /></div>}
        {!queue.data && !queue.error && <Loading what="queue" />}
        {queue.data &&
          (queue.data.tasks.length === 0 ? (
            <div className="empty">The queue is empty.</div>
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th className="num">#</th>
                  <th>Work</th>
                  <th className="num">Priority</th>
                  <th>Why</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                {queue.data.tasks.map((t) => (
                  <tr key={t.task_id}>
                    <td data-label="#" className="num">{t.position}</td>
                    <td data-label="Work">
                      {humanize(t.kind)} <span className="mono faint">{t.subject}</span>
                    </td>
                    <td data-label="Priority" className="num">{t.effective_priority}</td>
                    <td data-label="Why">
                      <Badge tone={t.eligible ? "ok" : ""}>{reasonText(t.reason)}</Badge>
                      {t.not_before && <span className="faint"> until {new Date(t.not_before).toLocaleString()}</span>}
                    </td>
                    <td>
                      <button className="btn small ghost" disabled={busy} onClick={() => run(() => api.cancelTask(t.task_id).then(reloadAll), "Canceled")}>
                        Cancel
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          ))}
      </section>

      <section className="card">
        <div className="card-head">
          <h2>Recently finished</h2>
        </div>
        {recent.data &&
          (recent.data.length === 0 ? (
            <div className="empty">Nothing yet.</div>
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th>Work</th>
                  <th>Result</th>
                  <th>Detail</th>
                  <th>Attempts</th>
                </tr>
              </thead>
              <tbody>
                {recent.data.slice(0, 50).map((t) => (
                  <tr key={t.id}>
                    <td data-label="Work">
                      {humanize(t.kind)} <span className="mono faint">{t.subject}</span>
                    </td>
                    <td data-label="Result">
                      <Badge tone={t.state === "done" ? "ok" : t.state === "failed" ? "danger" : ""}>{t.state}</Badge>
                    </td>
                    <td data-label="Detail" className="muted">{t.detail || humanize(t.last_outcome ?? "")}</td>
                    <td data-label="Attempts">{t.attempts}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ))}
      </section>
    </div>
  );
}

function InterventionRow({ task, onDone }: { task: Task; onDone: () => void }) {
  const [note, setNote] = useState("");
  const { busy, run } = useAction();
  return (
    <li style={{ flexDirection: "column", alignItems: "stretch" }}>
      <div className="row">
        <strong>{humanize(task.kind)}</strong>
        <span className="mono faint">{task.subject}</span>
        <span className="faint">{when(task.due_at)}</span>
      </div>
      <div className="muted">{task.detail}</div>
      <form
        className="row"
        onSubmit={(e) => {
          e.preventDefault();
          run(() => api.resolveTask(task.id, note.trim()).then(onDone), "Recorded");
        }}
      >
        <input className="input" placeholder="What did you check?" aria-label="Resolution note" value={note} onChange={(e) => setNote(e.target.value)} required style={{ maxWidth: 420 }} />
        <button className="btn small" disabled={busy}>Mark resolved</button>
      </form>
    </li>
  );
}

// Playback is reported only from measured, decoded evidence for each file.
function playbackNote(entry: AcquisitionEntry): string {
  const total = entry.media === "series" ? entry.covered ?? 0 : 1;
  const verified = entry.playback_verified ?? 0;
  if (entry.playback === "verified") return entry.media === "series" ? `playback verified · ${verified} of ${total}` : "playback verified";
  if (entry.playback === "partial") return `playback verified for ${verified} of ${total}`;
  return "playback not verified";
}
