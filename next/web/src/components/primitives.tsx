import { useRef, type ButtonHTMLAttributes, type ReactNode, type KeyboardEvent } from 'react';
import type { Quality, Status } from '../layout/presentation';

type BtnVariant = 'gilt' | 'molten' | 'iron' | 'ghost' | 'danger' | 'quiet';
type BtnSize = 'sm' | 'md' | 'lg';

export function Button({ variant = 'iron', size = 'md', icon, children, className = '', ...rest }: ButtonHTMLAttributes<HTMLButtonElement> & { variant?: BtnVariant; size?: BtnSize; icon?: ReactNode }) {
  return (
    <button type="button" className={`cf-btn cf-btn--${variant} cf-btn--${size} ${className}`} {...rest}>
      {icon && <span className="cf-btn__icon" aria-hidden="true">{icon}</span>}
      {children && <span className="cf-btn__label">{children}</span>}
    </button>
  );
}

export function IconButton({ label, children, className = '', active, ...rest }: ButtonHTMLAttributes<HTMLButtonElement> & { label: string; active?: boolean }) {
  return (
    <button type="button" aria-label={label} title={label} className={`cf-iconbtn${active ? ' is-active' : ''} ${className}`} {...rest}>
      {children}
    </button>
  );
}

/** Panel with chamfered corners, a hairline gold edge and optional corner rivets. */
export function Panel({ children, className = '', tone = 'default', as: Tag = 'section', label, ...rest }: { children: ReactNode; className?: string; tone?: 'default' | 'heat' | 'frost' | 'flat'; as?: 'section' | 'div' | 'article' | 'aside'; label?: string } & React.HTMLAttributes<HTMLElement>) {
  return (
    <Tag className={`cf-panel cf-panel--${tone} ${className}`} aria-label={label} {...rest}>
      <span className="cf-panel__rivet cf-panel__rivet--tl" aria-hidden="true" />
      <span className="cf-panel__rivet cf-panel__rivet--br" aria-hidden="true" />
      {children}
    </Tag>
  );
}

export function SectionTitle({ numeral, title, kicker, action, id }: { numeral?: string; title: string; kicker?: string; action?: ReactNode; id?: string }) {
  return (
    <header className="cf-sectitle">
      <div className="cf-sectitle__lead">
        {numeral && <span className="cf-sectitle__num" aria-hidden="true">{numeral}</span>}
        <div className="cf-sectitle__text">
          {kicker && <span className="cf-sectitle__kicker">{kicker}</span>}
          <h2 id={id} className="cf-sectitle__title">{title}</h2>
        </div>
      </div>
      <span className="cf-sectitle__rule" aria-hidden="true" />
      {action && <div className="cf-sectitle__action">{action}</div>}
    </header>
  );
}

export type RuneTone = 'ok' | 'warn' | 'danger' | 'ember' | 'gold' | 'frost' | 'muted';

export function StatusRune({ tone, label, pulse = false }: { tone: RuneTone; label?: string; pulse?: boolean }) {
  return (
    <span className={`cf-rune cf-rune--${tone}${pulse ? ' cf-rune--pulse' : ''}`}>
      <i aria-hidden="true" />
      {label && <span>{label}</span>}
    </span>
  );
}

const statusMeta: Record<Status, { label: string; tone: RuneTone }> = {
  available: { label: 'Available', tone: 'ok' },
  acquiring: { label: 'Acquiring', tone: 'ember' },
  wanted: { label: 'Wanted', tone: 'frost' },
  missing: { label: 'Missing', tone: 'danger' },
  unmonitored: { label: 'Unmonitored', tone: 'muted' },
  unreleased: { label: 'Unreleased', tone: 'muted' },
  partial: { label: 'Partly available', tone: 'warn' },
  unobserved: { label: 'Availability unverified', tone: 'frost' },
};
export const statusLabel = (s: Status) => statusMeta[s];

export function StatusBadge({ status }: { status: Status }) {
  const m = statusMeta[status];
  return <StatusRune tone={m.tone} label={m.label} pulse={status === 'acquiring'} />;
}

export function QualityTag({ quality, hdr, compact }: { quality: Quality; hdr?: string; compact?: boolean }) {
  if (quality === '—') return <span className="cf-qtag cf-qtag--none">No file</span>;
  const is4k = quality === '2160p';
  return (
    <span className={`cf-qtag${is4k ? ' cf-qtag--4k' : ''}`}>
      <b>{is4k ? '4K' : quality}</b>
      {hdr && !compact && <em>{hdr === 'Dolby Vision' ? 'DV' : hdr}</em>}
    </span>
  );
}

export function Tag({ children, tone = 'muted' }: { children: ReactNode; tone?: 'muted' | 'gold' | 'ember' | 'ok' | 'danger' }) {
  return <span className={`cf-tag cf-tag--${tone}`}>{children}</span>;
}

export function Switch({ checked, onChange, label, description, size = 'md', hideLabel = false }: { checked: boolean; onChange: (v: boolean) => void; label: string; description?: string; size?: 'sm' | 'md'; hideLabel?: boolean }) {
  return (
    <label className={`cf-switch cf-switch--${size}`}>
      {!hideLabel && (
        <span className="cf-switch__text">
          <span className="cf-switch__label">{label}</span>
          {description && <span className="cf-switch__desc">{description}</span>}
        </span>
      )}
      <button type="button" role="switch" aria-checked={checked} aria-label={label} className={`cf-switch__track${checked ? ' is-on' : ''}`} onClick={() => onChange(!checked)}>
        <span className="cf-switch__thumb" />
      </button>
    </label>
  );
}

