import { useState, type FormEvent } from "react";
import { api, type RestorePreview, type RestoreResult, type StorageDestination, type StorageDestinationInput } from "../api";
import { ErrorNote, Loading, message, useLoad } from "../ui";
import { AdvancedHint, AdvancedOnly, slug } from "../components/forms";
import { useOperator } from "../layout/operator";

const mediaLabel = { movie: "Movies", series: "Series" } as const;
type MediaKind = keyof typeof mediaLabel;
const kinds: MediaKind[] = ["movie", "series"];
const list = (m: MediaKind[]) => m.map((x) => mediaLabel[x]).join(" and ") || "Nothing";

/** Storage destinations: where new titles are placed. Saving or removing a
 * destination never moves files. */
export function StorageCard() {
  const dests = useLoad(api.storageDestinations);
  const { options } = useOperator();
  const [editing, setEditing] = useState<{ value: StorageDestinationInput; isNew: boolean }>();
  const [note, setNote] = useState<{ ok: boolean; text: string }>();
  const reload = () => { dests.reload(); options.reload(); };
  const remove = async (d: StorageDestination) => {
    setNote(undefined);
    try { await api.deleteStorageDestination(d.key); setNote({ ok: true, text: `${d.label} was removed. No files were touched.` }); reload(); }
    catch (err) { setNote({ ok: false, text: message(err) }); }
  };
  const served = dests.data?.find((d) => d.available)?.root;
  return (
    <section className="card card-body stack" aria-label="Storage">
      <h2 className="no-margin">Storage</h2>
      <p className="muted no-margin">Where new movies and series are kept. Each title stays where it was added: changing these settings never moves, copies or deletes files.</p>
      {dests.error ? <ErrorNote error={dests.error} retry={dests.reload} /> : !dests.data ? <Loading what="storage" /> : <>
        {dests.data.length === 0 && <p className="banner warn no-margin">No storage is set up on this server yet. Titles can be added only once storage is connected.</p>}
        <ul className="list cf-dest-list">
          {dests.data.map((d) => (
            <li key={d.key} className="cf-dest">
              <div className="stack" style={{ gap: 4 }}>
                <strong>{d.label}</strong>
                <span className={d.available ? "cf-dest__ok" : "cf-dest__off"}>{d.available ? "Ready for new titles" : "Not available"}</span>
                {d.description && <span className="muted small-text">{d.description}</span>}
                <span className="muted small-text">Holds {list(d.media)}{d.default_for.length ? ` · Default for ${list(d.default_for).toLowerCase()}` : ""} · {d.titles} {d.titles === 1 ? "title" : "titles"}</span>
                {!d.available && d.reason && <span className="muted small-text">{d.reason}</span>}
              </div>
              <div className="row">
                <button type="button" className="btn small" onClick={() => setEditing({ value: { ...d }, isNew: d.builtin })}>Edit</button>
                {!d.builtin && <button type="button" className="btn small" disabled={d.titles > 0} title={d.titles > 0 ? "Titles are stored here" : undefined}
                  onClick={() => void remove(d)}>Remove</button>}
              </div>
            </li>
          ))}
        </ul>
        <AdvancedHint what="Extra storage destinations" />
        <AdvancedOnly>
          <div><button type="button" className="btn" onClick={() => setEditing({ isNew: true, value: { key: "", label: "", description: "", kind: "virtual", root: "", media: ["movie"], default_for: [] } })}>Add a destination</button></div>
        </AdvancedOnly>
      </>}
      {editing && <DestinationForm key={editing.value.key || "new"} initial={editing.value} isNew={editing.isNew} served={served}
        taken={new Set(dests.data?.filter((d) => !d.builtin).map((d) => d.root))}
        onCancel={() => setEditing(undefined)} onSaved={(label) => { setEditing(undefined); setNote({ ok: true, text: `${label} was saved.` }); reload(); }} />}
      {note && <p className={note.ok ? "" : "error-text"} role={note.ok ? "status" : "alert"}>{note.text}</p>}
    </section>
  );
}

