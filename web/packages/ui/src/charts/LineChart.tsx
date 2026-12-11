import { useId, useState, type KeyboardEvent, type PointerEvent } from 'react';
import { cx } from '../cx';
import { formatCompact, formatCount } from '../format/money';
import { M } from '../locale';
import { ChartTip, Legend, cssColor, niceScale, pickLabels, textWidth, useChartBox, type ChartColor } from './common';

export interface LineSeries {
  name: string;
  /** 与 labels 等长；null 表示该点无数据（断线） */
  data: (number | null)[];
  /** 颜色令牌名，默认按 chart-1…6 轮换 */
  color?: ChartColor;
  /** 虚线（对比周期） */
  dashed?: boolean;
  /** 线下渐变面积 */
  area?: boolean;
}

export interface LineChartProps {
  /** 无障碍标题（必填），如「近7日各支付方式交易额」 */
  title: string;
  /** 横轴标签 */
  labels: string[];
  series: LineSeries[];
  /** 设计稿 viewBox：默认 640×240；通栏大图用 960×250 */
  width?: number;
  height?: number;
  /** 纵轴刻度格式化，默认紧凑数字（1.6万） */
  yFormat?: (n: number) => string;
  /** 提示框数值格式化，默认千分位 */
  valueFormat?: (n: number) => string;
  /** 图例：true 居中、'left' 左对齐、false 不显示 */
  legend?: boolean | 'left';
  /** 横轴最多显示的标签数，默认 7 */
  maxXLabels?: number;
  /** 在每条线末端画空心点，默认 true */
  endDots?: boolean;
  className?: string;
}

const PAD = { t: 12, r: 12, b: 26 };

