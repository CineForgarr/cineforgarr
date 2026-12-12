import { useEffect, useRef, useState, type FormEvent, type MutableRefObject } from "react";
import { api, type Goals, type Indexer, type KingdomPlan, type KingdomStatus, type Profile } from "../api";
import { ErrorNote, Link, Loading, message, useLoad } from "../ui";
import { ImageHeader } from "./premium";
import { BLANK } from "./indexers";
import { NumberField, slug } from "../components/forms";
import { useOperator } from "../layout/operator";

/** Getting Started: nine plain-language steps. Progress and draft choices
 * are saved on the server after every step, so setup resumes where it was
 * left, on any device. Steps may save configuration (an indexer, a quality
 * profile), but the operating mode changes only on the last step, after an
 * explicit confirmation. */
type Need = "required" | "recommended" | "optional";
const steps: { key: string; title: string; need: Need }[] = [
  { key: "welcome", title: "Welcome", need: "required" },
  { key: "mediaserver", title: "Media server", need: "optional" },
  { key: "storage", title: "Storage", need: "required" },
  { key: "sources", title: "Indexers", need: "recommended" },
  { key: "quality", title: "Quality", need: "required" },
  { key: "preferences", title: "Language and upgrades", need: "optional" },
  { key: "automation", title: "Automation", need: "required" },
  { key: "review", title: "Review and health", need: "required" },
  { key: "activate", title: "Confirm and turn on", need: "required" },
];
const needText: Record<Need, string> = { required: "Required", recommended: "Recommended", optional: "Optional" };

/** Draft choices: the reviewed plan plus defaults used elsewhere. */
interface Draft extends KingdomPlan {
  movie_profile?: string;
  series_profile?: string;
  language?: string;
  upgrades?: "yes" | "no";
  series_monitor?: string;
  destination?: string;
}
const recommended: Draft = { mode: "assisted", storage: "virtual", library: "fresh", discovery: "later", upgrades: "yes", series_monitor: "all", language: "" };
const modeText = {
  manual: ["Manual", "Nothing runs in the background. You add titles and press Search yourself."],
  assisted: ["Assisted", "Titles you add are searched and downloaded in the background. Suggestions from discovery wait for your approval."],
  autopilot: ["Autopilot", "Titles you add are searched in the background, and discovered titles are added automatically within your limits."],
} as const;
const targetOf = (m: KingdomPlan["mode"]) => (m === "manual" ? "off" : m === "autopilot" ? "autonomous" : "assisted");
const modeName = (m: string) => (m === "off" ? "Manual" : m === "autonomous" ? "Autopilot" : m === "assisted" ? "Assisted" : "Shadow");
const draftKeys = ["mode", "storage", "library", "discovery", "movie_profile", "series_profile", "language", "upgrades", "series_monitor", "destination"] as const;

/** A step may register work to finish before moving forward (for example
 * creating the chosen quality profiles). It returns an error message or
 * nothing. */
type Commit = MutableRefObject<(() => Promise<string | void>) | undefined>;

export function OnboardingPage() {
  const status = useLoad(api.kingdom);
  const { prefsLoaded } = useOperator();
  return (
    <div className="stack">
      <ImageHeader title="Getting Started" art="forge" description="Set up Cineforgarr one step at a time. Your progress is saved, you can go back at any time, and nothing is switched on until you confirm at the end." />
      {status.error ? <ErrorNote error={status.error} retry={status.reload} /> : status.data && prefsLoaded ? <Wizard saved={status.data} /> : <Loading what="setup" />}
    </div>
  );
}