function DestinationForm({ initial, isNew, served, taken, onCancel, onSaved }: {
  initial: StorageDestinationInput; isNew: boolean; served?: string; taken: Set<string>; onCancel: () => void; onSaved: (label: string) => void;
}) {
  const [d, setD] = useState(initial);
  const [where, setWhere] = useState(initial.root && initial.root !== served ? "other" : "served");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const rootFixed = !isNew || !!initial.root;
  const toggle = (k: "media" | "default_for", m: MediaKind, on: boolean) => setD((x) => {
    const next = { ...x, [k]: on ? [...new Set([...x[k], m])] : x[k].filter((v) => v !== m) };
    if (k === "media" && !on) next.default_for = next.default_for.filter((v) => v !== m);
    return next;
  });
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const root = rootFixed ? d.root : where === "served" ? served ?? "" : d.root.trim();
    const body = { ...d, key: d.key || slug(d.label, 48), root };
    setBusy(true); setError(undefined);
    try { await api.saveStorageDestination(body); onSaved(body.label.trim()); }
    catch (err) { setError(message(err)); }
    finally { setBusy(false); }
  };
  return (
    <form className="stack cf-dest-form" onSubmit={submit} aria-label={isNew ? "New storage destination" : `Edit ${initial.label}`}>
      <h3 className="no-margin">{isNew && !initial.root ? "New storage destination" : `Edit ${initial.label}`}</h3>
      <div className="form-grid">
        <label className="field">Name<input className="input" required maxLength={80} value={d.label} onChange={(e) => setD({ ...d, label: e.target.value })} placeholder="e.g. Kids movies" /></label>
        <label className="field">Description (optional)<input className="input" maxLength={240} value={d.description} onChange={(e) => setD({ ...d, description: e.target.value })} placeholder="What goes here" /></label>
      </div>
      <fieldset className="stack">
        <legend>Holds</legend>
        <div className="row">{kinds.map((m) => <label key={m} className="check"><input type="checkbox" checked={d.media.includes(m)} onChange={(e) => toggle("media", m, e.target.checked)} /> {mediaLabel[m]}</label>)}</div>
      </fieldset>
      <fieldset className="stack">
        <legend>Use as the default for</legend>
        <div className="row">{kinds.map((m) => <label key={m} className="check"><input type="checkbox" disabled={!d.media.includes(m)} checked={d.default_for.includes(m)} onChange={(e) => toggle("default_for", m, e.target.checked)} /> New {mediaLabel[m].toLowerCase()}</label>)}</div>
        <span className="help">The default is preselected when you add a title. Only one destination can be the default for each kind.</span>
      </fieldset>
      <fieldset className="stack">
        <legend>Storage service</legend>
        {rootFixed
          ? <p className="muted no-margin">Connected to storage “{d.root}”. This cannot be changed, so existing titles are never moved by accident.</p>
          : <>
            <label className="check"><input type="radio" name="where" checked={where === "served"} disabled={!served || taken.has(served)} onChange={() => setWhere("served")} />
              Virtual library service{served && taken.has(served) ? " (already used by another destination)" : !served ? " (not connected)" : ""}</label>
            <label className="check"><input type="radio" name="where" checked={where === "other"} onChange={() => setWhere("other")} /> Another storage location (not connected yet)</label>
            {where === "other" && <label className="field">Storage identifier
              <input className="input mono" required pattern="[a-z0-9][a-z0-9._\-]{0,63}" autoCapitalize="none" value={d.root} onChange={(e) => setD({ ...d, root: e.target.value })} placeholder="e.g. kids-library" />
              <span className="help">Lowercase letters, digits and dashes. Titles can be placed here only once a storage service for it is connected.</span></label>}
            <label className="check is-disabled"><input type="radio" name="where" disabled /> Files on local disks (not available in this version)</label>
          </>}
      </fieldset>
      {error && <p className="error-text" role="alert">{error}</p>}
      <div className="row">
        <button className="btn primary" disabled={busy || !d.label.trim() || d.media.length === 0}>{busy ? "Saving…" : "Save destination"}</button>
        <button type="button" className="btn" disabled={busy} onClick={onCancel}>Cancel</button>
      </div>
    </form>
  );
}

