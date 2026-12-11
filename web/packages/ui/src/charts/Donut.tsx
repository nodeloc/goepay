import { useState, type ReactNode } from 'react';
import { cx } from '../cx';
import { formatCount, formatPercent } from '../format/money';
import { ChartTip, cssColor, type ChartColor } from './common';

export interface DonutDatum {
  name: string;
  value: number;
  color?: ChartColor;
}

export interface DonutChartProps {
  /** 无障碍标题（必填）；各项占比会自动补充到读屏描述里 */
  title: string;
  data: DonutDatum[];
  /** 圆心大字（如 `¥12,846`） */
  centerValue?: string;
  /** 圆心小字（如「今日交易额」） */
  centerLabel?: string;
  /** 直径，默认 200 */
  size?: number;
  valueFormat?: (n: number) => string;
  /** 是否在图下方渲染明细列表（名称 / 数值 / 占比），默认 true */
  list?: boolean;
  className?: string;
}

const R = 84;
const r = 56;
const GAP = 1.38; // 相邻扇区之间的夹角（度）

function pt(radius: number, deg: number): string {
  const a = ((deg - 90) * Math.PI) / 180;
  return `${(100 + radius * Math.cos(a)).toFixed(2)},${(100 + radius * Math.sin(a)).toFixed(2)}`;
}

function arc(a0: number, a1: number): string {
  const large = a1 - a0 > 180 ? 1 : 0;
  return `M${pt(R, a0)} A${R},${R} 0 ${large} 1 ${pt(R, a1)} L${pt(r, a1)} A${r},${r} 0 ${large} 0 ${pt(r, a0)} Z`;
}

