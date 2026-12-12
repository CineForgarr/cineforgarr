import { useMemo, useState } from "react";
import { Search } from "lucide-react";
import { api, type EpisodeView, type MonitorMode, type Monitoring } from "../api";
import { Badge, Drawer, ErrorNote, Link, Loading, PageHead, humanize, useAction, useLoad, useRoute } from "../ui";
import { QualityLabel } from "./movies";
import { ReleaseSearch } from "./release-search";

const MODES: Array<{ mode: MonitorMode; label: string; help: string }> = [
  { mode: "all", label: "All episodes", help: "Every aired episode" },
  { mode: "future", label: "Future episodes", help: "Episodes airing from today" },
  { mode: "missing", label: "Missing only", help: "Episodes verified absent" },
  { mode: "existing", label: "Existing only", help: "Keep what is present (for upgrades)" },
  { mode: "seasons", label: "Chosen seasons", help: "Pick seasons below" },
  { mode: "episodes", label: "Chosen episodes", help: "Choose individual episodes and save" },
  { mode: "none", label: "Not monitored", help: "Nothing is searched" },
];

function decisionTone(e: EpisodeView): "ok" | "warn" | "danger" | "info" | "" {
  if (e.asset) return e.availability === "missing" ? "danger" : "ok";
  if (e.claimed) return "info";
  if (e.decision === "verified_missing") return "warn";
  return "";
}

function episodeLabel(e: EpisodeView): string {
  if (e.asset) return "available";
  if (e.claimed) return "acquiring";
  return humanize(e.decision);
}

