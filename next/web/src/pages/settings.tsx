import { useEffect, useState, type FormEvent } from "react";
import { api, type Policy, type Budget, type Window } from "../api";
import { ErrorNote, Link, Loading, PageHead, useAction, useLoad } from "../ui";
import { QualityProfiles } from "./quality";
import { BackupCard, StorageCard } from "./settings-storage";
import { AdvancedHint, AdvancedOnly, AdvancedSwitch, MultiSelect, NumberField } from "../components/forms";
import { useOperator } from "../layout/operator";

const NS_PER_MIN = 60_000_000_000;

function minutes(ns: number) {
  return Math.round(ns / NS_PER_MIN);
}

export function SettingsPage() {
  return (
    <div className="stack">
      <PageHead title="Settings" lead="Quality, storage, scheduling, backups and your account." />
      <div className="row">
        <Link className="btn" to="/settings/onboarding">Getting Started</Link>
        <Link className="btn" to="/settings/migration">Radarr / Sonarr migration</Link>
      </div>
      <section className="card card-body stack" aria-label="Interface">
        <h2 className="no-margin">Interface</h2>
        <AdvancedSwitch />
      </section>
      <QualityProfiles />
      <StorageCard />
      <PolicyCard />
      <BackupCard />
      <PasswordCard />
    </div>
  );
}

function PolicyCard() {
  const { data, error, reload } = useLoad(api.policy);
  const [draft, setDraft] = useState<Policy>();
  const { busy, run } = useAction();
  useEffect(() => {
    if (data) {
      setDraft(data);
    }
  }, [data]);
  if (error) return <ErrorNote error={error} retry={reload} />;
  if (!draft) return <Loading what="policy" />;
  const num = (k: keyof Policy, v: number) => setDraft({ ...draft, [k]: v });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    run(() => api.setPolicy(draft).then(reload), "Policy saved");
  };
  return (
    <form className="card" onSubmit={submit}>
      <div className="card-head">
        <h2>Scheduling</h2>
      </div>
      <div className="card-body stack">
        <div className="form-grid">
          <div className="field">
            <label htmlFor="loc">Time zone for schedule windows</label>
            <select id="loc" className="input" value={draft.location ?? "UTC"} onChange={(e) => setDraft({ ...draft, location: e.target.value })}>
              {timeZones(draft.location).map((z) => <option key={z} value={z}>{z.replaceAll("_", " ")}</option>)}
            </select>
          </div>
        </div>
        <AdvancedHint what="Concurrency, retries, budgets and schedule windows" />
        <AdvancedOnly>
        <div className="form-grid">
          <div className="field">
            <label htmlFor="mc">Concurrent tasks</label>
            <NumberField id="mc" min={1} max={64} value={draft.max_concurrent} onChange={(n) => num("max_concurrent", n ?? 1)} />
          </div>
          <div className="field">
            <label htmlFor="age">Aging step (minutes)</label>
            <NumberField id="age" min={1} max={525600} value={minutes(draft.aging_step)} onChange={(n) => num("aging_step", (n ?? 1) * NS_PER_MIN)} />
            <span className="help">Waiting work gains one priority point per step.</span>
          </div>
          <div className="field">
            <label htmlFor="cap">Aging cap</label>
            <NumberField id="cap" min={0} max={100} value={draft.aging_cap} onChange={(n) => num("aging_cap", n ?? 0)} />
          </div>
          <div className="field">
            <label htmlFor="bb">First retry after (minutes)</label>
            <NumberField id="bb" min={1} max={525600} value={minutes(draft.base_backoff)} onChange={(n) => num("base_backoff", (n ?? 1) * NS_PER_MIN)} />
          </div>
          <div className="field">
            <label htmlFor="mb">Longest retry delay (minutes)</label>
            <NumberField id="mb" min={1} max={525600} value={minutes(draft.max_backoff)} onChange={(n) => num("max_backoff", (n ?? 1) * NS_PER_MIN)} />
          </div>
          <div className="field">
            <label htmlFor="ma">Attempts before giving up</label>
            <NumberField id="ma" min={1} max={100} value={draft.max_attempts} onChange={(n) => num("max_attempts", n ?? 1)} />
          </div>
          <div className="field">
            <label htmlFor="emp">Minimum priority during playback</label>
            <NumberField id="emp" min={0} max={200} value={draft.elevated_min_priority} onChange={(n) => num("elevated_min_priority", n ?? 0)} />
          </div>
        </div>
        <Budgets rows={draft.budgets ?? []} onChange={(budgets) => setDraft({ ...draft, budgets })} />
        <Windows key={JSON.stringify(data?.windows)} rows={draft.windows ?? []} onChange={(windows) => setDraft({ ...draft, windows })} />
        <KindLimits value={draft.kind_concurrent ?? {}} onChange={(kind_concurrent) => setDraft({ ...draft, kind_concurrent })} />
        </AdvancedOnly>
        <div className="row">
          <button className="btn primary" disabled={busy}>Save policy</button>
        </div>
      </div>
    </form>
  );
}

