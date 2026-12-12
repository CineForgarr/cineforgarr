import { useState, type FormEvent } from "react";
import { api, type CustomFormat, type FormatField, type Profile, type ProfileSelection, type QualityPreview } from "../api";
import { ErrorNote, humanize, Loading, message, useLoad } from "../ui";
import { AdvancedHint, AdvancedOnly, asOptions, MultiSelect, NumberField, slug } from "../components/forms";
import { useOperator } from "../layout/operator";

/** Known-value lists, picked from what the release parser recognises. */
const vocabFields = {
  preferred_sources: ["source", "Preferred sources"],
  preferred_languages: ["language", "Preferred audio languages"],
  allowed_languages: ["language", "Only allow these audio languages (none = any)"],
  preferred_codecs: ["codec", "Preferred codecs"],
  preferred_hdr: ["hdr", "Preferred HDR"],
  preferred_audio: ["audio", "Preferred audio formats"],
  preferred_revisions: ["revision", "Preferred revisions"],
} as const;

/** Open-ended lists (release groups, title words) stay as text. */
const textFields = {
  preferred_groups: "Preferred release groups",
  excluded_groups: "Excluded release groups",
  required_terms: "Required title words",
  rejected_terms: "Rejected title words",
} as const;

const formatFields: { value: FormatField; label: string }[] = [
  { value: "source", label: "Source" }, { value: "quality", label: "Resolution" }, { value: "codec", label: "Codec" },
  { value: "hdr", label: "HDR" }, { value: "audio", label: "Audio" }, { value: "language", label: "Language" },
  { value: "group", label: "Release group" }, { value: "edition", label: "Edition" }, { value: "revision", label: "Revision" },
  { value: "term", label: "Title term" }, { value: "min_size_gib", label: "Size at least (GiB)" }, { value: "max_size_gib", label: "Size at most (GiB)" },
];

function ConditionValue({ field, value, vocab, onChange }: { field: FormatField; value: string; vocab: Record<string, string[]>; onChange: (v: string) => void }) {
  const known = vocab[field];
  if (known) return (
    <select className="input" aria-label="Value" required value={value} onChange={(e) => onChange(e.target.value)}>
      <option value="">Choose…</option>
      {[...known, ...(value && !known.includes(value) ? [value] : [])].map((v) => <option key={v} value={v}>{v}</option>)}
    </select>
  );
  if (field.endsWith("_size_gib")) return <NumberField label="Size in GiB" decimals min={0} max={1024} value={value === "" ? undefined : Number(value)} onChange={(n) => onChange(n === undefined ? "" : String(n))} />;
  return <input className="input" aria-label="Value" required maxLength={64} value={value} onChange={(e) => onChange(e.target.value)} />;
}

