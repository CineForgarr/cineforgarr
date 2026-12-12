import { useRef, type KeyboardEvent } from 'react';
import { Hand, Handshake, Sparkles } from 'lucide-react';
import type { Mode } from '../layout/presentation';

export const modeMeta: Record<Mode, { label: string; verb: string; desc: string; icon: typeof Hand }> = {
  manual: { label: 'Manual', verb: 'You decide', desc: 'Background discovery and backlog automation are off.', icon: Hand },
  shadow: { label: 'Shadow', verb: 'Preview decisions', desc: 'Shows what automation would do, without adding or downloading anything.', icon: Hand },
  assisted: { label: 'Assisted', verb: 'You approve discoveries', desc: 'Eligible backlog can run; discovered titles wait for review.', icon: Handshake },
  autopilot: { label: 'Autopilot', verb: 'Automatic admission', desc: 'Admits eligible discoveries and runs backlog within configured limits.', icon: Sparkles },
};

const order: Mode[] = ['manual', 'assisted', 'autopilot'];

/** Three-position mode switch (radiogroup, arrow keys). "grand" shows descriptions; "rail" is the compact header control. */
export function ModeSelector({ value, onChange, variant = 'rail', paused = false, disabled = false }: { value: Mode; onChange: (m: Mode) => void; variant?: 'rail' | 'grand' | 'mini'; paused?: boolean; disabled?: boolean }) {
  const refs = useRef<(HTMLButtonElement | null)[]>([]);
  const i = Math.max(0, order.indexOf(value));
  const onKey = (e: KeyboardEvent) => {
    const d = e.key === 'ArrowRight' || e.key === 'ArrowDown' ? 1 : e.key === 'ArrowLeft' || e.key === 'ArrowUp' ? -1 : 0;
    if (!d) return;
    e.preventDefault();
    // Arrows only move focus; Enter or Space chooses (then a confirmation opens).
    const at = refs.current.findIndex((el) => el === document.activeElement);
    const n = Math.max(0, Math.min(2, (at < 0 ? i : at) + d));
    refs.current[n]?.focus();
  };
  return (
    <div role="radiogroup" aria-label="Operating mode" className={`cf-mode cf-mode--${variant} cf-mode--at-${value}${paused ? ' is-paused' : ''}`} onKeyDown={onKey} style={{ ['--i' as string]: i }}>
      <span className="cf-mode__slider" aria-hidden="true" />
      {order.map((m, n) => {
        const meta = modeMeta[m];
        const Icon = meta.icon;
        return (
          <button
            key={m}
            ref={(el) => {
              refs.current[n] = el;
            }}
            type="button"
            role="radio"
            disabled={disabled}
            aria-checked={value === m}
            tabIndex={i === n ? 0 : -1}
            aria-label={`${meta.label}${value === m ? ", current mode" : ""}`}
            className={`cf-mode__opt cf-mode__opt--${m}${value === m ? ' is-on' : ''}`}
            onClick={() => onChange(m)}
          >
            <span className="cf-mode__gem" aria-hidden="true">
              <Icon size={variant === 'grand' ? 18 : 14} strokeWidth={1.8} />
            </span>
            <span className="cf-mode__txt">
              <span className="cf-mode__label">{meta.label}</span>
              {variant === 'grand' && (
                <>
                  <span className="cf-mode__verb">{meta.verb}</span>
                  <span className="cf-mode__desc">{meta.desc}</span>
                </>
              )}
            </span>
          </button>
        );
      })}
    </div>
  );
}