/** 折线 / 面积图（多序列）。悬停或键盘 ←→ 查看各点数值。结构与配色以 design/admin/Main、Analytics 为准。 */
export function LineChart({ title, labels, series, width = 640, height = 240, yFormat = formatCompact, valueFormat = formatCount, legend = true, maxXLabels = 7, endDots = true, className }: LineChartProps) {
  const uid = useId().replace(/[^a-zA-Z0-9]/g, '');
  const { ref, vw, scale } = useChartBox(width);
  const [active, setActive] = useState<number | null>(null);

  const n = labels.length;
  const values = series.flatMap((s) => s.data.filter((v): v is number => typeof v === 'number'));
  const sc = niceScale(Math.min(...values, 0), Math.max(...values, 0));
  const tickLabels = sc.ticks.map(yFormat);
  const left = Math.max(52, Math.ceil(Math.max(...tickLabels.map(textWidth))) + 16);
  const x0 = left;
  const x1 = vw - PAD.r;
  const y0 = PAD.t;
  const y1 = height - PAD.b;
  const xAt = (i: number) => (n <= 1 ? (x0 + x1) / 2 : x0 + ((x1 - x0) * i) / (n - 1));
  const yAt = (v: number) => y1 - ((v - sc.min) / (sc.max - sc.min || 1)) * (y1 - y0);
  const fx = (v: number) => Math.round(v * 10) / 10;

  const paths = series.map((s) => {
    let d = '';
    let pen = false;
    const segs: [number, number][] = [];
    s.data.forEach((v, i) => {
      if (typeof v !== 'number') {
        pen = false;
        return;
      }
      d += `${pen ? 'L' : 'M'}${fx(xAt(i))},${fx(yAt(v))} `;
      pen = true;
      segs.push([xAt(i), yAt(v)]);
    });
    const area = s.area && segs.length > 1 ? `${d}L${fx(segs[segs.length - 1][0])},${fx(yAt(Math.max(sc.min, 0)))} L${fx(segs[0][0])},${fx(yAt(Math.max(sc.min, 0)))} Z` : null;
    return { d: d.trim(), area, last: segs[segs.length - 1] };
  });

  // 横轴标签按可用宽度抽稀，窄屏下不重叠
  const labelSlot = labels.reduce((m, l) => Math.max(m, textWidth(l)), 24) + 14;
  const shown = pickLabels(n, Math.min(maxXLabels, Math.max(2, Math.floor((x1 - x0) / labelSlot))));
  const empty = values.length === 0;

  const onMove = (e: PointerEvent<SVGRectElement>) => {
    if (n === 0) return;
    const box = e.currentTarget.ownerSVGElement?.getBoundingClientRect();
    if (!box) return;
    const px = (e.clientX - box.left) / (box.width / vw);
    const i = n <= 1 ? 0 : Math.round(((px - x0) / (x1 - x0)) * (n - 1));
    setActive(Math.max(0, Math.min(n - 1, i)));
  };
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

  const activeRows =
    active === null
      ? []
      : series.map((s, i) => ({ color: cssColor(s.color, i), name: s.name, value: typeof s.data[active] === 'number' ? valueFormat(s.data[active] as number) : '-' }));
  const live = active === null ? '' : `${labels[active]}：${activeRows.map((r) => `${r.name} ${r.value}`).join('，')}`;

  return (
    <div className={cx('gp-chart-wrap', className)} style={{ display: 'flex', flexDirection: 'column', gap: 'var(--space-4)', minWidth: 0 }}>
      {legend && <Legend align={legend === 'left' ? 'left' : 'center'} items={series.map((s, i) => ({ name: s.name, color: s.color ?? `chart-${(i % 6) + 1}` }))} />}
      <div ref={ref} className="gp-chart" role="group" aria-label={title} tabIndex={0} onKeyDown={onKeyDown} onBlur={() => setActive(null)}>
        <svg viewBox={`0 0 ${vw} ${height}`} width="100%" role="img" aria-label={title}>
          <title>{title}</title>
          <g className="pa-ch-grid">
            {sc.ticks.slice(1).map((t) => (
              <line key={t} x1={x0} x2={x1} y1={fx(yAt(t))} y2={fx(yAt(t))} />
            ))}
          </g>
          <line className="pa-ch-axis" x1={x0} x2={x1} y1={fx(yAt(sc.ticks[0]))} y2={fx(yAt(sc.ticks[0]))} />
          <g textAnchor="end">
            {sc.ticks.map((t, i) => (
              <text key={t} x={x0 - 8} y={fx(yAt(t)) + 4}>
                {tickLabels[i]}
              </text>
            ))}
          </g>
          <g>
            {labels.map((l, i) =>
              shown.has(i) ? (
                <text key={i} x={fx(xAt(i))} y={height - 6} textAnchor={n > 1 && i === 0 ? 'start' : n > 1 && i === n - 1 ? 'end' : 'middle'}>
                  {l}
                </text>
              ) : null,
            )}
          </g>
          {active !== null && <line className="pa-ch-axis" x1={fx(xAt(active))} x2={fx(xAt(active))} y1={y0} y2={y1} />}
          <defs>
            {series.map((s, i) =>
              s.area ? (
                <linearGradient key={i} id={`${uid}-a${i}`} x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0" style={{ stopColor: cssColor(s.color, i), stopOpacity: 0.28 }} />
                  <stop offset=".5" style={{ stopColor: cssColor(s.color, i), stopOpacity: 0.1 }} />
                  <stop offset="1" style={{ stopColor: cssColor(s.color, i), stopOpacity: 0 }} />
                </linearGradient>
              ) : null,
            )}
          </defs>
          {paths.map((p, i) => (p.area ? <path key={`a${i}`} d={p.area} fill={`url(#${uid}-a${i})`} /> : null))}
          {paths.map((p, i) =>
            p.d ? (
              <path key={`l${i}`} d={p.d} fill="none" style={{ stroke: cssColor(series[i].color, i) }} strokeWidth={2} strokeLinejoin="round" strokeLinecap="round" strokeDasharray={series[i].dashed ? '5 4' : undefined} />
            ) : null,
          )}
          {endDots &&
            paths.map((p, i) =>
              p.last && !series[i].dashed ? <circle key={`e${i}`} cx={fx(p.last[0])} cy={fx(p.last[1])} r={3.5} style={{ fill: 'var(--bg-card)', stroke: cssColor(series[i].color, i) }} strokeWidth={2} /> : null,
            )}
          {active !== null &&
            series.map((s, i) => {
              const v = s.data[active];
              return typeof v === 'number' ? <circle key={`h${i}`} cx={fx(xAt(active))} cy={fx(yAt(v))} r={4} style={{ fill: cssColor(s.color, i), stroke: 'var(--bg-card)' }} strokeWidth={2} /> : null;
            })}
          <rect className="gp-chart-hit" x={x0} y={y0} width={Math.max(0, x1 - x0)} height={y1 - y0} onPointerMove={onMove} onPointerDown={onMove} onPointerLeave={() => setActive(null)} />
        </svg>
        {empty && <div className="gp-chart-empty">{M.chart.empty}</div>}
        {active !== null && !empty && <ChartTip x={xAt(active) * scale} y={height * scale * 0.12} boxWidth={vw * scale} head={labels[active]} rows={activeRows} />}
        <span className="gp-sr-only" aria-live="polite">
          {live}
        </span>
      </div>
    </div>
  );
}
