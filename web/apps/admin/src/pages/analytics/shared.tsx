import { DateRangePicker, Empty, ErrorState, Input, Skeleton, formatDate, presetRange, type DateRange } from '@goepay/ui';
import type { UseQueryResult } from '@tanstack/react-query';
import { useState, type ReactNode } from 'react';
import { useSearchParams } from 'react-router';
import '../dashboard/dashboard.css';

/**
 * 统计补充页（地区 / 支付用户 / 代付 / 投诉）的公共件：URL 同步的筛选参数、页头、商户号输入、横向条形图。
 * 样式沿用交易统计页（dashboard.css 的 an-* / db-*）。
 */

/** 最近 days 天（含今天）。 */
export function lastDays(days: number): DateRange {
  if (days === 7) return presetRange('last7');
  if (days === 30) return presetRange('last30');
  const now = new Date();
  return { from: formatDate(new Date(now.getFullYear(), now.getMonth(), now.getDate() - (days - 1))), to: formatDate(now) };
}

/**
 * 把一组筛选参数放在 URL 查询串里（刷新、分享链接可还原）。值等于默认值时从 URL 删除。
 * 返回当前值与立即生效的修改函数。
 */
export function useUrlState<K extends string>(defaults: Record<K, string>): [Record<K, string>, (patch: Partial<Record<K, string>>) => void] {
  const [sp, setSp] = useSearchParams();
  const values = { ...defaults };
  for (const k of Object.keys(defaults) as K[]) {
    const v = sp.get(k);
    if (v !== null) values[k] = v;
  }
  const patch = (p: Partial<Record<K, string>>) =>
    setSp(
      (prev) => {
        const out = new URLSearchParams(prev);
        for (const [k, v] of Object.entries(p) as [K, string | undefined][]) {
          if (!v || v === defaults[k]) out.delete(k);
          else out.set(k, v);
        }
        out.delete('page');
        return out;
      },
      { replace: true },
    );
  return [values, patch];
}

/** 统计页页头：标题 + 日期区间 + 筛选项 + 右侧操作。 */
export function StatHead({ title, range, onRange, children, actions }: { title: string; range: DateRange; onRange: (r: DateRange) => void; children?: ReactNode; actions?: ReactNode }) {
  return (
    <div className="an-head">
      <h1>{title}</h1>
      <DateRangePicker value={range} max={formatDate(new Date())} onChange={(r) => r.from && r.to && onRange(r)} />
      {children}
      {actions && <div className="an-actions">{actions}</div>}
    </div>
  );
}

/** 失焦或回车时生效的文本筛选框（商户号只保留数字）。 */
export function CommitInput({ value, onCommit, label, placeholder, numeric }: { value: string; onCommit: (v: string) => void; label: string; placeholder?: string; numeric?: boolean }) {
  const [draft, setDraft] = useState<{ base: string; v: string }>({ base: value, v: value });
  const cur = draft.base === value ? draft.v : value;
  const commit = () => {
    const v = numeric ? cur.trim().replace(/\D/g, '') : cur.trim();
    if (v !== value) onCommit(v);
  };
  return (
    <Input
      wrapClassName="an-filter"
      aria-label={label}
      placeholder={placeholder ?? label}
      inputMode={numeric ? 'numeric' : undefined}
      value={cur}
      onValueChange={(v) => setDraft({ base: value, v })}
      onBlur={commit}
      onKeyDown={(e) => e.key === 'Enter' && commit()}
    />
  );
}

export interface BarItem {
  key: string;
  label: ReactNode;
  /** 标签后的小字（笔数等） */
  sub?: ReactNode;
  /** 右侧数值文本 */
  value: ReactNode;
  /** 条长（0 ~ 100） */
  pct: number;
}

/** 横向条形图（与交易统计页「支付方式构成」同款）。 */
export function Bars({ items, empty, label }: { items: BarItem[]; empty: string; label: string }) {
  if (items.length === 0) return <Empty>{empty}</Empty>;
  return (
    <div className="an-bars" role="list" aria-label={label}>
      {items.map((r, i) => (
        <div key={r.key} className="an-bar" role="listitem">
          <div className="an-bar-row">
            <span>
              {r.label} {r.sub !== undefined && <small>{r.sub}</small>}
            </span>
            <span className="an-bar-val">{r.value}</span>
          </div>
          <div className="an-bar-track" aria-hidden="true">
            <i style={{ width: `${Math.max(0, Math.min(100, r.pct))}%`, background: `var(--chart-${(i % 6) + 1})` }} />
          </div>
        </div>
      ))}
    </div>
  );
}

/** 查询的加载 / 出错占位；数据就绪时渲染 children。 */
export function QueryBox<T>({ q, height = 200, children }: { q: UseQueryResult<T>; height?: number; children: (data: T) => ReactNode }) {
  if (q.isError) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  if (q.data === undefined) return <Skeleton height={height} />;
  return <>{children(q.data)}</>;
}