export function SeriesPage({ fixture }: { fixture: boolean }) {
  const { path, navigate } = useRoute();
  const { data, error, reload } = useLoad(api.series);
  const [query, setQuery] = useState("");
  const selected = Number(path.split("/")[2]) || undefined;
  const rows = useMemo(() => {
    const q = query.trim().toLowerCase();
    return (data ?? []).filter((s) => !q || s.title.toLowerCase().includes(q));
  }, [data, query]);
  return (
    <div>
      <PageHead title="Series" lead="Monitoring is per series; each episode keeps its own asset and history." actions={<Link className="btn primary" to="/add/series">Add series</Link>} />
      <div className="toolbar">
        <input className="input" type="search" placeholder="Filter by title" aria-label="Filter series" value={query} onChange={(e) => setQuery(e.target.value)} />
      </div>
      {error && <ErrorNote error={error} retry={reload} />}
      {!data && !error && <Loading what="series" />}
      {data && (
        <div className="card">
          {rows.length === 0 ? (
            <div className="empty">{data.length === 0 ? "No series yet." : "Nothing matches this filter."}</div>
          ) : (
            <table className="table">
              <thead>
                <tr>
                  <th>Title</th>
                  <th>Monitoring</th>
                  <th>Episodes</th>
                  <th>Status</th>
                </tr>
              </thead>
              <tbody>
                {rows.map((s) => (
                    <tr key={s.tmdb_id}>
                      <td data-label="Title">
                        <Link to={`/series/${s.tmdb_id}`}>{s.title}</Link>
                      </td>
                      <td data-label="Monitoring">{MODES.find((m) => m.mode === s.monitoring.mode)?.label ?? s.monitoring.mode}</td>
                      <td data-label="Episodes">
                        <div className="row episode-meter">
                          {s.aired > 0 && <progress className="meter" aria-label="Aired episodes confirmed available" max={s.aired} value={s.aired_available} />}
                          <span className="muted">{s.aired_available}/{s.aired}</span>
                        </div>
                      </td>
                      <td data-label="Status"><Badge tone="plain">{s.status}</Badge></td>
                    </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      )}
      {selected && <SeriesDrawer id={selected} fixture={fixture} onClose={() => navigate("/series")} onChanged={reload} />}
    </div>
  );
}

export function SeriesDrawer({ id, fixture, onClose, onChanged }: { id: number; fixture: boolean; onClose: () => void; onChanged: () => void }) {
  const { data, error, reload } = useLoad(() => api.seriesDetail(id), [id]);
  const { busy, run } = useAction();
  const [episodeDraft, setEpisodeDraft] = useState<number[]>();
  const seasons = useMemo(() => {
    const map = new Map<number, EpisodeView[]>();
    for (const e of data?.episode_list ?? []) {
      const list = map.get(e.season) ?? [];
      list.push(e);
      map.set(e.season, list);
    }
    return [...map.entries()].sort((a, b) => a[0] - b[0]);
  }, [data]);

  const save = (m: Monitoring) =>
    run(
      () =>
        api.setMonitoring(id, m).then(() => {
          reload();
          onChanged();
          setEpisodeDraft(undefined);
        }),
      "Monitoring saved",
    );

  const setMode = (mode: MonitorMode) => {
    if (!data) return;
    if (mode === "episodes") {
      setEpisodeDraft(data.monitoring.episode_ids ?? []);
      return;
    }
    setEpisodeDraft(undefined);
    const m: Monitoring = { mode, include_specials: data.monitoring.include_specials };
    if (mode === "seasons") m.seasons = data.monitoring.seasons?.length ? data.monitoring.seasons : seasons.map(([s]) => s).filter((s) => s > 0);
    if (mode === "future") m.started_on = new Date().toISOString().slice(0, 10);
    save(m);
  };

  const toggleSeason = (season: number) => {
    if (!data) return;
    const set = new Set(data.monitoring.seasons ?? []);
    if (set.has(season)) set.delete(season);
    else set.add(season);
    save({ ...data.monitoring, mode: "seasons", seasons: [...set].sort((a, b) => a - b) });
  };

  return (
    <Drawer title={data?.title ?? "Series"} onClose={onClose}>
      {error && <ErrorNote error={error} retry={reload} />}
      {!data && !error && <Loading what="series" />}
      {data && (
        <>
          <div className="field">
            <label htmlFor="mode">Monitoring</label>
            <select id="mode" className="input" value={episodeDraft ? "episodes" : data.monitoring.mode} disabled={busy} onChange={(e) => setMode(e.target.value as MonitorMode)}>
              {MODES.map((m) => (
                <option key={m.mode} value={m.mode}>
                  {m.label} — {m.help}
                </option>
              ))}
            </select>
          </div>
          {(episodeDraft || data.monitoring.mode === "episodes") && <div className="row">
            <button className="btn primary" type="button" disabled={busy || !episodeDraft?.length}
              onClick={() => episodeDraft && save({ mode: "episodes", episode_ids: episodeDraft, include_specials: data.monitoring.include_specials })}>Save selected episodes</button>
            <button className="btn" type="button" disabled={busy || !episodeDraft} onClick={() => setEpisodeDraft(undefined)}>Discard selection</button>
          </div>}
          <label className="check">
            <input
              type="checkbox"
              checked={data.monitoring.include_specials}
              disabled={busy}
              onChange={(e) => save({ ...data.monitoring, include_specials: e.target.checked })}
            />
            Include specials (season 0)
          </label>
          <div className="row">
            <button className="btn primary" disabled={!fixture || busy} onClick={() => run(() => api.searchSeries(id), "Search queued for wanted seasons")}>
              <Search size={16} aria-hidden="true" /> Search wanted episodes
            </button>
          </div>
          <p className="faint" style={{ margin: 0 }}>
            Only aired, monitored episodes verified missing in the last day are searched. Unobserved episodes are checked first.
          </p>
          {fixture && <ReleaseSearch key={id} media="series" id={id} onSelected={() => { reload(); onChanged(); }} />}
          {seasons.map(([season, eps]) => (
            <section key={season} className="season">
              <div className="row">
                <h3>{season === 0 ? "Specials" : `Season ${season}`}</h3>
                {data.monitoring.mode === "seasons" && (
                  <label className="check" style={{ marginLeft: "auto" }}>
                    <input type="checkbox" checked={(data.monitoring.seasons ?? []).includes(season)} disabled={busy} onChange={() => toggleSeason(season)} />
                    Monitor
                  </label>
                )}
              </div>
              <ul className="list">
                {eps.map((e) => (
                  <li key={e.id}>
                    {(episodeDraft || data.monitoring.mode === "episodes") && <input type="checkbox"
                      aria-label={`Select episode S${e.season} E${e.episode}: ${e.title}`}
                      disabled={busy || (e.season === 0 && !data.monitoring.include_specials)}
                      checked={(episodeDraft ?? data.monitoring.episode_ids ?? []).includes(e.id)}
                      onChange={(event) => {
                        const old = episodeDraft ?? data.monitoring.episode_ids ?? [];
                        setEpisodeDraft(event.target.checked ? [...old, e.id] : old.filter((id) => id !== e.id));
                      }} />}
                    <span className="mono faint" style={{ minWidth: 52 }}>
                      E{String(e.episode).padStart(2, "0")}
                    </span>
                    <span style={{ flex: 1, minWidth: 120 }}>{e.title}</span>
                    <span className="faint">{e.air_date || "TBA"}</span>
                    <QualityLabel quality={e.quality} proof={e.quality_proof} />
                    <Badge tone={decisionTone(e)}>{episodeLabel(e)}</Badge>
                  </li>
                ))}
              </ul>
            </section>
          ))}
        </>
      )}
    </Drawer>
  );
}
