import { useId, useMemo, useState } from 'react';
import { color } from '../tokens/tokens';

/** Progress bar filled with molten metal; the leading edge glows like a fresh pour. */
export function MoltenBar({ value, label, tone = 'molten', size = 'md', showValue = false, cooled = false }: { value: number; label: string; tone?: 'molten' | 'gold' | 'ok' | 'danger' | 'frost'; size?: 'xs' | 'sm' | 'md' | 'lg'; showValue?: boolean; cooled?: boolean }) {
  const v = Math.max(0, Math.min(100, value));
  return (
    <div className={`cf-molten cf-molten--${size} cf-molten--${tone}${cooled ? ' is-cooled' : ''}`}>
      <div className="cf-molten__track" role="progressbar" aria-label={label} aria-valuemin={0} aria-valuemax={100} aria-valuenow={Math.round(v)}>
        <div className="cf-molten__fill" style={{ width: `${v}%` }}>
          {v > 0 && v < 100 && <span className="cf-molten__edge" />}
        </div>
      </div>
      {showValue && <span className="cf-molten__value">{Math.round(v)}%</span>}
    </div>
  );
}

/** Segmented ring gauge. */
export function RingGauge({ value, size = 88, label, sub, tone = 'gold', segments = 36 }: { value: number; size?: number; label: string; sub?: string; tone?: 'gold' | 'ember' | 'ok' | 'danger' | 'frost'; segments?: number }) {
  const c = { gold: color.gold, ember: color.ember, ok: color.verdigrisText, danger: color.bloodText, frost: color.frost }[tone];
  const r = 40;
  const lit = Math.round((value / 100) * segments);
  return (
    <div className="cf-ring" style={{ width: size }} role="meter" aria-label={label} aria-valuenow={value} aria-valuemin={0} aria-valuemax={100}>
      <svg viewBox="0 0 100 100" width={size} height={size} aria-hidden="true">
        {Array.from({ length: segments }, (_, i) => {
          const a0 = (i / segments) * 300 + 120;
          const a1 = a0 + (300 / segments) * 0.62;
          const p = (a: number, rr: number) => [50 + Math.cos((a * Math.PI) / 180) * rr, 50 + Math.sin((a * Math.PI) / 180) * rr];
          const [x0, y0] = p(a0, r);
          const [x1, y1] = p(a1, r);
          return <path key={i} d={`M${x0} ${y0} A${r} ${r} 0 0 1 ${x1} ${y1}`} stroke={i < lit ? c : color.iron2} strokeWidth={i < lit ? 7 : 6} fill="none" opacity={i < lit ? 0.55 + (i / segments) * 0.45 : 1} />;
        })}
        <circle cx="50" cy="50" r="29" fill="none" stroke={color.iron2} strokeWidth=".8" strokeDasharray="1 3" />
      </svg>
      <div className="cf-ring__center">
        <b>{value}<small>%</small></b>
        {sub && <span>{sub}</span>}
      </div>
    </div>
  );
}

export function Sparkline({ data, w = 120, h = 32, stroke = color.gold, fill = true }: { data: number[]; w?: number; h?: number; stroke?: string; fill?: boolean }) {
  const id = useId().replace(/:/g, '');
  const min = Math.min(...data);
  const max = Math.max(...data);
  const pts = data.map((d, i) => [(i / (data.length - 1)) * w, h - 2 - ((d - min) / (max - min || 1)) * (h - 4)]);
  const line = pts.map((p, i) => `${i ? 'L' : 'M'}${p[0].toFixed(1)} ${p[1].toFixed(1)}`).join(' ');
  return (
    <svg width={w} height={h} viewBox={`0 0 ${w} ${h}`} aria-hidden="true" className="cf-spark">
      <defs>
        <linearGradient id={`sp${id}`} x1="0" y1="0" x2="0" y2="1">
          <stop offset="0" stopColor={stroke} stopOpacity=".28" />
          <stop offset="1" stopColor={stroke} stopOpacity="0" />
        </linearGradient>
      </defs>
      {fill && <path d={`${line} L${w} ${h} L0 ${h} Z`} fill={`url(#sp${id})`} />}
      <path d={line} fill="none" stroke={stroke} strokeWidth="1.5" />
      <circle cx={pts[pts.length - 1][0]} cy={pts[pts.length - 1][1]} r="2.5" fill={stroke} />
    </svg>
  );
}

