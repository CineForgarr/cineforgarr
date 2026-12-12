import { useEffect, useState, type FormEvent } from "react";
import { Copy, Eye, Plus, Trash2, Upload } from "lucide-react";
import { api, type Decision, type DiscoveryOutcome, type DiscoveryReport, type DiscoveryRule, type Goals, type StorageDestination } from "../api";
import { Badge, Drawer, ErrorNote, Link, Loading, humanize, message, useAction, useLoad, when } from "../ui";
import { asOptions, MultiSelect, NumberField, slug } from "../components/forms";
import { useOperator } from "../layout/operator";
import { ImageHeader } from "./premium";

const TONE: Record<DiscoveryOutcome, "ok" | "warn" | "danger" | "info" | ""> = {
  admitted: "ok",
  would_admit: "info",
  deferred: "warn",
  admission_failed: "danger",
  ineligible: "",
  already_present: "",
  excluded: "",
  awaiting_approval: "warn",
};

const NEW_RULE: DiscoveryRule = {
  key: "",
  label: "",
  media: "movie",
  enabled: false,
  priority: 10,
  max_per_day: 5,
  max_per_week: 20,
  profile: "",
  // Empty: the drawer fills in the default storage destination.
  root: "",
};

export function DiscoveryPage({ embedded = false, newRequest = 0 }: { embedded?: boolean; newRequest?: number }) {
  const { options } = useOperator();
  const rules = useLoad(api.discoveryRules);
  const lists = useLoad(api.lists);
  const goals = useLoad(api.goals);
  const last = useLoad(api.lastDiscovery);
  const [report, setReport] = useState<DiscoveryReport>();
  const [editing, setEditing] = useState<DiscoveryRule>();
  const [deleteRule, setDeleteRule] = useState<DiscoveryRule>();
  const [importing, setImporting] = useState(false);
  const { busy, run } = useAction();
  const shown = report ?? last.data;
  useEffect(() => { if (newRequest > 0) setEditing({ ...NEW_RULE }); }, [newRequest]);
  const refreshRules = () => { rules.reload(); setReport(undefined); };
  const preview = () => run(() => api.previewDiscovery().then(setReport));

  return (
    <div className="stack">
      {!embedded && <ImageHeader art="expedition" title="Discovery rules" description="Find titles from imported lists and check them against your rules."><Link className="btn" to="/autopilot">Back to Autopilot</Link></ImageHeader>}
      <div className="banner info">
        <div>
          <div className="title">Sources in this build</div>
          <div className="muted">
            Rules use imported lists. Preview Matches evaluates saved, enabled rules together, including priorities and budgets. It never starts acquisition.
          </div>
        </div>
      </div>

      <div className="grid two">
        <section className="card">
          <div className="card-head">
            <h2>Rules</h2>
              {rules.data && <span className="help">{rules.data.filter((r) => r.enabled).length} enabled · {rules.data.filter((r) => !r.enabled).length} paused</span>}
            <div className="actions">
              <button type="button" className="btn small" disabled={!rules.data || busy} onClick={() => setEditing({ ...NEW_RULE })}>
                <Plus size={14} aria-hidden="true" /> Add rule
              </button>
            </div>
          </div>
          <div className="card-body">
            {rules.error && <ErrorNote error={rules.error} retry={rules.reload} />}
            {rules.data && rules.data.length === 0 && <p className="muted" style={{ margin: 0 }}>No rules: nothing will be admitted.</p>}
            <ul className="list">
              {rules.data?.map((r) => (
                <li key={r.key}>
                  <div><strong>{r.label}</strong> <Badge tone={r.enabled ? "ok" : ""}>{r.enabled ? "Enabled" : "Paused"}</Badge>
                    {r.enabled && last.data?.sources?.some((s) => !!s.error && (!r.sources?.length || r.sources.includes(s.source))) && <Badge tone="warn">Source problem on last run</Badge>}
                    <p className="help">{ruleSummary(r)}</p></div>
                  <div className="row">
                    <button type="button" className="btn small" disabled={busy} onClick={() => setEditing(r)} aria-label={`Edit ${r.label}`}>Edit</button>
                    <button type="button" className="btn small" disabled={busy} onClick={() => setEditing({ ...r, key: "", label: `${r.label.slice(0, 110)} copy`, enabled: false })} aria-label={`Duplicate ${r.label}`}><Copy size={13} /> Duplicate</button>
                    <button type="button" className="btn small" disabled={busy} onClick={() => run(() => api.saveDiscoveryRule({ ...r, enabled: !r.enabled }).then(refreshRules), r.enabled ? "Rule paused" : "Rule enabled")} aria-label={`${r.enabled ? "Pause" : "Enable"} ${r.label}`}>{r.enabled ? "Pause" : "Enable"}</button>
                    <button type="button" className="btn small" disabled={busy} onClick={() => setDeleteRule(r)} aria-label={`Delete ${r.label}`}>Delete</button>
                  </div>
                </li>
              ))}
            </ul>
          </div>
        </section>
        <section className="card">
          <div className="card-head">
            <h2>Lists</h2>
            <div className="actions">
              <button className="btn small" onClick={() => setImporting(true)}>
                <Upload size={14} aria-hidden="true" /> Import list
              </button>
            </div>
          </div>
          <div className="card-body">
            {lists.data && lists.data.length === 0 && <p className="muted" style={{ margin: 0 }}>No lists yet.</p>}
            <ul className="list">
              {lists.data?.map((l) => (
                <li key={l.name}>
                  <span className="mono">{l.name}</span>
                  <span className="faint">{l.items} titles · {when(l.updated_at)}</span>
                  <button
                    className="btn ghost small"
                    aria-label={`Delete ${l.name}`}
                    style={{ marginLeft: "auto" }}
                    disabled={busy}
                    onClick={() => run(() => api.deleteList(l.name.replace(/^list:/, "")).then(() => { lists.reload(); options.reload(); setReport(undefined); }), "List deleted")}
                  >
                    <Trash2 size={14} />
                  </button>
                </li>
              ))}
            </ul>
          </div>
        </section>
      </div>

      {goals.data && <GoalsCard goals={goals.data} onSaved={goals.reload} />}

      <section className="card">
        <div className="card-head">
          <h2>{shown ? (shown.preview ? "Preview" : "Last run") : "Results"}</h2>
          <button className="btn" type="button" disabled={busy} onClick={preview}><Eye size={16} /> Preview Matches</button>
          {shown && <span className="faint">{when(shown.at)} · {shown.unique_candidates} unique titles</span>}
        </div>
        {!shown && !last.loading && <div className="empty">Run a preview to see what would be admitted and why.</div>}
        {last.loading && !shown && <Loading what="results" />}
        {shown && <ReportView report={shown} onExcluded={() => run(() => api.previewDiscovery().then(setReport))} />}
      </section>

      {editing && (
        <RuleDrawer
          rule={editing}
          isNew={!editing.key}
          onPreview={preview}
          onClose={() => setEditing(undefined)}
          onSaved={() => { refreshRules(); setEditing(undefined); }}
        />
      )}
      {importing && <ImportDrawer onClose={() => setImporting(false)} onSaved={() => { lists.reload(); options.reload(); setReport(undefined); setImporting(false); }} />}
      {deleteRule && <Drawer title={`Delete ${deleteRule.label}?`} onClose={() => { if (!busy) setDeleteRule(undefined); }}>
        <p>This removes the rule, not its imported lists, titles or media.</p>
        <div className="row"><button type="button" className="btn danger" disabled={busy} onClick={() => run(() => api.deleteDiscoveryRule(deleteRule.key).then(() => { setDeleteRule(undefined); refreshRules(); }), "Rule deleted")}>Delete rule</button>
          <button type="button" className="btn" disabled={busy} onClick={() => setDeleteRule(undefined)}>Cancel</button></div>
      </Drawer>}
    </div>
  );
}

