import { useState, type KeyboardEvent } from 'react';
import { cx } from '../cx';
import { formatCompact, formatCount } from '../format/money';
import { M } from '../locale';
import { ChartTip, Legend, cssColor, niceScale, pickLabels, textWidth, useChartBox, type ChartColor } from './common';

export interface BarSeries {
  name: string;
  data: number[];
  color?: ChartColor;
}

export interface BarChartProps {
  /** 纵轴上限至少为该值（如金额图传 0.04，避免数据很小时出现重复刻度） */
  yMinTop?: number;
  /** 无障碍标题（必填） */
  title: string;
  labels: string[];
  series: BarSeries[];
  /** 堆叠（订单状态分布）；默认分组并排 */
  stacked?: boolean;
  /** 设计稿 viewBox：默认 640×240；迷你柱图用 320×124 并关闭 yAxis */
  width?: number;
  height?: number;
  /** 是否显示纵轴刻度与网格，默认 true */
  yAxis?: boolean;
  /** 纵轴间隔数，默认 4 */
  intervals?: number;
  yFormat?: (n: number) => string;
  valueFormat?: (n: number) => string;
  legend?: boolean | 'left';
  /** 在最高的柱子上标注数值（迷你柱图用） */
  labelMax?: boolean;
  /** 堆叠时在提示框里显示合计 */
  showTotal?: boolean;
  maxXLabels?: number;
  className?: string;
}

