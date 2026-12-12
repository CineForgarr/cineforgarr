import { createContext, useContext, useState, type ReactNode } from 'react';
import { api, type AutopilotMode, type Preferences, type Status } from '../api';
import { useAction, useLoad, useToast } from '../ui';
import type { Mode } from './presentation';

const toBackend: Record<Mode, AutopilotMode> = { manual: 'off', shadow: 'shadow', assisted: 'assisted', autopilot: 'autonomous' };
const fromBackend: Record<AutopilotMode, Mode> = { off: 'manual', shadow: 'shadow', assisted: 'assisted', autonomous: 'autopilot' };
const defaultPrefs: Preferences = { advanced: false, setup: { step: 0, skipped: [], plan: {} } };
export { toBackend };

function useOperatorState(status: Status, onSignOut: () => void) {
  const automation = useLoad(api.autopilot, [], 8000);
  const proposals = useLoad(api.proposals, [], 15000);
  const pendingApprovals = proposals.error ? undefined : proposals.data?.filter((p) => !p.approved).length;
  const pauses = useLoad(api.pauses, [], 8000);
  const notices = useLoad(api.notifications, [], 20000);
  const health = useLoad(api.health, [], 30000);
  const options = useLoad(api.options);
  const prefs = useLoad(api.preferences);
  const [prefsOverride, setPrefsOverride] = useState<Preferences>();
  const [prefsBusy, setPrefsBusy] = useState(false);
  const [prefsError, setPrefsError] = useState<string>();
  const current: Preferences = prefsOverride ?? prefs.data ?? defaultPrefs;
  const advanced = current.advanced;
  /** Saves a change to the stored preferences and returns what the server kept. */
  const savePrefs = async (patch: Partial<Preferences>) => {
    const saved = await api.setPreferences({ ...current, ...patch });
    setPrefsOverride(saved);
    prefs.reload();
    return saved;
  };
  const setAdvanced = (next: boolean) => {
    if (prefsBusy) return;
    setPrefsBusy(true);
    setPrefsError(undefined);
    savePrefs({ advanced: next })
      .catch((err: unknown) => setPrefsError(`Advanced mode was not saved: ${err instanceof Error ? err.message : String(err)}`))
      .finally(() => setPrefsBusy(false));
  };
  const { busy, run } = useAction();
  const toast = useToast();
  const mode = automation.data ? fromBackend[automation.data.mode] : undefined;
  const global = pauses.data?.global;
  const pauseAvailable = Boolean(pauses.data && !pauses.error && !global?.startsWith('system:'));

  const togglePause = () => {
    if (!pauseAvailable || busy) return;
    void run(async () => {
      if (global) await api.resume('global');
      else await api.pause('global', 'Paused by the operator');
      pauses.reload();
    }, global ? 'Background work resumed' : 'New background work paused. Work already running finishes.');
  };
  // Every mode control asks for confirmation in one dialog (rendered by the
  // shell). The server re-checks prerequisites, so nothing is bypassed.
  const [pendingMode, setPendingMode] = useState<Mode>();
  const [modeBusy, setModeBusy] = useState(false);
  const [modeError, setModeError] = useState<string>();
  const setMode = (next: Mode) => {
    if (modeBusy || next === mode) return;
    setModeError(undefined);
    setPendingMode(next);
  };
  const cancelMode = () => { if (!modeBusy) { setPendingMode(undefined); setModeError(undefined); } };
  const confirmMode = async () => {
    if (!pendingMode) return;
    setModeBusy(true);
    setModeError(undefined);
    try {
      await api.setAutopilotMode(toBackend[pendingMode], true);
      setPendingMode(undefined);
      proposals.reload();
      toast(`Operating mode is now ${pendingMode === 'manual' ? 'Manual' : pendingMode === 'autopilot' ? 'Autopilot' : pendingMode === 'assisted' ? 'Assisted' : 'Shadow'}`);
    } catch (err) {
      setModeError(err instanceof Error ? err.message : String(err));
    } finally {
      setModeBusy(false);
      automation.reload(); // show what the server actually has, success or not
    }
  };
  return { status, onSignOut, automation, proposals, pendingApprovals, paused: Boolean(global), pauseAvailable, busy, mode, togglePause, setMode, notices, health, pendingMode, modeBusy, modeError, cancelMode, confirmMode, options, advanced, setAdvanced, prefsBusy, prefsError, setup: current.setup, prefsLoaded: !!prefs.data, savePrefs };
}

const Operator = createContext<ReturnType<typeof useOperatorState> | null>(null);

export function OperatorProvider({ status, onSignOut, children }: { status: Status; onSignOut: () => void; children: ReactNode }) {
  const value = useOperatorState(status, onSignOut);
  return <Operator.Provider value={value}>{children}</Operator.Provider>;
}

export function useOperator() {
  const value = useContext(Operator);
  if (!value) throw new Error('Operator shell requires an authenticated session');
  return value;
}
