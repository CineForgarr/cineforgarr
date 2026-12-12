import { useEffect, useState, type ReactNode } from 'react';
import { Bell, LogOut, Plus, Search, Settings2 } from 'lucide-react';
import { api } from '../api';
import { ErrorNote, Link, Loading, useAction, useLoad } from '../ui';
import { Crest, Wordmark } from '../components/Brand';
import { modeMeta } from '../components/ModeSelector';
import { Dialog } from '../components/Dialog';
import { IconButton } from '../components/primitives';
import { nav, places, routeById, routePath, type RouteId } from './nav';
import { toBackend, useOperator } from './operator';

/** Badge counts for the sections: suggestions waiting, problems open. */
function useBadges() {
  const { pendingApprovals, health } = useOperator();
  return {
    autopilot: pendingApprovals ?? 0,
    activity: health.data?.active.length ?? 0,
  } as Partial<Record<RouteId, number>>;
}

function modeWords(paused: boolean, mode: ReturnType<typeof useOperator>['mode'], automationOn: boolean | undefined) {
  if (paused) return { label: 'Paused', note: 'New work is on hold' };
  if (!mode) return { label: 'Status unavailable', note: '' };
  if (automationOn === false) return { label: modeMeta[mode].label, note: 'Background work is off on this server' };
  return { label: modeMeta[mode].label, note: modeMeta[mode].verb };
}

function Sidebar({ current }: { current: RouteId }) {
  const { paused, mode, automation, status } = useOperator();
  const badges = useBadges();
  const words = modeWords(paused, mode, automation.data?.automation);
  return (
    <aside className="cf-sidebar fg-sidebar">
      <Link to="/" className="cf-sidebar__brand" aria-label="Cineforgarr: go to Home">
        <Crest size={38} lit={!paused} className="cf-sidebar__crest" />
        <Wordmark />
      </Link>
      <nav className="cf-sidebar__nav fg-sidebar__nav" aria-label="Primary">
        {nav.map((n) => {
          const Icon = n.icon;
          const badge = badges[n.id] ?? 0;
          return (
            <Link key={n.id} to={routePath[n.id]} className={`cf-navlink fg-navlink${current === n.id ? ' is-current' : ''}`} aria-current={current === n.id ? 'page' : undefined}
              aria-label={badge ? `${n.name}, ${badge} ${n.id === 'autopilot' ? 'suggestions to review' : 'need attention'}` : n.name}>
              <span className="cf-navlink__icon" aria-hidden="true"><Icon size={18} strokeWidth={1.6} /></span>
              <span className="cf-navlink__text"><span className="cf-navlink__name">{n.name}</span></span>
              {badge > 0 && <span className={`cf-navlink__badge${n.id === 'autopilot' ? ' cf-navlink__badge--ember' : ''}`} aria-hidden="true">{badge}</span>}
            </Link>
          );
        })}
      </nav>
      <Link to="/add" className="cf-btn cf-btn--gilt cf-btn--md fg-sidebar__add" aria-label="Add a title"><span className="cf-btn__icon" aria-hidden="true"><Plus size={16} /></span><span className="cf-btn__label">Add a title</span></Link>
      <div className="cf-sidebar__foot">
        <Link to="/autopilot" className={`cf-autostatus cf-autostatus--${paused ? 'paused' : mode ?? 'unknown'} fg-autostatus`} aria-label={`Operating mode: ${words.label}. Open Autopilot`}>
          <span className="cf-autostatus__flame" aria-hidden="true" />
          <div>
            <b>{words.label}</b>
            <span>{words.note || `Version ${status.version}`}</span>
          </div>
        </Link>
      </div>
    </aside>
  );
}

function AlertsButton() {
  const [open, setOpen] = useState(false);
  const { notices } = useOperator();
  const { busy, run } = useAction();
  const unread = notices.data?.filter((notice) => !notice.read_at).length;
  return (
    <>
      <IconButton label={unread ? `Notifications, ${unread} unread` : 'Notifications'} onClick={() => setOpen(true)} className="cf-bell fg-iconbtn">
        <Bell size={19} />
        {!!unread && <span className="cf-bell__dot" aria-hidden="true" />}
      </IconButton>
      <Dialog open={open} onClose={() => setOpen(false)} title="Notifications">
        {notices.error ? <ErrorNote error={notices.error} retry={notices.reload} /> : !notices.data ? <Loading what="notifications" /> : <>
          {!unread && <p>Nothing new.</p>}
          <ul className="cf-alertlist">
            {notices.data.filter((notice) => !notice.read_at).slice(0, 10).map((notice) =>
              <li key={notice.id} className="cf-alert">
                <div><b>{notice.kind === 'incident' ? (notice.active ? 'Storage problem' : 'Storage problem resolved') : `Report · ${notice.period ?? ''}`}</b>
                  <p>{new Date(notice.at).toLocaleString()}</p>
                  <button className="btn small" type="button" disabled={busy} onClick={() => run(() => api.acknowledgeNotice(notice.id).then(notices.reload), 'Marked as read')}>Mark read</button>
                </div>
              </li>)}
          </ul>
          <Link to="/activity/notifications" onNavigate={() => setOpen(false)}>All notifications</Link>
        </>}
      </Dialog>
    </>
  );
}

