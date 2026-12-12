// Typed client for the operator API (/api/v1). Field names mirror the Go
// JSON tags; internal/api/contract_test.go checks that they stay in sync.

export type MovieStatus = "available" | "acquiring" | "wanted" | "unmonitored" | "missing" | "unreleased";

export interface MovieSummary {
  tmdb_id: number;
  title: string;
  year: number;
  release_date?: string;
  monitored: boolean;
  profile: string;
  root: string;
  status: MovieStatus;
  asset?: string;
  quality?: string;
  quality_proof?: "verified" | "advertised";
  availability?: string;
  job_state?: string;
}

export interface MovieHistoryEvent {
  at: number;
  kind: string;
  job?: number;
  asset_reference?: string;
  detail?: string;
}

export interface MovieDetail extends MovieSummary {
  history: MovieHistoryEvent[];
}

export type MonitorMode = "none" | "all" | "seasons" | "episodes" | "future" | "missing" | "existing";

export interface Monitoring {
  mode: MonitorMode;
  seasons?: number[];
  episode_ids?: number[];
  started_on?: string;
  include_specials: boolean;
}

export interface SeriesSummary {
  aired_available: number;
  tmdb_id: number;
  title: string;
  status: string;
  monitoring: Monitoring;
  profile: string;
  root: string;
  episodes: number;
  available: number;
  aired: number;
}

export interface EpisodeView {
  id: number;
  season: number;
  episode: number;
  title: string;
  air_date: string;
  monitored: boolean;
  decision: string;
  availability: string;
  asset?: string;
  quality?: string;
  quality_proof?: "verified" | "advertised";
  claimed: boolean;
}

export interface SeriesDetail extends SeriesSummary {
  episode_list: EpisodeView[];
}

export interface Profile {
  key: string;
  label: string;
  allow_upgrades?: boolean;
  upgrade_cutoff?: string;
  selection: ProfileSelection;
}

export interface ProfileSelection {
  quality_fallback: string[];
  preferred_sources?: string[];
  preferred_languages?: string[];
  preferred_codecs?: string[];
  preferred_hdr?: string[];
  preferred_audio?: string[];
  preferred_groups?: string[];
  allowed_languages?: string[];
  excluded_groups?: string[];
  preferred_revisions?: string[];
  required_terms?: string[];
  rejected_terms?: string[];
  term_scores?: { term: string; score: number }[];
  min_size_bytes?: number;
  max_size_bytes?: number;
  custom_formats?: CustomFormat[];
  min_format_score?: number;
}

export interface CalendarEntry {
  date: string;
  media: "movie" | "episode";
  tmdb_id: number;
  title: string;
  season?: number;
  episode?: number;
  episode_title?: string;
  monitored: boolean;
  status: "available" | "acquiring" | "wanted" | "missing" | "unmonitored" | "upcoming" | string;
}

export interface Option { value: string; label: string }

export interface CatalogStatus {
  movie_search: boolean;
  series_search: boolean;
  series_add: boolean;
  source: "synthetic" | "live" | "none" | string;
  reason?: string;
}

/** Known values forms offer as choices, from the server. */
export interface Options {
  release: Record<string, string[]>;
  quality_presets: QualityPreset[];
  storage_destinations: StorageDestination[];
  library_roots: Option[];
  add_root: string;
  task_kinds: Option[];
  series_monitoring: Option[];
  indexer_categories: Option[];
  discovery_sources: Option[];
  genres: string[];
  languages: Option[];
  catalog: CatalogStatus;
}

export interface QualityPreset extends Profile {
  description: string;
  recommended: boolean;
}

export interface StorageDestinationInput {
  key: string;
  label: string;
  description: string;
  kind: "virtual" | "physical";
  root: string;
  media: ("movie" | "series")[];
  default_for: ("movie" | "series")[];
}

export interface StorageDestination extends StorageDestinationInput {
  builtin: boolean;
  available: boolean;
  reason?: string;
  titles: number;
}

/** A settings-only backup. Never contains titles, files, history or credentials. */
export interface ConfigBackup {
  format: string;
  schema: number;
  app_version?: string;
  created_at: string;
  excludes?: string[];
  mode?: AutopilotMode;
  quality_profiles: Profile[];
  storage_destinations?: StorageDestinationInput[];
  discovery_rules?: DiscoveryRule[];
  discovery_goals?: Goals;
  scheduler?: Policy;
  preferences?: Preferences;
}

