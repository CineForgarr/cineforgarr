import type { ReactNode } from 'react';
import { ArrowRightLeft, BarChart3, ChevronRight, Download, Flag, Gauge, ListFilter, Pause, Play, Server, Settings2, ShieldCheck, Sparkles } from 'lucide-react';
import { api } from '../api';
import { ErrorNote, Link, Loading, useLoad } from '../ui';
import { AutopilotDial } from '../components/AutopilotDial';
import { ModeSelector, modeMeta } from '../components/ModeSelector';
import { Panel, SectionTitle, StatusRune } from '../components/primitives';
import { AdvancedSwitch } from '../components/forms';
import { useOperator } from '../layout/operator';
import { BackupCard } from './settings-storage';
import { PasswordCard } from './settings';

function Service({ name, simulated, state, tone, detail, action }: { name: string; simulated?: boolean; state: string; tone: 'ok' | 'warn' | 'danger' | 'muted' | 'frost'; detail?: ReactNode; action?: ReactNode }) {
  return (
    <li className="fg-service">
      <div className="fg-service__text">
        <b>{name}{simulated && <span className="fg-simulated" title="A built-in stand-in. Nothing real is contacted.">Simulated</span>}</b>
        {detail && <span>{detail}</span>}
      </div>
      <StatusRune tone={tone} label={state} />
      {action}
    </li>
  );
}

function Services() {
  const { status, options, advanced } = useOperator();
  const demo = status.fixture_acquisition;
  const indexers = useLoad(api.indexers, [], 30000);
  const storage = useLoad(api.storageDestinations, [], 30000);
  const infra = useLoad(api.infrastructure, [], 60000);
  const catalog = options.data?.catalog;
  const integrations = infra.data?.integrations ?? [];
  const integration = (needle: RegExp) => integrations.find((i) => needle.test(i.name));
  return (
    <Panel className="fg-panel" id="services" aria-labelledby="services-h">
      <SectionTitle id="services-h" title="Services" kicker="Connections" />
      {demo && <p className="fg-note">This demo uses built-in simulated services. They answer like real ones but contact nothing, and nothing is really downloaded.</p>}
      <h3 className="fg-group">Finding releases</h3>
      {indexers.error ? <ErrorNote error={indexers.error} retry={indexers.reload} /> : !indexers.data ? <Loading what="indexers" /> : (
        <ul className="fg-services">
          {indexers.data.length === 0 && <Service name="Indexers" state="None set up" tone="warn" action={<Link to="/indexers" className="cf-btn cf-btn--iron cf-btn--sm"><span className="cf-btn__label">Add</span></Link>} />}
          {indexers.data.map((ix) => {
            const cooling = ix.cooldown_until_unix_ms && ix.cooldown_until_unix_ms > Date.now();
            return <Service key={ix.key} name={ix.label} simulated={demo || ix.key.startsWith('synthetic')} tone={!ix.enabled ? 'muted' : cooling ? 'warn' : 'ok'}
              state={!ix.enabled ? 'Off' : cooling ? 'Resting' : 'Working'}
              detail={advanced ? `${ix.stats.requests} requests in ${ix.stats.window_days} days · ${ix.movie_search ? 'movies' : ''}${ix.movie_search && ix.tv_search ? ' and ' : ''}${ix.tv_search ? 'TV' : ''}` : ix.movie_search && ix.tv_search ? 'Movies and TV' : ix.movie_search ? 'Movies' : 'TV'}
              action={advanced ? <Link to="/indexers" className="fg-chev" aria-label={`Manage ${ix.label}`}><ChevronRight size={18} /></Link> : undefined} />;
          })}
        </ul>
      )}
      <h3 className="fg-group">Downloading and playback</h3>
      <ul className="fg-services">
        {demo ? <>
          <Service name="Demo downloader" simulated state="Working" tone="ok" detail="Pretends to download; writes tiny placeholder files only" />
          <Service name="Demo media server" simulated state="Working" tone="ok" detail="Pretends to add finished titles to a media library" />
        </> : <>
          <Service name="Download client" state={integration(/sab|download/i)?.status ?? 'Not set up'} tone={integration(/sab|download/i) ? 'ok' : 'muted'} />
          <Service name="Media server" state={integration(/silo|jellyfin|plex|media/i)?.status ?? 'Not set up'} tone={integration(/silo|jellyfin|plex|media/i) ? 'ok' : 'muted'} />
        </>}
      </ul>
      <h3 className="fg-group">Titles and artwork</h3>
      <ul className="fg-services">
        <Service name="Movie database (TMDB)" tone={catalog?.source === 'live' ? 'ok' : 'frost'}
          state={catalog?.source === 'live' ? 'Connected' : 'Not connected'}
          detail={catalog?.source === 'live' ? 'Search, details and artwork' : demo ? 'The demo uses its own catalog of fictional titles. Connecting TMDB is prepared but needs your approval first.' : catalog?.reason ?? 'Needed for search, details and artwork.'} />
      </ul>
      <h3 className="fg-group">Storage</h3>
      {storage.error ? <ErrorNote error={storage.error} retry={storage.reload} /> : !storage.data ? <Loading what="storage" /> : (
        <ul className="fg-services">
          {storage.data.map((d) => <Service key={d.key} name={d.label} simulated={demo && d.kind === 'virtual'} tone={d.available ? 'ok' : 'danger'} state={d.available ? 'Available' : 'Unavailable'}
            detail={`${d.titles} title${d.titles === 1 ? '' : 's'}${d.default_for.length ? ` · default for ${d.default_for.map((m) => (m === 'movie' ? 'movies' : 'TV')).join(' and ')}` : ''}${!d.available && d.reason ? ` · ${d.reason}` : ''}`} />)}
        </ul>
      )}
    </Panel>
  );
}

