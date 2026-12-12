import { useCallback, useEffect, useState, type FormEvent } from "react";
import { api, setCsrf, setUnauthorizedHandler, type Status } from "./api";
import { Link, RouterProvider, ToastProvider, message, useRoute } from "./ui";
import { Shell } from "./layout/Shell";
import { activeSection, places } from "./layout/nav";
import { OperatorProvider } from "./layout/operator";
import { Crest as BrandCrest, TAGLINE } from "./components/Brand";
import { IndexersPage } from "./pages/indexers";
import { DiscoveryPage } from "./pages/discovery";
import { AutopilotPage } from "./pages/autopilot";
import { AutopilotHome } from "./pages/autopilot-home";
import { QueuePage } from "./pages/queue";
import { SettingsPage } from "./pages/settings";
import { InsightsPage, MigrationPage } from "./pages/intelligence";
import { OnboardingPage } from "./pages/onboarding";
import { ChroniclePage } from "./pages/chronicle";
import { InfrastructurePage } from "./pages/infrastructure";
import { DoctorPage } from "./pages/doctor";
import { CalendarPage } from "./pages/calendar";
import { AddPage } from "./pages/add";
import { HomePage } from "./pages/home";
import { LibraryPage } from "./pages/library";
import { TitlePage } from "./pages/title";
import { DiscoverPage } from "./pages/discover";
import { ActivityPage } from "./pages/activity";
import { SettingsHome } from "./pages/settings-home";
import { NotificationsPage } from "./pages/notifications";

function current(path: string, to: string) {
  return path === to || path.startsWith(to + "/");
}

export function App() {
  return (
    <ToastProvider>
      <RouterProvider>
        <Gate />
      </RouterProvider>
    </ToastProvider>
  );
}

function Gate() {
  const [status, setStatus] = useState<Status>();
  const [error, setError] = useState<string>();
  const refresh = useCallback(() => {
    api
      .status()
      .then((s) => {
        setCsrf(s.csrf ?? "");
        setStatus(s);
        setError(undefined);
      })
      .catch((e) => setError(message(e)));
  }, []);
  useEffect(() => {
    refresh();
    setUnauthorizedHandler(() => setStatus((s) => (s ? { ...s, authenticated: false } : s)));
  }, [refresh]);

  if (error) {
    return (
      <div className="auth-wrap">
        <div className="banner danger" role="alert">
          <div>
            <div className="title">Cannot reach Cineforgarr</div>
            <div className="muted">{error}</div>
          </div>
          <button className="btn small" onClick={refresh}>Retry</button>
        </div>
      </div>
    );
  }
  if (!status) return <div className="auth-wrap muted">Loading…</div>;
  if (!status.configured) return <SetupScreen onDone={refresh} />;
  if (!status.authenticated) return <SignInScreen onDone={refresh} />;
  return <OperatorApp status={status} onSignOut={refresh} />;
}

function Crest({ subtitle }: { subtitle: string }) {
  return (
    <div className="crest">
      <BrandCrest size={54} />
      <h1>Cineforgarr</h1>
      <p>{TAGLINE}</p>
      <p className="muted no-margin">{subtitle}</p>
    </div>
  );
}

function SetupScreen({ onDone }: { onDone: () => void }) {
  const { navigate } = useRoute();
  const [token, setToken] = useState("");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (password !== confirm) {
      setError("Passwords do not match.");
      return;
    }
    setBusy(true);
    try {
      await api.setup(token.trim(), username.trim(), password);
      const s = await api.signIn(username.trim(), password);
      setCsrf(s.csrf);
      navigate("/settings/onboarding");
      onDone();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="auth-wrap">
      <form className="card auth-card" onSubmit={submit}>
        <Crest subtitle="Claim this instance. The setup token is printed in the server log on first start." />
        <div className="card-body stack">
          <div className="field">
            <label htmlFor="token">Setup token</label>
            <input id="token" className="input mono" autoComplete="off" value={token} onChange={(e) => setToken(e.target.value)} required />
          </div>
          <div className="field">
            <label htmlFor="user">Operator name</label>
            <input id="user" className="input" autoComplete="username" value={username} onChange={(e) => setUsername(e.target.value)} required />
          </div>
          <div className="field">
            <label htmlFor="pw">Password</label>
            <input id="pw" type="password" className="input" autoComplete="new-password" minLength={12} value={password} onChange={(e) => setPassword(e.target.value)} required />
            <span className="help">At least 12 characters.</span>
          </div>
          <div className="field">
            <label htmlFor="pw2">Confirm password</label>
            <input id="pw2" type="password" className="input" autoComplete="new-password" value={confirm} onChange={(e) => setConfirm(e.target.value)} required />
          </div>
          {error && <p className="error-text" role="alert">{error}</p>}
          <button className="btn primary" disabled={busy}>Create operator account</button>
        </div>
      </form>
    </div>
  );
}