export interface SectionPreview {
  key: string;
  label: string;
  present: boolean;
  add: number;
  change: number;
  same: number;
  notes: string[];
  problems: string[];
}

export interface RestorePreview {
  compatible: boolean;
  problems: string[];
  schema: number;
  app_version?: string;
  created_at: string;
  sections: SectionPreview[];
  notes: string[];
}

export interface RestoreResult {
  applied: Record<string, number>;
  previous: ConfigBackup;
}

export interface CatalogResult {
  media: "movie" | "series";
  tmdb_id: number;
  title: string;
  year?: number;
  status?: string;
  in_library: boolean;
}

export interface CatalogSearch extends CatalogStatus { results: CatalogResult[] }

export interface SetupDraft { step: number; skipped: string[]; plan: Record<string, string> }
export interface Preferences { advanced: boolean; setup: SetupDraft }
export interface ModeCheck { mode: AutopilotMode; allowed: boolean; blockers: string[] }

export interface SeriesMonitoringChoice { mode: string; include_specials: boolean; started_on?: string }

export type FormatField = "quality" | "source" | "codec" | "hdr" | "audio" | "language" | "group" | "edition" | "revision" | "term" | "min_size_gib" | "max_size_gib";
export interface FormatCondition { field: FormatField; value: string; negate?: boolean }
export interface CustomFormat { name: string; score: number; conditions: FormatCondition[] }

export interface QualityPreview {
  ranked: { id: string; score: number; tier: number; quality: ReleaseAttribute; formats?: string[]; format_score?: number }[];
  rejected: { id: string; reason: string }[];
}

export interface IndexerCapabilities {
  movie_search: boolean;
  movie_params: string[];
  tv_search: boolean;
  tv_params: string[];
  categories: string[];
  max_results: number;
  probed_at: number;
}

export interface IndexerStats {
  key: string;
  window_days: number;
  requests: number;
  successes: number;
  authentication_failures: number;
  rate_limits: number;
  outages: number;
  malformed: number;
  unsupported: number;
  canceled: number;
  unfinished: number;
  results_total: number;
  empty_results: number;
  average_latency_ms: number;
  success_rate: number;
  reliability: number;
  cooldown_until_unix_ms?: number;
  explanation: string;
  requests_today: number;
}

export interface Indexer {
  key: string;
  label: string;
  endpoint: string;
  daily_request_limit: number;
  minimum_interval_ms: number;
  enabled: boolean;
  priority: number;
  movie_search: boolean;
  tv_search: boolean;
  categories: string[];
  rate_limit_cooldown_seconds: number;
  authentication_cooldown_seconds: number;
  hourly_request_limit: number;
  daily_grab_limit: number;
  has_credential: boolean;
  cooldown_until_unix_ms?: number;
  capabilities?: IndexerCapabilities;
  stats: IndexerStats;
}

export interface IndexerInput {
  label: string;
  endpoint: string;
  daily_request_limit: number;
  minimum_interval_ms: number;
  priority: number;
  movie_search: boolean;
  tv_search: boolean;
  categories: string[];
  rate_limit_cooldown_seconds: number;
  authentication_cooldown_seconds: number;
  hourly_request_limit: number;
  daily_grab_limit: number;
  credential?: string;
}

export interface Diagnosis {
  key: string;
  reachable: boolean;
  outcome: string;
  message: string;
  capabilities?: {
    MovieSearch: boolean;
    SupportedParams: string[] | null;
    TVSearch: boolean;
    TVParams: string[] | null;
    Categories: string[] | null;
    MaxResults: number;
  };
}

export interface Explanation {
  task_id: number;
  kind: string;
  subject: string;
  effective_priority: number;
  position: number;
  eligible: boolean;
  reason: string;
  not_before?: string;
}

export type TaskState = "queued" | "leased" | "done" | "failed" | "obsolete" | "canceled" | "requires_intervention";

export interface Task {
  id: number;
  kind: string;
  subject: string;
  library?: string;
  rule?: string;
  indexer?: string;
  origin: string;
  priority: number;
  external_write: boolean;
  state: TaskState;
  created_at: number;
  due_at: number;
  attempts: number;
  last_outcome?: string;
  detail?: string;
}

export interface Conditions {
  pressure: number;
  playback: boolean;
}

export interface StorageIncident {
  id: number;
  opened_at: number;
  closed_at?: number;
  reason: string;
  affected: number;
}

