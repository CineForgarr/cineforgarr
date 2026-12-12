import { useEffect, useId, useState, type FormEvent } from "react";
import { BookOpen, Check, Link2, RotateCcw, Search, Settings2, Trash2, Tv } from "lucide-react";
import {
  api, type Candidate, type CollectionView, type LibraryPresetPreview, type LibraryPresetView, type Media, type PresetApplication,
  type ServiceToggle, type SourcePreview, type SourceSettings, type SourceState, type SourceView, type SubscribeRequest,
} from "../api";
import { Dialog } from "../components/Dialog";
import { CardArt } from "../components/TitleCard";
import { NumberField } from "../components/forms";
import { Panel, SectionTitle, Segmented, Switch, Tag } from "../components/primitives";
import { ErrorNote, Loading, message, relative, useLoad, useToast } from "../ui";

const stateMeta: Record<SourceState, { label: string; tone: "ok" | "gold" | "ember" | "muted" }> = {
  ready: { label: "Connected", tone: "ok" },
  simulated: { label: "Simulated", tone: "gold" },
  needs_connection: { label: "Needs setup", tone: "ember" },
  unsupported: { label: "Not supported", tone: "muted" },
};

export function StateTag({ state }: { state: SourceState }) {
  const m = stateMeta[state] ?? stateMeta.unsupported;
  return <Tag tone={m.tone}>{m.label}</Tag>;
}

const mediaLabel = (m: Media) => (m === "movie" ? "Movies" : "Series");
const runnable = (s: SourceState) => s === "ready" || s === "simulated";
const REGION_KEY = "cf.autopilot.region";

function savedRegion() {
  try { return localStorage.getItem(REGION_KEY) || "US"; } catch { return "US"; }
}

/* ---------- title previews ---------- */

const TMDB_POSTER = /^\/[A-Za-z0-9_-]{4,80}\.(jpg|jpeg|png|webp)$/;

/** TMDB artwork only when TMDB is really connected; otherwise the forged title card. */
export function posterURL(c: Candidate, state: SourceState) {
  return state === "ready" && c.poster && TMDB_POSTER.test(c.poster) ? `https://image.tmdb.org/t/p/w185${c.poster}` : undefined;
}

export function TitleStrip({ items, state, label }: { items: Candidate[]; state: SourceState; label: string }) {
  const art = items.some((c) => posterURL(c, state));
  return (
    <div className="fg-title-strip-wrap">
      <ul className="fg-title-strip" aria-label={label}>{items.map((c) => (
        <li key={`${c.media}:${c.tmdb_id}`} className="fg-title-strip__item">
          <div className="cf-poster fg-title-strip__art"><div className="cf-poster__hit" aria-hidden="true"><CardArt title={c.title} year={c.year} poster={posterURL(c, state)} /></div></div>
          <span className="fg-title-strip__name">{c.title}</span>
          <small>{[c.year, c.rating ? `★ ${c.rating.toFixed(1)}` : ""].filter(Boolean).join(" · ")}</small>
        </li>
      ))}</ul>
      {art && <small className="muted">Posters and details from TMDB.</small>}
    </div>
  );
}

/* ---------- library presets ---------- */

function summarize(p: LibraryPresetPreview) {
  let added = 0, changed = 0, off = 0, goals = false;
  for (const c of p.changes) {
    if (c.type === "goals") { goals = true; continue; }
    if (c.type !== "feed") continue;
    const after = c.after as { enabled?: boolean } | undefined;
    if (!c.before) added++;
    else if (after && after.enabled === false) off++;
    else changed++;
  }
  return { added, changed, off, goals };
}