function Wizard({ saved }: { saved: KingdomStatus }) {
  const { setup, savePrefs, automation } = useOperator();
  const known = steps.map((s) => s.key);
  const [status, setStatus] = useState(saved);
  const [step, setStep] = useState(Math.min(Math.max(setup.step, 0), steps.length - 1));
  const [skipped, setSkipped] = useState<string[]>(setup.skipped.filter((k) => known.includes(k)));
  const [plan, setPlan] = useState<Draft>(() => {
    const stored = Object.fromEntries(Object.entries(setup.plan).filter(([k]) => (draftKeys as readonly string[]).includes(k)));
    return { ...recommended, ...(saved.review?.plan ?? {}), ...(stored as Partial<Draft>) };
  });
  // The latest draft, readable synchronously: a step's commit may update it
  // just before navigation saves progress.
  const planRef = useRef(plan);
  const [saveError, setSaveError] = useState<string>();
  const [stepError, setStepError] = useState<string>();
  const [moving, setMoving] = useState(false);
  const commit: Commit = useRef(undefined);
  const heading = useRef<HTMLHeadingElement>(null);
  const persist = (next: { step?: number; skipped?: string[]; plan?: Draft }) => {
    const p = next.plan ?? planRef.current;
    const draft = Object.fromEntries(draftKeys.filter((k) => p[k] !== undefined && p[k] !== "").map((k) => [k, String(p[k])]));
    savePrefs({ setup: { step: next.step ?? step, skipped: next.skipped ?? skipped, plan: draft } })
      .then(() => setSaveError(undefined))
      .catch((err: unknown) => setSaveError(`Your progress was not saved: ${message(err)}. Check the connection and try again.`));
  };
  const go = async (n: number, skip = false) => {
    if (moving) return;
    setStepError(undefined);
    if (n > step && !skip && commit.current) {
      setMoving(true);
      const err = await commit.current().catch((e: unknown) => message(e));
      setMoving(false);
      if (err) { setStepError(err); return; }
    }
    const key = steps[step].key;
    const nextSkipped = skip ? [...new Set([...skipped, key])] : n > step ? skipped.filter((k) => k !== key) : skipped;
    commit.current = undefined;
    setSkipped(nextSkipped);
    setStep(n);
    persist({ step: n, skipped: nextSkipped });
    window.scrollTo({ top: 0 });
    setTimeout(() => heading.current?.focus(), 50);
  };
  const update = (patch: Partial<Draft>) => {
    const next = { ...planRef.current, ...patch };
    planRef.current = next;
    setPlan(next);
    persist({ plan: next });
  };
  const current = steps[step];
  return (
    <section className="card card-body stack" aria-label="Getting Started">
      <ol className="cf-stepper" aria-label="Steps">
        {steps.map((s, n) => (
          <li key={s.key}>
            <button type="button" className={`cf-stepper__step${n === step ? " is-current" : ""}${skipped.includes(s.key) ? " is-skipped" : ""}`} aria-current={n === step ? "step" : undefined}
              disabled={moving} onClick={() => void go(n)} title={s.title}>
              <span className="cf-stepper__num" aria-hidden="true">{n + 1}</span>
              <span className="cf-stepper__label">{s.title}{skipped.includes(s.key) ? " (skipped)" : ""}</span>
            </button>
          </li>
        ))}
      </ol>
      <p className="muted no-margin">Step {step + 1} of {steps.length} · <span className={`cf-need cf-need--${current.need}`}>{needText[current.need]}</span></p>
      <h2 className="no-margin" tabIndex={-1} ref={heading}>{current.title}</h2>
      {current.key === "welcome" && <WelcomeStep plan={plan} update={update} />}
      {current.key === "mediaserver" && <MediaServerStep />}
      {current.key === "storage" && <StorageStep plan={plan} status={status} update={update} commit={commit} />}
      {current.key === "sources" && <IndexerStep status={status} />}
      {current.key === "quality" && <QualityStep plan={plan} update={update} commit={commit} />}
      {current.key === "preferences" && <PreferencesStep plan={plan} update={update} commit={commit} />}
      {current.key === "automation" && <AutomationStep plan={plan} update={update} />}
      {current.key === "review" && <ReviewStep plan={plan} skipped={skipped} status={status} goTo={(n) => void go(n)} />}
      {current.key === "activate" && <ActivateStep plan={plan} status={status} onStatus={(s) => { setStatus(s); automation.reload(); }} goTo={(n) => void go(n)} />}
      {stepError && <p className="error-text" role="alert">{stepError}</p>}
      {saveError && <p className="error-text" role="alert">{saveError}</p>}
      <div className="row cf-wizard-nav">
        {step > 0 && <button className="btn" type="button" disabled={moving} onClick={() => void go(step - 1)}>Back</button>}
        {step < steps.length - 1 && <button className="btn primary" type="button" disabled={moving} onClick={() => void go(step + 1)}>{moving ? "Saving…" : "Continue"}</button>}
        {current.need !== "required" && step < steps.length - 1 && <button className="btn" type="button" disabled={moving} onClick={() => void go(step + 1, true)}>Skip this step</button>}
      </div>
    </section>
  );
}

function Choice({ name, value, current, onPick, title, text, disabled, badge }: { name: string; value: string; current: string; onPick: (v: string) => void; title: string; text: string; disabled?: string; badge?: string }) {
  return (
    <label className={`cf-choice${current === value ? " is-on" : ""}${disabled ? " is-disabled" : ""}`}>
      <input type="radio" name={name} value={value} checked={current === value} disabled={!!disabled} onChange={() => onPick(value)} />
      <span>
        <strong>{title}</strong>{badge && <span className="cf-choice__badge">{badge}</span>}
        <span className="cf-choice__text">{disabled ?? text}</span>
      </span>
    </label>
  );
}