/** 环形图（占比）。结构以 design/admin/Main「今日交易统计」为准。 */
export function DonutChart({ title, data, centerValue, centerLabel, size = 200, valueFormat = formatCount, list = true, className }: DonutChartProps) {
  const [active, setActive] = useState<number | null>(null);
  const [pos, setPos] = useState<{ x: number; y: number; w: number }>({ x: 0, y: 0, w: 0 });
  const items = data.filter((d) => d.value > 0);
  const total = items.reduce((s, d) => s + d.value, 0);
  const gap = items.length > 1 ? GAP : 0;

  const segs = items.reduce<{ d: string; item: DonutDatum; end: number }[]>((acc, item) => {
    const start = acc.length ? acc[acc.length - 1].end : 0;
    const sweep = (item.value / total) * 360;
    const a0 = start + gap / 2;
    const a1 = Math.max(a0 + 0.01, Math.min(start + sweep - gap / 2, start + 359.99));
    acc.push({ d: arc(a0, a1), item, end: start + sweep });
    return acc;
  }, []);

  const colorOf = (d: DonutDatum) => cssColor(d.color, data.indexOf(d));
  const desc = `${title}：${items.map((d) => `${d.name} ${formatPercent(d.value / total)}`).join('，')}`;
  const cur = active !== null ? items[active] : null;

  let center: ReactNode = null;
  if (centerValue != null || centerLabel != null) {
    center = (
      <>
        {centerValue != null && (
          <text className="pa-ch-strong" x={100} y={centerLabel != null ? 98 : 107} textAnchor="middle">
            {centerValue}
          </text>
        )}
        {centerLabel != null && (
          <text x={100} y={centerValue != null ? 118 : 104} textAnchor="middle">
            {centerLabel}
          </text>
        )}
      </>
    );
  }

  return (
    <div className={cx('gp-chart-wrap', className)} style={{ display: 'flex', flexDirection: 'column', gap: 'var(--space-4)', minWidth: 0 }}>
      <div className="gp-chart gp-chart-center">
        <svg
          viewBox="0 0 200 200"
          width={size}
          height={size}
          role="img"
          aria-label={total > 0 ? desc : title}
          style={{ maxWidth: '100%', height: 'auto' }}
          onPointerMove={(e) => {
            const box = e.currentTarget.parentElement?.getBoundingClientRect();
            if (box) setPos({ x: e.clientX - box.left, y: e.clientY - box.top, w: box.width });
          }}
          onPointerLeave={() => setActive(null)}
        >
          <title>{title}</title>
          {total <= 0 && <circle cx={100} cy={100} r={(R + r) / 2} fill="none" style={{ stroke: 'var(--bg-raised)' }} strokeWidth={R - r} />}
          {segs.map((s, i) => (
            <path key={s.item.name} className="gp-donut-seg" d={s.d} style={{ fill: colorOf(s.item), opacity: active !== null && active !== i ? 0.45 : 1 }} onPointerEnter={() => setActive(i)} />
          ))}
          {center}
        </svg>
        {cur && <ChartTip x={pos.x} y={pos.y + 12} boxWidth={pos.w} rows={[{ color: colorOf(cur), name: cur.name, value: `${valueFormat(cur.value)} · ${formatPercent(cur.value / total)}` }]} />}
      </div>
      {list && data.length > 0 && (
        <ul className="gp-donut-list">
          {data.map((d) => (
            <li key={d.name}>
              <i style={{ background: colorOf(d) }} />
              {d.name}
              <span className="gp-donut-val">{valueFormat(d.value)}</span>
              <span className="gp-donut-pct">{total > 0 ? formatPercent(d.value / total) : '-'}</span>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

export interface GaugeChartProps {
  /** 无障碍标题（必填） */
  title: string;
  /** 0–1 */
  value: number | null;
  /** 圆心下方小字（如「261 / 286 笔」） */
  label?: string;
  /** 刻度线位置（0–1），如 `[0.6, 0.8]` */
  marks?: number[];
  /** 低于该值时用警示色，默认不启用 */
  warnBelow?: number;
  className?: string;
}

/** 半环仪表（支付成功率）。结构以 design/admin/Main「支付成功率」为准。 */
export function GaugeChart({ title, value, label, marks = [], warnBelow, className }: GaugeChartProps) {
  const v = value === null || !Number.isFinite(value) ? null : Math.max(0, Math.min(1, value));
  const tone = v !== null && warnBelow !== undefined && v < warnBelow ? 'danger-text' : 'success-text';
  const at = (f: number, radius: number): [number, number] => {
    const a = Math.PI * (1 - f);
    return [120 + radius * Math.cos(a), 110 - radius * Math.sin(a)];
  };
  const end = v !== null ? at(v, 90) : null;
  return (
    <div className={cx('gp-chart gp-chart-center', className)}>
      <svg viewBox="0 0 240 130" width="100%" style={{ maxWidth: 300 }} role="img" aria-label={`${title}：${v === null ? '-' : formatPercent(v)}${label ? `，${label}` : ''}`}>
        <title>{title}</title>
        <path d="M30,110 A90,90 0 0 1 210,110" fill="none" style={{ stroke: 'var(--bg-raised)' }} strokeWidth={14} strokeLinecap="round" />
        {end && v !== null && v > 0 && <path d={`M30,110 A90,90 0 0 1 ${end[0].toFixed(2)},${end[1].toFixed(2)}`} fill="none" style={{ stroke: `var(--${tone})` }} strokeWidth={14} strokeLinecap="round" />}
        {marks.map((m) => {
          const [ax, ay] = at(m, 74);
          const [bx, by] = at(m, 106);
          return <line key={m} className="pa-ch-axis" x1={ax.toFixed(1)} y1={ay.toFixed(1)} x2={bx.toFixed(1)} y2={by.toFixed(1)} strokeWidth={1.5} />;
        })}
        <text x={120} y={98} textAnchor="middle" style={{ fontSize: 24, fontWeight: 600, fill: `var(--${v === null ? 'ink-muted' : tone})` }}>
          {v === null ? '-' : formatPercent(v)}
        </text>
        {label && (
          <text x={120} y={122} textAnchor="middle">
            {label}
          </text>
        )}
        <text x={30} y={128} textAnchor="middle">
          0%
        </text>
        <text x={210} y={128} textAnchor="middle">
          100%
        </text>
      </svg>
    </div>
  );
}

export interface SparklineProps {
  data: number[];
  color?: ChartColor;
  /** 高度（px），默认 32 */
  height?: number;
  /** 线下淡色面积，默认 true */
  area?: boolean;
  /** 提供后带无障碍名称；否则视为装饰 */
  title?: string;
  className?: string;
}

/** 迷你趋势线（KPI 卡片底部）。宽度撑满容器。 */
export function Sparkline({ data, color = 'chart-1', height = 32, area = true, title, className }: SparklineProps) {
  if (data.length < 2) return <div className={className} style={{ height, marginTop: 4 }} aria-hidden="true" />;
  const min = Math.min(...data);
  const max = Math.max(...data);
  const span = max - min || 1;
  const pts = data.map((v, i) => `${(2 + (116 * i) / (data.length - 1)).toFixed(1)},${(29 - ((v - min) / span) * 26).toFixed(1)}`);
  const line = `M${pts.join(' L')}`;
  const c = cssColor(color);
  return (
    <svg className={className} viewBox="0 0 120 32" width="100%" height={height} preserveAspectRatio="none" style={{ display: 'block', marginTop: 4 }} role={title ? 'img' : undefined} aria-label={title} aria-hidden={title ? undefined : true}>
      {area && <path d={`${line} L118,32 L2,32 Z`} style={{ fill: c, fillOpacity: 0.14 }} />}
      <path d={line} fill="none" style={{ stroke: c }} strokeWidth={1.6} vectorEffect="non-scaling-stroke" strokeLinejoin="round" />
    </svg>
  );
}