function SignInScreen({ onDone }: { onDone: () => void }) {
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState<string>();
  const [busy, setBusy] = useState(false);
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setBusy(true);
    try {
      const s = await api.signIn(username.trim(), password);
      setCsrf(s.csrf);
      onDone();
    } catch (err) {
      setError(message(err));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="auth-wrap">
      <form className="card auth-card" onSubmit={submit}>
        <Crest subtitle="Sign in to manage your library." />
        <div className="card-body stack">
          <div className="field">
            <label htmlFor="user">Operator name</label>
            <input id="user" className="input" autoComplete="username" value={username} onChange={(e) => setUsername(e.target.value)} required />
          </div>
          <div className="field">
            <label htmlFor="pw">Password</label>
            <input id="pw" type="password" className="input" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} required />
          </div>
          {error && <p className="error-text" role="alert">{error}</p>}
          <button className="btn primary" disabled={busy}>Sign in</button>
        </div>
      </form>
    </div>
  );
}

function OperatorApp({ status, onSignOut }: { status: Status; onSignOut: () => void }) {
  const { path } = useRoute();
  useEffect(() => {
    const section = activeSection(path);
    document.title = `${section[0].toUpperCase()}${section.slice(1)} · Cineforgarr`;
  }, [path]);
  const signOut = async () => {
    try {
      await api.signOut();
    } finally {
      setCsrf("");
      onSignOut();
    }
  };
  const movieMatch = /^\/movies\/(\d+)$/.exec(path);
  const seriesMatch = /^\/series\/(\d+)$/.exec(path);
  let page;
  if (path === "/") page = <HomePage />;
  else if (path === "/library") page = <LibraryPage />;
  else if (movieMatch) page = <TitlePage key={path} kind="movie" id={Number(movieMatch[1])} />;
  else if (seriesMatch) page = <TitlePage key={path} kind="series" id={Number(seriesMatch[1])} />;
  else if (path === "/movies" || path === "/series") page = <Redirect to={`/library?type=${path === "/movies" ? "movie" : "series"}`} />;
  else if (path === "/add" || path === "/add/movie" || path === "/add/series") page = <AddPage />;
  else if (path === "/discover") page = <DiscoverPage />;
  else if (path === "/autopilot/rules" || path === "/discover/rules" || current(path, "/discovery")) page = <DiscoveryPage />;
  else if (path === "/activity") page = <ActivityPage />;
  else if (path === "/activity/journal") page = <ChroniclePage />;
  else if (path === "/activity/notifications" || path === "/activity/reports") page = <NotificationsPage reports={path === "/activity/reports"} />;
  else if (path === "/autopilot/advanced") page = <AutopilotPage />;
  else if (current(path, "/autopilot")) page = <AutopilotHome />;
  else if (current(path, "/indexers")) page = <IndexersPage />;
  else if (path === "/infrastructure") page = <InfrastructurePage />;
  else if (current(path, "/queue")) page = <QueuePage />;
  else if (path === "/insights") page = <InsightsPage />;
  else if (path === "/calendar") page = <CalendarPage />;
  else if (path === "/doctor") page = <DoctorPage />;
  else if (path === "/settings") page = <SettingsHome />;
  else if (path === "/settings/all") page = <SettingsPage />;
  else if (path === "/settings/migration") page = <MigrationPage />;
  else if (path === "/settings/onboarding") page = <OnboardingPage />;
  else
    page = (
      <div className="fg-emptystate">
        <h1 className="cf-display cf-display--md">Not found</h1>
        <p><Link to="/">Go to Home</Link></p>
      </div>
    );
  const legacy = places.find((p) => p.to === path);
  const title = path === "/add" ? "Add a title" : legacy?.name;
  return (
    <OperatorProvider status={status} onSignOut={() => void signOut()}>
      <Shell current={activeSection(path)} title={title}>
        {status.fixture_acquisition && <p className="fg-demostrip" role="note"><b>Demo</b> Fictional titles and simulated services. Nothing is really downloaded.</p>}
        {page}
      </Shell>
    </OperatorProvider>
  );
}

/** Replaces the address with another route (keeps Back working). */
function Redirect({ to }: { to: string }) {
  const { navigate } = useRoute();
  useEffect(() => { navigate(to, { replace: true }); }, [to, navigate]);
  return null;
}