/** Library growth: two stacked series with an interactive, keyboard-accessible crosshair. */
export function GrowthChart({ data }: { data: { m: string; movies: number; series: number }[] }) {
  const id = useId().replace(/:/g, '');
  const [hover, setHover] = useState<number>(data.length - 1);
  const W = 640;
  const H = 220;
  const pad = { l: 8, r: 8, t: 16, b: 26 };
  const { mPath, mArea, sPath, sArea, xs, ym, ys } = useMemo(() => {
    const mMin = Math.min(...data.map((d) => d.movies)) * 0.96;
    const mMax = Math.max(...data.map((d) => d.movies)) * 1.01;
    const sMin = Math.min(...data.map((d) => d.series)) * 0.9;
    const sMax = Math.max(...data.map((d) => d.series)) * 1.04;
    const iw = W - pad.l - pad.r;
    const ih = H - pad.t - pad.b;
    const xs = data.map((_, i) => pad.l + (i / (data.length - 1)) * iw);
    const ym = data.map((d) => pad.t + ih - ((d.movies - mMin) / (mMax - mMin)) * ih * 0.9);
    const ys = data.map((d) => pad.t + ih - ((d.series - sMin) / (sMax - sMin)) * ih * 0.55);
    const smooth = (y: number[]) =>
      y
        .map((v, i) => {
          if (!i) return `M${xs[0]} ${v}`;
          const cx = (xs[i - 1] + xs[i]) / 2;
          return `C${cx} ${y[i - 1]} ${cx} ${v} ${xs[i]} ${v}`;
        })
        .join(' ');
    const mPath = smooth(ym);
    const sPath = smooth(ys);
    const base = H - pad.b;
    return { mPath, sPath, mArea: `${mPath} L${xs[xs.length - 1]} ${base} L${xs[0]} ${base} Z`, sArea: `${sPath} L${xs[xs.length - 1]} ${base} L${xs[0]} ${base} Z`, xs, ym, ys };
  }, [data, pad.b, pad.l, pad.r, pad.t]);

  const d = data[hover];
  const prev = data[Math.max(0, hover - 1)];
  return (
    <div className="cf-growth">
      <div className="cf-growth__readout" aria-live="polite">
        <span className="cf-growth__month">{d.m} 2026</span>
        <span className="cf-growth__val cf-growth__val--m">
          <i /> {d.movies.toLocaleString()} films <em>+{d.movies - prev.movies}</em>
        </span>
        <span className="cf-growth__val cf-growth__val--s">
          <i /> {d.series.toLocaleString()} series <em>+{d.series - prev.series}</em>
        </span>
      </div>
      <svg
        viewBox={`0 0 ${W} ${H}`}
        className="cf-growth__svg"
        tabIndex={0}
        role="img"
        aria-label="Library growth over 12 months. Use left and right arrow keys to inspect months."
        onKeyDown={(e) => {
          if (e.key === 'ArrowLeft') setHover((h) => Math.max(0, h - 1));
          if (e.key === 'ArrowRight') setHover((h) => Math.min(data.length - 1, h + 1));
        }}
        onPointerMove={(e) => {
          const r = (e.currentTarget as SVGSVGElement).getBoundingClientRect();
          const x = ((e.clientX - r.left) / r.width) * W;
          let best = 0;
          xs.forEach((v, i) => {
            if (Math.abs(v - x) < Math.abs(xs[best] - x)) best = i;
          });
          setHover(best);
        }}
      >
        <defs>
          <linearGradient id={`gm${id}`} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0" stopColor={color.gold} stopOpacity=".32" />
            <stop offset="1" stopColor={color.gold} stopOpacity="0" />
          </linearGradient>
          <linearGradient id={`gs${id}`} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0" stopColor={color.inferno} stopOpacity=".38" />
            <stop offset="1" stopColor={color.inferno} stopOpacity="0" />
          </linearGradient>
          <pattern id={`hatch${id}`} width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
            <line x1="0" y1="0" x2="0" y2="6" stroke={color.gold} strokeOpacity=".06" strokeWidth="2" />
          </pattern>
        </defs>
        {[0.25, 0.5, 0.75].map((f) => (
          <line key={f} x1="0" x2={W} y1={16 + (H - 42) * f} y2={16 + (H - 42) * f} stroke={color.gold} strokeOpacity=".07" strokeDasharray="2 6" />
        ))}
        <rect x={xs[hover] - 22} y="8" width="44" height={H - 34} fill={`url(#hatch${id})`} />
        <path d={mArea} fill={`url(#gm${id})`} />
        <path d={mPath} fill="none" stroke={color.gold} strokeWidth="2" />
        <path d={sArea} fill={`url(#gs${id})`} />
        <path d={sPath} fill="none" stroke={color.inferno} strokeWidth="2" />
        <line x1={xs[hover]} x2={xs[hover]} y1="8" y2={H - 26} stroke={color.ember} strokeOpacity=".6" strokeWidth="1" />
        <g transform={`translate(${xs[hover]} ${ym[hover]}) rotate(45)`}>
          <rect x="-5" y="-5" width="10" height="10" fill={color.obsidian} stroke={color.gold} strokeWidth="2" />
        </g>
        <g transform={`translate(${xs[hover]} ${ys[hover]}) rotate(45)`}>
          <rect x="-4.5" y="-4.5" width="9" height="9" fill={color.obsidian} stroke={color.inferno} strokeWidth="2" />
        </g>
        {data.map((p, i) => (
          <text key={p.m} x={xs[i]} y={H - 6} textAnchor={i === 0 ? 'start' : i === data.length - 1 ? 'end' : 'middle'} className={`cf-growth__tick${i === hover ? ' is-on' : ''}`}>
            {p.m}
          </text>
        ))}
      </svg>
    </div>
  );
}