/** Opens the title and page search from anywhere. */
export function openSearch() {
  window.dispatchEvent(new Event('cf:search'));
}

function TopBar({ current, title }: { current: RouteId; title?: string }) {
  const { status, onSignOut } = useOperator();
  const item = routeById(current);
  return (
    <header className="cf-topbar fg-topbar">
      <div className="cf-topbar__where">
        <span className="cf-topbar__realm">{item.name}</span>
        {title && title !== item.name && <><span aria-hidden="true">/</span><span className="cf-topbar__page">{title}</span></>}
      </div>
      <button type="button" className="cf-search-trigger fg-search" onClick={openSearch}>
        <Search size={16} aria-hidden="true" /><span>Search titles and pages</span><kbd>⌘K</kbd>
      </button>
      <div className="cf-topbar__right">
        <AlertsButton />
        <IconButton label={`Sign out${status.username ? ' (' + status.username + ')' : ''}`} onClick={onSignOut} className="fg-iconbtn"><LogOut size={17} /></IconButton>
      </div>
    </header>
  );
}

function MobileTop({ current, title }: { current: RouteId; title?: string }) {
  const { paused } = useOperator();
  const item = routeById(current);
  return (
    <header className="cf-mtop fg-mtop">
      <Link to="/" aria-label="Cineforgarr: go to Home" className="cf-mtop__crest">
        <Crest size={30} lit={!paused} />
      </Link>
      <div className="cf-mtop__title"><span>{title ?? item.name}</span></div>
      <IconButton label="Search titles and pages" onClick={openSearch} className="fg-iconbtn"><Search size={20} /></IconButton>
      <AlertsButton />
      <Link to="/settings" className="cf-iconbtn fg-iconbtn fg-iconbtn--gilt" aria-label="Settings" aria-current={current === 'settings' ? 'page' : undefined}><Settings2 size={21} aria-hidden="true" /></Link>
    </header>
  );
}

/** Confirms an operating-mode change, showing what it means, anything the
 * server says is missing, and the server's answer if it refuses. */
function ModeConfirm() {
  const { pendingMode, modeBusy, modeError, cancelMode, confirmMode, mode } = useOperator();
  const checks = useLoad(() => (pendingMode ? api.modeCheck() : Promise.resolve([])), [pendingMode]);
  if (!pendingMode) return null;
  const meta = modeMeta[pendingMode];
  const check = checks.data?.find((c) => c.mode === toBackend[pendingMode]);
  const blockers = check?.blockers ?? [];
  const same = pendingMode === mode;
  const acts = pendingMode === 'assisted' || pendingMode === 'autopilot';
  return (
    <Dialog open onClose={cancelMode} title={same ? `${meta.label} is already on` : `Switch to ${meta.label}?`}>
      <div className="stack cf-modeconfirm">
        <p className="no-margin"><strong>{meta.verb}.</strong> {meta.desc}</p>
        {acts && <p className="muted no-margin">Searches and downloads can start on their own, within your limits and schedule. You can switch back to Manual at any time.</p>}
        {pendingMode === 'manual' && <p className="muted no-margin">Background work stops. Anything already running finishes; nothing is deleted.</p>}
        {checks.loading && <p className="muted no-margin" role="status">Checking what this mode needs…</p>}
        {checks.error && <p className="error-text" role="alert">Could not check this mode: {checks.error}</p>}
        {blockers.length > 0 && (
          <div className="banner warn" role="status">
            <div>
              <div className="title">{meta.label} cannot be turned on yet</div>
              <ul className="list">{blockers.map((b) => <li key={b}>{b}</li>)}</ul>
              <Link to="/settings/onboarding" onNavigate={cancelMode}>Open Getting started →</Link>
            </div>
          </div>
        )}
        {modeError && <p className="error-text" role="alert">The mode was not changed: {modeError}</p>}
        <div className="row">
          <button type="button" className="btn primary" data-autofocus disabled={same || modeBusy || checks.loading || !!checks.error || blockers.length > 0} onClick={() => void confirmMode()}>
            {modeBusy ? 'Switching…' : same ? 'Already on' : `Switch to ${meta.label}`}
          </button>
          <button type="button" className="btn" disabled={modeBusy} onClick={cancelMode}>Cancel</button>
        </div>
      </div>
    </Dialog>
  );
}

