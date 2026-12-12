import { useState } from "react";
import { ArrowRight, Clock3, Plus, Sparkles } from "lucide-react";
import { api, type Proposal } from "../api";
import { AutopilotDial } from "../components/AutopilotDial";
import { ModeSelector } from "../components/ModeSelector";
import { Panel, SectionTitle } from "../components/primitives";
import { useOperator } from "../layout/operator";
import { Badge, ErrorNote, Link, Loading, message, useLoad, when } from "../ui";
import { DiscoveryPage } from "./discovery";
import { CuratorBrowse, LibraryPresets, ListByURL, PopularFeeds, PresetHistory, ProviderStatus, StreamingServices, YourSources } from "./autopilot-sources";

export function PendingApprovals() {
  const { automation, proposals: items } = useOperator();
  const [reviewed, setReviewed] = useState<Record<string, "approve" | "reject">>({});
  const [busy, setBusy] = useState("");
  const [notice, setNotice] = useState("");
  const [error, setError] = useState("");
  const key = (p: Proposal) => `${p.media}:${p.tmdb_id}`;
  const review = async (p: Proposal, verb: "approve" | "reject") => {
    setBusy(key(p));
    setError("");
    setNotice("");
    try {
      await api.reviewProposal(p.media, p.tmdb_id, verb);
      setReviewed((before) => ({ ...before, [key(p)]: verb }));
      setNotice(verb === "approve"
        ? `${p.title} is approved, not added yet. A later discovery run will recheck your limits.`
        : `${p.title} was dismissed.`);
      items.reload();
      automation.reload();
    } catch (err) { setError(message(err)); }
    finally { setBusy(""); }
  };
  const waiting = items.data?.filter((p) => !p.approved && !reviewed[key(p)]) ?? [];
  const approved = items.data?.filter((p) => p.approved || reviewed[key(p)] === "approve") ?? [];
  return (
    <section id="approvals" aria-labelledby="approval-heading">
      <SectionTitle id="approval-heading" title="Pending approvals" action={items.data && <span className="fg-count">{waiting.length}</span>} />
      <Panel>
        {items.error ? <ErrorNote error={items.error} retry={items.reload} /> : !items.data ? <Loading what="approvals" /> : <>
          {waiting.length === 0 && <p className="muted">No titles are waiting for approval.</p>}
          <ul className="fg-auto-list">{waiting.map((p) => (
            <li key={key(p)}>
              <div><strong>{p.title}</strong> <small>{p.media === "movie" ? "Movie" : "Series"}{p.year ? ` · ${p.year}` : ""}</small>
                <p>{p.reason}{p.rule ? ` · Rule: ${p.rule}` : ""}</p></div>
              <div className="row"><button type="button" className="btn primary small" disabled={!!busy} onClick={() => void review(p, "approve")} aria-label={`Approve ${p.title}`}>Approve</button>
                <button type="button" className="btn small" disabled={!!busy} onClick={() => void review(p, "reject")} aria-label={`Dismiss ${p.title}`}>Dismiss</button></div>
            </li>
          ))}</ul>
          {approved.length > 0 && <details><summary>Approved, awaiting a list check ({approved.length})</summary>
            <ul>{approved.map((p) => <li key={key(p)}>{p.title}</li>)}</ul>
          </details>}
        </>}
        {notice && <p role="status">{notice}</p>}
        {error && <p role="alert" className="error-text">{error}</p>}
      </Panel>
    </section>
  );
}