function HowItRuns() {
  const { mode, setMode, paused, togglePause, pauseAvailable, busy, automation } = useOperator();
  return (
    <Panel className="fg-panel fg-howitruns" id="how-it-runs" aria-labelledby="how-h">
      <SectionTitle id="how-h" title="How it runs" kicker="Operating mode" />
      {automation.error ? <ErrorNote error={automation.error} retry={automation.reload} /> : !mode ? <Loading what="operating mode" /> : (
        <div className="fg-howitruns__body">
          <AutopilotDial mode={mode} paused={paused} size={190} />
          <div className="fg-howitruns__controls">
            <p className="cf-lede no-margin">{paused ? 'Paused. New searches and downloads wait until you resume.' : modeMeta[mode].desc}</p>
            {automation.data && !automation.data.automation && <p className="fg-note">Background work is switched off on this server, so modes only take effect when it is turned on.</p>}
            <ModeSelector value={mode} onChange={setMode} paused={paused} disabled={busy} />
            <p className="fg-hint">Changing the mode always asks you to confirm first.</p>
            <button type="button" className={`cf-btn cf-btn--${paused ? 'molten' : 'ghost'} cf-btn--md`} aria-pressed={paused} disabled={busy || !pauseAvailable} onClick={togglePause}>
              <span className="cf-btn__icon" aria-hidden="true">{paused ? <Play size={15} /> : <Pause size={15} />}</span>
              <span className="cf-btn__label">{paused ? 'Resume' : 'Pause new work'}</span>
            </button>
          </div>
        </div>
      )}
    </Panel>
  );
}

function Defaults() {
  const { setup, savePrefs, prefsBusy } = useOperator();
  const profiles = useLoad(api.profiles);
  const save = (key: string, value: string) => void savePrefs({ setup: { ...setup, plan: { ...setup.plan, [key]: value } } });
  const row = (key: 'movie_profile' | 'series_profile', label: string) => (
    <label className="fg-select fg-select--block"><span>{label}</span>
      <select value={setup.plan[key] ?? profiles.data?.[0]?.key ?? ''} disabled={prefsBusy || !profiles.data} onChange={(e) => save(key, e.target.value)}>
        {(profiles.data ?? []).map((p) => <option key={p.key} value={p.key}>{p.label}</option>)}
      </select>
    </label>
  );
  return (
    <Panel className="fg-panel" id="defaults" aria-labelledby="defaults-h">
      <SectionTitle id="defaults-h" title="Your defaults" kicker="Used when you add a title" />
      {profiles.error ? <ErrorNote error={profiles.error} retry={profiles.reload} /> : <>
        {row('movie_profile', 'Quality for new movies')}
        {row('series_profile', 'Quality for new series')}
        <p className="fg-hint">You can still pick something else under “More options” when adding a title.</p>
      </>}
    </Panel>
  );
}

const expert: { to: string; name: string; sub: string; icon: typeof Gauge }[] = [
  { to: '/settings/all', name: 'Quality, storage and scheduling', sub: 'Quality profiles, custom formats, storage destinations, schedule windows, budgets', icon: Settings2 },
  { to: '/autopilot', name: 'Automation', sub: 'Presets, budgets, goals and the decision journal', icon: Sparkles },
  { to: '/discover/rules', name: 'Discovery rules', sub: 'Rules, imported lists, goals and exclusions', icon: ListFilter },
  { to: '/indexers', name: 'Indexers', sub: 'Setup, credentials, limits and tests', icon: Gauge },
  { to: '/queue', name: 'Download queue', sub: 'Scheduler tasks and interactive release search', icon: Download },
  { to: '/doctor', name: 'Health', sub: 'Findings with acknowledgement history', icon: ShieldCheck },
  { to: '/infrastructure', name: 'Infrastructure', sub: 'Integrations, resources and storage checks', icon: Server },
  { to: '/settings/migration', name: 'Radarr / Sonarr migration', sub: 'Plan and review adopting an existing library', icon: ArrowRightLeft },
  { to: '/insights', name: 'Library insights', sub: 'Collections and statistics', icon: BarChart3 },
  { to: '/settings/onboarding', name: 'Getting started', sub: 'The step-by-step setup', icon: Flag },
];

export function SettingsHome() {
  const { advanced } = useOperator();
  return (
    <div className="fg-page fg-settings">
      <header className="fg-pagehead">
        <h1 className="cf-display cf-display--md">Settings</h1>
        <p className="cf-lede">The basics first. Turn on Advanced mode to see every expert control.</p>
      </header>
      <HowItRuns />
      <div className="fg-settings__grid">
        <Defaults />
        <Panel className="fg-panel" id="interface" aria-labelledby="interface-h">
          <SectionTitle id="interface-h" title="Interface" />
          <AdvancedSwitch />
          <p className="fg-hint">Getting started again? <Link to="/settings/onboarding">Open the setup guide</Link>.</p>
        </Panel>
      </div>
      <Services />
      {advanced && (
        <Panel className="fg-panel" id="expert" aria-labelledby="expert-h">
          <SectionTitle id="expert-h" title="Expert settings" kicker="Advanced" />
          <ul className="fg-expert">{expert.map((x) => (
            <li key={x.to}><Link to={x.to} className="fg-expert__item">
              <span className="fg-expert__icon" aria-hidden="true"><x.icon size={18} /></span>
              <span className="fg-expert__text"><b>{x.name}</b><span>{x.sub}</span></span>
              <ChevronRight size={18} aria-hidden="true" />
            </Link></li>
          ))}</ul>
        </Panel>
      )}
      <div className="fg-settings__grid">
        <BackupCard />
        <PasswordCard />
      </div>
    </div>
  );
}
