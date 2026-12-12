import { useId } from 'react';
import type { Mode } from '../layout/presentation';
import { modeMeta } from './ModeSelector';
import { Crest } from './Brand';

/** Automation status dial. Rings turn while Autopilot runs; the dial turns frost-blue when paused. */
export function AutopilotDial({ mode, paused, size = 240, caption = true }: { mode: Mode; paused: boolean; size?: number; caption?: boolean }) {
  const uid = useId().replace(/:/g, '');
  const state = paused ? 'paused' : mode;
  const ticks = 72;
  const label = paused ? 'Paused' : modeMeta[mode].label;
  return (
    <div className={`cf-dial cf-dial--${state}`} style={{ width: size, height: size }} role="img" aria-label={`Automation status: ${label}`}>
      <svg viewBox="0 0 200 200" className="cf-dial__svg" aria-hidden="true">
        <defs>
          <radialGradient id={`core${uid}`} cx=".5" cy=".5" r=".5">
            <stop offset="0" stopColor="var(--dial-core)" stopOpacity=".55" />
            <stop offset=".55" stopColor="var(--dial-core)" stopOpacity=".12" />
            <stop offset="1" stopColor="var(--dial-core)" stopOpacity="0" />
          </radialGradient>
          <path id={`ring${uid}`} d="M100 100 m-79 0 a79 79 0 1 1 158 0 a79 79 0 1 1 -158 0" />
        </defs>
        <circle cx="100" cy="100" r="96" fill={`url(#core${uid})`} />
        <g className="cf-dial__outer">
          {Array.from({ length: ticks }, (_, i) => {
            const long = i % 6 === 0;
            return <line key={i} x1="100" y1={long ? 4 : 7} x2="100" y2={long ? 14 : 11} stroke="var(--dial-tick)" strokeWidth={long ? 1.6 : 0.8} opacity={long ? 0.9 : 0.45} transform={`rotate(${(i * 360) / ticks} 100 100)`} />;
          })}
        </g>
        <circle cx="100" cy="100" r="86" fill="none" stroke="var(--dial-ring)" strokeWidth=".8" />
        <g className="cf-dial__runes">
          <text className="cf-dial__runetext">
            <textPath href={`#ring${uid}`} startOffset="0">
              ◆ DISCOVER ◆ ACQUIRE ◆ IMPORT ◆ REVIEW ◆ DISCOVER ◆ ACQUIRE ◆ IMPORT ◆ REVIEW
            </textPath>
          </text>
        </g>
        <circle cx="100" cy="100" r="70" fill="#0E0C0B" stroke="var(--dial-ring)" strokeWidth="1.2" />
        <circle cx="100" cy="100" r="64" fill="none" stroke="var(--dial-tick)" strokeOpacity=".25" strokeWidth=".6" strokeDasharray="2 4" className="cf-dial__inner" />
        {/* Arc showing mode position */}
        <path d="M44 128 A62 62 0 0 0 156 128" fill="none" stroke="#2A2520" strokeWidth="3" strokeLinecap="butt" />
        <path d="M44 128 A62 62 0 0 0 156 128" fill="none" stroke="var(--dial-arc)" strokeWidth="3" pathLength={100} strokeDasharray={`${paused ? 0 : mode === 'manual' ? 12 : mode === 'assisted' ? 55 : 100} 100`} className="cf-dial__arc" />
      </svg>
      <div className="cf-dial__core">
        <Crest size={size * 0.27} lit={!paused} />
        {caption && (
          <>
            <span className="cf-dial__state">{label}</span>
            <span className="cf-dial__sub">{paused ? 'Dispatch on hold' : modeMeta[mode].verb}</span>
          </>
        )}
      </div>
    </div>
  );
}