function FormatsEditor({ formats, vocab, onChange }: { formats: CustomFormat[]; vocab: Record<string, string[]>; onChange: (f: CustomFormat[]) => void }) {
  const set = (i: number, f: CustomFormat) => onChange(formats.map((x, n) => (n === i ? f : x)));
  return <fieldset className="stack">
    <legend>Custom formats</legend>
    <p className="muted no-margin">A release matches a format when all its conditions hold; the format's score is added to its ranking score. Unknown evidence never matches, even for “is not”.</p>
    {formats.map((f, i) => <div className="card card-body stack" key={i}>
      <div className="form-grid">
        <label className="field">Format name<input className="input" required maxLength={60} value={f.name} onChange={(e) => set(i, { ...f, name: e.target.value })} /></label>
        <label className="field">Score<NumberField min={-10000} max={10000} value={f.score} onChange={(n) => set(i, { ...f, score: n ?? 0 })} /></label>
      </div>
      {f.conditions.map((c, j) => <div className="row" key={j}>
        <select className="input" aria-label="Field" value={c.field} onChange={(e) => set(i, { ...f, conditions: f.conditions.map((x, m) => (m === j ? { ...x, field: e.target.value as FormatField } : x)) })}>
          {formatFields.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
        </select>
        <select className="input" aria-label="Comparison" value={c.negate ? "not" : "is"} onChange={(e) => set(i, { ...f, conditions: f.conditions.map((x, m) => (m === j ? { ...x, negate: e.target.value === "not" } : x)) })}>
          <option value="is">{c.field === "term" ? "contains" : "is"}</option><option value="not">{c.field === "term" ? "does not contain" : "is not"}</option>
        </select>
        <ConditionValue field={c.field} value={c.value} vocab={vocab} onChange={(value) => set(i, { ...f, conditions: f.conditions.map((x, m) => (m === j ? { ...x, value } : x)) })} />
        <button type="button" className="btn small" disabled={f.conditions.length < 2} onClick={() => set(i, { ...f, conditions: f.conditions.filter((_, m) => m !== j) })}>Remove condition</button>
      </div>)}
      <div className="row">
        <button type="button" className="btn small" disabled={f.conditions.length >= 8} onClick={() => set(i, { ...f, conditions: [...f.conditions, { field: "source", value: "" }] })}>Add condition</button>
        <button type="button" className="btn small" onClick={() => onChange(formats.filter((_, n) => n !== i))}>Remove format</button>
      </div>
    </div>)}
    <div><button type="button" className="btn" disabled={formats.length >= 32} onClick={() => onChange([...formats, { name: "", score: 0, conditions: [{ field: "source", value: "" }] }])}>Add custom format</button></div>
  </fieldset>;
}

const blank: Profile = { key: "", label: "", selection: { quality_fallback: ["1080p", "720p"] } };
const split = (v: string) => v.split(",").map((s) => s.trim()).filter(Boolean);
const mib = 2 ** 20;

export function QualityProfiles() {
  const profiles = useLoad(api.profiles);
  const { options } = useOperator();
  const presets = options.data?.quality_presets ?? [];
  const [editing, setEditing] = useState<Profile>();
  const [preset, setPreset] = useState("balanced-1080p");
  const start = () => {
    const p = presets.find((x) => x.key === preset);
    const taken = new Set(profiles.data?.map((x) => x.key));
    if (!p) return setEditing(blank);
    const { description: _d, recommended: _r, ...profile } = p;
    setEditing({ ...profile, key: freeKey(slug(p.label), taken) });
  };
  return <section className="card card-body stack">
    <h2>Quality profiles</h2>
    <p className="muted">A profile decides which releases are acceptable and which is best. Saving a profile never changes media you already have.</p>
    {profiles.error ? <ErrorNote error={profiles.error} retry={profiles.reload} /> : !profiles.data ? <Loading what="profiles" /> : <>
      <div className="row">{profiles.data.map((p) => <button key={p.key} className="btn" aria-pressed={editing?.key === p.key} onClick={() => setEditing(p)}>Edit {p.label}</button>)}</div>
      <div className="row">
        <label className="field"><span>Start a new profile from</span>
          <select className="input" value={preset} onChange={(e) => setPreset(e.target.value)}>
            {presets.map((p) => <option key={p.key} value={p.key}>{p.label}{p.recommended ? " (recommended)" : ""}</option>)}
            <option value="">Blank profile</option>
          </select>
        </label>
        <button className="btn" style={{ alignSelf: "end" }} onClick={start}>New profile</button>
      </div>
    </>}
    {editing && <ProfileEditor key={editing.key || "new"} existing={editing} isNew={!profiles.data?.some((p) => p.key === editing.key)}
      taken={new Set(profiles.data?.map((x) => x.key))} onSaved={(saved) => { setEditing(saved); profiles.reload(); }} />}
  </section>;
}

function freeKey(base: string, taken: Set<string>) {
  let key = base, n = 2;
  while (taken.has(key)) key = `${base}-${n++}`;
  return key;
}

function ProfileEditor({ existing, isNew, taken, onSaved }: { existing: Profile; isNew: boolean; taken: Set<string>; onSaved: (p: Profile) => void }) {
  const { options } = useOperator();
  const vocab = options.data?.release ?? {};
  const langLabel = new Map(options.data?.languages.map((l) => [l.value, l.label]));
  const [fields, setFields] = useState(() => Object.fromEntries(Object.keys(textFields).map((key) => [
    key, (existing.selection[key as keyof typeof textFields] ?? []).join(", "),
  ])));
  const [profile, setProfile] = useState(existing);
  const [keyTouched, setKeyTouched] = useState(!isNew);
  const [scores, setScores] = useState(() => (existing.selection.term_scores ?? []).map((x) => `${x.term}=${x.score}`).join("\n"));
  const [samples, setSamples] = useState("");
  const [result, setResult] = useState<QualityPreview>();
  const [status, setStatus] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const sel = profile.selection;
  const setSel = (patch: Partial<ProfileSelection>) => setProfile((p) => ({ ...p, selection: { ...p.selection, ...patch } }));
  const tiers = sel.quality_fallback ?? [];
  const apply = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const preview = (event.nativeEvent as SubmitEvent).submitter?.getAttribute("value") === "preview";
    setBusy(true); setError(""); setStatus(""); setResult(undefined);
    try {
      if (!tiers.length) throw new Error("Choose at least one resolution.");
      const terms = scores.split("\n").map((line) => line.trim()).filter(Boolean).map((line) => {
        const m = /^([^=]+)=\s*(-?\d+)$/.exec(line);
        if (!m) throw new Error("Enter one word=score per line.");
        return { term: m[1].trim(), score: Number(m[2]) };
      });
      const selection = { ...sel, ...Object.fromEntries(Object.entries(fields).map(([k, v]) => [k, split(v)])), term_scores: terms } as ProfileSelection;
      const draft = { ...profile, selection, upgrade_cutoff: profile.allow_upgrades ? profile.upgrade_cutoff : undefined };
      if (preview) {
        const releases = samples.split("\n").map((line) => line.trim()).filter(Boolean).map((line) => {
          const [title, size] = line.split("|");
          return { title: title.trim(), size_bytes: size ? Math.round(Number(size.trim()) * mib) : 0 };
        });
        setResult(await api.previewProfile(draft, releases));
      } else {
        onSaved(await api.saveProfile(draft));
        setStatus("Profile saved.");
      }
    } catch (err) { setError(message(err)); } finally { setBusy(false); }
  };
  return <form className="stack" onSubmit={apply} aria-label={isNew ? "New quality profile" : `Edit ${existing.label}`}>
    <div className="form-grid">
      <label className="field">Name<input className="input" value={profile.label} required maxLength={120}
        onChange={(e) => setProfile({ ...profile, label: e.target.value, key: keyTouched ? profile.key : freeKey(slug(e.target.value, 64), taken) })} /></label>
      <AdvancedOnly>
        <label className="field">Profile key<input className="input mono" value={profile.key} required readOnly={!isNew} pattern="[a-z0-9](?:[a-z0-9_]|-){0,63}"
          onChange={(e) => { setKeyTouched(true); setProfile({ ...profile, key: e.target.value }); }} />
          <span className="help">{isNew ? "Made from the name; you can change it now but not later." : "Keys cannot be changed."}</span></label>
      </AdvancedOnly>
    </div>
    <MultiSelect legend="Acceptable resolutions (best first)" options={asOptions(vocab.quality ?? tiers)} value={tiers}
      help="The best resolution with an acceptable release wins; lower ones are fallbacks."
      onChange={(quality_fallback) => setProfile((p) => ({ ...p, selection: { ...p.selection, quality_fallback },
        upgrade_cutoff: p.upgrade_cutoff && quality_fallback.includes(p.upgrade_cutoff) ? p.upgrade_cutoff : quality_fallback[0] }))} />
    <label className="check"><input type="checkbox" checked={!!profile.allow_upgrades}
      onChange={(e) => setProfile({ ...profile, allow_upgrades: e.target.checked, upgrade_cutoff: profile.upgrade_cutoff || tiers[0] })} /> Upgrade to a better release when one appears</label>
    {profile.allow_upgrades && <label className="field">Stop upgrading at<select className="input" required value={profile.upgrade_cutoff ?? ""} onChange={(e) => setProfile({ ...profile, upgrade_cutoff: e.target.value })}>
      <option value="">Choose a resolution</option>{tiers.map((q) => <option key={q}>{q}</option>)}
    </select></label>}
    <AdvancedHint what="Sources, languages, codecs, sizes, custom formats and scores" />
    <AdvancedOnly>
      {Object.entries(vocabFields).map(([key, [field, label]]) => (
        <MultiSelect key={key} legend={label}
          options={(vocab[field] ?? []).map((v) => ({ value: v, label: field === "language" ? `${langLabel.get(v) ?? v} (${v})` : v }))}
          value={(sel[key as keyof typeof vocabFields] as string[] | undefined) ?? []}
          onChange={(v) => setSel({ [key]: v })} />
      ))}
      <div className="form-grid">
        {Object.entries(textFields).map(([key, label]) => <label className="field" key={key}>{label}
          <input className="input" value={fields[key]} onChange={(e) => setFields({ ...fields, [key]: e.target.value })} />
          <span className="help">Separate with commas.</span></label>)}
        {(["min_size_bytes", "max_size_bytes"] as const).map((key) => <label className="field" key={key}>{key.startsWith("min") ? "Minimum" : "Maximum"} size (MiB; empty means no limit)
          <NumberField decimals min={0} max={10485760} blank={0} zeroBlank value={(sel[key] ?? 0) / mib} onChange={(n) => setSel({ [key]: Math.round((n ?? 0) * mib) })} />
        </label>)}
      </div>
      <FormatsEditor formats={sel.custom_formats ?? []} vocab={vocab} onChange={(custom_formats) => setSel({ custom_formats })} />
      <label className="field">Minimum custom format score (blank means none)
        <NumberField min={-320000} max={320000} blank={null} placeholder="None" value={sel.min_format_score} onChange={(n) => setSel({ min_format_score: n })} />
      </label>
      <label className="field">Word scores (word=score, one per line)<textarea className="input" value={scores} onChange={(e) => setScores(e.target.value)} /></label>
      <label className="field">Preview with release names (one per line; optional size as name | MiB)<textarea className="input" value={samples} onChange={(e) => setSamples(e.target.value)} /></label>
    </AdvancedOnly>
    <div className="row"><button className="btn primary" disabled={busy}>Save profile</button>
      <AdvancedOnly><button className="btn" value="preview" disabled={busy || !samples.trim()}>Preview ranking</button></AdvancedOnly></div>
    {status && <p role="status">{status}</p>}{error && <p className="error-text" role="alert">{error}</p>}
    {result && <div aria-live="polite"><p>Ranked by resolution tier, score, then size:</p>
      <ol className="list">{result.ranked.map((r) => <li key={r.id}>Sample {r.id}: {r.quality.value} (advertised), tier {r.tier + 1}, score {r.score}{r.formats?.length ? ` · formats: ${r.formats.join(", ")} (${r.format_score ?? 0})` : ""}</li>)}</ol>
      <ul className="list">{result.rejected.map((r) => <li key={r.id}>Sample {r.id}: {humanize(r.reason)}</li>)}</ul>
    </div>}
  </form>;
}