/** 柱状图：分组或堆叠。悬停或键盘 ←→ 查看数值。结构以 design/admin/Main、Analytics、MerchantDetail 为准。 */
export function BarChart({ title, labels, series, stacked = false, width = 640, height = 240, yAxis = true, intervals = 4, yFormat = formatCompact, valueFormat = formatCount, legend = true, labelMax = false, showTotal = stacked, maxXLabels = 12, yMinTop = 0, className }: BarChartProps) {
  const { ref, vw, scale } = useChartBox(width);
  const [active, setActive] = useState<number | null>(null);
  const n = labels.length;
  const k = Math.max(1, series.length);

  const totals = labels.map((_, i) => series.reduce((sum, s) => sum + Math.max(0, s.data[i] ?? 0), 0));
  const all = series.flatMap((s) => s.data);
  const dataMax = Math.max(stacked ? Math.max(...totals, 0) : Math.max(...all, 0), yMinTop);
  const dataMin = stacked ? 0 : Math.min(...all, 0);
  const sc = niceScale(dataMin, dataMax, intervals);
  const tickLabels = sc.ticks.map(yFormat);

  const left = yAxis ? Math.max(40, Math.ceil(Math.max(...tickLabels.map(textWidth))) + 16) : 0;
  const x0 = left;
  const x1 = vw - (yAxis ? 12 : 0);
  const y0 = yAxis ? 12 : labelMax ? 15 : 4;
  const y1 = height - (yAxis ? 26 : 24);
  const band = n > 0 ? (x1 - x0) / n : 0;
  const gap = 4;
  const bw = stacked ? Math.min(32, band * 0.5) : Math.max(2, Math.min(yAxis ? 18 : 24, (band * 0.62 - gap * (k - 1)) / k));
  const groupW = stacked ? bw : bw * k + gap * (k - 1);
  const yAt = (v: number) => y1 - ((v - sc.min) / (sc.max - sc.min || 1)) * (y1 - y0);
  const zero = yAt(Math.max(sc.min, 0) === 0 ? 0 : sc.min);
  const fx = (v: number) => Math.round(v * 10) / 10;
  const groupX = (i: number) => x0 + band * i + (band - groupW) / 2;
  const shown = pickLabels(n, Math.min(maxXLabels, Math.max(2, Math.floor((x1 - x0) / 44))));
  const empty = all.length === 0 || n === 0;

  let maxI = -1;
  if (labelMax && !empty) {
    const tops = stacked ? totals : labels.map((_, i) => Math.max(...series.map((s) => s.data[i] ?? 0)));
    maxI = tops.indexOf(Math.max(...tops));
  }

  const onKeyDown = (e: KeyboardEvent) => {
    if (n === 0) return;
    if (e.key === 'ArrowRight' || e.key === 'ArrowLeft') {
      e.preventDefault();
      const step = e.key === 'ArrowRight' ? 1 : -1;
      setActive((a) => Math.max(0, Math.min(n - 1, (a ?? (step > 0 ? -1 : n)) + step)));
    } else if (e.key === 'Home') {
      e.preventDefault();
      setActive(0);
    } else if (e.key === 'End') {
      e.preventDefault();
      setActive(n - 1);
    } else if (e.key === 'Escape') {
      setActive(null);
    }
  };

  const rows =
    active === null
      ? []
      : [
          ...series.map((s, i) => ({ color: cssColor(s.color, i), name: s.name, value: valueFormat(s.data[active] ?? 0) })),
          ...(showTotal && series.length > 1 ? [{ name: M.chart.total, value: valueFormat(totals[active]) }] : []),
        ];
  const live = active === null ? '' : `${labels[active]}：${rows.map((r) => `${r.name} ${r.value}`).join('，')}`;

  return (
    <div className={cx('gp-chart-wrap', className)} style={{ display: 'flex', flexDirection: 'column', gap: 'var(--space-4)', minWidth: 0 }}>
      {legend && series.length > 1 && <Legend align={legend === 'left' ? 'left' : 'center'} items={series.map((s, i) => ({ name: s.name, color: s.color ?? `chart-${(i % 6) + 1}` }))} />}
      <div ref={ref} className="gp-chart" role="group" aria-label={title} tabIndex={0} onKeyDown={onKeyDown} onBlur={() => setActive(null)}>
        <svg viewBox={`0 0 ${vw} ${height}`} width="100%" role="img" aria-label={title}>
          <title>{title}</title>
          {yAxis && (
            <>
              <g className="pa-ch-grid">
                {sc.ticks.slice(1).map((t) => (
                  <line key={t} x1={x0} x2={x1} y1={fx(yAt(t))} y2={fx(yAt(t))} />
                ))}
              </g>
              <g textAnchor="end">
                {sc.ticks.map((t, i) => (
                  <text key={t} x={x0 - 8} y={fx(yAt(t)) + 4}>
                    {tickLabels[i]}
                  </text>
                ))}
              </g>
            </>
          )}
          {active !== null && <rect className="gp-chart-band" x={fx(x0 + band * active)} y={y0} width={fx(band)} height={y1 - y0} rx={3} />}
          <line className="pa-ch-axis" x1={x0} x2={x1} y1={fx(zero)} y2={fx(zero)} />
          {series.map((s, si) => {
            const last = si === series.length - 1;
            return (
              <g key={si} style={{ fill: cssColor(s.color, si) }}>
                {labels.map((_, i) => {
                  const v = s.data[i] ?? 0;
                  if (stacked) {
                    const below = series.slice(0, si).reduce((sum, p) => sum + Math.max(0, p.data[i] ?? 0), 0);
                    const yTop = yAt(below + Math.max(0, v));
                    const h = yAt(below) - yTop;
                    return h > 0 ? <rect key={i} x={fx(groupX(i))} y={fx(yTop)} width={fx(bw)} height={fx(h)} rx={last ? 1 : 0} /> : null;
                  }
                  const yv = yAt(v);
                  const h = Math.abs(zero - yv);
                  return h > 0 ? <rect key={i} x={fx(groupX(i) + si * (bw + gap))} y={fx(Math.min(yv, zero))} width={fx(bw)} height={fx(h)} rx={Math.min(3, h / 2)} /> : null;
                })}
              </g>
            );
          })}
          {maxI >= 0 && (
            <text className="pa-ch-label" x={fx(groupX(maxI) + groupW / 2)} y={fx(yAt(stacked ? totals[maxI] : Math.max(...series.map((s) => s.data[maxI] ?? 0))) - 5)} textAnchor="middle">
              {valueFormat(stacked ? totals[maxI] : Math.max(...series.map((s) => s.data[maxI] ?? 0)))}
            </text>
          )}
          <g textAnchor="middle">
            {labels.map((l, i) =>
              shown.has(i) ? (
                <text key={i} x={fx(x0 + band * (i + 0.5))} y={height - 6}>
                  {l}
                </text>
              ) : null,
            )}
          </g>
          {labels.map((_, i) => (
            <rect key={i} className="gp-chart-hit" x={fx(x0 + band * i)} y={y0} width={fx(band)} height={y1 - y0} onPointerEnter={() => setActive(i)} onPointerDown={() => setActive(i)} onPointerLeave={() => setActive((a) => (a === i ? null : a))} />
          ))}
        </svg>
        {empty && <div className="gp-chart-empty">{M.chart.empty}</div>}
        {active !== null && !empty && <ChartTip x={(x0 + band * (active + 0.5)) * scale} y={height * scale * 0.1} boxWidth={vw * scale} head={labels[active]} rows={rows} />}
        <span className="gp-sr-only" aria-live="polite">
          {live}
        </span>
      </div>
    </div>
  );
}