function ReportView({ report, onExcluded }: { report: DiscoveryReport; onExcluded: () => void }) {
  const [filter, setFilter] = useState<DiscoveryOutcome | "all">("all");
  const { busy, run } = useAction();
  const outcomes = Object.entries(report.counts) as Array<[DiscoveryOutcome, number]>;
  const rows = report.decisions.filter((d) => filter === "all" || d.outcome === filter);
  const exclude = (d: Decision) => run(() => api.exclude(d.media, d.tmdb_id, "excluded from discovery results").then(onExcluded), "Excluded");
  return (
    <>
      <div className="card-body stack">
        {(report.sources ?? []).filter((s) => s.error).map((s) => (
          <div className="banner danger" key={s.source}>
            <div>
              <div className="title">{s.source} failed</div>
              <div className="muted">{s.error}</div>
            </div>
          </div>
        ))}
        <div className="segmented" role="group" aria-label="Outcome filter">
          <button aria-pressed={filter === "all"} onClick={() => setFilter("all")}>all ({report.decisions.length})</button>
          {outcomes.map(([o, n]) => (
            <button key={o} aria-pressed={filter === o} onClick={() => setFilter(o)}>
              {humanize(o)} ({n})
            </button>
          ))}
        </div>
      </div>
      {rows.length === 0 ? (
        <div className="empty">Nothing in this category.</div>
      ) : (
        <table className="table">
          <thead>
            <tr>
              <th>Title</th>
              <th>Outcome</th>
              <th>Why</th>
              <th>Found in</th>
              <th />
            </tr>
          </thead>
          <tbody>
            {rows.slice(0, 300).map((d) => (
              <tr key={`${d.media}:${d.tmdb_id}`}>
                <td data-label="Title">
                  {d.title} {d.year ? <span className="faint">({d.year})</span> : null} <span className="faint">{d.media}</span>
                </td>
                <td data-label="Outcome"><Badge tone={TONE[d.outcome]}>{humanize(d.outcome)}</Badge></td>
                <td data-label="Why" className="muted">{d.reason}</td>
                <td data-label="Found in" className="faint">{(d.sources ?? []).map((s) => `${s.source} #${s.rank}`).join(", ")}</td>
                <td>
                  {!report.preview && d.outcome === "deferred" && <button className="btn ghost small" disabled={busy} onClick={() => exclude(d)}>Exclude</button>}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </>
  );
}

function GoalsCard({ goals, onSaved }: { goals: Goals; onSaved: () => void }) {
  const [g, setG] = useState(goals);
  const { busy, run } = useAction();
  return (
    <form className="card" onSubmit={(e) => { e.preventDefault(); run(() => api.setGoals(g).then(onSaved), "Goals saved"); }}>
      <div className="card-head">
        <h2>Library goals (optional)</h2>
      </div>
      <p className="card-body muted no-margin">Limits for titles that discovery adds on its own. Titles you add yourself are never blocked. Leave a box empty for no limit.</p>
      <div className="card-body form-grid">
        <div className="field">
          <label htmlFor="gm">Stop adding movies automatically once the library has</label>
          <NumberField id="gm" min={0} max={100000} blank={0} zeroBlank value={g.max_movies} onChange={(n) => setG({ ...g, max_movies: n ?? 0 })} />
          <span className="help">movies. Empty means no limit.</span>
        </div>
        <div className="field">
          <label htmlFor="gs">Stop adding series automatically once the library has</label>
          <NumberField id="gs" min={0} max={100000} blank={0} zeroBlank value={g.max_series} onChange={(n) => setG({ ...g, max_series: n ?? 0 })} />
          <span className="help">series. Empty means no limit.</span>
        </div>
        <div className="field">
          <label htmlFor="gd">Add at most this many discovered titles per day</label>
          <NumberField id="gd" min={0} max={1000} blank={0} zeroBlank value={g.max_admissions_per_day} onChange={(n) => setG({ ...g, max_admissions_per_day: n ?? 0 })} />
          <span className="help">Across all rules. Empty means no daily limit.</span>
        </div>
        <div className="row" style={{ alignSelf: "end" }}>
          <button className="btn" disabled={busy}>Save goals</button>
        </div>
      </div>
    </form>
  );
}

/** Storage choices for a rule: destinations holding this media (by root),
 * plus any root already saved on the rule so it is never dropped. */
function storageChoices(dests: StorageDestination[], roots: { value: string; label: string }[], media: string, current: string) {
  const out = dests.filter((d) => d.media.includes(media as "movie" | "series"))
    .map((d) => ({ value: d.root, label: d.available ? d.label : `${d.label} (not available)`, disabled: !d.available && d.root !== current }));
  if (current && !out.some((o) => o.value === current)) out.push({ value: current, label: roots.find((x) => x.value === current)?.label ?? current, disabled: false });
  return out;
}

function ruleSummary(r: DiscoveryRule, profile = r.profile, storage = r.root) {
  const phrases = [r.sources?.length ? `from ${r.sources.map((x) => x.replace(/^list:/, "")).join(" or ")}` : "from any imported list"];
  if (r.min_rating) phrases.push(`rated at least ${r.min_rating}/10`);
  if (r.min_votes) phrases.push(`with at least ${r.min_votes} votes`);
  if (r.year_from) phrases.push(`released from ${r.year_from}`);
  if (r.year_to) phrases.push(`released through ${r.year_to}`);
  if (r.include_genres?.length) phrases.push(`in any of ${r.include_genres.join(", ")}`);
  if (r.exclude_genres?.length) phrases.push(`excluding ${r.exclude_genres.join(", ")}`);
  if (r.languages?.length) phrases.push(`in ${r.languages.join(" or ")}`);
  return `${r.enabled ? "Consider" : "When enabled, consider"} ${r.media === "movie" ? "movies" : "series"} ${phrases.join(", ")}. ${!r.max_per_day || !r.max_per_week ? "Do not admit any titles." : `Allow up to ${r.max_per_day} a day and ${r.max_per_week} a week${profile && storage ? `, using ${profile} in ${storage}` : ""}.`}${r.media === "series" ? ` Series monitoring: ${r.series_monitor || "future"}.` : ""}`;
}

function RuleDrawer({ rule, isNew, onClose, onSaved, onPreview }: { rule: DiscoveryRule; isNew: boolean; onClose: () => void; onSaved: () => void; onPreview: () => void }) {
  const { options } = useOperator();
  // New rules start in the default destination for their media kind, then
  // any available destination, then the server's add root.
  const defaultRoot = (media: string) => {
    const held = (options.data?.storage_destinations ?? []).filter((d) => d.available && d.media.includes(media as "movie" | "series"));
    return (held.find((d) => d.default_for.includes(media as "movie" | "series")) ?? held[0])?.root ?? options.data?.add_root ?? "";
  };
  const [r, setR] = useState(() => ({ ...rule, root: rule.root || defaultRoot(rule.media) }));
  const [step, setStep] = useState(1);
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const profiles = useLoad(api.profiles);
  // A new rule starts with the first quality profile, like Add Media does.
  const firstProfile = profiles.data?.[0]?.key;
  useEffect(() => {
    if (isNew && firstProfile) setR((x) => (x.profile ? x : { ...x, profile: firstProfile }));
  }, [isNew, firstProfile]);
  const set = <K extends keyof DiscoveryRule>(k: K, v: DiscoveryRule[K]) => setR((x) => ({ ...x, [k]: v }));
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError("");
    if (!r.label.trim() || r.label.trim().length > 120) { setError("Enter a rule name of 1–120 characters."); return; }
    if (step === 1 && r.year_from && r.year_to && r.year_from > r.year_to) { setError("The start year must be before or equal to the end year."); return; }
    if (step > 1 && (!r.profile || !r.root)) { setError("Choose a quality profile and storage destination."); return; }
    if (step < 3) { setStep(step + 1); return; }
    const key = r.key || `${slug(r.label, 40) || "rule"}-${crypto.randomUUID().slice(0, 8)}`;
    setSaving(true);
    try { await api.saveDiscoveryRule({ ...r, key, label: r.label.trim() }); onSaved(); }
    catch (err) { setError(message(err)); }
    finally { setSaving(false); }
  };
  return (
    <Drawer title={isNew ? "New discovery rule" : r.label} onClose={() => { if (!saving) onClose(); }}>
      <form className="stack" onSubmit={submit}>
        <p className="cf-kicker" role="status">Step {step} of 3 · {["Match titles", "Placement and limits", "Review"][step-1]}</p>
        {step === 1 && <>
        {isNew && <div role="group" aria-label="Rule templates" className="row">
          <button type="button" className="btn small" onClick={() => setR((x) => ({ ...x, label: "Well-rated movies", media: "movie", min_rating: 7, min_votes: 100, root: defaultRoot("movie") }))}>Well-rated movies</button>
          <button type="button" className="btn small" onClick={() => setR((x) => ({ ...x, label: "Follow new episodes", media: "series", min_rating: 0, min_votes: 0, series_monitor: "future", root: defaultRoot("series") }))}>Follow new episodes</button>
        </div>}
        <div className="form-grid">
          <div className="field">
            <label htmlFor="rl">Name</label>
            <input id="rl" className="input" value={r.label} onChange={(e) => set("label", e.target.value)} maxLength={120} required />
          </div>
          <div className="field">
            <label htmlFor="rm">Media</label>
            <select id="rm" className="input" value={r.media} onChange={(e) => {
              const media = e.target.value as DiscoveryRule["media"];
              // Follow the media kind's default unless the chosen destination also holds it.
              const holds = (options.data?.storage_destinations ?? []).some((d) => d.root === r.root && d.media.includes(media));
              setR((x) => ({ ...x, media, root: holds ? x.root : defaultRoot(media) }));
            }}>
              <option value="movie">Movies</option>
              <option value="series">Series</option>
            </select>
          </div>
        </div>
        <MultiSelect legend="Imported lists" none="Any imported list" options={options.data?.discovery_sources ?? []} value={r.sources ?? []} onChange={(v) => set("sources", v)} />
        <details className="fg-rule-advanced"><summary>More match criteria</summary>
        <p className="help">All selected categories of criteria must pass. Within lists, included genres and languages, any selected choice can match.</p>
        <div className="form-grid">
          <div className="field">
            <label htmlFor="rp">Evaluation order</label>
            <NumberField id="rp" min={1} max={100} value={r.priority} onChange={(n) => set("priority", n ?? 1)} />
          </div>
          <div className="field">
            <label htmlFor="rmin">Minimum rating</label>
            <select id="rmin" className="input" value={String(r.min_rating ?? 0)} onChange={(e) => set("min_rating", Number(e.target.value))}>
              {[...new Set([0, 5, 6, 6.5, 7, 7.5, 8, 8.5, r.min_rating ?? 0])].sort((a, b) => a - b).map((v) => <option key={v} value={String(v)}>{v === 0 ? "Any rating" : `${v} or higher`}</option>)}
            </select>
          </div>
          <div className="field">
            <label htmlFor="rvotes">Minimum votes</label>
            <NumberField id="rvotes" min={0} max={10000000} blank={0} zeroBlank placeholder="Any" value={r.min_votes ?? 0} onChange={(n) => set("min_votes", n ?? 0)} />
          </div>
          <div className="field">
            <label htmlFor="ry1">From year</label>
            <NumberField id="ry1" min={1870} max={2200} blank={0} zeroBlank placeholder="Any year" value={r.year_from ?? 0} onChange={(n) => set("year_from", n ?? 0)} />
          </div>
          <div className="field">
            <label htmlFor="ry2">To year</label>
            <NumberField id="ry2" min={1870} max={2200} blank={0} zeroBlank placeholder="Any year" value={r.year_to ?? 0} onChange={(n) => set("year_to", n ?? 0)} />
          </div>
        </div>
        <MultiSelect legend="Include genres" options={asOptions(options.data?.genres ?? [])} value={r.include_genres ?? []} onChange={(v) => set("include_genres", v)} />
        <MultiSelect legend="Exclude genres" options={asOptions(options.data?.genres ?? [])} value={r.exclude_genres ?? []} onChange={(v) => set("exclude_genres", v)} />
        <MultiSelect legend="Original languages" options={options.data?.languages ?? []} value={r.languages ?? []} onChange={(v) => set("languages", v)} />
        </details>
        </>}
        {step === 2 && <>
        <div className="form-grid">
          <div className="field">
            <label htmlFor="rd">Per day</label>
            <NumberField id="rd" min={0} max={500} value={r.max_per_day} onChange={(n) => set("max_per_day", n ?? 0)} />
          </div>
          <div className="field">
            <label htmlFor="rw">Per week</label>
            <NumberField id="rw" min={0} max={2000} value={r.max_per_week} onChange={(n) => set("max_per_week", n ?? 0)} />
          </div>
          <div className="field">
            <label htmlFor="rprof">Quality profile</label>
            <select id="rprof" className="input" value={r.profile} onChange={(e) => set("profile", e.target.value)} required>
              <option value="">Choose…</option>
              {profiles.data?.map((p) => (
                <option key={p.key} value={p.key}>{p.label}</option>
              ))}
            </select>
          </div>
          <div className="field">
            <label htmlFor="rroot">Storage</label>
            <select id="rroot" className="input" value={r.root} onChange={(e) => set("root", e.target.value)} required>
              <option value="">Choose…</option>
              {storageChoices(options.data?.storage_destinations ?? [], options.data?.library_roots ?? [], r.media, r.root)
                .map((o) => <option key={o.value} value={o.value} disabled={o.disabled}>{o.label}</option>)}
            </select>
            <span className="help">Where titles this rule adds are stored.</span>
          </div>
        </div>
        {r.media === "series" && (
          <div className="field">
            <label htmlFor="rsm">Monitor admitted series</label>
            <select id="rsm" className="input" value={r.series_monitor || "future"} onChange={(e) => set("series_monitor", e.target.value)}>
              {(options.data?.series_monitoring ?? []).map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
            </select>
          </div>
        )}
        <p className="help">Custom formats follow the quality profile. Approval and execution timing follow the global operating mode. A zero limit prevents admissions.</p>
        </>}
        {step === 3 && <>
        <p>{ruleSummary(r, profiles.data?.find((p) => p.key === r.profile)?.label, storageChoices(options.data?.storage_destinations ?? [], options.data?.library_roots ?? [], r.media, r.root).find((o) => o.value === r.root)?.label)}</p>
        <label className="check">
          <input type="checkbox" checked={r.enabled} onChange={(e) => set("enabled", e.target.checked)} /> Enabled
        </label>
        <p className="help">Unsaved drafts cannot be previewed by this server. Preview Matches uses saved, enabled rules and never starts a download.</p>
        </>}
        {error && <p className="error-text" role="alert">{error}</p>}
        <div className="row">
          <button className="btn primary" disabled={saving}>{saving ? "Saving…" : step === 3 ? "Save rule" : "Continue"}</button>
          {step > 1 && <button type="button" className="btn" disabled={saving} onClick={() => { setStep(step - 1); setError(""); }}>Back</button>}
          {step === 3 && <button type="button" className="btn" disabled={saving} onClick={() => { onClose(); onPreview(); }}>Close draft and preview saved rules</button>}
        </div>
      </form>
    </Drawer>
  );
}

function ImportDrawer({ onClose, onSaved }: { onClose: () => void; onSaved: () => void }) {
  const [name, setName] = useState("");
  const [doc, setDoc] = useState("");
  const { busy, run } = useAction();
  return (
    <Drawer title="Import list" onClose={onClose}>
      <form className="stack" onSubmit={(e) => { e.preventDefault(); run(() => api.saveList(name.trim(), doc).then(onSaved), "List imported"); }}>
        <div className="field">
          <label htmlFor="ln">List name</label>
          <input id="ln" className="input mono" value={name} pattern="[a-z0-9][a-z0-9_\-]{0,63}" onChange={(e) => setName(e.target.value)} required />
          <span className="help">Rules refer to it as list:{name || "name"}. Importing again replaces it.</span>
        </div>
        <div className="field">
          <label htmlFor="ld">Titles</label>
          <textarea id="ld" className="input" value={doc} onChange={(e) => setDoc(e.target.value)} required placeholder={"media,tmdb_id,title,year\nmovie,603,The Matrix,1999"} />
          <span className="help">One title per line (media, TMDB id, title, optional year), or a JSON array of candidates. Every line must be valid.</span>
        </div>
        <button className="btn primary" disabled={busy}>Import</button>
      </form>
    </Drawer>
  );
}
