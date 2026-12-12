import { useState } from "react";
import { api, type ReleaseOffers } from "../api";
import { humanize, message, useAction } from "../ui";

export function ReleaseSearch({ media, id, onSelected }: { media: "movies" | "series"; id: number; onSelected: () => void }) {
  const [episode, setEpisode] = useState("");
  const scope = media === "series" ? `?season=1${episode ? `&episode=${encodeURIComponent(episode)}` : ""}` : "";
  const [rows, setRows] = useState<ReleaseOffers>();
  const [searched, setSearched] = useState<string>();
  const [failure, setFailure] = useState("");
  const [loading, setLoading] = useState(false);
  const { busy, run } = useAction();
  const preview = async () => {
    setLoading(true);
    setRows(undefined);
    setFailure("");
    try {
      setRows(await api.releasePreview(media, id, scope));
      setSearched(scope);
    } catch (err) {
      setFailure(message(err));
    } finally {
      setLoading(false);
    }
  };
  return (
    <section className="card card-body stack" aria-label="Interactive release search">
      <h3>Interactive release search</h3>
      <p className="muted no-margin">Synthetic results only. Advertised attributes are inferred from the release name, not verified.</p>
      <form className="row" onSubmit={(e) => { e.preventDefault(); void preview(); }}>
        {media === "series" && <label className="field">Season 1 scope
          <select className="input" value={episode} disabled={loading || busy} onChange={(e) => setEpisode(e.target.value)}>
            <option value="">Season pack</option>
            {[1, 2, 3].map((n) => <option key={n} value={n}>Episode {n}</option>)}
          </select>
        </label>}
        <button className="btn" disabled={loading || busy}>{loading ? "Searching…" : "Find releases"}</button>
      </form>
      {failure && <p className="error-text no-margin" role="alert">{failure}</p>}
      {rows && searched === scope && <>
        {rows.ranked.length === 0 && <p>No eligible releases from configured fixture indexers.</p>}
        {rows.ranked.map((r) => (
          <article className="card card-body stack" key={r.id}>
            <strong>{r.title}</strong>
            <p className="muted no-margin">{r.indexer} · {r.size_bytes ? `${(r.size_bytes / 1048576).toFixed(1)} MiB` : "Unknown size"} · Score {r.score}</p>
            {r.formats?.length ? <p className="no-margin">Custom formats: {r.formats.join(", ")} ({(r.format_score ?? 0) >= 0 ? "+" : ""}{r.format_score ?? 0})</p> : null}
            <p className="no-margin">{([["Resolution",r.quality],["Source",r.source],["Codec",r.codec],["Audio",r.audio],["Language",r.language],["HDR",r.hdr],["Group",r.group]] as const).map(([name, attr]) =>
              `${name}: ${attr.value || "unknown"}`).join(" · ")}</p>
            <p className="muted no-margin">{r.reason}</p>
            <div><button className="btn primary" type="button" disabled={busy} onClick={() => {
              if (window.confirm(`Select this synthetic release? ${r.title}`)) run(() => api.releaseSelect(media,id,scope,r.id).then(onSelected),"Release selected");
            }}>Select release</button></div>
          </article>
        ))}
        {rows.rejected.filter((r) => r.reason === "release_cooling_down").map((r) => (
          <article className="card card-body stack" key={r.id} aria-disabled="true">
            <strong>{r.title || "Unnamed release"}</strong>
            <p className="muted no-margin">{r.indexer} · Failed definitively earlier; cooling down until {r.cooldown_until ? new Date(r.cooldown_until).toLocaleString() : "further notice"}.</p>
            <div><button className="btn" type="button" disabled>Unavailable: cooling down</button></div>
          </article>
        ))}
        {rows.rejected.some((r) => r.reason !== "release_cooling_down") && <details><summary>{rows.rejected.filter((r) => r.reason !== "release_cooling_down").length} rejected</summary><ul>
          {rows.rejected.filter((r) => r.reason !== "release_cooling_down").map((r) => <li key={r.id}>{r.title || "Unnamed release"} · {r.indexer} · {humanize(r.reason)}</li>)}
        </ul></details>}
      </>}
    </section>
  );
}
