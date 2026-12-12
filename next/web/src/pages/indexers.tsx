import { useState, type FormEvent } from "react";
import { Plus, PlugZap } from "lucide-react";
import { api, type Diagnosis, type Indexer, type IndexerInput } from "../api";
import { Badge, Drawer, ErrorNote, Loading, PageHead, relative, useAction, useLoad } from "../ui";
import { AdvancedHint, AdvancedOnly, MultiSelect, NumberField, slug } from "../components/forms";
import { useOperator } from "../layout/operator";

export const BLANK: IndexerInput = {
  label: "",
  endpoint: "https://",
  daily_request_limit: 100,
  minimum_interval_ms: 2000,
  priority: 25,
  movie_search: true,
  tv_search: true,
  categories: [],
  rate_limit_cooldown_seconds: 900,
  authentication_cooldown_seconds: 3600,
  hourly_request_limit: 0,
  daily_grab_limit: 0,
};

function toInput(i: Indexer): IndexerInput {
  return {
    label: i.label,
    endpoint: i.endpoint,
    daily_request_limit: i.daily_request_limit,
    minimum_interval_ms: i.minimum_interval_ms,
    priority: i.priority,
    movie_search: i.movie_search,
    tv_search: i.tv_search,
    categories: i.categories,
    rate_limit_cooldown_seconds: i.rate_limit_cooldown_seconds,
    authentication_cooldown_seconds: i.authentication_cooldown_seconds,
    hourly_request_limit: i.hourly_request_limit,
    daily_grab_limit: i.daily_grab_limit,
  };
}

function reliabilityTone(r: number): "ok" | "warn" | "danger" {
  if (r >= 0.8) return "ok";
  if (r >= 0.5) return "warn";
  return "danger";
}

export function IndexersPage() {
  const { data, error, reload } = useLoad(api.indexers, [], 30000);
  const [editing, setEditing] = useState<Indexer | "new">();
  return (
    <div>
      <PageHead
        title="Indexers"
        lead="Searched in priority order. Credentials are write-only and never shown again."
        actions={
          <button className="btn primary" onClick={() => setEditing("new")}>
            <Plus size={16} aria-hidden="true" /> Add indexer
          </button>
        }
      />
      {error && <ErrorNote error={error} retry={reload} />}
      {!data && !error && <Loading what="indexers" />}
      {data && (
        <div className="card">
          {data.length === 0 ? (
            <div className="empty">No indexers configured. Add one to begin searching.</div>
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th>Name</th>
                  <th className="num">Priority</th>
                  <th>Searches</th>
                  <th>Reliability (7d)</th>
                  <th>State</th>
                </tr>
              </thead>
              <tbody>
                {[...data]
                  .sort((a, b) => a.priority - b.priority || a.key.localeCompare(b.key))
                  .map((i) => (
                    <tr key={i.key} className="clickable" onClick={() => setEditing(i)}>
                      <td data-label="Name">
                        <a href="#" onClick={(e) => e.preventDefault()}>{i.label}</a> <span className="faint mono">{i.key}</span>
                      </td>
                      <td data-label="Priority" className="num">{i.priority}</td>
                      <td data-label="Searches">{[i.movie_search && "movies", i.tv_search && "TV"].filter(Boolean).join(" + ")}</td>
                      <td data-label="Reliability (7d)" title={i.stats.explanation}>
                        <Badge tone={reliabilityTone(i.stats.reliability)}>{Math.round(i.stats.reliability * 100)}%</Badge>{" "}
                        <span className="faint">{i.stats.requests_today}/{i.daily_request_limit} today</span>
                      </td>
                      <td data-label="State">
                        {!i.enabled ? (
                          <Badge>disabled</Badge>
                        ) : i.cooldown_until_unix_ms ? (
                          <Badge tone="warn">cooling {relative(i.cooldown_until_unix_ms)}</Badge>
                        ) : (
                          <Badge tone="ok">active</Badge>
                        )}
                      </td>
                    </tr>
                  ))}
              </tbody>
            </table>
          )}
        </div>
      )}
      {editing && (
        <IndexerDrawer
          indexer={editing === "new" ? undefined : data?.find((d) => d.key === editing.key) ?? editing}
          onClose={() => setEditing(undefined)}
          onChanged={reload}
        />
      )}
    </div>
  );
}

