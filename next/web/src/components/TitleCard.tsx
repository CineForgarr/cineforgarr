import { Check } from 'lucide-react';
import { Crest } from './Brand';
import { forgedStyle } from '../layout/artwork';
import { plainLabel, plainTone, type Item } from '../layout/library-model';

/** A CSS-only title card used when no redistributable poster is included. */
export function ForgedArt({ title, year }: { title: string; year?: number }) {
  return (
    <div className="fg-forged" style={forgedStyle(title)} aria-hidden="true">
      <span className="fg-forged__paint" />
      <span className="fg-forged__frame" />
      <Crest size={26} lit={false} className="fg-forged__crest" />
      <span className="fg-forged__title">{title}</span>
      {year && <span className="fg-forged__year">{year}</span>}
    </div>
  );
}

export function CardArt({ title, year, poster }: { title: string; year?: number; poster?: string }) {
  return (
    <div className="cf-poster__art">
      {poster ? <img src={poster} alt="" loading="lazy" decoding="async" /> : <ForgedArt title={title} year={year} />}
    </div>
  );
}

/** A poster card. In selection mode a tap picks the card instead of opening it. */
export function TitleCard({ item, onOpen, selecting = false, selected = false, onToggle, size = 'md' }: {
  item: Item; onOpen: (item: Item) => void; selecting?: boolean; selected?: boolean; onToggle?: (item: Item) => void; size?: 'sm' | 'md';
}) {
  const tone = plainTone[item.plain];
  const label = plainLabel[item.plain];
  const sub = [item.year, item.detail ?? (item.kind === 'series' ? 'Series' : undefined)].filter(Boolean).join(' · ');
  return (
    <article className={`cf-poster fg-card fg-card--${size}${selected ? ' is-selected' : ''}${selecting ? ' is-selecting' : ''}`}>
      <button type="button" className="cf-poster__hit" aria-pressed={selecting ? selected : undefined}
        aria-label={selecting ? `${selected ? 'Deselect' : 'Select'} ${item.title}` : `${item.title}. ${label}. Open details`}
        onClick={() => (selecting && onToggle ? onToggle(item) : onOpen(item))}>
        <CardArt title={item.title} year={item.year} poster={item.poster} />
        <span className="cf-poster__shade" aria-hidden="true" />
        {item.plain !== 'ready' && <span className={`cf-poster__ribbon cf-poster__ribbon--${tone === 'muted' ? 'frost' : tone === 'gold' ? '' : tone}`} aria-hidden="true">{label}</span>}
        {item.plain === 'downloading' && <span className="fg-card__forge" aria-hidden="true"><i /></span>}
        {selecting && <span className="fg-card__check" aria-hidden="true">{selected && <Check size={16} strokeWidth={3} />}</span>}
      </button>
      <div className="fg-card__caption">
        <span className="fg-card__title">{item.title}</span>
        {sub && <span className="fg-card__sub">{sub}</span>}
        {item.quality && <span className="fg-card__quality">{item.quality}</span>}
        {item.episodesReady && <progress className="fg-episodes-progress" max={item.episodesReady.total} value={item.episodesReady.count} aria-label={`${item.title}: ${item.episodesReady.count} of ${item.episodesReady.total} aired episodes ready`} />}
      </div>
    </article>
  );
}