export function AutopilotHome() {
  const { automation, mode, setMode, paused, togglePause, pauseAvailable, busy } = useOperator();
  const history = useLoad(() => api.autopilotJournal(20), [], 30000);
  const last = useLoad(api.lastDiscovery, [], 30000);
  const [showRules, setShowRules] = useState(false);
  const [newRule, setNewRule] = useState(0);
  const [version, setVersion] = useState(0);
  const changed = () => { setVersion((v) => v + 1); automation.reload(); };
  const catalog = useLoad(api.sourceCatalog, []);
  const st = automation.data;
  const recent = last.data?.decisions.filter((x) => x.outcome === "admitted") ?? [];
  const issues = last.data?.sources?.filter((s) => s.error) ?? [];
  return (
    <div className="fg-page fg-autopilot">
      <section className="cf-hero cf-hero--band fg-band" aria-labelledby="autopilot-heading">
        <div className="cf-hero__art" aria-hidden="true" />
        <div className="cf-hero__veil" aria-hidden="true" />
        <div className="cf-hero__inner fg-band__inner fg-auto-hero">
          <div><span className="cf-kicker"><Sparkles size={13} /> Automation</span>
            <h1 className="cf-display" id="autopilot-heading">Autopilot</h1>
            <p className="cf-lede">{paused ? "New work is paused. Existing work is not cancelled." : st?.explanation ?? "Choose how the Forge works for you."}</p>
            <div className="row">
              <a className="btn primary" href="#presets-heading" onClick={(e) => { e.preventDefault(); document.getElementById("presets-heading")?.scrollIntoView({ behavior: "smooth", block: "start" }); }}><Sparkles size={16} /> Choose what to add</a>
              <button type="button" className="btn" disabled={busy || !pauseAvailable} onClick={togglePause}>{paused ? "Resume new work" : "Pause new work"}</button>
            </div>
          </div>
          {mode && <AutopilotDial mode={mode} paused={paused} size={166} />}
        </div>
      </section>
      {automation.error && <ErrorNote error={automation.error} retry={automation.reload} />}
      <Panel className="fg-auto-mode">
        {mode && <ModeSelector value={mode} onChange={setMode} paused={paused} disabled={busy || !!automation.error} />}
        <dl className="fg-auto-times">
          <div><dt><Clock3 size={14} /> Last discovery execution</dt><dd>{last.error ? "Unavailable" : last.loading ? "Checking…" : last.data ? when(last.data.at) : "No recorded run"}</dd></div>
          <div><dt>Next discovery execution</dt><dd>{!st ? "Unavailable" : !st.automation ? "Background work is off" : paused ? "Paused" : st.mode === "off" ? "Not scheduled in Manual" : "Daily policy · exact time not reported"}</dd></div>
        </dl>
      </Panel>
      {issues.length > 0 && <section aria-label="Unhealthy discovery sources"><Panel><strong>Some rules may not have all their matches</strong>
        <ul>{issues.map((s) => <li key={s.source}>{s.source}: {s.error}</li>)}</ul></Panel></section>}
      <LibraryPresets version={version} changed={changed} />
      <StreamingServices version={version} changed={changed} regions={catalog.data?.regions ?? []} />
      <PopularFeeds version={version} changed={changed} />
      <CuratorBrowse version={version} changed={changed} />
      <ListByURL changed={changed} />
      <YourSources version={version} changed={changed} />
      <div className="fg-auto-more">
        <ProviderStatus version={version} />
        <PresetHistory version={version} changed={changed} />
      </div>
      <PendingApprovals />
      <section aria-labelledby="recent-heading">
        <SectionTitle id="recent-heading" title="Recent automated additions" />
        <Panel>
          {last.error ? <ErrorNote error={last.error} retry={last.reload} /> : recent.length === 0 ? <p className="muted">No titles were added on the latest recorded discovery run.</p> :
            <ul className="fg-auto-list">{recent.slice(0, 12).map((d) => <li key={`${d.media}:${d.tmdb_id}`}><Link to={`/${d.media === "movie" ? "movies" : "series"}/${d.tmdb_id}`}>{d.title}</Link><span>{d.rule ? `Rule: ${d.rule}` : d.reason}</span></li>)}</ul>}
          <small>Only the latest report is available here. A manual check can also produce that report.</small>
        </Panel>
      </section>
      {!showRules ? <section aria-labelledby="rules-heading">
        <SectionTitle id="rules-heading" kicker="Optional" title="Advanced rules" action={<button type="button" className="btn" onClick={() => setShowRules(true)}>Open rule builder <ArrowRight size={15} /></button>} />
        <Panel><p>Sources above create their rules for you. Use the rule builder only for custom filters such as genres, years or languages. Rule previews never add anything.</p>
          <button type="button" className="btn small" onClick={() => { setNewRule((n) => n + 1); setShowRules(true); }}><Plus size={14} /> Create a custom rule</button></Panel>
      </section> : <DiscoveryPage embedded newRequest={newRule} />}
      <section aria-labelledby="history-heading">
        <SectionTitle id="history-heading" title="Automation history" action={<Link to="/autopilot/advanced">Advanced controls →</Link>} />
        <Panel>{history.error ? <ErrorNote error={history.error} retry={history.reload} /> : !history.data ? <Loading what="automation history" /> : !history.data.length ? <p>No passes have been recorded.</p> :
          <ul className="fg-auto-list">{history.data.map((tick) => <li key={tick.id}><div><strong>{when(tick.at)}</strong> <Badge>{tick.mode === "off" ? "Manual" : tick.mode === "autonomous" ? "Autopilot" : tick.mode}</Badge>
            {(tick.actions ?? []).map((action, i) => <p key={i}>{action.summary}{action.reason ? ` — ${action.reason}` : ""}</p>)}{tick.repeats > 0 && <small>Same result repeated {tick.repeats} more times</small>}</div></li>)}</ul>}</Panel>
      </section>
    </div>
  );
}
