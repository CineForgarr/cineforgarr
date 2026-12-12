import { useState } from "react";
import { Check, Play, X } from "lucide-react";
import { api, type AutopilotTick, type PresetView, type Progress } from "../api";
import { Badge, Drawer, ErrorNote, Link, Loading, relative, useAction, useLoad, when } from "../ui";
import { ModeSelector, modeMeta } from "../components/ModeSelector";
import { useOperator } from "../layout/operator";
import { ImageHeader } from "./premium";

function Goal({ label, value, max, hint }: { label: string; value: number; max: number; hint?: string }) {
  return (
    <div className="card stat">
      <div className="label">{label}</div>
      <div className="value">
        {value}
        {max > 0 && <span className="faint stat-unit"> / {max}</span>}
      </div>
      {max > 0 ? (
        <progress className="meter" aria-label={label} max={max} value={Math.min(max, value)} />
      ) : (
        <div className="hint">{hint ?? "No limit set"}</div>
      )}
    </div>
  );
}

function Goals({ p }: { p: Progress }) {
  return (
    <div className="grid stats">
      <Goal label="Movies" value={p.movies} max={p.max_movies} />
      <Goal label="Series" value={p.series} max={p.max_series} />
      <Goal label="Added today" value={p.admitted_today} max={p.max_admissions_per_day} />
      <Goal label="Wanted" value={p.wanted_movies + p.wanted_seasons} max={0} hint={`${p.wanted_movies} movies · ${p.wanted_seasons} seasons`} />
    </div>
  );
}

function TickView({ tick }: { tick: AutopilotTick }) {
  return (
    <li className="stack" style={{ gap: 4, alignItems: "stretch" }}>
      <div className="row">
        <Badge tone={tick.mode === "autonomous" || tick.mode === "assisted" ? "ok" : tick.mode === "shadow" ? "info" : ""}>{tick.mode}</Badge>
        <span className="faint" title={when(tick.at)}>
          {relative(tick.at)}
          {tick.repeats > 0 && ` · same result ${tick.repeats + 1} times, until ${relative(tick.until)}`}
        </span>
      </div>
      <ul className="list" style={{ margin: 0 }}>
        {tick.actions.map((a, i) => (
          <li key={i}>
            <span>{a.applied ? "✓" : "○"}</span>
            <span>{a.summary}</span>
            {a.reason && <span className="faint">— {a.reason}</span>}
          </li>
        ))}
      </ul>
    </li>
  );
}

