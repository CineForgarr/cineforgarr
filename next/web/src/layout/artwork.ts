// This publication candidate omits images whose redistribution rights have
// not been verified. Text and CSS gradients remain usable placeholders.

export type MediaKind = 'movie' | 'series';

/** No bundled posters are shipped until redistribution rights are verified. */
export function posterFor(kind: MediaKind, id: number, demo: boolean): string | undefined {
  void kind;
  void id;
  void demo;
  return undefined;
}

/** Whether a title belongs to the fictional showcase catalog. */
export function isShowcase(kind: MediaKind, id: number) {
  return kind === 'movie' ? id > 910000 && id < 910100 : id > 920000 && id < 920100;
}

/** A stable seed per title, used to vary the forged title card. */
export function seedOf(text: string) {
  let h = 2166136261;
  for (let i = 0; i < text.length; i++) h = Math.imul(h ^ text.charCodeAt(i), 16777619);
  return h >>> 0;
}

/** CSS-only title-card treatment; no unverified image assets are referenced. */
export function forgedStyle(title: string): Record<string, string> {
  const s = seedOf(title);
  const hue = ((s >> 15) % 70) - 35;
  return {
    '--fg-art': `linear-gradient(${(s % 120) + 120}deg, hsl(${hue + 24} 20% 19%), hsl(${hue + 5} 28% 8%))`,
    '--fg-x': '50%',
    '--fg-y': '50%',
    '--fg-hue': '0deg',
  };
}