function PresetDialog({ preset, onClose, onApplied }: { preset: LibraryPresetView; onClose: () => void; onApplied: () => void }) {
  const toast = useToast();
  const [region, setRegion] = useState(savedRegion);
  const [services, setServices] = useState<string[]>([]);
  const catalog = useLoad(api.sourceCatalog, []);
  const available = useLoad(() => (preset.uses_services ? api.services(region) : Promise.resolve([] as ServiceToggle[])), [region, preset.uses_services]);
  const choices = preset.uses_services ? { region, services } : {};
  const preview = useLoad(() => api.previewLibraryPreset(preset.key, choices), [preset.key, region, services.join(",")]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const apply = async () => {
    setBusy(true);
    setError("");
    try {
      await api.applyLibraryPreset(preset.key, choices);
      toast(`${preset.label} is now your library preset. You can undo it from Preset history.`);
      onApplied();
      onClose();
    } catch (e) { setError(message(e)); } finally { setBusy(false); }
  };
  const sum = preview.data ? summarize(preview.data) : undefined;
  const sel = preset.profile.selection;
  return (
    <Dialog open onClose={onClose} title={`${preset.label} preset`} wide>
      <div className="fg-preset-dialog">
        <p>{preset.description}</p>
        <dl className="fg-preset-facts">
          <div><dt>Quality order</dt><dd>{sel.quality_fallback.join(" → ")}</dd></div>
          {sel.preferred_languages?.length ? <div><dt>Preferred language</dt><dd>{sel.preferred_languages.join(", ")} (dual-audio allowed)</dd></div> : null}
          <div><dt>Refused</dt><dd>CAM, telesync, DVD and 3D releases</dd></div>
          <div><dt>Storage</dt><dd>{preset.storage_preference[0] === "virtual" ? "Virtual storage first" : "Physical storage"}</dd></div>
          <div><dt>Daily limit</dt><dd>At most {preset.goals.max_admissions_per_day} new titles a day across all sources</dd></div>
          <div><dt>Upgrades</dt><dd>{preset.profile.allow_upgrades ? `Until ${preset.profile.upgrade_cutoff} is reached` : "Off"}</dd></div>
        </dl>
        {preset.uses_services && <fieldset className="fg-preset-services">
          <legend>Your streaming services</legend>
          <RegionPicker value={region} onChange={setRegion} regions={catalog.data?.regions ?? [region]} id="preset-region" />
          {available.error ? <ErrorNote error={available.error} retry={available.reload} /> : !available.data ? <Loading what="services" /> :
            <div className="fg-chip-grid">{available.data.map((s) => {
              const offered = (s.movies || s.series) && runnable(s.state);
              const on = services.includes(s.key);
              return <button key={s.key} type="button" className={`fg-chip${on ? " is-on" : ""}`} aria-pressed={on} disabled={!offered}
                title={offered ? undefined : s.reason || `Not listed in ${region}`}
                onClick={() => setServices((x) => (on ? x.filter((k) => k !== s.key) : [...x, s.key]))}>
                {on && <Check size={14} aria-hidden="true" />} {s.name}{!offered && <small> · not in {region}</small>}
              </button>;
            })}</div>}
          {services.length === 0 && <p className="help">Pick at least one service, or apply now and add services later.</p>}
        </fieldset>}
        <section aria-label="What changes" className="fg-preset-changes">
          <h3>What changes</h3>
          {preview.error ? <ErrorNote error={preview.error} retry={preview.reload} /> : !sum ? <Loading what="preview" /> :
            preview.data!.changes.length === 0 ? <p>Nothing: this preset is already applied exactly.</p> :
              <ul>
                {sum.added > 0 && <li>{sum.added} new source{sum.added === 1 ? "" : "s"} with their own daily and weekly limits</li>}
                {sum.changed > 0 && <li>{sum.changed} source{sum.changed === 1 ? "" : "s"} reset to the preset's settings</li>}
                {sum.off > 0 && <li>{sum.off} source{sum.off === 1 ? "" : "s"} from your previous preset turned off (kept, not deleted)</li>}
                {sum.goals && <li>Library limits set to {preset.goals.max_movies} movies, {preset.goals.max_series} series</li>}
                <li>Quality profile “{preset.profile.label}” {preview.data!.profile_status === "new" ? "created" : preview.data!.profile_status === "same" ? "already present" : "updated"}</li>
              </ul>}
          <p className="help">Your Autopilot mode does not change. Titles already in your library are never removed, and you can undo this from Preset history.</p>
        </section>
        {error && <p role="alert" className="error-text">{error}</p>}
        <div className="row fg-dialog-actions">
          <button type="button" className="btn primary" disabled={busy || !preview.data} onClick={() => void apply()}>{busy ? "Applying…" : `Use ${preset.label}`}</button>
          <button type="button" className="btn" onClick={onClose}>Cancel</button>
        </div>
      </div>
    </Dialog>
  );
}

export function LibraryPresets({ version, changed }: { version: number; changed: () => void }) {
  const list = useLoad(api.libraryPresets, [version]);
  const [open, setOpen] = useState<LibraryPresetView>();
  return (
    <section aria-labelledby="presets-heading">
      <SectionTitle id="presets-heading" kicker="Step 1 · optional" title="Start from a library preset" />
      {list.error ? <ErrorNote error={list.error} retry={list.reload} /> : !list.data ? <Loading what="presets" /> :
        <div className="fg-preset-grid">{list.data.map((p) => (
          <Panel key={p.key} as="article" className={`fg-preset${p.active ? " is-active" : ""}`} aria-labelledby={`preset-${p.key}`}>
            <div className="fg-preset__head">
              <h3 id={`preset-${p.key}`}>{p.label}</h3>
              {p.active ? <Tag tone="ok">In use</Tag> : p.recommended ? <Tag tone="gold">Recommended</Tag> : null}
            </div>
            <p className="fg-preset__tag">{p.tagline}</p>
            <ul className="fg-preset__points">{p.highlights.map((h) => <li key={h}>{h}</li>)}</ul>
            <button type="button" className={`btn${p.active ? "" : " primary"} small`} onClick={() => setOpen(p)} aria-label={`${p.active ? "Review" : "Preview"} ${p.label} preset`}>
              {p.active ? "Review" : "Preview and use"}
            </button>
          </Panel>
        ))}</div>}
      {open && <PresetDialog preset={open} onClose={() => setOpen(undefined)} onApplied={changed} />}
    </section>
  );
}

/* ---------- streaming services ---------- */

function RegionPicker({ value, onChange, regions, id }: { value: string; onChange: (r: string) => void; regions: string[]; id: string }) {
  const names = (() => { try { return new Intl.DisplayNames(undefined, { type: "region" }); } catch { return undefined; } })();
  return (
    <div className="field fg-region">
      <label htmlFor={id}>Region</label>
      <select id={id} className="input" value={value} onChange={(e) => {
        onChange(e.target.value);
        try { localStorage.setItem(REGION_KEY, e.target.value); } catch { /* per-viewer convenience only */ }
      }}>
        {regions.map((r) => <option key={r} value={r}>{names?.of(r) ?? r}</option>)}
      </select>
    </div>
  );
}

export function StreamingServices({ version, changed, regions }: { version: number; changed: () => void; regions: string[] }) {
  const toast = useToast();
  const [region, setRegion] = useState(savedRegion);
  const list = useLoad(() => api.services(region), [region, version]);
  const sources = useLoad(api.sources, [version]);
  const [busy, setBusy] = useState("");
  const toggle = async (s: ServiceToggle, media: Media, on: boolean) => {
    setBusy(`${s.key}:${media}`);
    try {
      if (on) {
        await api.subscribe({ service: s.key, region, media });
        toast(`${s.name} ${mediaLabel(media).toLowerCase()} added as a source.`);
      } else {
        const feed = sources.data?.find((v) => v.feed.kind === "service" && v.feed.params.service === s.key && v.feed.params.region === region && v.feed.media === media);
        if (feed) {
          await api.updateSource(feed.feed.key, settingsOf(feed, { enabled: false }));
          toast(`${s.name} ${mediaLabel(media).toLowerCase()} turned off. Titles already added stay.`);
        }
      }
      changed();
    } catch (e) { toast(message(e)); } finally { setBusy(""); }
  };
  const flip = (s: ServiceToggle, media: Media, v: boolean) => {
    if (busy) return;
    if (v && !runnable(s.state)) { toast(s.reason || "Streaming availability needs a TMDB connection."); return; }
    if (v && !(media === "movie" ? s.movies : s.series)) { toast(`${s.name} has no ${mediaLabel(media).toLowerCase()} listed in ${region}.`); return; }
    void toggle(s, media, v);
  };
  const state = list.data?.[0]?.state;
  return (
    <section aria-labelledby="services-heading">
      <SectionTitle id="services-heading" kicker="Step 2" title="Streaming services" action={state && <StateTag state={state} />} />
      <Panel>
        <div className="fg-section-intro">
          <p>Turn on the services you watch. Autopilot then adds their popular titles, a few a day.</p>
          <RegionPicker value={region} onChange={setRegion} regions={regions.length ? regions : [region]} id="svc-region" />
        </div>
        {list.error ? <ErrorNote error={list.error} retry={list.reload} /> : !list.data ? <Loading what="streaming services" /> : <>
          {state && !runnable(state) && <p className="fg-note" role="note">{list.data[0].reason}</p>}
          <ul className="fg-service-grid" aria-label={`Streaming services in ${region}`}>{list.data.map((s) => {
            const any = s.movies || s.series;
            return <li key={s.key} className={`fg-service${s.movies_on || s.series_on ? " is-on" : ""}`}>
              <div className="fg-service__name"><Tv size={16} aria-hidden="true" /> <strong>{s.name}</strong></div>
              {runnable(s.state) && !any ? <small className="muted">Not available in {region}</small> : <div className="fg-service__toggles">
                <Switch size="sm" label={`${s.name} movies`} checked={s.movies_on} onChange={(v) => flip(s, "movie", v)} />
                <Switch size="sm" label={`${s.name} series`} checked={s.series_on} onChange={(v) => flip(s, "series", v)} />
              </div>}
            </li>;
          })}</ul>
          <small className="help">Streaming availability comes from JustWatch via TMDB{state === "simulated" ? "; on this demo it is simulated" : ""}. Turning a service off never removes titles.</small>
        </>}
      </Panel>
    </section>
  );
}

/* ---------- popular feeds ---------- */

export function PopularFeeds({ version, changed }: { version: number; changed: () => void }) {
  const toast = useToast();
  const catalog = useLoad(api.sourceCatalog, [version]);
  const sources = useLoad(api.sources, [version]);
  const [busy, setBusy] = useState("");
  const [media, setMedia] = useState<Media>("movie");
  const toggle = async (key: string, label: string, on: boolean) => {
    setBusy(key);
    try {
      if (on) await api.subscribe({ option: key });
      else {
        const s = sources.data?.find((v) => v.feed.key === key);
        if (s) await api.updateSource(key, settingsOf(s, { enabled: false }));
      }
      toast(on ? `${label} added as a source.` : `${label} turned off. Titles already added stay.`);
      changed();
    } catch (e) { toast(message(e)); } finally { setBusy(""); }
  };
  const providers = new Map((catalog.data?.providers ?? []).map((p) => [p.key, p]));
  const feeds = catalog.data?.feeds.filter((f) => f.media === media) ?? [];
  return (
    <section aria-labelledby="popular-heading">
      <SectionTitle id="popular-heading" kicker="Step 3" title="Popular and trending" />
      <Panel>
        <div className="fg-section-intro">
          <p>Follow the charts. Each one adds a few well-rated titles a day.</p>
          <Segmented label="Show charts for" value={media} onChange={setMedia} size="sm" options={[{ value: "movie", label: "Movies" }, { value: "series", label: "Series" }]} />
        </div>
        {catalog.error ? <ErrorNote error={catalog.error} retry={catalog.reload} /> : !catalog.data ? <Loading what="charts" /> :
          <ul className="fg-auto-list">{feeds.map((f) => {
            const p = providers.get(f.provider);
            const on = f.subscribed && f.enabled;
            return <li key={f.key}>
              <div><strong>{f.label}</strong> <StateTag state={f.state} />
                <p>{f.blurb}{p?.attribution && f.provider === "simkl" ? ` · Data: ${p.attribution}` : ""}</p>
                {!runnable(f.state) && <small>{f.reason}</small>}</div>
              <Switch hideLabel size="sm" label={`Follow ${f.label}`} checked={on} onChange={(v) => {
                if (busy) return;
                if (v && !runnable(f.state)) toast(f.reason);
                else void toggle(f.key, f.label, v);
              }} />
            </li>;
          })}</ul>}
      </Panel>
    </section>
  );
}

/* ---------- Curator ---------- */

export function CuratorBrowse({ version, changed }: { version: number; changed: () => void }) {
  const toast = useToast();
  const [q, setQ] = useState("");
  const [term, setTerm] = useState("");
  const [media, setMedia] = useState<Media | "">("");
  const list = useLoad(() => api.curator(term, media), [term, media, version]);
  const [busy, setBusy] = useState("");
  const [peek, setPeek] = useState<Record<string, SourcePreview | string>>({});
  useEffect(() => { const t = window.setTimeout(() => setTerm(q), 250); return () => window.clearTimeout(t); }, [q]);
  const preview = async (c: CollectionView) => {
    if (peek[c.key]) { setPeek(({ [c.key]: _drop, ...rest }) => rest); return; }
    setPeek((p) => ({ ...p, [c.key]: "" }));
    try {
      const p = await api.previewSource({ collection: c.key });
      setPeek((all) => ({ ...all, [c.key]: p.error ? p.error : p.items.length ? p : p.reason || "No titles right now." }));
    } catch (e) { setPeek((all) => ({ ...all, [c.key]: message(e) })); }
  };
  const follow = async (c: CollectionView) => {
    setBusy(c.key);
    try {
      await api.subscribe({ collection: c.key });
      toast(`Following “${c.title}”.`);
      changed();
    } catch (e) { toast(message(e)); } finally { setBusy(""); }
  };
  return (
    <section aria-labelledby="curator-heading">
      <SectionTitle id="curator-heading" kicker="Step 4" title="Curator collections" />
      <Panel>
        <div className="fg-curator-search">
          <div className="field">
            <label htmlFor="curator-q">Search collections</label>
            <div className="fg-input-icon"><Search size={15} aria-hidden="true" />
              <input id="curator-q" className="input" type="search" value={q} maxLength={80} placeholder="family, sci-fi, crime…" onChange={(e) => setQ(e.target.value)} /></div>
          </div>
          <Segmented label="Collection type" value={media || "all"} size="sm" onChange={(v) => setMedia(v === "all" ? "" : v as Media)}
            options={[{ value: "all", label: "All" }, { value: "movie", label: "Movies" }, { value: "series", label: "Series" }]} />
        </div>
        {list.error ? <ErrorNote error={list.error} retry={list.reload} /> : !list.data ? <Loading what="collections" /> :
          list.data.length === 0 ? <p className="muted">No collection matches “{term}”.</p> :
            <ul className="fg-curator-grid">{list.data.map((c) => (
              <li key={c.key} className="fg-curator">
                <div className="fg-curator__head"><BookOpen size={15} aria-hidden="true" /> <strong>{c.title}</strong> <small>{mediaLabel(c.media)}</small></div>
                <p>{c.description}</p>
                <details><summary>How it picks titles</summary><small>{c.explain}</small></details>
                {c.key in peek && <div role="status" aria-live="polite">{peek[c.key] === "" ? <p className="muted">Loading titles…</p> :
                  typeof peek[c.key] === "string" ? <p className="error-text">{peek[c.key] as string}</p> :
                    <TitleStrip items={(peek[c.key] as SourcePreview).items} state={(peek[c.key] as SourcePreview).state} label={`Titles in ${c.title}`} />}</div>}
                <div className="row">
                  {c.subscribed ? <Tag tone="ok">Following</Tag> :
                    <button type="button" className="btn small" disabled={busy === c.key} onClick={() => void follow(c)} aria-label={`Follow ${c.title}`}>Follow</button>}
                  <button type="button" className="btn small" aria-expanded={c.key in peek && peek[c.key] !== ""} onClick={() => void preview(c)}
                    aria-label={`${c.key in peek ? "Hide" : "Preview"} titles in ${c.title}`}>{c.key in peek ? "Hide" : "Preview"}</button>
                </div>
              </li>
            ))}</ul>}
      </Panel>
    </section>
  );
}

/* ---------- list URL ---------- */

export function ListByURL({ changed }: { changed: () => void }) {
  const toast = useToast();
  const [url, setUrl] = useState("");
  const [media, setMedia] = useState<Media>("movie");
  const [preview, setPreview] = useState<SourcePreview>();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const req = (): SubscribeRequest => ({ url: url.trim(), media });
  const check = async (e?: FormEvent) => {
    e?.preventDefault();
    setBusy(true); setError(""); setPreview(undefined);
    try { setPreview(await api.previewSource(req())); } catch (err) { setError(message(err)); } finally { setBusy(false); }
  };
  const add = async () => {
    setBusy(true); setError("");
    try {
      const f = await api.subscribe(req());
      toast(`${f.label} added. It syncs with every discovery run.`);
      setUrl(""); setPreview(undefined);
      changed();
    } catch (err) { setError(message(err)); } finally { setBusy(false); }
  };
  const supported = preview && preview.parsed?.supported !== false && preview.state !== "unsupported";
  return (
    <section aria-labelledby="url-heading">
      <SectionTitle id="url-heading" kicker="Step 5 · optional" title="Add a list by its address" />
      <Panel>
        <form className="fg-url-form" onSubmit={(e) => void check(e)}>
          <div className="field">
            <label htmlFor="list-url">List address</label>
            <div className="fg-input-icon"><Link2 size={15} aria-hidden="true" />
              <input id="list-url" className="input" type="url" inputMode="url" autoComplete="off" spellCheck={false} maxLength={300} value={url}
                placeholder="https://www.themoviedb.org/list/…" onChange={(e) => { setUrl(e.target.value); setPreview(undefined); }} /></div>
            <span className="help">Public TMDB, Trakt and MDBList lists sync once their provider is connected. IMDb lists and Trakt watchlists are recognised but not synced.</span>
          </div>
          <Segmented label="This list holds" value={media} onChange={(m) => { setMedia(m); setPreview(undefined); }} size="sm" options={[{ value: "movie", label: "Movies" }, { value: "series", label: "Series" }]} />
          <button type="submit" className="btn" disabled={busy || url.trim().length < 12}>{busy && !preview ? "Checking…" : "Check list"}</button>
        </form>
        {error && <p role="alert" className="error-text">{error}</p>}
        {preview && <div className="fg-url-preview" role="status" aria-live="polite">
          <div className="row"><strong>{preview.parsed?.label ?? preview.feed.label}</strong> <StateTag state={supported ? preview.state : "unsupported"} /></div>
          {!supported ? <p>{preview.reason}</p> : <>
            {!runnable(preview.state) && <p>{preview.reason} You can add it now; it starts syncing once connected.</p>}
            {preview.error && <p className="error-text">{preview.error}</p>}
            {preview.items.length > 0 && <><p className="muted">First titles in this list:</p>
              <TitleStrip items={preview.items} state={preview.state} label="First titles in this list" /></>}
            <button type="button" className="btn primary" disabled={busy} onClick={() => void add()}>Add this list</button>
          </>}
        </div>}
      </Panel>
    </section>
  );
}

/* ---------- your sources ---------- */

function settingsOf(v: SourceView, patch: Partial<SourceSettings> = {}): SourceSettings {
  const f = v.feed;
  return { enabled: f.enabled, max_items: f.max_items, max_per_day: f.max_per_day, max_per_week: f.max_per_week,
    min_rating: f.min_rating ?? 0, series_monitor: f.media === "series" ? f.series_monitor : undefined, ...patch };
}

function originLabel(origin: string) {
  if (origin.startsWith("preset:")) return `From the ${origin.slice(7).split("@")[0]} preset`;
  return { service: "Streaming service", curator: "Curator", url: "Pasted list", feed: "Chart" }[origin] ?? origin;
}

function SourceEditor({ v, onDone }: { v: SourceView; onDone: () => void }) {
  const toast = useToast();
  const id = useId();
  const [s, setS] = useState(() => settingsOf(v));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (s.max_per_day > s.max_per_week) { setError("The daily limit cannot be higher than the weekly limit."); return; }
    setBusy(true); setError("");
    try { await api.updateSource(v.feed.key, s); toast(`${v.feed.label} saved.`); onDone(); } catch (err) { setError(message(err)); } finally { setBusy(false); }
  };
  return (
    <form className="fg-source-editor" onSubmit={(e) => void save(e)} aria-label={`Settings for ${v.feed.label}`}>
      <Switch label="Active" description="Off keeps the source and its titles but stops new additions." checked={s.enabled} onChange={(enabled) => setS({ ...s, enabled })} />
      <div className="fg-source-editor__grid">
        <div className="field"><label htmlFor={`${id}-d`}>New titles per day</label>
          <NumberField id={`${id}-d`} min={0} max={50} value={s.max_per_day} onChange={(n) => setS({ ...s, max_per_day: n ?? 0 })} /></div>
        <div className="field"><label htmlFor={`${id}-w`}>New titles per week</label>
          <NumberField id={`${id}-w`} min={0} max={200} value={s.max_per_week} onChange={(n) => setS({ ...s, max_per_week: n ?? 0 })} /></div>
        <div className="field"><label htmlFor={`${id}-n`}>Titles read per sync</label>
          <NumberField id={`${id}-n`} min={20} max={200} value={s.max_items} onChange={(n) => setS({ ...s, max_items: n ?? 20 })} /></div>
        <div className="field"><label htmlFor={`${id}-r`}>Minimum rating</label>
          <NumberField id={`${id}-r`} min={0} max={10} decimals blank={0} zeroBlank placeholder="Any" value={s.min_rating} onChange={(n) => setS({ ...s, min_rating: n ?? 0 })} /></div>
        {v.feed.media === "series" && <div className="field"><label htmlFor={`${id}-m`}>For new series, follow</label>
          <select id={`${id}-m`} className="input" value={s.series_monitor || "future"} onChange={(e) => setS({ ...s, series_monitor: e.target.value })}>
            <option value="future">New episodes only</option><option value="all">All episodes</option><option value="missing">Missing episodes</option>
          </select></div>}
      </div>
      {error && <p role="alert" className="error-text">{error}</p>}
      <div className="row"><button type="submit" className="btn primary small" disabled={busy}>Save</button><button type="button" className="btn small" onClick={onDone}>Cancel</button></div>
    </form>
  );
}

export function YourSources({ version, changed }: { version: number; changed: () => void }) {
  const toast = useToast();
  const list = useLoad(api.sources, [version], 60000);
  const [editing, setEditing] = useState("");
  const [removing, setRemoving] = useState<SourceView>();
  const remove = async (v: SourceView) => {
    try { await api.removeSource(v.feed.key); toast(`${v.feed.label} removed. Titles it added stay in your library.`); changed(); }
    catch (e) { toast(message(e)); } finally { setRemoving(undefined); }
  };
  const on = list.data?.filter((v) => v.feed.enabled).length ?? 0;
  return (
    <section aria-labelledby="sources-heading">
      <SectionTitle id="sources-heading" title="Your sources" action={list.data && <span className="fg-count" aria-label={`${on} active sources`}>{on}</span>} />
      <Panel>
        {list.error ? <ErrorNote error={list.error} retry={list.reload} /> : !list.data ? <Loading what="sources" /> :
          list.data.length === 0 ? <p className="muted">No sources yet. Pick a preset, a streaming service, a chart or a collection above.</p> :
            <ul className="fg-auto-list fg-sources">{list.data.map((v) => (
              <li key={v.feed.key} className={v.feed.enabled ? "" : "is-off"}>
                <div className="fg-source__main">
                  <div className="row"><strong>{v.feed.label}</strong> <StateTag state={v.state} />{!v.feed.enabled && <Tag>Off</Tag>}</div>
                  <p>{mediaLabel(v.feed.media)} · {originLabel(v.feed.origin)} · up to {v.feed.max_per_day}/day, {v.feed.max_per_week}/week{v.feed.min_rating ? ` · rating ≥ ${v.feed.min_rating}` : ""}</p>
                  <small>{!runnable(v.state) ? v.reason : v.last_run_at ? `Last run ${relative(v.last_run_at)}: read ${v.last_items}, added ${v.last_admitted}${v.last_error ? ` · ${v.last_error}` : ""}` : "Not run yet"}</small>
                </div>
                <div className="row">
                  <button type="button" className="btn small" aria-expanded={editing === v.feed.key} onClick={() => setEditing(editing === v.feed.key ? "" : v.feed.key)} aria-label={`Settings for ${v.feed.label}`}><Settings2 size={14} aria-hidden="true" /> Settings</button>
                  <button type="button" className="btn small danger" onClick={() => setRemoving(v)} aria-label={`Remove ${v.feed.label}`}><Trash2 size={14} aria-hidden="true" /> Remove</button>
                </div>
                {editing === v.feed.key && <SourceEditor v={v} onDone={() => { setEditing(""); changed(); }} />}
              </li>
            ))}</ul>}
        <small className="help">Each title is added once, however many sources list it. When a title leaves a list, it stays in your library.</small>
      </Panel>
      {removing && <Dialog open onClose={() => setRemoving(undefined)} title={`Remove ${removing.feed.label}?`}>
        <p>Autopilot stops reading this source. Titles it already added stay in your library, with their history.</p>
        <div className="row fg-dialog-actions"><button type="button" className="btn danger" onClick={() => void remove(removing)} data-autofocus>Remove source</button>
          <button type="button" className="btn" onClick={() => setRemoving(undefined)}>Keep it</button></div>
      </Dialog>}
    </section>
  );
}

/* ---------- provider status and preset history ---------- */

export function ProviderStatus({ version }: { version: number }) {
  const catalog = useLoad(api.sourceCatalog, [version]);
  return (
    <details className="fg-providers">
      <summary>Connections and supported sources</summary>
      {catalog.error ? <ErrorNote error={catalog.error} retry={catalog.reload} /> : !catalog.data ? <Loading what="connections" /> :
        <ul className="fg-auto-list">{catalog.data.providers.map((p) => (
          <li key={p.key}><div><strong>{p.name}</strong> <StateTag state={p.state} /><p>{p.reason}</p>
            {p.needs && !runnable(p.state) && p.state !== "unsupported" && <small>Needs: {p.needs}</small>}
            <small>{p.contract} <a href={p.docs} target="_blank" rel="noreferrer noopener">Documentation</a></small>
            {p.attribution && <small>{p.attribution}</small>}</div></li>
        ))}</ul>}
    </details>
  );
}

export function PresetHistory({ version, changed }: { version: number; changed: () => void }) {
  const toast = useToast();
  const list = useLoad(api.presetHistory, [version]);
  const [busy, setBusy] = useState(0);
  const undo = async (a: PresetApplication) => {
    setBusy(a.id);
    try {
      const r = await api.rollbackPreset(a.id);
      toast(r.kept_operator_changes.length ? `Undone. ${r.kept_operator_changes.length} setting(s) you changed afterwards were kept.` : "Undone. Your previous sources and limits are back.");
      changed();
    } catch (e) { toast(message(e)); } finally { setBusy(0); }
  };
  if (!list.data?.length && !list.error) return null;
  return (
    <details className="fg-providers">
      <summary>Preset history</summary>
      {list.error ? <ErrorNote error={list.error} retry={list.reload} /> :
        <ul className="fg-auto-list">{list.data!.map((a, i) => (
          <li key={a.id}><div><strong>{a.preset}</strong> <small>v{a.version} · {relative(a.at)} · {a.changes.length} changes</small>
            {a.rolled_back_at ? <p>Undone {relative(a.rolled_back_at)}</p> : null}</div>
            {!a.rolled_back_at && a.changes.length > 0 && <button type="button" className="btn small" disabled={!!busy} onClick={() => void undo(a)}
              aria-label={`Undo ${a.preset} preset applied ${relative(a.at)}`}><RotateCcw size={14} aria-hidden="true" /> Undo{i > 0 ? " (older)" : ""}</button>}</li>
        ))}</ul>}
    </details>
  );
}
