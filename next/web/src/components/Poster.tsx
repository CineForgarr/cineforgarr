import { Bookmark, BookmarkCheck } from 'lucide-react';
import type { PosterRecord } from '../layout/presentation';
import { QualityTag, statusLabel } from './primitives';
import { Crest } from './Brand';

/** Typographic fallback when no artwork exists — still on-brand, never a grey box. */
export function PosterFallback({ title, year }: { title: string; year?: string }) {
  return (
    <div className="cf-poster__fallback" aria-hidden="true">
      <Crest size={34} lit={false} />
      <span className="cf-poster__fallback-title">{title}</span>
      <span className="cf-poster__fallback-year">{year ? `${year} · ` : ''}No artwork</span>
    </div>
  );
}

export function PosterArt({ t, className = '' }: { t: PosterRecord; className?: string }) {
  return (
    <div className={`cf-poster__art ${className}`}>
      {t.poster ? <img src={t.poster} alt="" loading="lazy" decoding="async" /> : <PosterFallback title={t.title} year={t.year} />}
    </div>
  );
}

export function Poster({ t, onOpen, onToggleMonitor, size = 'md' }: { t: PosterRecord; onOpen: (id: string) => void; onToggleMonitor?: (id: string) => void; size?: 'sm' | 'md' | 'lg' }) {
  const st = statusLabel(t.status);
  return (
    <article className={`cf-poster cf-poster--${size} cf-poster--${t.status}`}>
      <button type="button" className="cf-poster__hit" onClick={() => onOpen(t.id)} aria-label={`${t.title}. ${st.label}. Open details`}>
        <PosterArt t={t} />
        <span className="cf-poster__shade" aria-hidden="true" />
        {t.status !== 'available' && (
          <span className={`cf-poster__ribbon cf-poster__ribbon--${st.tone}`} aria-hidden="true">
            {st.label}
          </span>
        )}
        <span className="cf-poster__meta" aria-hidden="true">
          <span className="cf-poster__title">{t.title}</span>
          <span className="cf-poster__sub">
            {t.year ? `${t.year} · ` : ''}{t.note}
          </span>
        </span>
        {t.quality && (
          <span className="cf-poster__q" aria-hidden="true">
            <QualityTag quality={t.quality} compact />
          </span>
        )}
      </button>
      {onToggleMonitor && (
        <button type="button" className={`cf-poster__mon${t.monitored ? ' is-on' : ''}`} aria-pressed={t.monitored} aria-label={t.monitored ? `Stop monitoring ${t.title}` : `Monitor ${t.title}`} title={t.monitored ? 'Monitored' : 'Unmonitored'} onClick={() => onToggleMonitor(t.id)}>
          {t.monitored ? <BookmarkCheck size={15} /> : <Bookmark size={15} />}
        </button>
      )}
    </article>
  );
}
