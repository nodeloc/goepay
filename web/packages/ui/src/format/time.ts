import { M } from '../locale';

export type TimeInput = string | number | Date | null | undefined;

function toDate(v: TimeInput): Date | null {
  if (v === null || v === undefined || v === '') return null;
  const d = v instanceof Date ? v : new Date(v);
  return Number.isNaN(d.getTime()) ? null : d;
}

const p2 = (n: number) => String(n).padStart(2, '0');

/** 本地时区 `YYYY-MM-DD HH:mm:ss`（后端给 RFC3339）。空值 / 非法值 → `-`。 */
export function formatTime(v: TimeInput, empty = '-'): string {
  const d = toDate(v);
  if (!d) return empty;
  return `${formatDate(d)} ${p2(d.getHours())}:${p2(d.getMinutes())}:${p2(d.getSeconds())}`;
}

/** 本地时区 `YYYY-MM-DD`。 */
export function formatDate(v: TimeInput, empty = '-'): string {
  const d = toDate(v);
  if (!d) return empty;
  return `${d.getFullYear()}-${p2(d.getMonth() + 1)}-${p2(d.getDate())}`;
}

/** 本地时区 `MM-DD`（图表横轴）。 */
export function formatDay(v: TimeInput, empty = '-'): string {
  const d = toDate(v);
  if (!d) return empty;
  return `${p2(d.getMonth() + 1)}-${p2(d.getDate())}`;
}

/** 本地时区 `HH:mm:ss`。 */
export function formatClock(v: TimeInput, empty = '-'): string {
  const d = toDate(v);
  if (!d) return empty;
  return `${p2(d.getHours())}:${p2(d.getMinutes())}:${p2(d.getSeconds())}`;
}

/** 相对时间：`3 分钟前`、`2 小时后`；超过 30 天退回 `YYYY-MM-DD`。 */
export function formatRelative(v: TimeInput, now: Date = new Date(), empty = '-'): string {
  const d = toDate(v);
  if (!d) return empty;
  const diff = Math.round((now.getTime() - d.getTime()) / 1000);
  const abs = Math.abs(diff);
  const past = diff >= 0;
  const T = M.time;
  if (abs < 10) return T.justNow;
  if (abs < 60) return past ? T.secondsAgo(abs) : T.inSeconds(abs);
  if (abs < 3600) return past ? T.minutesAgo(Math.floor(abs / 60)) : T.inMinutes(Math.floor(abs / 60));
  if (abs < 86400) return past ? T.hoursAgo(Math.floor(abs / 3600)) : T.inHours(Math.floor(abs / 3600));
  if (abs < 86400 * 30) return past ? T.daysAgo(Math.floor(abs / 86400)) : T.inDays(Math.floor(abs / 86400));
  return formatDate(d);
}

export interface DateRange {
  /** `YYYY-MM-DD`，本地时区；空串表示不限 */
  from: string;
  to: string;
}

export type RangePreset = 'today' | 'yesterday' | 'last7' | 'last30';

/** 快捷日期范围（含当天，本地时区）。 */
export function presetRange(preset: RangePreset, now: Date = new Date()): DateRange {
  const day = (offset: number) => {
    const d = new Date(now.getFullYear(), now.getMonth(), now.getDate() + offset);
    return formatDate(d);
  };
  switch (preset) {
    case 'today':
      return { from: day(0), to: day(0) };
    case 'yesterday':
      return { from: day(-1), to: day(-1) };
    case 'last7':
      return { from: day(-6), to: day(0) };
    case 'last30':
      return { from: day(-29), to: day(0) };
  }
}

/**
 * 把本地日期范围换算成 RFC3339 时间区间 `[start, end)`，用于传给后端的时间过滤参数。
 * `to` 取次日零点，因此范围包含结束当天。
 */
export function rangeToRFC3339(range: DateRange): { start: string; end: string } {
  const parse = (s: string, addDays: number): string => {
    const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s);
    if (!m) return '';
    return new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]) + addDays).toISOString();
  };
  return { start: parse(range.from, 0), end: parse(range.to, 1) };
}