function IndexerDrawer({ indexer, onClose, onChanged }: { indexer?: Indexer; onClose: () => void; onChanged: () => void }) {
  const isNew = !indexer;
  const { options } = useOperator();
  const [key, setKey] = useState("");
  const [keyTouched, setKeyTouched] = useState(false);
  const [form, setForm] = useState<IndexerInput>(indexer ? toInput(indexer) : BLANK);
  const [credential, setCredential] = useState("");
  const [categories, setCategories] = useState<string[]>(indexer?.categories ?? []);
  const standard = options.data?.indexer_categories ?? [];
  const categoryOptions = [...standard, ...(indexer?.capabilities?.categories ?? []).filter((c) => !standard.some((o) => o.value === c)).map((c) => ({ value: c, label: `Category ${c}` }))];
  const [diagnosis, setDiagnosis] = useState<Diagnosis>();
  const [confirmDelete, setConfirmDelete] = useState(false);
  const { busy, run } = useAction();
  const set = <K extends keyof IndexerInput>(k: K, v: IndexerInput[K]) => setForm((f) => ({ ...f, [k]: v }));

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const input: IndexerInput = {
      ...form,
      categories,
      credential: credential || undefined,
    };
    const ok = await run(() => (isNew ? api.addIndexer(key.trim(), input) : api.updateIndexer(indexer.key, input)), isNew ? "Indexer added (disabled until you enable it)" : "Saved");
    if (ok) {
      setCredential("");
      onChanged();
      if (isNew) onClose();
    }
  };

  return (
    <Drawer title={isNew ? "Add indexer" : indexer.label} onClose={onClose}>
      {!isNew && (
        <div className="stack">
          <div className="row">
            {indexer.enabled ? <Badge tone="ok">enabled</Badge> : <Badge>disabled</Badge>}
            {indexer.has_credential ? <Badge tone="plain">credential set</Badge> : <Badge tone="danger">no credential</Badge>}
            {indexer.cooldown_until_unix_ms && <Badge tone="warn">cooling until {new Date(indexer.cooldown_until_unix_ms).toLocaleTimeString()}</Badge>}
          </div>
          <p className="muted" style={{ margin: 0 }}>{indexer.stats.explanation}</p>
          <div className="row">
            <button className="btn" disabled={busy} onClick={() => run(() => api.testIndexer(indexer.key).then((d) => { setDiagnosis(d); onChanged(); }))}>
              <PlugZap size={16} aria-hidden="true" /> Test connection
            </button>
            <button
              className="btn"
              disabled={busy}
              onClick={() => run(() => api.setIndexerEnabled(indexer.key, !indexer.enabled).then(onChanged), indexer.enabled ? "Disabled" : "Enabled")}
            >
              {indexer.enabled ? "Disable" : "Enable"}
            </button>
            {indexer.cooldown_until_unix_ms && (
              <button className="btn" disabled={busy} onClick={() => run(() => api.clearCooldown(indexer.key).then(onChanged), "Cooldown cleared")}>
                Clear cooldown
              </button>
            )}
          </div>
          {diagnosis && (
            <div className={`banner ${diagnosis.reachable ? "info" : "danger"}`} role="status">
              <div>
                <div className="title">{diagnosis.reachable ? "Reachable" : diagnosis.outcome.replace(/_/g, " ")}</div>
                <div className="muted">{diagnosis.message}</div>
              </div>
            </div>
          )}
          {indexer.capabilities && (
            <dl className="kv">
              <dt>Movie search</dt>
              <dd>{indexer.capabilities.movie_search ? indexer.capabilities.movie_params.join(", ") || "yes" : "no"}</dd>
              <dt>TV search</dt>
              <dd>{indexer.capabilities.tv_search ? indexer.capabilities.tv_params.join(", ") || "yes" : "no"}</dd>
              <dt>Categories</dt>
              <dd>{indexer.capabilities.categories?.length ?? 0}</dd>
            </dl>
          )}
          <dl className="kv">
            <dt>Requests (7d)</dt>
            <dd>{indexer.stats.requests} · {indexer.stats.successes} ok · {indexer.stats.rate_limits} rate-limited · {indexer.stats.authentication_failures} auth failures</dd>
            <dt>Results</dt>
            <dd>{indexer.stats.results_total} ({indexer.stats.empty_results} empty searches)</dd>
            <dt>Latency</dt>
            <dd>{indexer.stats.average_latency_ms} ms average</dd>
          </dl>
        </div>
      )}
      <form className="stack" onSubmit={submit}>
        {isNew && <AdvancedOnly>
          <div className="field">
            <label htmlFor="key">Key</label>
            <input id="key" className="input mono" pattern="[a-z0-9][a-z0-9_\-]{0,55}" value={key} onChange={(e) => { setKeyTouched(true); setKey(e.target.value); }} required />
            <span className="help">Made from the name. Cannot be changed later.</span>
          </div>
        </AdvancedOnly>}
        <div className="form-grid">
          <div className="field">
            <label htmlFor="label">Name</label>
            <input id="label" className="input" value={form.label} onChange={(e) => { set("label", e.target.value); if (isNew && !keyTouched) setKey(slug(e.target.value, 56)); }} required maxLength={120} />
          </div>
          <div className="field">
            <label htmlFor="endpoint">API endpoint</label>
            <input id="endpoint" className="input mono" type="url" value={form.endpoint} onChange={(e) => set("endpoint", e.target.value)} required />
            <span className="help">HTTPS, without query parameters. Changing it disables the indexer until re-tested.</span>
          </div>
        </div>
        <div className="field">
          <label htmlFor="credential">{isNew ? "API key" : "Replace API key"}</label>
          <input
            id="credential"
            className="input"
            type="password"
            autoComplete="off"
            value={credential}
            onChange={(e) => setCredential(e.target.value)}
            required={isNew}
            placeholder={isNew ? "" : "Leave empty to keep the current key"}
          />
        </div>
        <AdvancedHint what="Priority, request limits, cooldowns and categories" />
        <AdvancedOnly>
        <div className="form-grid">
          <div className="field">
            <label htmlFor="priority">Priority</label>
            <NumberField id="priority" min={1} max={100} value={form.priority} onChange={(n) => set("priority", n ?? 0)} />
            <span className="help">1 is searched first.</span>
          </div>
          <div className="field">
            <label htmlFor="limit">Daily request limit</label>
            <NumberField id="limit" min={1} max={10000} value={form.daily_request_limit} onChange={(n) => set("daily_request_limit", n ?? 0)} />
          </div>
          <div className="field">
            <label htmlFor="interval">Minimum interval (ms)</label>
            <NumberField id="interval" min={0} max={60000} value={form.minimum_interval_ms} onChange={(n) => set("minimum_interval_ms", n ?? 0)} />
          </div>
          <div className="field">
            <label htmlFor="rate">Rate-limit cooldown (s)</label>
            <NumberField id="rate" min={0} max={86400} value={form.rate_limit_cooldown_seconds} onChange={(n) => set("rate_limit_cooldown_seconds", n ?? 0)} />
          </div>
          <div className="field">
            <label htmlFor="authcool">Auth-failure cooldown (s)</label>
            <NumberField id="authcool" min={0} max={86400} value={form.authentication_cooldown_seconds} onChange={(n) => set("authentication_cooldown_seconds", n ?? 0)} />
          </div>
          <div className="field">
            <label htmlFor="hourly">Hourly request limit (empty = no limit)</label>
            <NumberField id="hourly" min={0} max={10000} blank={0} zeroBlank value={form.hourly_request_limit} onChange={(n) => set("hourly_request_limit", n ?? 0)} />
          </div>
          <div className="field">
            <label htmlFor="grabs">Daily grab limit (empty = no limit)</label>
            <NumberField id="grabs" min={0} max={10000} blank={0} zeroBlank value={form.daily_grab_limit} onChange={(n) => set("daily_grab_limit", n ?? 0)} />
          </div>
        </div>
        <MultiSelect legend="Categories to search (none = indexer default)" options={categoryOptions} value={categories} onChange={setCategories} />
        </AdvancedOnly>
        <div className="row">
          <label className="check">
            <input type="checkbox" checked={form.movie_search} onChange={(e) => set("movie_search", e.target.checked)} /> Use for movies
          </label>
          <label className="check">
            <input type="checkbox" checked={form.tv_search} onChange={(e) => set("tv_search", e.target.checked)} /> Use for TV
          </label>
        </div>
        <div className="row">
          <button className="btn primary" disabled={busy}>{isNew ? "Add indexer" : "Save changes"}</button>
          {!isNew &&
            (confirmDelete ? (
              <button
                type="button"
                className="btn danger"
                disabled={busy}
                onClick={() => run(() => api.removeIndexer(indexer.key).then(() => { onChanged(); onClose(); }), "Indexer removed; request history kept")}
              >
                Confirm removal
              </button>
            ) : (
              <button type="button" className="btn danger" onClick={() => setConfirmDelete(true)}>
                Remove
              </button>
            ))}
        </div>
      </form>
    </Drawer>
  );
}
