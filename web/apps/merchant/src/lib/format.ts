import { ApiError, formatRate, type DateRange } from '@goepay/ui';

/** 业务码（docs/CONSOLE_API_MERCHANT.md 1.2）。 */
export const CODE = {
  balanceLow: 1001,
  totpRequired: 1002,
  locked: 1003,
  badPassword: 1101,
  noPassword: 1102,
  badEmailCode: 1103,
  /** 登录邮箱尚未验证归属：不能绑定其它登录方式 / 开启密钥登录（到「安全设置」验证邮箱） */
  emailUnverified: 1104,
  /** 14：快捷登录 state 失效 / 绑定票据失效 / 该方式未开放 */
  oauthState: 1201,
  bindTicket: 1202,
  oauthClosed: 1203,
  /** 13：功能未开放 / 超出限额 / 请求编号冲突 / 需要先实名 */
  featureClosed: 1401,
  overLimit: 1402,
  requestConflict: 1403,
  needRealname: 1404,
} as const;

export const isCode = (err: unknown, code: number): boolean => err instanceof ApiError && err.code === code;

/** 金额输入是否合法：正数、最多两位小数。 */
export function isAmount(v: string): boolean {
  return /^\d{1,9}(\.\d{1,2})?$/.test(v.trim()) && Number(v) > 0;
}

/** 把金额输入限制为数字与一个小数点、两位小数（输入过程中调用）。 */
export function cleanAmount(v: string): string {
  const s = v.replace(/[^\d.]/g, '');
  const i = s.indexOf('.');
  if (i < 0) return s.slice(0, 9);
  return `${s.slice(0, i).slice(0, 9) || '0'}.${s.slice(i + 1).replace(/\./g, '').slice(0, 2)}`;
}

/**
 * 比较两个「元」字符串（不经过浮点）：a > b 返回正数。
 * 只用于表单校验提示，金额计算一律由后端完成。
 */
export function compareAmount(a: string, b: string): number {
  const cents = (v: string): bigint => {
    const m = /^(-?)(\d+)(?:\.(\d{0,2}))?/.exec(v.trim());
    if (!m) return 0n;
    const n = BigInt(m[2]) * 100n + BigInt((m[3] ?? '').padEnd(2, '0'));
    return m[1] ? -n : n;
  };
  const d = cents(a) - cents(b);
  return d > 0n ? 1 : d < 0n ? -1 : 0;
}

export const isZeroAmount = (v: string | null | undefined): boolean => !v || compareAmount(v, '0') === 0;

/** 费率区间：两端相等只显示一个值。 */
export function rateRange(min: string, max: string): string {
  return min === max ? formatRate(min) : `${formatRate(min)} – ${formatRate(max)}`;
}

/** useList 过滤项里的 `created_from` / `created_to`（YYYY-MM-DD）与 DateRangePicker 的值互转。 */
export const toRange = (f: { created_from: string; created_to: string }): DateRange => ({ from: f.created_from, to: f.created_to });

/** 生成前端幂等键：`前缀-时间-随机`（字母数字与 `-`，符合后端单号规则）。 */
export function newBizNo(prefix: string): string {
  const d = new Date();
  const p = (n: number, w = 2) => String(n).padStart(w, '0');
  const ts = `${d.getFullYear()}${p(d.getMonth() + 1)}${p(d.getDate())}${p(d.getHours())}${p(d.getMinutes())}${p(d.getSeconds())}`;
  const rnd = new Uint32Array(1);
  crypto.getRandomValues(rnd);
  return `${prefix}-${ts}-${rnd[0].toString(36).padStart(7, '0')}`;
}

/** 粗略识别 UA 里的浏览器与系统，仅用于会话列表展示。 */
export function describeUA(ua: string): string {
  if (!ua) return '-';
  const browser = /Edg\//.test(ua) ? 'Edge' : /Chrome\//.test(ua) ? 'Chrome' : /Firefox\//.test(ua) ? 'Firefox' : /Safari\//.test(ua) ? 'Safari' : /curl\//.test(ua) ? 'curl' : '';
  const os = /Windows/.test(ua) ? 'Windows' : /Android/.test(ua) ? 'Android' : /iPhone|iPad/.test(ua) ? 'iOS' : /Mac OS X/.test(ua) ? 'macOS' : /Linux/.test(ua) ? 'Linux' : '';
  const s = [browser, os].filter(Boolean).join(' · ');
  return s || ua.slice(0, 40);
}

/** 站点开发文档地址：接口根地址下的 `doc`。 */
export function docsUrl(apiUrl: string): string {
  try {
    return new URL('doc', apiUrl.endsWith('/') ? apiUrl : `${apiUrl}/`).toString();
  } catch {
    return '/doc';
  }
}

/**
 * 写操作的幂等请求编号（13 节 `request_id`）：打开确认框时生成一个，网络失败重试时沿用，成功后再换新的。
 * 8–64 位字母、数字、`_`、`-`。
 */
export function newRequestId(): string {
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID();
  const b = new Uint8Array(16);
  crypto.getRandomValues(b);
  return Array.from(b, (x) => x.toString(16).padStart(2, '0')).join('');
}

/** 中国大陆 11 位手机号。 */
export const isMobile = (v: string): boolean => /^1\d{10}$/.test(v.trim());

/** 被平台规则关闭的功能与原因的中文名（13 节 `restricted`）。 */
export const RESTRICT_TEXT = {
  feature: { pay: '收款', settle: '结算', transfer: '代付' } as Record<string, string>,
  reason: { realname: '尚未完成实名认证', deposit: '保证金未缴足' } as Record<string, string>,
};