export interface Overview {
  movies: Partial<Record<MovieStatus, number>>;
  series: number;
  episodes: { aired: number; available: number };
  queue: Partial<Record<TaskState, number>>;
  interventions: number;
  indexers_enabled: number;
  indexers_total: number;
  open_incident?: StorageIncident;
  pauses: Record<string, string>;
  credentials_encrypted: boolean;
}

export interface Budget {
  scope: "global" | "kind" | "library" | "rule" | "indexer";
  key?: string;
  window: number; // nanoseconds (Go time.Duration)
  limit: number;
}

export interface Window {
  kinds: string[];
  start_minute: number;
  end_minute: number;
  days?: number[];
}

export interface Policy {
  max_concurrent: number;
  kind_concurrent?: Record<string, number>;
  budgets?: Budget[];
  windows?: Window[];
  location?: string;
  aging_step: number;
  aging_cap: number;
  base_backoff: number;
  max_backoff: number;
  max_attempts: number;
  lease_ttl: number;
  revisit_after: number;
  fairness_window: number;
  essential?: string[];
  elevated_min_priority: number;
}

export interface Status {
  fixture_acquisition: boolean;
  configured: boolean;
  authenticated: boolean;
  version: string;
  username?: string;
  csrf?: string;
}

export interface SyncReport {
  added: number;
  kept: number;
  obsoleted: number;
  blocked_by_intervention: number;
}

export type Media = "movie" | "series";

export interface DiscoveryRule {
  key: string;
  label: string;
  media: Media;
  enabled: boolean;
  priority: number;
  sources?: string[];
  min_rating?: number;
  min_votes?: number;
  year_from?: number;
  year_to?: number;
  include_genres?: string[];
  exclude_genres?: string[];
  languages?: string[];
  max_per_day: number;
  max_per_week: number;
  profile: string;
  root: string;
  series_monitor?: string;
}

export interface Goals {
  max_movies: number;
  max_series: number;
  max_admissions_per_day: number;
}

export interface Provenance {
  source: string;
  rank: number;
}

export type DiscoveryOutcome = "admitted" | "would_admit" | "ineligible" | "already_present" | "excluded" | "deferred" | "admission_failed" | "awaiting_approval";

export interface Decision {
  media: Media;
  tmdb_id: number;
  title: string;
  year?: number;
  rule?: string;
  outcome: DiscoveryOutcome;
  reason: string;
  sources: Provenance[] | null;
}

export interface SourceResult {
  source: string;
  items: number;
  invalid: number;
  error?: string;
}

export interface DiscoveryReport {
  run_id?: number;
  at: number;
  preview: boolean;
  sources: SourceResult[] | null;
  unique_candidates: number;
  counts: Partial<Record<DiscoveryOutcome, number>>;
  decisions: Decision[];
}

export interface ListInfo {
  name: string;
  items: number;
  updated_at: number;
}

export type AutopilotMode = "off" | "shadow" | "assisted" | "autonomous";

export interface Progress {
  movies: number;
  max_movies: number;
  series: number;
  max_series: number;
  admitted_today: number;
  max_admissions_per_day: number;
  wanted_movies: number;
  wanted_seasons: number;
  unobserved_episodes: number;
  storage_incident: boolean;
  proposals: number;
  discovery_rules: number;
}

export interface AutopilotAction {
  area: string;
  applied: boolean;
  summary: string;
  reason?: string;
}

export interface AutopilotTick {
  id: number;
  at: number;
  until: number;
  repeats: number;
  mode: AutopilotMode;
  actions: AutopilotAction[];
}

export interface AutopilotStatus {
  mode: AutopilotMode;
  explanation: string;
  automation: boolean;
  progress: Progress;
  last?: AutopilotTick;
  advice: string[];
}

export interface PresetChange {
  setting: string;
  from: string;
  to: string;
}

export interface PresetView {
  key: string;
  label: string;
  description: string;
  changes: PresetChange[];
  current: boolean;
}

export interface Proposal extends Decision {
  approved: boolean;
}

export interface Exclusion {
  media: Media;
  tmdb_id: number;
  reason: string;
  at: number;
}

/* ---------- plug-and-play Autopilot sources ---------- */

/** ready: connected · simulated: demo simulator · needs_connection: owner setup required · unsupported: not offered, with a reason. */
export type SourceState = "ready" | "simulated" | "needs_connection" | "unsupported";

export type FeedKind = "tmdb.trending" | "tmdb.chart" | "tmdb.list" | "service" | "curator" | "trakt.chart" | "trakt.list" | "simkl.trending" | "mdblist.list";

export interface FeedParams {
  window?: string;
  chart?: string;
  region?: string;
  service?: string;
  list_id?: string;
  user?: string;
  collection?: string;
  url?: string;
}