/** Full-width area chart with horizontal guides. Scales to its container width. */
export function AreaChart({ data, h = 120, max, stroke = color.ember, label, unit = '', labels }: { data: number[]; h?: number; max?: number; stroke?: string; label: string; unit?: string; labels?: string[] }) {
  const id = useId().replace(/:/g, '');
  const w = 400;
  const top = max ?? Math.max(...data) * 1.15;
  const pts = data.map((d, i) => [(i / (data.length - 1)) * w, h - (d / top) * (h - 8)]);
  const line = pts.map((p, i) => `${i ? 'L' : 'M'}${p[0].toFixed(1)} ${p[1].toFixed(1)}`).join(' ');
  const last = data[data.length - 1];
  return (
    <figure className="cf-area">
      <svg viewBox={`0 0 ${w} ${h}`} preserveAspectRatio="none" role="img" aria-label={`${label}: latest ${last}${unit}, peak ${Math.max(...data)}${unit}`}>
        <defs>
          <linearGradient id={`ar${id}`} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0" stopColor={stroke} stopOpacity=".32" />
            <stop offset="1" stopColor={stroke} stopOpacity="0" />
          </linearGradient>
        </defs>
        {[0.25, 0.5, 0.75].map((g) => (
          <line key={g} x1="0" x2={w} y1={h * g} y2={h * g} stroke="rgba(212,175,103,.09)" strokeDasharray="3 5" vectorEffect="non-scaling-stroke" />
        ))}
        <path d={`${line} L${w} ${h} L0 ${h} Z`} fill={`url(#ar${id})`} />
        <path d={line} fill="none" stroke={stroke} strokeWidth="1.8" vectorEffect="non-scaling-stroke" />
      </svg>
      {labels && (
        <figcaption className="cf-area__axis" aria-hidden="true">
          {labels.map((l) => (
            <span key={l}>{l}</span>
          ))}
        </figcaption>
      )}
    </figure>
  );
}
