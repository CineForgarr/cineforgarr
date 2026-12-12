import { useState } from "react";
import { api, type CalendarEntry } from "../api";
import { StatusRune, type RuneTone } from "../components/primitives";
import { ErrorNote, Link, Loading, PageHead, humanize, useLoad } from "../ui";

const DAY = 86_400_000;
const WINDOW = 28;
const iso = (d: Date) => d.toISOString().slice(0, 10);
const startOfWeek = (d: Date) => new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate() - ((d.getUTCDay() + 6) % 7)));
const tone: Record<string, RuneTone> = { available: "ok", acquiring: "ember", wanted: "warn", missing: "danger", upcoming: "frost", unmonitored: "muted" };

export function CalendarPage() {
  const [start, setStart] = useState(() => startOfWeek(new Date()));
  const [media, setMedia] = useState<"all" | "movie" | "episode">("all");
  const from = iso(start);
  const to = iso(new Date(start.getTime() + (WINDOW - 1) * DAY));
  const cal = useLoad(() => api.calendar(from, to), [from, to]);
  const shift = (days: number) => setStart(new Date(start.getTime() + days * DAY));
  const entries = (cal.data?.entries ?? []).filter((e) => media === "all" || e.media === media);
  const byDate = entries.reduce<Record<string, CalendarEntry[]>>((acc, e) => ((acc[e.date] ??= []).push(e), acc), {});
  const today = iso(new Date());
  return (
    <div className="stack">
      <PageHead title="Calendar" lead="Release and air dates for titles in your library, with what the library has recorded for each." />
      <div className="row">
        <button type="button" className="btn" onClick={() => shift(-WINDOW)}>Previous 4 weeks</button>
        <button type="button" className="btn" onClick={() => setStart(startOfWeek(new Date()))}>This week</button>
        <button type="button" className="btn" onClick={() => shift(WINDOW)}>Next 4 weeks</button>
        <label>Show <select className="input" value={media} onChange={(e) => setMedia(e.target.value as typeof media)}>
          <option value="all">Movies and episodes</option><option value="movie">Movies</option><option value="episode">Episodes</option>
        </select></label>
      </div>
      <p className="small-text muted">{from} to {to} (UTC dates from stored metadata). Titles outside your library are not shown.</p>
      {cal.error ? <ErrorNote error={cal.error} retry={cal.reload} /> : !cal.data ? <Loading what="calendar" /> :
        entries.length === 0 ? <p>Nothing in your library is released or airs in these four weeks.</p> :
          Object.entries(byDate).map(([date, items]) => (
            <section key={date} className="card card-body stack" aria-label={date}>
              <h2 className="no-margin">{new Date(date + "T00:00:00Z").toLocaleDateString(undefined, { weekday: "long", month: "long", day: "numeric", timeZone: "UTC" })}{date === today ? " · Today" : ""}</h2>
              <ul className="list">
                {items.map((e) => (
                  <li key={`${e.media}:${e.tmdb_id}:${e.season ?? 0}:${e.episode ?? 0}`}>
                    <Link to={`/${e.media === "movie" ? "movies" : "series"}/${e.tmdb_id}`}>
                      {e.title}{e.media === "episode" ? ` · S${String(e.season).padStart(2, "0")}E${String(e.episode).padStart(2, "0")}${e.episode_title ? ` · ${e.episode_title}` : ""}` : " · Movie release"}
                    </Link>
                    <StatusRune tone={tone[e.status] ?? "muted"} label={humanize(e.status)} />
                  </li>
                ))}
              </ul>
            </section>
          ))}
    </div>
  );
}
