import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { ChevronDown } from "lucide-react";
import type { Option } from "../api";
import { useOperator } from "../layout/operator";

/** Renders its children only in Advanced mode. Hidden controls keep their
 * values: forms hold the whole record, so saving never resets them. */
export function AdvancedOnly({ children }: { children: ReactNode }) {
  const { advanced } = useOperator();
  return advanced ? <>{children}</> : null;
}

/** A quiet pointer to options that Advanced mode would show. */
export function AdvancedHint({ what }: { what: string }) {
  const { advanced, setAdvanced, prefsBusy } = useOperator();
  if (advanced) return null;
  return (
    <p className="muted small-text cf-advanced-hint">
      {what} keep their current values and are hidden in the simple view.{" "}
      <button type="button" className="btn small" disabled={prefsBusy} onClick={() => setAdvanced(true)}>Show advanced options</button>
    </p>
  );
}

/** The global Advanced mode switch, persisted on the server. */
export function AdvancedSwitch() {
  const { advanced, setAdvanced, prefsBusy, prefsError } = useOperator();
  return (
    <div className="stack">
      <label className="check cf-switch">
        <input type="checkbox" role="switch" aria-checked={advanced} checked={advanced} disabled={prefsBusy} onChange={(e) => setAdvanced(e.target.checked)} />
        <span><strong>Advanced mode</strong> · {advanced ? "On" : "Off"}</span>
      </label>
      <p className="muted small-text no-margin">
        Off shows the settings most people need, with safe defaults. On shows every expert control. Switching never changes a saved setting; it only changes what is shown, on every device.
      </p>
      {prefsError && <p className="error-text" role="alert">{prefsError}</p>}
    </div>
  );
}

/** A dropdown for picking several known values: a full-width button that
 * opens a list of large checkbox rows (Escape or Done closes it). Values that
 * are saved but not offered (for example from an older version) stay listed
 * and selected, so they are never dropped silently. */
export function MultiSelect({ legend, options, value, onChange, help, none = "None selected" }: {
  legend: string;
  options: Option[];
  value: string[];
  onChange: (next: string[]) => void;
  help?: string;
  none?: string;
}) {
  const [open, setOpen] = useState(false);
  const id = useId();
  const box = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const known = new Set(options.map((o) => o.value));
  const all = [...options, ...value.filter((v) => !known.has(v)).map((v) => ({ value: v, label: v }))];
  const picked = all.filter((o) => value.includes(o.value));
  const summary = picked.length === 0 ? none : picked.length <= 3 ? picked.map((o) => o.label).join(", ") : `${picked.slice(0, 2).map((o) => o.label).join(", ")} and ${picked.length - 2} more`;
  useEffect(() => {
    if (!open) return;
    const el = box.current;
    const away = (e: PointerEvent) => { if (!el?.contains(e.target as Node)) setOpen(false); };
    // A capturing document listener runs before an enclosing dialog's own
    // Escape handler wherever focus is, so Escape closes only this open list,
    // not the drawer around it. Safari does not focus buttons or checkboxes
    // on click, so focus is often outside the list when Escape is pressed.
    const esc = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      setOpen(false);
      button.current?.focus();
    };
    document.addEventListener("pointerdown", away);
    document.addEventListener("keydown", esc, true);
    return () => { document.removeEventListener("pointerdown", away); document.removeEventListener("keydown", esc, true); };
  }, [open]);
  const toggle = (v: string, on: boolean) => {
    const next = new Set(value);
    if (on) next.add(v);
    else next.delete(v);
    onChange(all.map((o) => o.value).filter((x) => next.has(x)));
  };
  const close = () => { setOpen(false); button.current?.focus(); };
  return (
    <div className="field cf-multi" ref={box}>
      <span id={`${id}-l`}>{legend}</span>
      <button ref={button} id={`${id}-b`} type="button" className="input cf-multi__button" aria-haspopup="true" aria-expanded={open} aria-controls={`${id}-p`}
        aria-labelledby={`${id}-l ${id}-b`} onClick={() => setOpen(!open)}>
        <span className="cf-multi__summary">{summary}</span><ChevronDown size={18} aria-hidden="true" />
      </button>
      {help && <span className="help">{help}</span>}
      {open && (
        <div className="cf-multi__panel" id={`${id}-p`} role="group" aria-labelledby={`${id}-l`}>
          {all.map((o) => (
            <label key={o.value} className={`cf-multi__opt${value.includes(o.value) ? " is-on" : ""}`}>
              <input type="checkbox" checked={value.includes(o.value)} onChange={(e) => toggle(o.value, e.target.checked)} />
              <span>{o.label}</span>
            </label>
          ))}
          <div className="cf-multi__foot">
            <button type="button" className="btn" disabled={!value.length} onClick={() => onChange([])}>Clear</button>
            <button type="button" className="btn primary" onClick={close}>Done</button>
          </div>
        </div>
      )}
    </div>
  );
}

