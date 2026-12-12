// Typed mirror of tokens.css for use in charts, canvas and SVG.
export const color = {
  obsidian: '#0C0B0A',
  steel: '#191715',
  steel2: '#1F1C19',
  iron: '#2A2520',
  iron2: '#3A332B',
  gold: '#D4AF67',
  goldBright: '#ECD096',
  goldDim: '#8C7444',
  inferno: '#E85D24',
  ember: '#FFB45C',
  parchment: '#F0E6D2',
  parchment2: '#C9BEA9',
  parchment3: '#968B7B',
  blood: '#A63838',
  bloodText: '#E07A70',
  verdigris: '#628C76',
  verdigrisText: '#8FC1A6',
  frost: '#8AA1B5',
} as const;

export const font = {
  display: "'Cinzel', Georgia, serif",
  body: "'Inter Variable', system-ui, sans-serif",
  mono: "'JetBrains Mono', ui-monospace, monospace",
} as const;

export const space = { s1: 4, s2: 8, s3: 12, s4: 16, s5: 20, s6: 24, s8: 32, s10: 40, s12: 48 } as const;

export const breakpoint = { mobile: 760, tablet: 1100, wide: 1480 } as const;

export type Tone = 'gold' | 'ember' | 'ok' | 'danger' | 'frost' | 'muted';
export const toneColor: Record<Tone, string> = {
  gold: color.gold,
  ember: color.ember,
  ok: color.verdigrisText,
  danger: color.bloodText,
  frost: color.frost,
  muted: color.parchment3,
};