function Note({ note }: { note?: { ok: boolean; text: string } }) {
  return note ? <p className={note.ok ? "" : "error-text"} role={note.ok ? "status" : "alert"}>{note.text}</p> : null;
}

function WelcomeStep({ plan, update }: { plan: Draft; update: (p: Partial<Draft>) => void }) {
  return (
    <div className="stack">
      <p className="no-margin">Cineforgarr finds, downloads and organises movies and TV series for you. You tell it what you want; it searches your indexers, picks the best release for your quality settings and places it where your media server can play it.</p>
      <ul className="list">
        <li><strong>Takes about 5 minutes.</strong> Each step explains what it does and suggests a sensible choice.</li>
        <li><strong>You can stop at any time.</strong> Progress is saved and you can come back later from Settings → Getting Started.</li>
        <li><strong>Nothing switches on by itself.</strong> Background work starts only when you confirm on the last step.</li>
      </ul>
      <fieldset className="stack">
        <legend>Are you starting fresh or moving from Radarr or Sonarr?</legend>
        <Choice name="library" value="fresh" current={plan.library} onPick={(v) => update({ library: v as Draft["library"] })} title="Start fresh" badge="Recommended" text="Add the movies and series you want, one at a time." />
        <Choice name="library" value="migrate" current={plan.library} onPick={(v) => update({ library: v as Draft["library"] })} title="Move from Radarr or Sonarr" text="After setup, preview your exported library. Imported titles stay unmonitored until you review them." />
      </fieldset>
      {plan.library === "migrate" && <p className="muted no-margin">The migration preview is under Settings → Radarr / Sonarr migration. Finish these steps first so your quality profiles exist.</p>}
    </div>
  );
}

function MediaServerStep() {
  const infra = useLoad(api.infrastructure);
  const servers = (infra.data?.integrations ?? []).filter((i) => /silo|plex|jellyfin|emby/i.test(i.name));
  return (
    <div className="stack">
      <p className="no-margin">Your media server (for example Silo) is the app you watch on. Cineforgarr places titles in the library folder it reads and, where supported, asks it to look for new titles straight away.</p>
      {infra.error ? <ErrorNote error={infra.error} retry={infra.reload} /> : !infra.data ? <Loading what="media servers" /> :
        servers.length === 0
          ? <p className="banner warn no-margin">No media server connection is configured on this server.</p>
          : <ul className="list">{servers.map((s) => <li key={s.name}><strong>{s.name}</strong> · {s.status}{s.features.length ? <div className="muted small-text">{s.features.join(" · ")}</div> : null}</li>)}</ul>}
      <div className="banner info stack" role="note">
        <div className="title">What is supported in this version</div>
        <ul className="list no-margin">
          <li><strong>Silo</strong>: supported. Its connection is set in the server's configuration file by whoever installed Cineforgarr; it cannot be entered here yet.</li>
          <li><strong>Plex, Jellyfin and Emby</strong>: not supported yet. They can usually read the library folder on their own, but Cineforgarr cannot ask them to refresh, and this has not been tested.</li>
        </ul>
      </div>
      <p className="muted no-margin">You can skip this step: titles are still downloaded and placed in your library.</p>
    </div>
  );
}

function StorageStep({ plan, status, update, commit }: { plan: Draft; status: KingdomStatus; update: (p: Partial<Draft>) => void; commit: Commit }) {
  const { options } = useOperator();
  const dests = options.data?.storage_destinations ?? [];
  const available = dests.filter((d) => d.available);
  const pick = (v: string) => update({ storage: v as Draft["storage"], movies_storage: undefined, television_storage: undefined });
  useEffect(() => {
    if (plan.storage === "virtual" && !plan.destination && available[0]) update({ destination: available.find((d) => d.default_for.length > 0)?.key ?? available[0].key });
  }); // eslint-disable-line react-hooks/exhaustive-deps
  commit.current = async () => {
    if (plan.storage === "virtual" && !status.virtual_fixture && available.length === 0) return "Virtual storage is not available on this server. Choose “Decide later”, or connect a storage service first.";
  };
  return (
    <div className="stack">
      <fieldset className="stack">
        <legend>Where should your library's files live?</legend>
        <Choice name="storage" value="virtual" current={plan.storage} onPick={pick} title="Virtual library" badge="Recommended"
          text="Files are streamed on demand from your storage service, so they take almost no local disk space. Your media server sees ordinary files."
          disabled={status.virtual_fixture || available.length ? undefined : "Not available on this server: no storage service is connected."} />
        <Choice name="storage" value="physical" current={plan.storage} onPick={pick} title="Files on local disks or a NAS" text="" disabled="Not available in this version. It is being built and tested; nothing here will copy or move files." />
        <Choice name="storage" value="hybrid" current={plan.storage} onPick={pick} title="Both (virtual and local disks)" text="" disabled="Not available in this version." />
        <Choice name="storage" value="later" current={plan.storage} onPick={pick} title="Decide later" text="You can still add titles, but only Manual mode can be turned on until storage is chosen." />
      </fieldset>
      {plan.storage === "virtual" && available.length > 0 && (
        <label className="field">Default place for new titles
          <select className="input" value={plan.destination ?? ""} onChange={(e) => update({ destination: e.target.value })}>
            {dests.map((d) => <option key={d.key} value={d.key} disabled={!d.available}>{d.label}{d.available ? "" : " (not available)"}</option>)}
          </select>
          <span className="help">{dests.find((d) => d.key === plan.destination)?.description || "You can add more destinations later in Settings → Storage."}</span>
        </label>
      )}
      {status.virtual_fixture && <p className="muted no-margin">This server uses synthetic test storage: titles are simulated, nothing is downloaded and nothing plays.</p>}
    </div>
  );
}