const scopeLabel: Record<string, string> = { kind: "Task kind", library: "Library", rule: "Profile or discovery rule", indexer: "Indexer" };

function withCurrent(options: { value: string; label: string }[], current?: string) {
  return current && !options.some((o) => o.value === current) ? [...options, { value: current, label: current }] : options;
}

function Budgets({ rows, onChange }: { rows: Budget[]; onChange: (rows: Budget[]) => void }) {
  const { options } = useOperator();
  const profiles = useLoad(api.profiles);
  const rules = useLoad(api.discoveryRules);
  const indexers = useLoad(api.indexers);
  const scopeChoices: Record<string, { value: string; label: string }[]> = {
    kind: options.data?.task_kinds ?? [],
    library: options.data?.library_roots ?? [],
    rule: [...(profiles.data ?? []).map((p) => ({ value: p.key, label: `Profile: ${p.label}` })), ...(rules.data ?? []).map((r) => ({ value: r.key, label: `Rule: ${r.label}` }))],
    indexer: (indexers.data ?? []).map((x) => ({ value: x.key, label: x.label })),
  };
  const patch = (i: number, patch: Partial<Budget>) => onChange(rows.map((row, j) => i === j ? { ...row, ...patch } : row));
  return <section className="policy-subform stack">
    <h3>Dispatch budgets</h3><p className="muted">These limit how many background tasks may start in each time window. They do not limit download size.</p>
    {rows.map((row, i) => <fieldset key={i}>
      <legend>Budget {i + 1}</legend>
      <div className="form-grid">
        <label className="field">Scope<select className="input" value={row.scope} onChange={(e) => patch(i, { scope: e.target.value as Budget["scope"], key: undefined })}>
          <option value="global">Global</option><option value="kind">Task kind</option><option value="library">Library</option><option value="rule">Rule</option><option value="indexer">Indexer</option>
        </select></label>
        {row.scope !== "global" && <label className="field">{scopeLabel[row.scope] ?? "Applies to"}<select className="input" required value={row.key ?? ""} onChange={(e) => patch(i, { key: e.target.value })}>
          <option value="">Choose…</option>{withCurrent(scopeChoices[row.scope] ?? [], row.key).map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
        </select></label>}
        <label className="field">Window in minutes<NumberField min={1} max={44640} value={row.window / NS_PER_MIN} onChange={(n) => patch(i, { window: (n ?? 1) * NS_PER_MIN })} /></label>
        <label className="field">Maximum dispatches<NumberField min={0} max={1000000} value={row.limit} onChange={(n) => patch(i, { limit: n ?? 0 })} /></label>
      </div>
      <button className="btn small" type="button" onClick={() => onChange(rows.filter((_, j) => i !== j))}>Remove budget {i + 1}</button>
    </fieldset>)}
    <div><button className="btn" type="button" onClick={() => onChange([...rows, { scope: "global", window: 60 * NS_PER_MIN, limit: 10 }])}>Add budget</button></div>
  </section>;
}

function Windows({ rows, onChange }: { rows: Window[]; onChange: (rows: Window[]) => void }) {
  const patch = (i: number, patch: Partial<Window>) => onChange(rows.map((row, j) => i === j ? { ...row, ...patch } : row));
  const { options } = useOperator();
  const time = (minutes: number) => [Math.floor(minutes / 60), minutes % 60].map((n) => String(n).padStart(2, "0")).join(":");
  const fromTime = (value: string) => Number(value.slice(0, 2)) * 60 + Number(value.slice(3));
  return <section className="policy-subform stack">
    <h3>Schedule windows</h3><p className="muted">No selected days means every day. A window can cross midnight; equal times represent a full day.</p>
    {rows.map((row, i) => <fieldset key={i}>
      <legend>Window {i + 1}</legend>
      <div className="form-grid">

        <label className="field">Start<input className="input" type="time" required value={time(row.start_minute)} onChange={(e) => patch(i, { start_minute: fromTime(e.target.value) })} /></label>
        <label className="field">End<input className="input" type="time" required value={time(row.end_minute)} onChange={(e) => patch(i, { end_minute: fromTime(e.target.value) })} /></label>
      </div>
      <MultiSelect legend="Task kinds allowed in this window" options={options.data?.task_kinds ?? []} value={row.kinds} onChange={(kinds) => patch(i, { kinds })} />
      <div className="row" role="group" aria-label={`Days for window ${i + 1}`}>{["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"].map((day, j) =>
        <label className="check" key={day}><input type="checkbox" checked={row.days?.includes(j) ?? false} onChange={(e) => patch(i, { days: e.target.checked ? [...(row.days ?? []), j] : row.days?.filter((d) => d !== j) })} />{day}</label>)}</div>
      <button className="btn small" type="button" onClick={() => onChange(rows.filter((_, j) => i !== j))}>Remove window {i + 1}</button>
    </fieldset>)}
    <div><button className="btn" type="button" onClick={() => onChange([...rows, { kinds: ["movie_search"], start_minute: 0, end_minute: 0 }])}>Add schedule window</button></div>
  </section>;
}


function timeZones(current?: string) {
  const intl = Intl as unknown as { supportedValuesOf?: (key: string) => string[] };
  const zones = intl.supportedValuesOf?.("timeZone") ?? [];
  return Array.from(new Set(["UTC", ...(current ? [current] : []), ...zones]));
}

/** Per-kind concurrency limits. A blank field means no separate limit;
 * limits for kinds not listed here are kept as saved. */
function KindLimits({ value, onChange }: { value: Record<string, number>; onChange: (v: Record<string, number>) => void }) {
  const { options } = useOperator();
  const kinds = withCurrentKinds(options.data?.task_kinds ?? [], value);
  return <section className="policy-subform stack">
    <h3>Limits per task kind</h3><p className="muted">Blank means the kind only counts toward the overall limit.</p>
    <div className="form-grid">{kinds.map((k) => <label className="field" key={k.value}>{k.label}
      <NumberField min={0} max={64} blank={null} placeholder="No separate limit" value={value[k.value]} onChange={(n) => {
        const next = { ...value };
        if (n === undefined) delete next[k.value];
        else next[k.value] = n;
        onChange(next);
      }} />
    </label>)}</div>
  </section>;
}

function withCurrentKinds(kinds: { value: string; label: string }[], value: Record<string, number>) {
  return [...kinds, ...Object.keys(value).filter((k) => !kinds.some((o) => o.value === k)).map((k) => ({ value: k, label: k }))];
}

export function PasswordCard() {
  const [current, setCurrent] = useState("");
  const [next, setNext] = useState("");
  const { busy, run } = useAction();
  return (
    <form
      className="card"
      onSubmit={(e) => {
        e.preventDefault();
        run(() => api.changePassword(current, next).then(() => window.location.reload()), "Password changed; sign in again");
      }}
    >
      <div className="card-head">
        <h2>Operator account</h2>
      </div>
      <div className="card-body form-grid">
        <div className="field">
          <label htmlFor="cur">Current password</label>
          <input id="cur" className="input" type="password" autoComplete="current-password" value={current} onChange={(e) => setCurrent(e.target.value)} required />
        </div>
        <div className="field">
          <label htmlFor="new">New password</label>
          <input id="new" className="input" type="password" autoComplete="new-password" minLength={12} value={next} onChange={(e) => setNext(e.target.value)} required />
          <span className="help">Changing it signs out every session.</span>
        </div>
        <div className="row" style={{ alignSelf: "end" }}>
          <button className="btn" disabled={busy}>Change password</button>
        </div>
      </div>
    </form>
  );
}
