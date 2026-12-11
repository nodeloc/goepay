import { useCallback, useRef, useState, type CSSProperties, type ReactNode } from 'react';
import { cx } from '../cx';

/**
 * 图表颜色：传令牌名（不带 `--`），如 `chart-1`…`chart-6`、`chart-total`、`chart-axis`、`success-text`。
 * 实际颜色由 CSS 变量解析，切换主题时自动变化。
 */
export type ChartColor = string;

export const DEFAULT_COLORS: ChartColor[] = ['chart-1', 'chart-2', 'chart-3', 'chart-4', 'chart-5', 'chart-6'];

export function cssColor(c: ChartColor | undefined, index = 0): string {
  const name = c ?? DEFAULT_COLORS[index % DEFAULT_COLORS.length];
  return name.startsWith('var(') ? name : `var(--${name.replace(/^--/, '')})`;
}

export interface Scale {
  min: number;
  max: number;
  ticks: number[];
}

const STEPS = [1, 2, 2.5, 4, 5, 10];

/** 生成「好看」的纵轴刻度：默认 4 个间隔，从 0 起（有负值时向下扩展）。 */
export function niceScale(dataMin: number, dataMax: number, intervals = 4): Scale {
  const lo = Math.min(0, Number.isFinite(dataMin) ? dataMin : 0);
  const hi = Math.max(0, Number.isFinite(dataMax) ? dataMax : 0);
  const span = hi - lo || 1;
  const raw = span / intervals;
  const mag = Math.pow(10, Math.floor(Math.log10(raw)));
  let step = STEPS[STEPS.length - 1] * mag;
  for (const s of STEPS) {
    const cand = s * mag;
    const min = Math.floor(lo / cand) * cand;
    if (min + cand * intervals >= hi - 1e-9) {
      step = cand;
      break;
    }
  }
  const min = Math.floor(lo / step) * step;
  const ticks = Array.from({ length: intervals + 1 }, (_, i) => round(min + step * i));
  return { min, max: ticks[ticks.length - 1], ticks };
}

function round(n: number): number {
  return Math.round(n * 1e6) / 1e6;
}

/** 估算 11px 文字宽度（用于给纵轴标签留白）。 */
export function textWidth(s: string): number {
  let w = 0;
  for (const ch of s) w += ch.charCodeAt(0) > 0x2e7f ? 11 : 6.3;
  return w;
}

/**
 * 自适应画布宽度：按容器的实际像素宽度绘制（viewBox 宽 = 容器宽），文字恒为 11px、高度恒为设计高度，
 * 宽屏下只是横向拉开，不会整体放大（否则 2K/4K 屏上刻度文字与图高会被放大数倍）。
 * 首次测量前用设计稿宽度；极窄容器（< 260px）时缩小绘制以保证可读。
 */
export function useChartBox(designWidth: number): { ref: (el: HTMLDivElement | null) => void; vw: number; scale: number } {
  const [w, setW] = useState(0);
  const obs = useRef<ResizeObserver | null>(null);
  const ref = useCallback((el: HTMLDivElement | null) => {
    obs.current?.disconnect();
    obs.current = null;
    if (!el || typeof ResizeObserver === 'undefined') return;
    const ro = new ResizeObserver((entries) => {
      const cw = Math.round(entries[0].contentRect.width);
      setW((prev) => (prev === cw ? prev : cw));
    });
    ro.observe(el);
    obs.current = ro;
  }, []);
  const vw = w > 0 ? Math.max(260, w) : designWidth;
  return { ref, vw, scale: w > 0 ? w / vw : 1 };
}

export interface TipRow {
  color?: string;
  name: ReactNode;
  value: ReactNode;
}

export interface ChartTipProps {
  /** 相对容器的像素位置 */
  x: number;
  y: number;
  /** 容器宽度，用于决定提示框朝向 */
  boxWidth: number;
  head?: ReactNode;
  rows: TipRow[];
}

/** 图表悬浮提示（.pa-tip）。 */
export function ChartTip({ x, y, boxWidth, head, rows }: ChartTipProps) {
  const flip = x > boxWidth * 0.55;
  const style: CSSProperties = { left: x, top: y, transform: flip ? 'translateX(calc(-100% - 12px))' : 'translateX(12px)' };
  return (
    <div className="pa-tip" style={style} aria-hidden="true">
      {head != null && <div className="pa-tip-head">{head}</div>}
      {rows.map((r, i) => (
        <div className="pa-tip-row" key={i}>
          {r.color && <i style={{ background: r.color }} />}
          <span>{r.name}</span>
          <b>{r.value}</b>
        </div>
      ))}
    </div>
  );
}

export interface LegendItem {
  name: ReactNode;
  color: ChartColor;
}

/** 图例（.pa-legend）。`align="left"` 对应设计稿的 .pa-legend--left。 */
export function Legend({ items, align = 'center', className }: { items: LegendItem[]; align?: 'center' | 'left'; className?: string }) {
  return (
    <div className={cx('pa-legend', align === 'left' && 'pa-legend--left', className)}>
      {items.map((it, i) => (
        <span key={i}>
          <i style={{ background: cssColor(it.color, i) }} />
          {it.name}
        </span>
      ))}
    </div>
  );
}

/** 横轴标签抽稀：最多显示 max 个，首尾必显。 */
export function pickLabels(n: number, max: number): Set<number> {
  const out = new Set<number>();
  if (n <= 0) return out;
  if (n <= max) {
    for (let i = 0; i < n; i++) out.add(i);
    return out;
  }
  const step = Math.ceil((n - 1) / (max - 1));
  for (let i = 0; i < n - 1; i += step) out.add(i);
  // 末尾标签与前一个太近时去掉前一个
  const last = Math.max(...out);
  if (n - 1 - last < step * 0.75) out.delete(last);
  out.add(n - 1);
  return out;
}
