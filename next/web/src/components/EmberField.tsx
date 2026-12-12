import { useEffect, useRef } from 'react';

/** Rising embers rendered on canvas. Slows to drifting ash when `paused`; static when reduced motion is requested. */
export function EmberField({ density = 40, paused = false, className = '' }: { density?: number; paused?: boolean; className?: string }) {
  const ref = useRef<HTMLCanvasElement>(null);
  useEffect(() => {
    const cv = ref.current;
    if (!cv) return;
    const ctx = cv.getContext('2d');
    if (!ctx) return;
    const reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
    let w = 0;
    let h = 0;
    const dpr = Math.min(2, window.devicePixelRatio || 1);
    const resize = () => {
      w = cv.clientWidth;
      h = cv.clientHeight;
      cv.width = w * dpr;
      cv.height = h * dpr;
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    };
    resize();
    const ro = new ResizeObserver(resize);
    ro.observe(cv);
    const spawn = (initial = false) => ({
      x: Math.random() * w,
      y: initial ? Math.random() * h : h + 10,
      r: Math.random() * 1.6 + 0.4,
      vy: (Math.random() * 0.5 + 0.25) * (paused ? 0.35 : 1),
      vx: (Math.random() - 0.5) * 0.25,
      life: Math.random() * 0.6 + 0.4,
      phase: Math.random() * Math.PI * 2,
    });
    const ps = Array.from({ length: density }, () => spawn(true));
    let raf = 0;
    const draw = () => {
      ctx.clearRect(0, 0, w, h);
      for (const p of ps) {
        p.phase += 0.03;
        p.y -= p.vy;
        p.x += p.vx + Math.sin(p.phase) * 0.18;
        if (p.y < -10) Object.assign(p, spawn());
        const k = Math.max(0, Math.min(1, p.y / h)) * p.life;
        const g = ctx.createRadialGradient(p.x, p.y, 0, p.x, p.y, p.r * 4);
        if (paused) {
          g.addColorStop(0, `rgba(170,190,205,${0.5 * k})`);
          g.addColorStop(1, 'rgba(138,161,181,0)');
        } else {
          g.addColorStop(0, `rgba(255,214,150,${0.95 * k})`);
          g.addColorStop(0.35, `rgba(232,93,36,${0.55 * k})`);
          g.addColorStop(1, 'rgba(232,93,36,0)');
        }
        ctx.fillStyle = g;
        ctx.beginPath();
        ctx.arc(p.x, p.y, p.r * 4, 0, Math.PI * 2);
        ctx.fill();
      }
      if (!reduce) raf = requestAnimationFrame(draw);
    };
    draw();
    return () => {
      cancelAnimationFrame(raf);
      ro.disconnect();
    };
  }, [density, paused]);
  return <canvas ref={ref} className={`cf-embers ${className}`} aria-hidden="true" />;
}
