import { useState } from "react";
import { api } from "../api";
import { ErrorNote, humanize, Link, Loading, PageHead, useAction, useLoad, when } from "../ui";

export function NotificationsPage({ reports = false }: { reports?: boolean }) {
  const { data, error, reload } = useLoad(api.notifications, [], 30_000);
  const { busy, run } = useAction();
  const [unread, setUnread] = useState(false);
  const items = data?.filter((notice) => (!reports || notice.kind === "decree") && (!unread || !notice.read_at));
  return (
    <div className="stack">
      <PageHead title={reports ? "Reports" : "Notifications"} lead={reports ? "Scheduled summaries of recorded jobs and storage incidents. Scheduling is configured on the server." : "Storage incidents and scheduled reports. This inbox does not send messages externally."} />
      <div className="row">
        <Link className="btn" to="/activity">Back to events</Link>
        <label className="check"><input type="checkbox" checked={unread} onChange={(e) => setUnread(e.target.checked)} />Unread only</label>
      </div>
      {error ? <ErrorNote error={error} retry={reload} /> : !items ? <Loading what="notifications" /> : items.length === 0 ?
        <p className="muted">{unread ? "No unread items in this view." : reports ? "No scheduled reports recorded yet." : "No notifications yet."}</p> :
        items.map((notice) => (
          <section key={notice.id} className="card card-body stack">
            <h2>{notice.kind === "incident" ? (notice.active ? "Open storage incident" : "Resolved storage incident") : `${humanize(notice.period ?? "Scheduled")} report`}</h2>
            <p className="no-margin muted">{humanize(notice.level)} · {when(notice.at)} · {notice.read_at ? "Read" : "Unread"}</p>
            {notice.kind === "incident" && <p className="no-margin"><Link to="/doctor">Review Library Health</Link>. Marking read does not resolve the incident.</p>}
            {notice.totals && <div>
              <p>UTC window: {notice.start && new Date(notice.start).toISOString().slice(0, 10)} to {notice.end && new Date(notice.end).toISOString().slice(0, 10)} (exclusive).</p>
              <p>{notice.totals.published_jobs} published jobs · {notice.totals.indexed_jobs} jobs with indexing evidence · {notice.totals.failed_jobs} failed jobs · {notice.totals.storage_incidents} storage incidents opened.</p>
            </div>}
            {!notice.read_at && <div><button className="btn small" type="button" disabled={busy} onClick={() => run(() => api.acknowledgeNotice(notice.id).then(reload), "Marked read")}>Mark read</button></div>}
          </section>
        ))}
    </div>
  );
}
