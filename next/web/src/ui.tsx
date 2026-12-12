import { createContext, useCallback, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { ApiError } from "./api";
import { Dialog } from "./components/Dialog";
import { PageHeader } from "./components/primitives";
import { activeSection, routeById } from "./layout/nav";

/* ---------- routing (History API, no dependency) ---------- */

const RouteContext = createContext<{ path: string; query: URLSearchParams; navigate: (to: string, opts?: { replace?: boolean }) => void }>({ path: "/", query: new URLSearchParams(), navigate: () => {} });

/** Scrolls to a #fragment once the page for it has rendered. */
function revealHash(hash: string) {
  if (!hash) return window.scrollTo(0, 0);
  let tries = 0;
  const seek = () => {
    const el = document.getElementById(decodeURIComponent(hash.slice(1)));
    if (el) el.scrollIntoView({ block: "start" });
    else if (tries++ < 20) setTimeout(seek, 50);
  };
  seek();
}

export function RouterProvider({ children }: { children: ReactNode }) {
  const [path, setPath] = useState(window.location.pathname);
  const [search, setSearch] = useState(window.location.search);
  useEffect(() => {
    const onPop = () => { setPath(window.location.pathname); setSearch(window.location.search); };
    window.addEventListener("popstate", onPop);
    if (window.location.hash) revealHash(window.location.hash);
    return () => window.removeEventListener("popstate", onPop);
  }, []);
  const navigate = useCallback((to: string, opts?: { replace?: boolean }) => {
    const url = new URL(to, window.location.origin);
    const target = url.pathname + url.search + url.hash;
    const here = window.location.pathname + window.location.search + window.location.hash;
    if (target !== here) window.history[opts?.replace ? "replaceState" : "pushState"](null, "", target);
    setPath(url.pathname);
    setSearch(url.search);
    if (!opts?.replace) revealHash(url.hash);
  }, []);
  const query = new URLSearchParams(search);
  return <RouteContext.Provider value={{ path, query, navigate }}>{children}</RouteContext.Provider>;
}

export const useRoute = () => useContext(RouteContext);

export function Link({ to, children, className, onNavigate, ...rest }: { to: string; children: ReactNode; className?: string; onNavigate?: () => void; "aria-label"?: string; "aria-current"?: "page" | undefined }) {
  const { navigate } = useRoute();
  return (
    <a
      href={to}
      className={className}
      aria-current={rest["aria-current"]}
      aria-label={rest["aria-label"]}
      onClick={(e) => {
        if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
        e.preventDefault();
        onNavigate?.();
        navigate(to);
      }}
    >
      {children}
    </a>
  );
}

/* ---------- data loading ---------- */

export interface Loaded<T> {
  data: T | undefined;
  error: string | undefined;
  loading: boolean;
  reload: () => void;
}

export function useLoad<T>(fn: () => Promise<T>, deps: unknown[] = [], refreshMs = 0): Loaded<T> {
  const [data, setData] = useState<T>();
  const [error, setError] = useState<string>();
  const [loading, setLoading] = useState(true);
  const [tick, setTick] = useState(0);
  const fnRef = useRef(fn);
  fnRef.current = fn;
  useEffect(() => {
    let live = true;
    setLoading(true);
    fnRef
      .current()
      .then((d) => {
        if (live) {
          setData(d);
          setError(undefined);
        }
      })
      .catch((e: unknown) => live && setError(message(e)))
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, tick]);
  useEffect(() => {
    if (!refreshMs) return;
    const id = window.setInterval(() => {
      if (document.visibilityState === "visible") setTick((t) => t + 1);
    }, refreshMs);
    return () => window.clearInterval(id);
  }, [refreshMs]);
  return { data, error, loading, reload: () => setTick((t) => t + 1) };
}

export function message(e: unknown): string {
  if (e instanceof ApiError) return e.message;
  if (e instanceof Error) return e.message;
  return "Something went wrong";
}

/* ---------- toast ---------- */

const ToastContext = createContext<(msg: string) => void>(() => {});

export function ToastProvider({ children }: { children: ReactNode }) {
  const [msg, setMsg] = useState<string>();
  useEffect(() => {
    if (!msg) return;
    const id = window.setTimeout(() => setMsg(undefined), 4000);
    return () => window.clearTimeout(id);
  }, [msg]);
  return (
    <ToastContext.Provider value={setMsg}>
      {children}
      <div aria-live="polite" role="status">
        {msg && <div className="toast">{msg}</div>}
      </div>
    </ToastContext.Provider>
  );
}

export const useToast = () => useContext(ToastContext);

/** Runs an action, reports its error or success, and tracks busy state. */
export function useAction() {
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const run = useCallback(
    async (fn: () => Promise<unknown>, success?: string) => {
      setBusy(true);
      try {
        await fn();
        if (success) toast(success);
        return true;
      } catch (e) {
        toast(message(e));
        return false;
      } finally {
        setBusy(false);
      }
    },
    [toast],
  );
  return { busy, run };
}

/* ---------- small components ---------- */

export function PageHead({ title, lead, actions }: { title: string; lead?: ReactNode; actions?: ReactNode }) {
  const { path } = useRoute();
  const Icon = routeById(activeSection(path)).icon;
  return <PageHeader icon={<Icon size={23} />} title={title} description={lead} actions={actions} />;
}

type Tone = "ok" | "warn" | "danger" | "info" | "plain" | "";

export function Badge({ tone = "", children, title }: { tone?: Tone; children: ReactNode; title?: string }) {
  return (
    <span className={`badge ${tone}`} title={title}>
      {children}
    </span>
  );
}

export function Loading({ what }: { what: string }) {
  return <div className="empty" aria-busy="true">Loading {what}…</div>;
}

export function ErrorNote({ error, retry }: { error: string; retry?: () => void }) {
  return (
    <div className="banner danger" role="alert">
      <div>
        <div className="title">Could not load</div>
        <div className="muted">{error}</div>
      </div>
      {retry && (
        <button className="btn small" onClick={retry} style={{ marginLeft: "auto" }}>
          Retry
        </button>
      )}
    </div>
  );
}

export function Drawer({ title, onClose, children, actions }: { title: ReactNode; onClose: () => void; children: ReactNode; actions?: ReactNode }) {
  return <Dialog open onClose={onClose} title={title} wide>
    {actions && <div className="row">{actions}</div>}
    <div className="stack">{children}</div>
  </Dialog>;
}

export function when(ms?: number): string {
  if (!ms) return "—";
  return new Date(ms).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

export function relative(ms?: number): string {
  if (!ms) return "—";
  const diff = ms - Date.now();
  const abs = Math.abs(diff);
  const fmt = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
  if (abs < 60_000) return fmt.format(Math.round(diff / 1000), "second");
  if (abs < 3_600_000) return fmt.format(Math.round(diff / 60_000), "minute");
  if (abs < 86_400_000) return fmt.format(Math.round(diff / 3_600_000), "hour");
  return fmt.format(Math.round(diff / 86_400_000), "day");
}

export function humanize(code: string): string {
  return code.replace(/_/g, " ");
}