function download(name: string, data: unknown) {
  const url = URL.createObjectURL(new Blob([JSON.stringify(data, null, 2)], { type: "application/json" }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  document.body.appendChild(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(url), 10_000);
}

const sectionNames: Record<string, string> = { quality_profiles: "Quality profiles", storage_destinations: "Storage destinations",
  discovery_rules: "Discovery rules", discovery_goals: "Library goals", scheduler: "Scheduling", preferences: "Interface" };

/** Settings-only backup and restore. */
export function BackupCard() {
  const { options } = useOperator();
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<{ ok: boolean; text: string }>();
  const [file, setFile] = useState<{ name: string; data: unknown }>();
  const [preview, setPreview] = useState<RestorePreview>();
  const [chosen, setChosen] = useState<string[]>([]);
  const [confirming, setConfirming] = useState(false);
  const [result, setResult] = useState<RestoreResult>();
  const backup = async () => {
    setBusy(true); setNote(undefined);
    try {
      const b = await api.configBackup();
      download(`cineforgarr-settings-${b.created_at.slice(0, 10)}.json`, b);
      setNote({ ok: true, text: "Settings backup downloaded." });
    } catch (err) { setNote({ ok: false, text: message(err) }); } finally { setBusy(false); }
  };
  const pick = async (f: File | undefined) => {
    setPreview(undefined); setResult(undefined); setConfirming(false); setNote(undefined); setFile(undefined);
    if (!f) return;
    if (f.size > 2 << 20) return setNote({ ok: false, text: "That file is too large to be a settings backup." });
    let data: unknown;
    try { data = JSON.parse(await f.text()); } catch { return setNote({ ok: false, text: "That file is not a settings backup (it is not valid JSON)." }); }
    setBusy(true);
    try {
      const p = await api.previewRestore(data);
      setFile({ name: f.name, data }); setPreview(p);
      setChosen(p.sections.filter((s) => s.present && s.problems.length === 0 && s.add + s.change > 0).map((s) => s.key));
    } catch (err) { setNote({ ok: false, text: message(err) }); } finally { setBusy(false); }
  };
  const restore = async () => {
    if (!file) return;
    setBusy(true); setNote(undefined);
    try {
      const r = await api.restoreConfig(file.data, chosen);
      setResult(r); setPreview(undefined); setConfirming(false); options.reload();
    } catch (err) { setNote({ ok: false, text: message(err) }); setConfirming(false); } finally { setBusy(false); }
  };
  return (
    <section className="card card-body stack" aria-label="Backup and restore">
      <h2 className="no-margin">Backup and restore settings</h2>
      <p className="no-margin">A settings backup saves your quality profiles, storage destinations, discovery rules, library goals, scheduling and interface preference, so you can recover them or move them to a new server.</p>
      <details className="cf-details">
        <summary>What is not included</summary>
        <ul className="list">
          <li>Your movies, series and their files, and download and activity history. This is not a media or database backup: keep those with your normal backup tool.</li>
          <li>Passwords, API keys and other credentials, and indexer, media server and storage service connection details. Re-enter them after restoring on a new server.</li>
          <li>The operating mode. After restoring, choose it yourself with the mode switch.</li>
        </ul>
      </details>
      <div className="row">
        <button type="button" className="btn primary" disabled={busy} onClick={() => void backup()}>Download settings backup</button>
      </div>
      <label className="field">Restore from a backup file
        <input className="input" type="file" accept=".json,application/json" disabled={busy} onChange={(e) => void pick(e.target.files?.[0])} />
        <span className="help">You will see exactly what would change before anything is saved.</span>
      </label>
      {preview && (
        <div className="stack cf-restore" aria-label="Restore preview">
          {!preview.compatible
            ? <p className="banner warn no-margin" role="alert">{preview.problems.join(" ")}</p>
            : <>
              <p className="muted no-margin">Backup from {new Date(preview.created_at).toLocaleString()}{preview.app_version ? ` · version ${preview.app_version}` : ""}. Choose what to restore:</p>
              {preview.sections.filter((s) => s.present).map((s) => {
                const blocked = s.problems.length > 0;
                return (
                  <div key={s.key} className="cf-restore__row">
                    <label className="check"><input type="checkbox" disabled={blocked} checked={chosen.includes(s.key)}
                      onChange={(e) => setChosen(e.target.checked ? [...chosen, s.key] : chosen.filter((k) => k !== s.key))} /> <strong>{s.label}</strong></label>
                    <span className="muted small-text">{[s.add && `${s.add} new`, s.change && `${s.change} changed`, s.same && `${s.same} unchanged`].filter(Boolean).join(" · ") || "Nothing to change"}</span>
                    {s.problems.map((p) => <span key={p} className="error-text small-text">{p}</span>)}
                    {s.notes.map((n) => <span key={n} className="muted small-text">{n}</span>)}
                  </div>
                );
              })}
              <ul className="list muted small-text">{preview.notes.map((n) => <li key={n}>{n}</li>)}</ul>
              {!confirming
                ? <div className="row"><button type="button" className="btn primary" disabled={busy || chosen.length === 0} onClick={() => setConfirming(true)}>Restore selected</button>
                  <button type="button" className="btn" onClick={() => { setPreview(undefined); setFile(undefined); }}>Cancel</button></div>
                : <div className="banner info stack" role="group" aria-label="Confirm restore">
                  <div className="title">Restore {chosen.length} {chosen.length === 1 ? "section" : "sections"} now?</div>
                  <p className="no-margin">Matching settings are replaced with the ones in the file. Nothing else is deleted, and you can download the current settings afterwards to undo.</p>
                  <div className="row"><button type="button" className="btn primary" disabled={busy} onClick={() => void restore()}>{busy ? "Restoring…" : "Yes, restore"}</button>
                    <button type="button" className="btn" disabled={busy} onClick={() => setConfirming(false)}>Back</button></div>
                </div>}
            </>}
        </div>
      )}
      {result && (
        <div className="banner info stack" role="status">
          <div className="title">Settings restored</div>
          <p className="no-margin">{Object.entries(result.applied).map(([k, n]) => `${sectionNames[k] ?? k.replaceAll("_", " ")}: ${n}`).join(" · ") || "Nothing needed changing."}</p>
          <div><button type="button" className="btn" onClick={() => download(`cineforgarr-settings-before-restore-${new Date().toISOString().slice(0, 10)}.json`, result.previous)}>Download settings from before the restore</button></div>
        </div>
      )}
      {note && <p className={note.ok ? "" : "error-text"} role={note.ok ? "status" : "alert"}>{note.text}</p>}
    </section>
  );
}