export interface Feed {
  key: string;
  kind: FeedKind;
  label: string;
  media: Media;
  enabled: boolean;
  params: FeedParams;
  max_items: number;
  max_per_day: number;
  max_per_week: number;
  series_monitor?: string;
  min_rating?: number;
  origin: string;
  created_at: number;
}

export interface ProviderInfo {
  key: string;
  name: string;
  state: SourceState;
  reason: string;
  needs?: string;
  attribution?: string;
  docs: string;
  contract: string;
}

export interface FeedOption {
  key: string;
  provider: string;
  label: string;
  media: Media;
  kind: FeedKind;
  params: FeedParams;
  blurb: string;
}

export interface FeedOptionView extends FeedOption {
  state: SourceState;
  reason: string;
  subscribed: boolean;
  enabled: boolean;
}

export interface SourceCatalog {
  providers: ProviderInfo[];
  feeds: FeedOptionView[];
  regions: string[];
  region: string;
}

export interface ServiceView {
  key: string;
  name: string;
  state: SourceState;
  reason?: string;
  movies: boolean;
  series: boolean;
  provider_id?: number;
}

export interface ServiceToggle extends ServiceView {
  movies_on: boolean;
  series_on: boolean;
}

export interface Collection {
  key: string;
  title: string;
  description: string;
  media: Media;
  tags: string[];
  explain: string;
}

export interface CollectionView extends Collection {
  subscribed: boolean;
}

export interface SubscribeRequest {
  option?: string;
  service?: string;
  region?: string;
  media?: Media;
  collection?: string;
  url?: string;
}

export interface Candidate {
  media: Media;
  tmdb_id: number;
  imdb_id?: string;
  tvdb_id?: number;
  title: string;
  year?: number;
  release_date?: string;
  rating?: number;
  votes?: number;
  popularity?: number;
  genres?: string[];
  language?: string;
  /** TMDB image path such as "/abc.jpg"; shown only when TMDB is really connected. */
  poster?: string;
  sources?: Provenance[];
}

export interface ParsedList {
  provider: string;
  kind?: FeedKind;
  params: FeedParams;
  canonical_url: string;
  media?: Media;
  supported: boolean;
  reason?: string;
  label: string;
}

export interface SourcePreview {
  feed: Feed;
  parsed?: ParsedList;
  state: SourceState;
  reason: string;
  items: Candidate[];
  error?: string;
}

export interface SourceSettings {
  enabled: boolean;
  max_items: number;
  max_per_day: number;
  max_per_week: number;
  min_rating: number;
  series_monitor?: string;
  profile?: string;
}

export interface SourceView {
  feed: Feed;
  provider: string;
  state: SourceState;
  reason: string;
  profile: string;
  root: string;
  last_items: number;
  last_admitted: number;
  last_error?: string;
  last_run_at?: number;
}

export interface PresetSeed {
  option: string;
  per_day: number;
  per_week: number;
  min_rating?: number;
  series_monitor?: string;
  max_items?: number;
}

export interface LibraryPreset {
  key: string;
  version: number;
  label: string;
  tagline: string;
  description: string;
  recommended: boolean;
  highlights: string[];
  profile: Profile;
  storage_preference: string[];
  feeds: PresetSeed[] | null;
  goals: Goals;
  uses_services: boolean;
}

export interface LibraryPresetView extends LibraryPreset {
  active: boolean;
  application_id?: number;
}

export interface PresetChoices {
  region?: string;
  services?: string[];
}

export interface StateChange {
  type: "rule" | "feed" | "goals";
  key: string;
  before?: unknown;
  after?: unknown;
}

export interface LibraryPresetPreview {
  preset: string;
  version: number;
  changes: StateChange[];
  profile_status: "new" | "same" | "updated";
}

export interface PresetApplication {
  id: number;
  preset: string;
  version: number;
  at: number;
  changes: StateChange[];
  rolled_back_at?: number;
}

export interface LibraryPresetApplied {
  application: PresetApplication;
  profile: string;
}

export interface RollbackResult {
  restored: StateChange[];
  kept_operator_changes: StateChange[];
}

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

let csrf = "";
let onUnauthorized: () => void = () => {};

export function setCsrf(token: string) {
  csrf = token;
}