export function AutopilotPage() {
  const { automation: status, mode, setMode, paused, togglePause, pauseAvailable, busy: switching } = useOperator();
  const proposals = useLoad(api.proposals);
  const presets = useLoad(api.presets);
  const journal = useLoad(() => api.autopilotJournal(50));
  const [preset, setPreset] = useState<PresetView>();
  const { busy, run } = useAction();
  const reload = () => {
    status.reload();
    journal.reload();
    proposals.reload();
    presets.reload();
  };
  const st = status.data;

  return (
    <div className="stack">
      <ImageHeader art="forgemaster"
        title="Autopilot"
        description="Choose what happens automatically and review decisions, budgets and approvals."
      >
          <button className="btn" disabled={busy || !st} onClick={() => run(() => api.runAutopilot().then(reload), "Autopilot pass finished")}>
            <Play size={16} aria-hidden="true" /> Run a pass now
          </button>
      </ImageHeader>
      <div className="row"><Link className="btn" to="/settings">Budgets and schedule</Link><Link className="btn" to="/discovery">Discovery rules and goals</Link>
        <button className="btn" type="button" disabled={switching || !pauseAvailable} onClick={togglePause}>{paused ? "Resume background work" : "Pause new background work"}</button></div>
      {status.error && <ErrorNote error={status.error} retry={status.reload} />}
      {!st && status.loading && <Loading what="Autopilot" />}
      {st && (
        <>
          <section className="card" aria-labelledby="mode-h">
            <div className="card-head">
              <h2 id="mode-h">Mode</h2>
            </div>
            <div className="card-body stack">
              {mode && <><p>Current mode: {modeMeta[mode].label}</p><ModeSelector value={mode} onChange={setMode} variant="grand" paused={paused} disabled={switching || !!status.error} /></>}
              <div className="row"><button className="btn" type="button" disabled={switching || mode === "shadow"} onClick={() => setMode("shadow")}>Use Shadow preview</button>
                <span>Assisted and Autopilot changes require a reviewed setup.</span></div>
              <p style={{ margin: 0 }}>{st.explanation}</p>
              {st.advice.map((a) => (
                <div className="banner info" key={a}>
                  <div className="muted">{a}</div>
                </div>
              ))}
            </div>
          </section>

          <Goals p={st.progress} />

          {(proposals.data?.length ?? 0) > 0 && (
            <section className="card">
              <div className="card-head">
                <h2>Waiting for approval</h2>
                <span className="faint">Approved titles are added on the next discovery pass, if budgets allow.</span>
              </div>
              <table className="table">
                <thead>
                  <tr>
                    <th>Title</th>
                    <th>Why</th>
                    <th />
                  </tr>
                </thead>
                <tbody>
                  {proposals.data!.map((p) => (
                    <tr key={`${p.media}:${p.tmdb_id}`}>
                      <td data-label="Title">
                        {p.title} {p.year ? <span className="faint">({p.year})</span> : null} <span className="faint">{p.media}</span>
                      </td>
                      <td data-label="Why" className="muted">{p.reason}</td>
                      <td>
                        {p.approved ? (
                          <Badge tone="ok">approved</Badge>
                        ) : (
                          <div className="row">
                            <button className="btn small" disabled={busy} onClick={() => run(() => api.reviewProposal(p.media, p.tmdb_id, "approve").then(reload), "Approved")}>
                              <Check size={14} aria-hidden="true" /> Approve
                            </button>
                            <button className="btn ghost small" disabled={busy} onClick={() => run(() => api.reviewProposal(p.media, p.tmdb_id, "reject").then(reload), "Rejected and excluded")}>
                              <X size={14} aria-hidden="true" /> Reject
                            </button>
                          </div>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </section>
          )}
        </>
      )}

      <section className="card">
        <div className="card-head">
          <h2>Presets</h2>
          <span className="faint">Each preset shows exactly what it changes before you apply it.</span>
        </div>
        <div className="card-body grid two">
          {presets.data?.map((p) => (
            <div className="card stat" key={p.key}>
              <div className="row">
                <strong>{p.label}</strong>
                {p.current && <Badge tone="ok">current</Badge>}
              </div>
              <p className="muted" style={{ margin: "6px 0 10px" }}>{p.description}</p>
              <button className="btn small" disabled={p.current} onClick={() => setPreset(p)}>
                {p.current ? "In use" : `Review ${p.changes.length} changes`}
              </button>
            </div>
          ))}
        </div>
      </section>

      <section className="card">
        <div className="card-head">
          <h2>Journal</h2>
          <span className="faint">What Autopilot did, or would have done, and why.</span>
        </div>
        <div className="card-body">
          {journal.data && journal.data.length === 0 && <p className="muted" style={{ margin: 0 }}>Nothing recorded yet.</p>}
          <ul className="list" style={{ gap: 14 }}>
            {journal.data?.map((t) => <TickView key={t.id} tick={t} />)}
          </ul>
        </div>
      </section>

      {preset && (
        <Drawer title={`Apply the ${preset.label} preset`} onClose={() => setPreset(undefined)}>
          <div className="stack">
            <p className="muted" style={{ margin: 0 }}>{preset.description}</p>
            <table className="table">
              <thead>
                <tr>
                  <th>Setting</th>
                  <th>Now</th>
                  <th>After</th>
                </tr>
              </thead>
              <tbody>
                {preset.changes.map((c) => (
                  <tr key={c.setting}>
                    <td data-label="Setting">{c.setting}</td>
                    <td data-label="Now" className="muted">{c.from}</td>
                    <td data-label="After">{c.to}</td>
                  </tr>
                ))}
              </tbody>
            </table>
            <p className="faint" style={{ margin: 0 }}>Other scheduling settings, windows and indexer budgets are kept.</p>
            <div className="row">
              <button
                className="btn primary"
                disabled={busy}
                onClick={() => run(() => api.applyPreset(preset.key).then(() => { setPreset(undefined); reload(); }), `${preset.label} preset applied`)}
              >
                Apply preset
              </button>
              <button className="btn ghost" onClick={() => setPreset(undefined)}>Cancel</button>
            </div>
          </div>
        </Drawer>
      )}
    </div>
  );
}