/** An indexer the server will accept for activation: turned on, holding a
 * key, tested, and offering a search it is allowed to use. */
const searchReady = (i: Indexer) => i.enabled && i.has_credential && !!i.capabilities &&
  ((i.movie_search && i.capabilities.movie_search) || (i.tv_search && i.capabilities.tv_search));

function IndexerStep({ status }: { status: KingdomStatus }) {
  const indexers = useLoad(api.indexers);
  const [name, setName] = useState("");
  const [endpoint, setEndpoint] = useState("https://");
  const [key, setKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<{ ok: boolean; text: string }>();
  const act = async (fn: () => Promise<unknown>, ok: string) => {
    setBusy(true); setNote(undefined);
    try { await fn(); setNote({ ok: true, text: ok }); indexers.reload(); } catch (err) { setNote({ ok: false, text: message(err) }); } finally { setBusy(false); }
  };
  const add = (e: FormEvent) => {
    e.preventDefault();
    void act(() => api.addIndexer(slug(name), { ...BLANK, label: name.trim(), endpoint: endpoint.trim(), credential: key }), "Indexer added. Test it, then turn it on.");
  };
  const test = (k: string, label: string) => act(() => api.testIndexer(k).then((d) => {
    if (!d.reachable) throw new Error(`${label} did not answer the test: ${d.message || "no reply"}. Check the address and API key, then try again.`);
  }), `${label} answered the test.`);
  const list = indexers.data ?? [];
  return (
    <div className="stack">
      <p className="no-margin">An indexer is a Usenet search service. Cineforgarr asks it for releases of the titles you want. Without at least one working indexer, nothing can be found.</p>
      {indexers.error && <ErrorNote error={indexers.error} retry={indexers.reload} />}
      {list.map((i) => (
        <div key={i.key} className="cf-add-result">
          <div className="cf-add-result__id"><strong>{i.label}</strong><div className="muted small-text">{searchReady(i) ? "Tested and turned on" : i.enabled ? "Turned on, but not tested yet" : i.capabilities ? "Tested, not turned on yet" : "Added, not tested or turned on yet"}</div></div>
          <div className="row">
            <button type="button" className="btn" disabled={busy} onClick={() => void test(i.key, i.label)}>Test connection</button>
            {!i.enabled && <button type="button" className="btn primary" disabled={busy} onClick={() => void act(() => api.setIndexerEnabled(i.key, true), `${i.label} is turned on.`)}>Turn on</button>}
          </div>
        </div>
      ))}
      {indexers.data && list.some(searchReady) && <p className="banner info no-margin" role="status">You have a working indexer. You can add more later under Indexers.</p>}
      {indexers.data && list.length > 0 && !list.some(searchReady) && <p className="banner warn no-margin" role="status">Test an indexer and turn it on. Assisted and Autopilot cannot start until one passes the test.</p>}
      {indexers.data && !list.length && status.synthetic_indexer && (
        <div className="banner info stack">
          <p className="no-margin">This is a test install. You can use the built-in <strong>synthetic test indexer</strong>: it returns made-up releases and never contacts the internet.</p>
          <div><button type="button" className="btn primary" disabled={busy} onClick={() => void act(async () => {
            const made = await api.addSyntheticIndexer();
            const d = await api.testIndexer(made.key);
            if (!d.reachable) throw new Error(`The synthetic test indexer did not answer: ${d.message || "no reply"}.`);
            await api.setIndexerEnabled(made.key, true);
          }, "The synthetic test indexer is added, tested and turned on.")}>Use the synthetic test indexer</button></div>
        </div>
      )}
      {/* Results show next to the buttons, not below the form, so they are on screen on a phone. */}
      <Note note={note} />
      {indexers.data && !list.length && (
        <form className="stack" onSubmit={add} aria-label="Add an indexer">
          <div className="form-grid">
            <label className="field">Name<input className="input" required maxLength={120} value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. My indexer" /></label>
            <label className="field">Address (URL)<input className="input mono" type="url" required inputMode="url" autoCapitalize="none" autoCorrect="off" value={endpoint} onChange={(e) => setEndpoint(e.target.value)} /><span className="help">From your indexer's API page, starting with https://</span></label>
            <label className="field">API key<input className="input" type="password" required autoComplete="off" value={key} onChange={(e) => setKey(e.target.value)} /><span className="help">Stored encrypted and never shown again.</span></label>
          </div>
          <div><button className="btn primary" disabled={busy || !name.trim()}>Add indexer</button></div>
        </form>
      )}
      <p className="muted no-margin">Prowlarr is not needed: Cineforgarr manages indexers itself. Torrent trackers are not supported.</p>
    </div>
  );
}

const presetValue = (key: string) => `preset:${key}`;

function QualityStep({ plan, update, commit }: { plan: Draft; update: (p: Partial<Draft>) => void; commit: Commit }) {
  const { options } = useOperator();
  const profiles = useLoad(api.profiles);
  const presets = options.data?.quality_presets ?? [];
  const best = presets.find((p) => p.recommended) ?? presets[0];
  const fallback = profiles.data?.[0]?.key ?? (best ? presetValue(best.key) : "");
  const valid = (v?: string) => !!v && (profiles.data?.some((p) => p.key === v) || presets.some((p) => presetValue(p.key) === v));
  const movie = valid(plan.movie_profile) ? plan.movie_profile! : fallback;
  const series = valid(plan.series_profile) ? plan.series_profile! : fallback;
  useEffect(() => {
    if (profiles.data && (movie !== plan.movie_profile || series !== plan.series_profile)) update({ movie_profile: movie, series_profile: series });
  }); // eslint-disable-line react-hooks/exhaustive-deps
  commit.current = async () => {
    if (!profiles.data) return "Quality profiles are still loading.";
    // Create a profile for each chosen preset that does not exist yet.
    const made: Record<string, string> = {};
    for (const choice of new Set([movie, series])) {
      const preset = presets.find((p) => presetValue(p.key) === choice);
      if (!preset) continue;
      const existing = profiles.data.find((p) => p.key === preset.key);
      if (existing) { made[choice] = existing.key; continue; }
      const { description: _d, recommended: _r, ...profile } = preset;
      made[choice] = (await api.saveProfile(profile)).key;
    }
    if (Object.keys(made).length) {
      update({ movie_profile: made[movie] ?? movie, series_profile: made[series] ?? series });
      profiles.reload();
    }
  };
  const describe = (v: string) => {
    const preset = presets.find((p) => presetValue(p.key) === v || p.key === v);
    return preset?.description ?? "One of your own profiles. Edit it any time in Settings → Quality profiles.";
  };
  const select = (label: string, value: string, set: (v: string) => void) => (
    <label className="field">{label}
      <select className="input" value={value} onChange={(e) => set(e.target.value)}>
        {(profiles.data ?? []).length > 0 && <optgroup label="Your profiles">{profiles.data!.map((p) => <option key={p.key} value={p.key}>{p.label}</option>)}</optgroup>}
        <optgroup label="Start from a preset">{presets.filter((p) => !profiles.data?.some((x) => x.key === p.key))
          .map((p) => <option key={p.key} value={presetValue(p.key)}>{p.label}{p.recommended ? " (recommended)" : ""}</option>)}</optgroup>
      </select>
      <span className="help">{describe(value)}</span>
    </label>
  );
  return (
    <div className="stack">
      <p className="no-margin">Quality decides which releases are acceptable and which is best. Bigger is not always better: 4K files are several times larger than 1080p.</p>
      {profiles.error ? <ErrorNote error={profiles.error} retry={profiles.reload} /> : !profiles.data ? <Loading what="quality profiles" /> : <>
        {select("Movies", movie, (v) => update({ movie_profile: v }))}
        {select("TV series", series, (v) => update({ series_profile: v }))}
        {[movie, series].some((v) => v.startsWith("preset:")) && <p className="muted no-margin">Continue saves the chosen preset as a quality profile you can change later.</p>}
      </>}
    </div>
  );
}

function PreferencesStep({ plan, update, commit }: { plan: Draft; update: (p: Partial<Draft>) => void; commit: Commit }) {
  const { options } = useOperator();
  const profiles = useLoad(api.profiles);
  const goals = useLoad(api.goals);
  const languages = options.data?.release.language ?? [];
  const names = new Map((options.data?.languages ?? []).map((l) => [l.value, l.label]));
  const chosen = [...new Set([plan.movie_profile, plan.series_profile])].filter((k): k is string => !!k && !k.startsWith("preset:"));
  commit.current = async () => {
    if (!profiles.data) return "Quality profiles are still loading.";
    for (const key of chosen) {
      const p = profiles.data.find((x) => x.key === key);
      if (!p) continue;
      const upgrades = plan.upgrades !== "no";
      const next: Profile = { ...p, allow_upgrades: upgrades, upgrade_cutoff: upgrades ? (p.upgrade_cutoff || p.selection.quality_fallback[0]) : undefined,
        selection: { ...p.selection, preferred_languages: plan.language ? [plan.language] : [] } };
      if (JSON.stringify(next) !== JSON.stringify(p)) await api.saveProfile(next);
    }
    profiles.reload();
  };
  const usedLabels = chosen.map((k) => profiles.data?.find((p) => p.key === k)?.label ?? k).join(" and ");
  return (
    <div className="stack">
      <p className="no-margin">These choices are saved to the quality {chosen.length === 1 ? "profile" : "profiles"} you picked{usedLabels ? ` (${usedLabels})` : ""} when you continue.</p>
      <label className="field">Preferred audio language
        <select className="input" value={plan.language ?? ""} onChange={(e) => update({ language: e.target.value })}>
          <option value="">No preference</option>
          {languages.map((l) => <option key={l} value={l}>{names.get(l) ?? l}</option>)}
        </select>
        <span className="help">Releases in this language are preferred when there is a choice. Others are still accepted, because most releases do not say their language.</span>
      </label>
      <fieldset className="stack">
        <legend>When a better version appears later</legend>
        <Choice name="upgrades" value="yes" current={plan.upgrades ?? "yes"} onPick={(v) => update({ upgrades: v as "yes" | "no" })} title="Upgrade automatically" badge="Recommended"
          text="If only a lower quality was available at first, the better version replaces it once it appears. The old file is kept until the new one is ready." />
        <Choice name="upgrades" value="no" current={plan.upgrades ?? "yes"} onPick={(v) => update({ upgrades: v as "yes" | "no" })} title="Keep the first version"
          text="Saves downloads and storage. You can still search for a better version yourself." />
      </fieldset>
      <label className="field">For new TV series, watch for
        <select className="input" value={plan.series_monitor ?? "all"} onChange={(e) => update({ series_monitor: e.target.value })}>
          {(options.data?.series_monitoring ?? []).map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
        </select>
        <span className="help">Preselected when you add a series; you can change it for each series.</span>
      </label>
      <details className="cf-details">
        <summary>Optional: limits for titles added automatically</summary>
        {goals.error ? <ErrorNote error={goals.error} retry={goals.reload} /> : goals.data ? <GoalsForm initial={goals.data} onSaved={goals.reload} /> : <Loading what="limits" />}
      </details>
    </div>
  );
}

function GoalsForm({ initial, onSaved }: { initial: Goals; onSaved: () => void }) {
  const [g, setG] = useState(initial);
  const [note, setNote] = useState<{ ok: boolean; text: string }>();
  return (
    <form className="stack" onSubmit={(e) => { e.preventDefault(); api.setGoals(g).then(() => { setNote({ ok: true, text: "Limits saved." }); onSaved(); }, (err) => setNote({ ok: false, text: message(err) })); }}>
      <p className="muted no-margin">These only limit discovery. Titles you add yourself are never blocked. Leave a box empty for no limit.</p>
      <div className="form-grid">
        <label className="field">Most movies in the library<NumberField min={0} max={100000} blank={0} zeroBlank value={g.max_movies} onChange={(n) => setG({ ...g, max_movies: n ?? 0 })} /></label>
        <label className="field">Most series in the library<NumberField min={0} max={100000} blank={0} zeroBlank value={g.max_series} onChange={(n) => setG({ ...g, max_series: n ?? 0 })} /></label>
        <label className="field">Most titles added per day<NumberField min={0} max={1000} blank={0} zeroBlank value={g.max_admissions_per_day} onChange={(n) => setG({ ...g, max_admissions_per_day: n ?? 0 })} /></label>
      </div>
      <div><button className="btn">Save limits</button></div>
      <Note note={note} />
    </form>
  );
}

function AutomationStep({ plan, update }: { plan: Draft; update: (p: Partial<Draft>) => void }) {
  const checks = useLoad(api.modeCheck);
  const blockersFor = (m: KingdomPlan["mode"]) => checks.data?.find((c) => c.mode === targetOf(m))?.blockers ?? [];
  return (
    <div className="stack">
      <fieldset className="stack">
        <legend>How much should run on its own? Choosing here changes nothing yet; you confirm at the end, and can switch any time from the top bar.</legend>
        {(Object.keys(modeText) as KingdomPlan["mode"][]).map((m) => {
          const b = plan.storage === "later" && m !== "manual" ? ["Choose storage first (step 3)."] : blockersFor(m);
          return <Choice key={m} name="mode" value={m} current={plan.mode} onPick={(v) => update({ mode: v as KingdomPlan["mode"] })} title={modeText[m][0]}
            badge={m === "assisted" ? "Recommended" : undefined} text={modeText[m][1]} disabled={b.length ? `Not available yet: ${b.join(" ")}` : undefined} />;
        })}
        {checks.error && <p className="error-text" role="alert">Could not check which modes are available: {checks.error}</p>}
      </fieldset>
      <fieldset className="stack">
        <legend>Suggestions from lists (discovery)</legend>
        <Choice name="discovery" value="later" current={plan.discovery} onPick={(v) => update({ discovery: v as Draft["discovery"] })} title="Not now" badge="Recommended" text="No suggestions. You can turn this on later under Discovery." />
        <Choice name="discovery" value="lists" current={plan.discovery} onPick={(v) => update({ discovery: v as Draft["discovery"] })} title="Use lists I import"
          text="Titles from lists you import are checked against your rules and limits. Live TMDB, Trakt and MDBList lists are not available in this version." />
      </fieldset>
    </div>
  );
}

function ReviewStep({ plan, skipped, status, goTo }: { plan: Draft; skipped: string[]; status: KingdomStatus; goTo: (n: number) => void }) {
  const { options } = useOperator();
  const indexers = useLoad(api.indexers);
  const profiles = useLoad(api.profiles);
  const health = useLoad(api.health);
  const target = targetOf(plan.mode);
  const storageOk = (plan.storage === "virtual" && (status.virtual_fixture || (options.data?.storage_destinations ?? []).some((d) => d.available))) || (plan.storage === "later" && target === "off");
  const ready = (indexers.data ?? []).filter(searchReady);
  const profileName = (k?: string) => profiles.data?.find((p) => p.key === k)?.label ?? (k ? "Not created yet" : "Not chosen");
  const lang = options.data?.languages.find((l) => l.value === plan.language)?.label ?? (plan.language || "No preference");
  const at = (key: string) => steps.findIndex((s) => s.key === key);
  const row = (label: string, value: string, key: string, warn?: string) => (
    <div className="cf-review-row">
      <dt>{label}</dt>
      <dd>{value}{skipped.includes(key) ? " · skipped" : ""}{warn && <span className="cf-review-warn"> · {warn}</span>}
        {" "}<button type="button" className="btn small" onClick={() => goTo(at(key))}>Change</button></dd>
    </div>
  );
  const issues = health.data?.active ?? [];
  return (
    <div className="stack">
      <dl className="cf-review">
        {row("Starting point", plan.library === "migrate" ? "Move from Radarr / Sonarr" : "Start fresh", "welcome")}
        {row("Storage", plan.storage === "virtual" ? (options.data?.storage_destinations.find((d) => d.key === plan.destination)?.label ?? "Virtual library") : plan.storage === "later" ? "Decide later" : "Not available", "storage", storageOk ? undefined : "not supported for this mode")}
        {row("Indexers", indexers.data ? (ready.length ? `${ready.length} tested and turned on` : "None tested and turned on") : "Checking…", "sources",
          indexers.data && !ready.length ? (target === "off" ? "nothing can be searched yet" : "needed before this mode can start") : undefined)}
        {row("Movie quality", profileName(plan.movie_profile), "quality")}
        {row("TV quality", profileName(plan.series_profile), "quality")}
        {row("Language and upgrades", `${lang} · ${plan.upgrades === "no" ? "keep first version" : "upgrade automatically"}`, "preferences")}
        {row("Automation", modeText[plan.mode][0], "automation", target !== "off" && !status.automation ? "the server's automation loop is off" : undefined)}
        {row("Discovery", plan.discovery === "lists" ? "Use imported lists" : "Not now", "automation")}
      </dl>
      <h3 className="no-margin">Connection health</h3>
      {health.error ? <ErrorNote error={health.error} retry={health.reload} /> : !health.data ? <Loading what="health" /> :
        issues.length === 0
          ? <p className="no-margin" role="status">No problems found.</p>
          : <ul className="list">{issues.slice(0, 6).map((i) => <li key={i.key}><strong>{i.title}</strong>{i.detail ? ` · ${i.detail}` : ""}{i.link && <> · <Link to={i.link}>Open</Link></>}</li>)}</ul>}
      <p className="muted no-margin">Continue to the last step to confirm. Nothing has been switched on yet.</p>
    </div>
  );
}

function ActivateStep({ plan, status, onStatus, goTo }: { plan: Draft; status: KingdomStatus; onStatus: (s: KingdomStatus) => void; goTo: (n: number) => void }) {
  const { options } = useOperator();
  const [busy, setBusy] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [note, setNote] = useState<{ ok: boolean; text: string }>();
  const target = targetOf(plan.mode);
  const review = status.review;
  const reviewed = !!review && review.current && (["mode", "storage", "library", "discovery"] as const).every((k) => review.plan[k] === plan[k]);
  const stale = !!review && !reviewed;
  const storageOk = (plan.storage === "virtual" && (status.virtual_fixture || (options.data?.storage_destinations ?? []).some((d) => d.available))) || (plan.storage === "later" && target === "off");
  const automationOk = status.automation || target === "off";
  const indexers = useLoad(api.indexers);
  const indexerOk = target === "off" || !indexers.data || indexers.data.some(searchReady);
  const run = async (fn: () => Promise<KingdomStatus>, ok: string) => {
    setBusy(true); setNote(undefined);
    try { onStatus(await fn()); setNote({ ok: true, text: ok }); } catch (err) {
      setNote({ ok: false, text: message(err) });
      // The server is the authority; show what it now holds (for example a
      // review made stale by a settings change).
      api.kingdom().then(onStatus, () => {});
    } finally { setBusy(false); setConfirming(false); }
  };
  const kingdomPlan: KingdomPlan = { mode: plan.mode, storage: plan.storage, library: plan.library, discovery: plan.discovery };
  return (
    <div className="stack">
      <p className="no-margin">Currently running: <strong>{modeName(status.mode)}</strong>. You chose: <strong>{modeText[plan.mode][0]}</strong>. {modeText[plan.mode][1]}</p>
      <p className="muted no-margin">Turning on changes only the operating mode. It does not import titles or change anything else you set up.</p>
      {!reviewed
        ? <div className="stack">
          <p className="no-margin">{stale ? "Your settings changed since the setup was last saved. Save it again so the review matches what will run." : "First save your setup. This records your choices; it does not switch anything on."}</p>
          <div><button className="btn primary" type="button" disabled={busy} onClick={() => void run(() => api.reviewKingdom(kingdomPlan), "Setup saved. Nothing has been switched on yet.")}>Save my setup</button></div>
        </div>
        : status.mode === target
          ? <p className="banner info no-margin" role="status">Setup is saved and {modeText[plan.mode][0]} is on. <Link to="/add/movie">Add your first title</Link> or <Link to="/">go to the Dashboard</Link>.</p>
          : !storageOk || !automationOk || !indexerOk
            ? <div className="banner warn stack" role="status">
              <p className="no-margin">Your setup is saved, but {modeText[plan.mode][0]} cannot be turned on here yet: {!storageOk ? "the chosen storage is not available" : !automationOk ? "the server's automation loop is turned off" : "no indexer has passed a test and been turned on"}.</p>
              <div className="row"><button type="button" className="btn" onClick={() => goTo(steps.findIndex((s) => s.key === (!storageOk ? "storage" : !automationOk ? "automation" : "sources")))}>Change it</button></div>
            </div>
            : !confirming
              ? <div><button className="btn primary" type="button" disabled={busy} onClick={() => setConfirming(true)}>Turn on {modeText[plan.mode][0]}</button></div>
              : <div className="banner info stack" role="group" aria-label="Confirm">
                <div className="title">Turn on {modeText[plan.mode][0]} now?</div>
                <p className="no-margin">{target === "off" ? "Background work stops. Work already running finishes; nothing is deleted." : "Background searches and downloads can start on their own within your limits. You can switch back to Manual at any time."}</p>
                <div className="row">
                  <button className="btn primary" type="button" disabled={busy} onClick={() => void run(() => api.activateKingdom(review!.revision, status.mode), `${modeText[plan.mode][0]} is on.`)}>Yes, turn it on</button>
                  <button className="btn" type="button" disabled={busy} onClick={() => setConfirming(false)}>Cancel</button>
                </div>
              </div>}
      <Note note={note} />
    </div>
  );
}

