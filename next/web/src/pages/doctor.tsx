import { useState } from "react";
import { api, type HealthIssue } from "../api";
import { StatusRune } from "../components/primitives";
import { ErrorNote, Link, Loading, PageHead, humanize, useAction, when } from "../ui";
import { useOperator } from "../layout/operator";

const guidance: Record<string, string> = {
  storage_incident: "Review storage health first. Per-asset storage findings are held until reconciliation records a clean pass.",
  acquisition_needs_review: "Inspect the recorded acquisition before retrying. Do not submit again when the backend outcome may be uncertain.",
  asset_missing: "Check the movie's recorded availability evidence and current storage health before requesting a replacement.",
  previously_imported_episodes_absent: "Review episode evidence individually. Do not reacquire the whole season based on this count.",
  incomplete_import: "Review the materialized asset and import status. Leave existing working assets in place.",
  indexing_unconfirmed: "Review catalog evidence separately from storage. Lack of an indexing record is not proof that the file is missing or unplayable.",
  repeated_acquisition_failure: "Review failed history and available alternatives before issuing any new request.",
  requires_intervention: "Open the queue to review the task. Resolving it there is a separate, explicit action.",
  indexer_cooldown: "The indexer is skipped until its cooldown ends. Check credentials or limits on the indexer page.",
  resource_pressure: "Background work yields while pressure lasts. Review the infrastructure page.",
};

const sourceLabel: Record<HealthIssue["source"], string> = { doctor: "Library evidence", queue: "Scheduled work", indexer: "Indexer", resources: "Resources" };
const tone = { critical: "danger", warning: "warn", info: "frost" } as const;

function IssueCard({ issue, onAck, busy }: { issue: HealthIssue; onAck?: () => void; busy: boolean }) {
  return (
    <section className="card card-body stack health-issue" data-severity={issue.severity}>
      <div className="row">
        <StatusRune tone={tone[issue.severity]} label={humanize(issue.severity)} />
        <span className="muted small-text">{sourceLabel[issue.source]}</span>
        {issue.changed && <span className="badge">Changed since acknowledged</span>}
      </div>
      <h2 className="no-margin">{issue.title}</h2>
      {issue.detail && <p className="no-margin">{issue.detail.split(":").map((p, i) => (i ? " · " + humanize(p) : p))}</p>}
      <p className="no-margin muted">{guidance[issue.code] ?? "Review the recorded evidence."}</p>
      {issue.ack && <p className="no-margin small-text muted">{issue.changed ? "Previously acknowledged" : "Acknowledged"} by {issue.ack.by} · {when(issue.ack.at)}</p>}
      <div className="row">
        {issue.link && <Link className="btn" to={issue.link}>Review</Link>}
        {onAck && <button type="button" className="btn" disabled={busy} onClick={onAck}>Acknowledge</button>}
      </div>
    </section>
  );
}

export function DoctorPage() {
  const { health } = useOperator();
  const { busy, run } = useAction();
  const [showAcked, setShowAcked] = useState(false);
  const data = health.data;
  const ack = (i: HealthIssue) => run(() => api.acknowledgeHealth(i.key, i.fingerprint).then(health.reload), "Acknowledged. It returns here if it changes.");
  return (
    <div className="stack">
      <PageHead title="Health" lead="Every warning in one place: library evidence, work that needs review, indexers and resources." />
      <div className="row">
        <button type="button" className="btn" onClick={health.reload}>Refresh</button>
        <Link className="btn" to="/insights">Library insights</Link>
      </div>
      <p className="muted">Read-only diagnosis from recorded evidence. Acknowledging hides a warning until it changes materially; it does not fix, retry or delete anything, and the record is kept below.</p>
      {health.error ? <ErrorNote error={health.error} retry={health.reload} /> : !data ? <Loading what="health" /> : <>
        <p className="small-text muted">Evidence reviewed at {when(data.at)}.</p>
        <h2>Needs attention ({data.active.length})</h2>
        {data.active.length === 0 && <p>No active warnings.</p>}
        {data.active.map((i) => <IssueCard key={i.key} issue={i} busy={busy} onAck={() => ack(i)} />)}
        <div className="row">
          <h2 className="no-margin">Acknowledged ({data.acknowledged.length})</h2>
          {data.acknowledged.length > 0 && <button type="button" className="btn small" onClick={() => setShowAcked((v) => !v)} aria-expanded={showAcked}>{showAcked ? "Hide" : "Show"}</button>}
        </div>
        {showAcked && data.acknowledged.map((i) => <IssueCard key={i.key} issue={i} busy={busy} />)}
        <h2>Acknowledgement history</h2>
        {data.history.length === 0 ? <p className="muted">Nothing acknowledged yet.</p> :
          <ul className="list">{data.history.map((a, n) => <li key={n}><span>{a.title}</span><span className="muted small-text">{a.by} · {when(a.at)}</span></li>)}</ul>}
      </>}
    </div>
  );
}
