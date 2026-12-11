/**
 * 金额格式化。后端金额一律是「元」的十进制字符串（如 "12.30"），
 * 这里只做字符串层面的千分位处理，不经过浮点，避免精度问题。
 */

const DEC = /^([+-]?)(\d+)(?:\.(\d+))?$/;

export interface MoneyOptions {
  /** 货币符号，默认 `¥`；传 `''` 不显示 */
  symbol?: string;
  /** 正数是否显示 `+`（流水的收入方向） */
  sign?: boolean;
  /** 空值占位，默认 `-` */
  empty?: string;
  /** 小数位，默认 2 */
  digits?: number;
}

function group(int: string): string {
  return int.replace(/\B(?=(\d{3})+(?!\d))/g, ',');
}

/** `formatMoney("12846")` → `¥12,846.00`；`formatMoney("-5.97")` → `-¥5.97`；空值 → `-`。 */
export function formatMoney(value: string | number | null | undefined, opts: MoneyOptions = {}): string {
  const { symbol = '¥', sign = false, empty = '-', digits = 2 } = opts;
  if (value === null || value === undefined || value === '') return empty;
  const raw = typeof value === 'number' ? (Number.isFinite(value) ? value.toFixed(digits) : '') : value.trim().replace(/,/g, '');
  const m = DEC.exec(raw);
  if (!m) return empty;
  const neg = m[1] === '-';
  const int = m[2].replace(/^0+(?=\d)/, '');
  const frac = (m[3] ?? '').padEnd(digits, '0').slice(0, digits);
  const zero = /^0*$/.test(int) && /^0*$/.test(frac);
  const prefix = neg && !zero ? '-' : sign && !zero ? '+' : '';
  return `${prefix}${symbol}${group(int)}${digits > 0 ? `.${frac}` : ''}`;
}

/** 整数千分位：`formatCount(18402)` → `18,402`。 */
export function formatCount(value: number | string | null | undefined, empty = '-'): string {
  if (value === null || value === undefined || value === '') return empty;
  const s = String(value).trim();
  if (!/^-?\d+$/.test(s)) return s;
  return s.startsWith('-') ? `-${group(s.slice(1))}` : group(s);
}

/** 费率：后端给百分比字符串（"98.50"），展示为 `98.5%`（去掉多余的 0）。 */
export function formatRate(value: string | number | null | undefined, empty = '-'): string {
  if (value === null || value === undefined || value === '') return empty;
  const s = String(value).trim();
  if (!/^-?\d+(\.\d+)?$/.test(s)) return empty;
  const t = s.includes('.') ? s.replace(/0+$/, '').replace(/\.$/, '') : s;
  return `${t}%`;
}

/** 百分比（图表、占比）：`formatPercent(0.913)` → `91.3%`。 */
export function formatPercent(ratio: number | null | undefined, digits = 1, empty = '-'): string {
  if (ratio === null || ratio === undefined || !Number.isFinite(ratio)) return empty;
  return `${(ratio * 100).toFixed(digits)}%`;
}

/** 图表坐标轴的紧凑数字：`16000` → `1.6万`，`8000` → `8,000`。 */
export function formatCompact(n: number): string {
  const abs = Math.abs(n);
  if (abs >= 1e8) return `${trim(n / 1e8)}亿`;
  if (abs >= 1e4) return `${trim(n / 1e4)}万`;
  return group(String(Math.round(n * 100) / 100));
}

function trim(n: number): string {
  return String(Math.round(n * 100) / 100);
}

/** 把元字符串转成 number（仅供图表使用，不要用于金额计算）。 */
export function moneyToNumber(value: string | number | null | undefined): number {
  if (typeof value === 'number') return Number.isFinite(value) ? value : 0;
  if (!value) return 0;
  const n = Number(value.replace(/,/g, ''));
  return Number.isFinite(n) ? n : 0;
}
