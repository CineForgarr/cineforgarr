import { useId } from 'react';

/** Cineforgarr brand mark: a chamfered shield holding a reel-shaped "C" around an ember core. */
export function Crest({ size = 40, lit = true, className, title = 'Cineforgarr' }: { size?: number; lit?: boolean; className?: string; title?: string }) {
  const uid = useId().replace(/:/g, '');
  const gold = `g${uid}`;
  const core = `c${uid}`;
  return (
    <svg className={className} width={size} height={size * 1.125} viewBox="0 0 64 72" role="img" aria-label={title}>
      <defs>
        <linearGradient id={gold} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor="#F1DBA6" />
          <stop offset=".55" stopColor="#D4AF67" />
          <stop offset="1" stopColor="#9C8150" />
        </linearGradient>
        <linearGradient id={core} x1="0" y1="1" x2="0" y2="0">
          <stop offset="0" stopColor={lit ? '#C2461C' : '#4A5A6A'} />
          <stop offset="1" stopColor={lit ? '#FFB45C' : '#B4C5D3'} />
        </linearGradient>
      </defs>
      <path d="M12 5 H52 L58 11 V36 C58 52.5 46.5 62.5 32 69 C17.5 62.5 6 52.5 6 36 V11 Z" fill="#15120F" stroke={`url(#${gold})`} strokeWidth="2.6" strokeLinejoin="miter" />
      <path d="M13.6 9 H50.4 L54 12.6 V36 C54 49.8 44.6 58.4 32 64.4 C19.4 58.4 10 49.8 10 36 V12.6 Z" fill="none" stroke="#D4AF67" strokeOpacity=".28" strokeWidth=".9" />
      <path d="M41.2 26.2 A13 13 0 1 0 41.2 44.6" fill="none" stroke={`url(#${gold})`} strokeWidth="4.2" strokeLinecap="butt" />
      {[150, 210, 270, 90].map((a) => {
        const r = (a * Math.PI) / 180;
        return <circle key={a} cx={32 + Math.cos(r) * 13} cy={35.4 + Math.sin(r) * 13} r="1.15" fill="#15120F" />;
      })}
      <path d="M32 28.6 L38.8 35.4 L32 42.2 L25.2 35.4 Z" fill={`url(#${core})`} />
    </svg>
  );
}

export const TAGLINE = 'Your library. On autopilot.';

export function Wordmark({ compact = false, tagline = true }: { compact?: boolean; tagline?: boolean }) {
  return (
    <span className={`cf-wordmark${compact ? ' cf-wordmark--compact' : ''}`}>
      <span className="cf-wordmark__name">Cineforgarr</span>
      {tagline && <span className="cf-wordmark__tag">{TAGLINE}</span>}
    </span>
  );
}

/** Decorative divider: hairline with a central lozenge. */
export function Filigree({ className = '' }: { className?: string }) {
  return (
    <svg className={`cf-filigree ${className}`} viewBox="0 0 240 12" preserveAspectRatio="none" aria-hidden="true">
      <path d="M0 6 H104" stroke="currentColor" strokeWidth=".8" />
      <path d="M136 6 H240" stroke="currentColor" strokeWidth=".8" />
      <path d="M110 6 L120 1 L130 6 L120 11 Z" fill="none" stroke="currentColor" strokeWidth=".9" />
      <path d="M116 6 L120 4 L124 6 L120 8 Z" fill="currentColor" />
      <circle cx="106" cy="6" r="1.2" fill="currentColor" />
      <circle cx="134" cy="6" r="1.2" fill="currentColor" />
    </svg>
  );
}