function BottomNav({ current }: { current: RouteId }) {
  const badges = useBadges();
  return (
    <nav className="cf-bottomnav fg-bottomnav" aria-label="Primary">
      {nav.filter((n) => n.id !== 'settings').map((n) => {
        const Icon = n.icon;
        const badge = badges[n.id] ?? 0;
        return (
          <Link key={n.id} to={routePath[n.id]} className={`fg-tab${current === n.id ? ' is-current' : ''}`} aria-current={current === n.id ? 'page' : undefined}
            aria-label={badge ? `${n.name}, ${badge} ${n.id === 'autopilot' ? 'suggestions to review' : 'need attention'}` : n.name}>
            <Icon size={23} strokeWidth={1.6} aria-hidden="true" />
            <span className="fg-tab__label">{n.name}</span>
            {badge > 0 && <span className="fg-tab__badge" aria-hidden="true">{badge}</span>}
          </Link>
        );
      })}
    </nav>
  );
}

function SearchDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const [q, setQ] = useState('');
  const { advanced } = useOperator();
  const titles = useLoad(async () => {
    if (!open) return [];
    const [movies, series] = await Promise.all([api.movies(), api.series()]);
    return [...movies.map((t) => ({ title: t.title, to: `/movies/${t.tmdb_id}`, kind: 'Movie' })), ...series.map((t) => ({ title: t.title, to: `/series/${t.tmdb_id}`, kind: 'Series' }))];
  }, [open]);
  const query = q.trim().toLowerCase();
  const results = query ? (titles.data ?? []).filter((t) => t.title.toLowerCase().includes(query)).slice(0, 8) : [];
  const destinations = [...nav.map((n) => ({ name: n.name, sub: n.sub, to: routePath[n.id], icon: n.icon, expert: false })), ...places]
    .filter((p) => advanced || !p.expert)
    .filter((p) => !query || (p.name + ' ' + p.sub).toLowerCase().includes(query))
    .slice(0, query ? 8 : 6);
  return (
    <Dialog open={open} onClose={onClose} title="Search">
      <div className="cf-cmd">
        <label className="cf-input cf-input--lg">
          <Search size={18} aria-hidden="true" />
          <input data-autofocus value={q} onChange={(e) => setQ(e.target.value)} placeholder="Titles and pages…" aria-label="Search" />
        </label>
        {titles.error && <ErrorNote error={titles.error} retry={titles.reload} />}
        {!!query && !titles.loading && !titles.error && !results.length && <p>No titles in your library match. <Link to={`/add?q=${encodeURIComponent(q.trim())}`} onNavigate={onClose}>Search to add “{q.trim()}”</Link></p>}
        {results.length > 0 && (
          <div className="cf-cmd__group">
            <span>In your library</span>
            {results.map((t) => (
              <Link key={t.to} to={t.to} onNavigate={onClose} className="cf-cmd__item">
                <span className="cf-cmd__ph" />
                <b>{t.title}</b>
                <small>{t.kind}</small>
              </Link>
            ))}
          </div>
        )}
        {destinations.length > 0 && <div className="cf-cmd__group">
          <span>Go to</span>
          {destinations.map((n) => (
            <Link key={n.to} to={n.to} onNavigate={onClose} className="cf-cmd__item">
              <n.icon size={16} aria-hidden="true" />
              <b>{n.name}</b>
              <small>{n.sub}</small>
            </Link>
          ))}
        </div>}
      </div>
    </Dialog>
  );
}

export function Shell({ current, title, children }: { current: RouteId; title?: string; children: ReactNode }) {
  const { paused, mode } = useOperator();
  const [search, setSearch] = useState(false);
  useEffect(() => {
    const key = (e: KeyboardEvent) => {
      if (!document.querySelector('[aria-modal="true"]') && (e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        setSearch(true);
      }
    };
    const open = () => setSearch(true);
    window.addEventListener('keydown', key);
    window.addEventListener('cf:search', open);
    return () => {
      window.removeEventListener('keydown', key);
      window.removeEventListener('cf:search', open);
    };
  }, []);
  return (
    <div className={`cf-app fg-app cf-app--${paused ? 'paused' : mode ?? 'unknown'}`}>
      <a href="#main" className="cf-skip">Skip to content</a>
      <Sidebar current={current} />
      <div className="cf-main">
        <TopBar current={current} title={title} />
        <MobileTop current={current} title={title} />
        <main id="main" className="cf-content fg-content" tabIndex={-1}>
          {children}
        </main>
      </div>
      <BottomNav current={current} />
      <SearchDialog open={search} onClose={() => setSearch(false)} />
      <ModeConfirm />
    </div>
  );
}
