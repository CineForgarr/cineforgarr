import { api } from "../api";
import { Panel, SectionTitle, StatusRune } from "../components/primitives";
import { ErrorNote, humanize, Link, Loading, PageHead, useAction, useLoad } from "../ui";

export function InfrastructurePage() {
  const { data, error, reload } = useLoad(api.infrastructure, [], 30_000);
  const indexers = useLoad(api.indexers, [], 30000);
  const observed = data?.resources;
  const { run, busy } = useAction();
  const pressure = ["Normal", "Elevated", "Critical"];
  return (
    <div className="stack">
      <PageHead title="Infrastructure" lead="Runtime observations, configured connections and supported capabilities." />
      <div className="row"><Link className="btn" to="/indexers">Manage indexers</Link></div>
      {error ? <ErrorNote error={error} retry={reload} /> : !data ? <Loading what="infrastructure" /> : <>
        {data.physical_fixtures?.length ? <Panel className="premium-panel stack">
          <SectionTitle title="Physical storage fixtures" />
          <p>These sandbox libraries publish synthetic files without changing the virtual library. Paths below are naming previews relative to the fixture root.</p>
          {data.physical_fixtures.map((entry) => <section key={entry.key} className="card card-body stack">
            <h3>{entry.label}</h3><p>{humanize(entry.policy)} · {entry.published} of {entry.paths.length} verified publications</p>
            {!!entry.unverified && <p role="alert">{entry.unverified} fixture assets need ownership review.</p>}
            <ul className="list">{entry.paths.map((path) => <li key={path}>{path}</li>)}</ul>
            <div><button className="btn" disabled={busy || !!entry.unverified || entry.published === entry.paths.length} onClick={() => {
              if (window.confirm("Run this synthetic import in the isolated fixture library?")) {
                void run(() => api.runPhysicalFixture(entry.key).then(reload), "Synthetic import verified");
              }
            }}>Run synthetic import</button></div>
          </section>)}
        </Panel> : null}
        <Panel className="premium-panel stack">
          <SectionTitle title="Service topology" />
          <p>Cineforgarr → configured Newznab indexers. Reference adapters below are not live connections.</p>
          {indexers.error ? <ErrorNote error={indexers.error} retry={indexers.reload} /> : !indexers.data ? <Loading what="indexers" /> :
            indexers.data.length === 0 ? <p>No indexers configured.</p> : <ul className="premium-topology">{indexers.data.map((i) => <li key={i.key}>
              <strong>{i.label}</strong><p><StatusRune tone={!i.enabled ? "muted" : i.cooldown_until_unix_ms ? "warn" : "gold"} label={!i.enabled ? "Disabled" : i.cooldown_until_unix_ms ? "Cooling down" : i.capabilities ? "Enabled · capabilities recorded" : "Enabled · not tested"} /></p>
              {i.stats.explanation && <small>{i.stats.explanation}</small>}
            </li>)}</ul>}
        </Panel>
        <section className="card card-body stack">
          <h2>Server load</h2>
          <p className="muted no-margin">Only the application data volume and recorded storage incidents are observed here. Live playback, backend queue and provider telemetry are not connected.</p>
          {observed ? <>
            <p className="no-margin"><strong>{pressure[observed.conditions.pressure] ?? "Unknown"}</strong>{observed.observed_at ? ` · sampled ${new Date(observed.observed_at).toLocaleString()}` : ""}</p>
            {observed.data_disk_free_gib != null && <p className="no-margin">{observed.data_disk_free_gib} GiB free on the application data volume.</p>}
            {observed.signals.length > 0 && <ul>{observed.signals.map((signal) => <li key={signal}>{humanize(signal)}</li>)}</ul>}
            {observed.recover_after && <p className="no-margin">The next recovery step is eligible no earlier than {new Date(observed.recover_after).toLocaleString()} if conditions remain clear.</p>}
          </> : <p className="no-margin">No resource observations recorded.</p>}
        </section>
        <section className="card card-body stack">
          <h2>Reference integrations</h2>
          <p className="muted no-margin">These are adapter capabilities, not claims that a live service is installed or healthy.</p>
          <ul className="list">{data.integrations.map((integration) => (
            <li key={integration.name}>
              <strong>{integration.name}</strong>
              <span>{humanize(integration.status)}</span>
              {integration.features.length > 0 && <span className="muted">{integration.features.join(", ")}</span>}
            </li>
          ))}</ul>
        </section>
      </>}
    </div>
  );
}