/** A number box that lets people clear it and retype freely. The typed text
 * is kept as a draft; only a valid number within bounds is passed on, and
 * the form will not submit while the draft is invalid. `blank` is what an
 * empty box means (for example 0 for "no limit"); without it the field is
 * required. With `zeroBlank`, a stored 0 is shown as an empty box. */
export function NumberField({ value, onChange, min, max, decimals = false, blank, zeroBlank = false, id, label, className = "input", placeholder }: {
  value: number | undefined;
  onChange: (n: number | undefined) => void;
  min?: number;
  max?: number;
  decimals?: boolean;
  blank?: number | null;
  zeroBlank?: boolean;
  id?: string;
  label?: string;
  className?: string;
  placeholder?: string;
}) {
  const show = (n: number | undefined) => (n === undefined || (zeroBlank && n === 0) ? "" : String(n));
  const [draft, setDraft] = useState(() => show(value));
  const [error, setError] = useState("");
  const [focused, setFocused] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  const errId = useId();
  useEffect(() => {
    if (!focused && !error) setDraft(show(value));
  }, [value, focused]); // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => { input.current?.setCustomValidity(error); }, [error]);
  const range = min !== undefined && max !== undefined ? ` from ${min} to ${max}` : min !== undefined ? ` of at least ${min}` : max !== undefined ? ` up to ${max}` : "";
  const check = (text: string): [string, number | undefined | "skip"] => {
    const t = text.trim().replace(",", ".");
    if (t === "") return blank === undefined ? ["Enter a number.", "skip"] : ["", blank === null ? undefined : blank];
    if (!(decimals ? /^-?\d+(\.\d+)?$/ : /^-?\d+$/).test(t)) return [`Enter a ${decimals ? "" : "whole "}number${range}.`, "skip"];
    const n = Number(t);
    if ((min !== undefined && n < min) || (max !== undefined && n > max)) return [`Enter a ${decimals ? "" : "whole "}number${range}.`, "skip"];
    return ["", n];
  };
  return (
    <>
      <input ref={input} id={id} className={className} type="text" inputMode={decimals || (min !== undefined && min < 0) ? "decimal" : "numeric"}
        autoComplete="off" enterKeyHint="done" aria-label={label} placeholder={placeholder ?? (blank !== undefined && (zeroBlank || blank === null) ? "No limit" : undefined)}
        aria-invalid={error ? true : undefined} aria-describedby={error ? errId : undefined} value={draft}
        onFocus={() => setFocused(true)}
        onChange={(e) => {
          const text = e.target.value;
          if (!/^-?[0-9]*([.,][0-9]*)?$/.test(text.trim())) return;
          setDraft(text);
          const [msg, n] = check(text);
          setError(msg);
          if (n !== "skip") onChange(n);
        }}
        onBlur={() => {
          setFocused(false);
          const [msg, n] = check(draft);
          setError(msg);
          if (!msg && n !== "skip") setDraft(show(n));
        }} />
      {error && <span id={errId} className="error-text small-text" role="alert">{error}</span>}
    </>
  );
}

export const asOptions = (values: string[]): Option[] => values.map((v) => ({ value: v, label: v }));

/** A stable key from a display name: lowercase letters, digits and hyphens. */
export function slug(name: string, max = 56) {
  const s = name.toLowerCase().normalize("NFKD").replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "").slice(0, max).replace(/-+$/, "");
  return s || "item";
}