/** Radiogroup with roving focus — used for view toggles, tabs-lite and filters. */
export function Segmented<T extends string>({ value, onChange, options, label, size = 'md' }: { value: T; onChange: (v: T) => void; options: { value: T; label: ReactNode; icon?: ReactNode; aria?: string }[]; label: string; size?: 'sm' | 'md' }) {
  const refs = useRef<(HTMLButtonElement | null)[]>([]);
  const idx = options.findIndex((o) => o.value === value);
  const onKey = (e: KeyboardEvent) => {
    const d = e.key === 'ArrowRight' || e.key === 'ArrowDown' ? 1 : e.key === 'ArrowLeft' || e.key === 'ArrowUp' ? -1 : 0;
    if (!d) return;
    e.preventDefault();
    const n = (idx + d + options.length) % options.length;
    onChange(options[n].value);
    refs.current[n]?.focus();
  };
  return (
    <div role="radiogroup" aria-label={label} className={`cf-seg cf-seg--${size}`} onKeyDown={onKey}>
      {options.map((o, i) => (
        <button
          key={o.value}
          ref={(el) => {
            refs.current[i] = el;
          }}
          type="button"
          role="radio"
          aria-checked={o.value === value}
          aria-label={o.aria}
          tabIndex={o.value === value ? 0 : -1}
          className={`cf-seg__opt${o.value === value ? ' is-on' : ''}`}
          onClick={() => onChange(o.value)}
        >
          {o.icon}
          {o.label && <span>{o.label}</span>}
        </button>
      ))}
    </div>
  );
}

export function Stat({ label, value, unit, delta, foot, tone = 'gold' }: { label: string; value: string; unit?: string; delta?: string; foot?: ReactNode; tone?: 'gold' | 'ember' | 'parchment' }) {
  return (
    <div className={`cf-stat cf-stat--${tone}`}>
      <span className="cf-stat__label">{label}</span>
      <span className="cf-stat__value">
        {value}
        {unit && <small>{unit}</small>}
      </span>
      {delta && <span className="cf-stat__delta">{delta}</span>}
      {foot && <span className="cf-stat__foot">{foot}</span>}
    </div>
  );
}

export function Kbd({ children }: { children: ReactNode }) {
  return <kbd className="cf-kbd">{children}</kbd>;
}

/** Compact page header for operational screens: icon, title, description, actions and an optional KPI strip. */
export function PageHeader({ icon, title, description, actions, children, art }: { icon: ReactNode; title: string; description: ReactNode; actions?: ReactNode; children?: ReactNode; art?: string }) {
  return (
    <header className={`cf-phead${art ? ' cf-phead--art' : ''}`}>
      {art && <span className="cf-phead__art" style={{ backgroundImage: `url(${art})` }} aria-hidden="true" />}
      <div className="cf-phead__main">
        <span className="cf-phead__icon" aria-hidden="true">
          {icon}
        </span>
        <div className="cf-phead__text">
          <h1 className="cf-phead__title">{title}</h1>
          <p className="cf-phead__desc">{description}</p>
        </div>
        {actions && <div className="cf-phead__actions">{actions}</div>}
      </div>
      {children && <dl className="cf-kpis">{children}</dl>}
    </header>
  );
}

export function Kpi({ label, value, unit, sub, tone }: { label: string; value: ReactNode; unit?: string; sub?: ReactNode; tone?: 'ok' | 'warn' | 'danger' | 'ember' }) {
  return (
    <div className={`cf-kpi${tone ? ` cf-kpi--${tone}` : ''}`}>
      <dt>{label}</dt>
      <dd>
        <span className="cf-kpi__value">
          {value}
          {unit && <small>{unit}</small>}
        </span>
        {sub && <span className="cf-kpi__sub">{sub}</span>}
      </dd>
    </div>
  );
}

/** Accessible tab list with arrow-key navigation. Consumers render panels with id `${idBase}-${tab.id}-panel`. */
export function Tabs<T extends string>({ tabs, value, onChange, label, idBase }: { tabs: { id: T; label: string; count?: number }[]; value: T; onChange: (v: T) => void; label: string; idBase: string }) {
  const refs = useRef<(HTMLButtonElement | null)[]>([]);
  const idx = tabs.findIndex((t) => t.id === value);
  const onKey = (e: KeyboardEvent) => {
    const d = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0;
    if (!d) return;
    e.preventDefault();
    const n = (idx + d + tabs.length) % tabs.length;
    onChange(tabs[n].id);
    refs.current[n]?.focus();
  };
  return (
    <div className="cf-tabs" role="tablist" aria-label={label} onKeyDown={onKey}>
      {tabs.map((t, i) => (
        <button
          key={t.id}
          ref={(el) => {
            refs.current[i] = el;
          }}
          type="button"
          role="tab"
          id={`${idBase}-${t.id}-tab`}
          aria-selected={t.id === value}
          aria-controls={`${idBase}-${t.id}-panel`}
          tabIndex={t.id === value ? 0 : -1}
          className={`cf-tab${t.id === value ? ' is-on' : ''}`}
          onClick={() => onChange(t.id)}
        >
          {t.label}
          {t.count !== undefined && <span className="cf-tab__count">{t.count}</span>}
        </button>
      ))}
    </div>
  );
}
