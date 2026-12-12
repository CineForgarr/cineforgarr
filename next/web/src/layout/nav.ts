import { Activity, Compass, Flag, Gauge, Home, Library, Server, Settings2, ShieldCheck, Sparkles, Download, CalendarDays, ArrowRightLeft, BarChart3, ListFilter } from 'lucide-react';

/** Six desktop sections; Settings is in the mobile header. */
export type RouteId = 'home' | 'library' | 'discover' | 'autopilot' | 'activity' | 'settings';

export interface NavItem {
  id: RouteId;
  name: string;
  /** One-line description, used in search and page metadata. */
  sub: string;
  icon: typeof Library;
}

export const nav: NavItem[] = [
  { id: 'home', name: 'Home', sub: 'What needs you, what is downloading, what is new', icon: Home },
  { id: 'library', name: 'Library', sub: 'Your movies and series', icon: Library },
  { id: 'discover', name: 'Discover', sub: 'Find movies and series to add', icon: Compass },
  { id: 'autopilot', name: 'Autopilot', sub: 'Automation status, rules and approvals', icon: Sparkles },
  { id: 'activity', name: 'Activity', sub: 'Downloads, history and problems', icon: Activity },
  { id: 'settings', name: 'Settings', sub: 'How it runs, services and preferences', icon: Settings2 },
];

export const routePath: Record<RouteId, string> = { home: '/', library: '/library', discover: '/discover', autopilot: '/autopilot', activity: '/activity', settings: '/settings' };

export const routeById = (id: RouteId) => nav.find((n) => n.id === id) ?? nav[0];

/** Other destinations, offered in search. Expert pages are marked. */
export interface Place { name: string; sub: string; to: string; icon: typeof Library; expert?: boolean }

export const places: Place[] = [
  { name: 'Add a title', sub: 'Search for a movie or series to add', to: '/add', icon: Library },
  { name: 'Calendar', sub: 'Upcoming releases and episodes', to: '/calendar', icon: CalendarDays },
  { name: 'Getting started', sub: 'Set Cineforgarr up step by step', to: '/settings/onboarding', icon: Flag },
  { name: 'Discovery rules', sub: 'Rules, lists and goals', to: '/autopilot/rules', icon: ListFilter },
  { name: 'Download queue', sub: 'Scheduler tasks and release search', to: '/queue', icon: Download, expert: true },
  { name: 'Health', sub: 'Warnings with acknowledgement history', to: '/doctor', icon: ShieldCheck, expert: true },
  { name: 'Indexers', sub: 'Indexer setup, tests and limits', to: '/indexers', icon: Gauge, expert: true },
  { name: 'Infrastructure', sub: 'Services, storage and resources', to: '/infrastructure', icon: Server, expert: true },
  { name: 'All settings', sub: 'Quality profiles, storage, scheduling, backup, password', to: '/settings/all', icon: Settings2, expert: true },
  { name: 'Radarr / Sonarr migration', sub: 'Review catalog adoption', to: '/settings/migration', icon: ArrowRightLeft, expert: true },
  { name: 'Library insights', sub: 'Collections and library statistics', to: '/insights', icon: BarChart3, expert: true },
];

export function activeSection(path: string): RouteId {
  if (path === '/') return 'home';
  if (/^\/(library|movies|series|add|calendar|insights)(\/|$)/.test(path)) return 'library';
  if (/^\/(autopilot|discovery)(\/|$)/.test(path) || path === '/discover/rules') return 'autopilot';
  if (/^\/discover(\/|$)/.test(path)) return 'discover';
  if (/^\/(activity|queue|doctor)(\/|$)/.test(path)) return 'activity';
  return 'settings';
}