export function setUnauthorizedHandler(fn: () => void) {
  onUnauthorized = fn;
}

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = {};
  if (body !== undefined) headers["Content-Type"] = "application/json";
  if (method !== "GET" && csrf) headers["X-CSRF-Token"] = csrf;
  const res = await fetch(`/api/v1${path}`, {
    method,
    headers,
    credentials: "same-origin",
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (res.status === 204) return undefined as T;
  let data: unknown = null;
  try {
    data = await res.json();
  } catch {
    data = null;
  }
  if (!res.ok) {
    if (res.status === 401 && path !== "/session") onUnauthorized();
    const msg = (data as { error?: string } | null)?.error ?? `Request failed (${res.status})`;
    throw new ApiError(res.status, msg);
  }
  return data as T;
}

export interface LibraryInsightItem {
  media: "movie" | "series";
  tmdb_id: number;
  title: string;
  detail?: string;
}

export interface LibraryFinding {
  key: string;
  severity: "info" | "attention" | "problem";
  title: string;
  detail: string;
  action: string;
  count: number;
  items: LibraryInsightItem[];
}

export interface LibraryBucket {
  key: string;
  count: number;
}

export interface LibraryInsights {
  at: number;
  movies: number;
  series: number;
  movie_status: LibraryBucket[];
  quality: LibraryBucket[];
  roots: LibraryBucket[];
  profiles: LibraryBucket[];
  episodes_aired: number;
  episodes_available: number;
  findings: LibraryFinding[];
}

export type MigrationKind = "radarr" | "sonarr";

export interface MigrationMapping {
  profiles: Record<string, string>;
  roots: Record<string, string>;
}

export interface MigrationRequest {
  kind: MigrationKind;
  export: unknown[];
  mapping: MigrationMapping;
  confirm?: boolean;
  review_digest?: string;
}

export interface MigrationSeen {
  key: string;
  count: number;
  mapped_to?: string;
}

export interface MigrationRow {
  media: "movie" | "series";
  tmdb_id?: number;
  tvdb_id?: number;
  title: string;
  year?: number;
  monitored: boolean;
  profile?: string;
  root?: string;
  outcome: string;
  reason: string;
  existing_file?: string;
}

export interface MigrationPlan {
  kind: MigrationKind;
  applied: boolean;
  profiles: MigrationSeen[];
  roots: MigrationSeen[];
  counts: Partial<Record<string, number>>;
  rows: MigrationRow[];
  review_digest?: string;
}

export interface KingdomPlan {
  mode: "manual" | "assisted" | "autopilot";
  storage: "virtual" | "physical" | "hybrid" | "later";
  library: "fresh" | "migrate" | "later";
  discovery: "lists" | "later";
  movies_storage?: "virtual" | "physical";
  television_storage?: "virtual" | "physical";
}

export interface KingdomReview {
  plan: KingdomPlan;
  revision: string;
  reviewed_at: number;
  current: boolean;
}

export interface KingdomStatus {
  review: KingdomReview | null;
  mode: AutopilotMode;
  automation: boolean;
  virtual_fixture: boolean;
  synthetic_indexer: boolean;
}

export interface ResourceSnapshot {
  observed_at?: string;
  conditions: Conditions;
  signals: string[];
  recover_after?: string;
  data_disk_free_gib?: number;
}

export interface ReferenceIntegration {
  name: string;
  status: string;
  features: string[];
}

export interface InfrastructureStatus {
  resources: ResourceSnapshot | null;
  integrations: ReferenceIntegration[];
  physical_fixtures?: PhysicalFixtureView[];
}

export interface PhysicalFixtureView {
  key: string;
  label: string;
  backend: string;
  policy: "copy" | "hardlink";
  paths: string[];
  published: number;
  unverified: number;
}

export interface DoctorFinding {
  code: string;
  media: "movie" | "series" | "storage";
  subject: number;
  title: string;
  affected: number;
  evidence_at: number;
  /** Sanitized "state:class" for acquisition_needs_review only. */
  reason?: string;
}

export type HealthSeverity = "critical" | "warning" | "info";
export interface HealthAck {
  key: string;
  fingerprint: string;
  title: string;
  by: string;
  at: number;
}
export interface HealthIssue {
  key: string;
  source: "doctor" | "queue" | "indexer" | "resources";
  code: string;
  severity: HealthSeverity;
  title: string;
  detail?: string;
  link?: string;
  fingerprint: string;
  ack?: HealthAck;
  changed?: boolean;
}
export interface HealthView {
  at: number;
  active: HealthIssue[];
  acknowledged: HealthIssue[];
  history: HealthAck[];
}

export interface DoctorReport {
  at: number;
  findings: DoctorFinding[];
  truncated: boolean;
}

export interface RoyalTotals {
  published_jobs: number;
  indexed_jobs: number;
  failed_jobs: number;
  storage_incidents: number;
}

export interface Notice {
  id: string;
  kind: "incident" | "decree";
  level: "critical" | "info";
  at: number;
  read_at?: number;
  active?: boolean;
  period?: string;
  start?: number;
  end?: number;
  totals?: RoyalTotals;
}

export interface AcquisitionEntry {
  id: number;
  media: "movie" | "series";
  subject: number;
  season?: number;
  state: string;
  covered?: number;
  missing?: number;
  failure?: string;
  accessible?: number;
  playback_verified?: number;
  /** Evidence-based summary for imported items; absent before import. */
  playback?: "verified" | "partial" | "not_verified";
}

export interface ReleaseAttribute { value: string; evidence: string }
export interface ReleaseOffer {
  id: string;
  title: string;
  indexer: string;
  size_bytes?: number;
  quality: ReleaseAttribute;
  source: ReleaseAttribute;
  codec: ReleaseAttribute;
  audio: ReleaseAttribute;
  language: ReleaseAttribute;
  hdr: ReleaseAttribute;
  group: ReleaseAttribute;
  score: number;
  tier: number;
  formats?: string[];
  format_score?: number;
  reason: string;
}
export interface ReleaseOffers {
  ranked: ReleaseOffer[];
  rejected: { id: string; title: string; indexer: string; reason: string; cooldown_until?: string }[];
}

export const api = {
  status: () => request<Status>("GET", "/status"),
  setup: (token: string, username: string, password: string) =>
    request<{ configured: boolean }>("POST", "/setup", { token, username, password }),
  signIn: (username: string, password: string) =>
    request<{ username: string; csrf: string }>("POST", "/session", { username, password }),
  signOut: () => request<void>("DELETE", "/session"),
  changePassword: (current: string, next: string) => request<void>("POST", "/account/password", { current, next }),

  overview: () => request<Overview>("GET", "/overview"),
  profiles: () => request<Profile[]>("GET", "/profiles"),
  saveProfile: (profile: Profile) => request<Profile>("PUT", `/profiles/${encodeURIComponent(profile.key)}`, profile),
  previewProfile: (profile: Profile, releases: { title: string; size_bytes: number }[]) =>
    request<QualityPreview>("POST", "/profiles/preview", { profile, releases }),
  incidents: () => request<StorageIncident[]>("GET", "/incidents"),
  insights: () => request<LibraryInsights>("GET", "/insights"),
  infrastructure: () => request<InfrastructureStatus>("GET", "/infrastructure"),
  runPhysicalFixture: (key: string) => request<PhysicalFixtureView>("POST", `/infrastructure/physical-fixtures/${encodeURIComponent(key)}`, { confirm: true }),
  doctor: () => request<DoctorReport>("GET", "/doctor"),
  health: () => request<HealthView>("GET", "/health"),
  calendar: (from: string, to: string) => request<{ from: string; to: string; entries: CalendarEntry[] }>("GET", `/calendar?from=${encodeURIComponent(from)}&to=${encodeURIComponent(to)}`),
  acknowledgeHealth: (key: string, fingerprint: string) => request<void>("POST", "/health/acknowledgements", { key, fingerprint }),
  notifications: () => request<Notice[]>("GET", "/notifications"),
  acknowledgeNotice: (id: string) => request<void>("PUT", `/notifications/${encodeURIComponent(id)}/read`),
  migrationPlan: (body: MigrationRequest) => request<MigrationPlan>("POST", "/migration/plan", body),
  migrationApply: (body: MigrationRequest) => request<MigrationPlan>("POST", "/migration/apply", { ...body, confirm: true }),
  kingdom: () => request<KingdomStatus>("GET", "/onboarding"),
  reviewKingdom: (plan: KingdomPlan) => request<KingdomStatus>("PUT", "/onboarding/review", { plan, confirm: true }),
  activateKingdom: (revision: string, expected_mode: AutopilotMode) =>
    request<KingdomStatus>("POST", "/onboarding/activate", { revision, expected_mode, confirm: true }),

  movies: () => request<MovieSummary[]>("GET", "/movies"),
  storageDestinations: () => request<StorageDestination[]>("GET", "/storage/destinations"),
  saveStorageDestination: (d: StorageDestinationInput) => request<StorageDestinationInput>("PUT", `/storage/destinations/${encodeURIComponent(d.key)}`, d),
  deleteStorageDestination: (key: string) => request<void>("DELETE", `/storage/destinations/${encodeURIComponent(key)}`),
  configBackup: () => request<ConfigBackup>("GET", "/config/backup"),
  previewRestore: (backup: unknown) => request<RestorePreview>("POST", "/config/restore/preview", backup),
  restoreConfig: (backup: unknown, sections: string[]) => request<RestoreResult>("POST", "/config/restore", { backup, sections, confirm: true }),
  addMovie: (id: number, profile: string, monitored: boolean, destination?: string) =>
    request<MovieSummary>("POST", "/movies", { id, profile, monitored, destination }),
  addSeries: (id: number, profile: string, monitoring: SeriesMonitoringChoice, destination?: string) =>
    request<SeriesDetail>("POST", "/series", { id, profile, monitoring, destination }),
  options: () => request<Options>("GET", "/options"),
  catalogSearch: (media: "movie" | "series", q: string) =>
    request<CatalogSearch>("GET", `/catalog/search?media=${media}&q=${encodeURIComponent(q)}`),
  preferences: () => request<Preferences>("GET", "/preferences"),
  setPreferences: (p: Preferences) => request<Preferences>("PUT", "/preferences", p),
  acquisitions: () => request<AcquisitionEntry[]>("GET", "/acquisitions"),
  releasePreview: (media: "movies" | "series", id: number, scope: string) =>
    request<ReleaseOffers>("GET", `/${media}/${id}/releases${scope}`),
  releaseSelect: (media: "movies" | "series", id: number, scope: string, candidate_id: string) =>
    request<{ acquisition: number }>("POST", `/${media}/${id}/releases/select${scope}`, { candidate_id, confirm: true }),
  rerequestMovie: (id: number) => request<{ acquisition: number }>("POST", `/movies/${id}/rerequest`, { confirm: true }),
  movie: (id: number) => request<MovieDetail>("GET", `/movies/${id}`),
  updateMovies: (ids: number[], patch: { monitored?: boolean; profile?: string }) =>
    request<void>("PATCH", "/movies/bulk", { ids, ...patch }),
  patchMovie: (id: number, patch: { monitored?: boolean; profile?: string; root?: string }) =>
    request<MovieSummary>("PATCH", `/movies/${id}`, patch),
  removeMovie: (id: number) => request<void>("DELETE", `/movies/${id}`),
  searchMovie: (id: number) => request<{ task: number; created: boolean }>("POST", `/movies/${id}/search`),

  series: () => request<SeriesSummary[]>("GET", "/series"),
  seriesDetail: (id: number) => request<SeriesDetail>("GET", `/series/${id}`),
  setMonitoring: (id: number, m: Monitoring) => request<SeriesDetail>("PUT", `/series/${id}/monitoring`, m),
  searchSeries: (id: number) => request<{ tasks: number[] }>("POST", `/series/${id}/search`),

  indexers: () => request<Indexer[]>("GET", "/indexers"),
  addIndexer: (key: string, input: IndexerInput) => request<Indexer>("POST", "/indexers", { key, ...input }),
  updateIndexer: (key: string, input: IndexerInput) => request<Indexer>("PUT", `/indexers/${key}`, input),
  setCredential: (key: string, credential: string) => request<void>("PUT", `/indexers/${key}/credential`, { credential }),
  removeIndexer: (key: string) => request<void>("DELETE", `/indexers/${key}`),
  addSyntheticIndexer: () => request<Indexer>("POST", "/indexers/synthetic"),
  setIndexerEnabled: (key: string, enabled: boolean) => request<void>("POST", `/indexers/${key}/enabled`, { enabled }),
  testIndexer: (key: string) => request<Diagnosis>("POST", `/indexers/${key}/test`),
  clearCooldown: (key: string) => request<void>("DELETE", `/indexers/${key}/cooldown`),

  queue: () => request<{ conditions: Conditions; tasks: Explanation[] }>("GET", "/queue"),
  tasks: (states: TaskState[]) => request<Task[]>("GET", `/tasks?state=${states.join(",")}`),
  cancelTask: (id: number) => request<void>("POST", `/tasks/${id}/cancel`),
  resolveTask: (id: number, note: string) => request<void>("POST", `/tasks/${id}/resolve`, { note }),
  policy: () => request<Policy>("GET", "/scheduler/policy"),
  setPolicy: (p: Policy) => request<Policy>("PUT", "/scheduler/policy", p),
  pauses: () => request<Record<string, string>>("GET", "/pauses"),
  pause: (scope: string, reason: string) => request<void>("POST", "/pauses", { scope, reason }),
  resume: (scope: string) => request<void>("DELETE", `/pauses/${encodeURIComponent(scope)}`),
  discoveryRules: () => request<DiscoveryRule[]>("GET", "/discovery/rules"),
  saveDiscoveryRule: (r: DiscoveryRule) => request<DiscoveryRule>("PUT", `/discovery/rules/${r.key}`, r),
  deleteDiscoveryRule: (key: string) => request<void>("DELETE", `/discovery/rules/${key}`),
  goals: () => request<Goals>("GET", "/discovery/goals"),
  setGoals: (g: Goals) => request<Goals>("PUT", "/discovery/goals", g),
  lists: () => request<ListInfo[]>("GET", "/discovery/lists"),
  saveList: (name: string, document: string) => request<{ items: number }>("PUT", `/discovery/lists/${name}`, { document }),
  deleteList: (name: string) => request<void>("DELETE", `/discovery/lists/${name}`),
  previewDiscovery: () => request<DiscoveryReport>("POST", "/discovery/preview"),
  runDiscovery: () => request<DiscoveryReport>("POST", "/discovery/run"),
  lastDiscovery: () => request<DiscoveryReport | undefined>("GET", "/discovery/last"),
  exclusions: () => request<Exclusion[]>("GET", "/discovery/exclusions"),
  exclude: (media: Media, tmdb_id: number, reason: string) => request<void>("POST", "/discovery/exclusions", { media, tmdb_id, reason }),
  unexclude: (media: Media, id: number) => request<void>("DELETE", `/discovery/exclusions/${media}/${id}`),
  autopilot: () => request<AutopilotStatus>("GET", "/autopilot"),
  setAutopilotMode: (mode: AutopilotMode, confirm = false) => request<void>("PUT", "/autopilot/mode", { mode, confirm }),
  modeCheck: () => request<ModeCheck[]>("GET", "/autopilot/mode/check"),
  autopilotJournal: (limit = 100) => request<AutopilotTick[]>("GET", `/autopilot/journal?limit=${limit}`),
  presets: () => request<PresetView[]>("GET", "/autopilot/presets"),
  applyPreset: (key: string) => request<PresetChange[]>("POST", `/autopilot/presets/${encodeURIComponent(key)}`),
  runAutopilot: () => request<AutopilotTick>("POST", "/autopilot/run"),
  proposals: () => request<Proposal[]>("GET", "/autopilot/proposals"),
  reviewProposal: (media: Media, id: number, verb: "approve" | "reject") => request<void>("POST", `/autopilot/proposals/${media}/${id}/${verb}`),
  refreshBacklog: () => request<{ suspended: boolean; sync: SyncReport }>("POST", "/backlog/refresh"),

  sourceCatalog: () => request<SourceCatalog>("GET", "/autopilot/catalog"),
  services: (region: string) => request<ServiceToggle[]>("GET", `/autopilot/services?region=${encodeURIComponent(region)}`),
  curator: (q: string, media: Media | "" = "") =>
    request<CollectionView[]>("GET", `/autopilot/curator?q=${encodeURIComponent(q)}&media=${media}`),
  sources: () => request<SourceView[]>("GET", "/autopilot/sources"),
  previewSource: (req: SubscribeRequest) => request<SourcePreview>("POST", "/autopilot/sources/preview", req),
  subscribe: (req: SubscribeRequest) => request<Feed>("POST", "/autopilot/sources", req),
  updateSource: (key: string, s: SourceSettings) => request<Feed>("PUT", `/autopilot/sources/${encodeURIComponent(key)}`, s),
  removeSource: (key: string) => request<void>("DELETE", `/autopilot/sources/${encodeURIComponent(key)}`),
  libraryPresets: () => request<LibraryPresetView[]>("GET", "/autopilot/library-presets"),
  previewLibraryPreset: (key: string, c: PresetChoices) =>
    request<LibraryPresetPreview>("POST", `/autopilot/library-presets/${encodeURIComponent(key)}/preview`, c),
  applyLibraryPreset: (key: string, c: PresetChoices) =>
    request<LibraryPresetApplied>("POST", `/autopilot/library-presets/${encodeURIComponent(key)}/apply`, c),
  presetHistory: () => request<PresetApplication[]>("GET", "/autopilot/library-presets/history"),
  rollbackPreset: (id: number) => request<RollbackResult>("POST", `/autopilot/library-presets/history/${id}/rollback`),
};
