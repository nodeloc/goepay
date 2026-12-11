/** 脱敏工具。只用于展示；不要把脱敏结果回传后端。 */

/** 手机号：`13812342046` → `138****2046`。 */
export function maskPhone(v: string | null | undefined, empty = '-'): string {
  if (!v) return empty;
  const s = v.trim();
  if (s.length < 7) return s.length <= 2 ? s : `${s[0]}${'*'.repeat(s.length - 2)}${s[s.length - 1]}`;
  return `${s.slice(0, 3)}****${s.slice(-4)}`;
}

/** 邮箱：`zhaokai@example.com` → `zha***@example.com`。 */
export function maskEmail(v: string | null | undefined, empty = '-'): string {
  if (!v) return empty;
  const at = v.lastIndexOf('@');
  if (at <= 0) return v;
  const name = v.slice(0, at);
  const keep = name.length <= 3 ? 1 : 3;
  return `${name.slice(0, keep)}***${v.slice(at)}`;
}

/** 密钥：保留首尾各 4 位，中间用 • 代替：`a8f2••••••••••••3c91`。 */
export function maskSecret(v: string | null | undefined, empty = '-'): string {
  if (!v) return empty;
  if (v.length <= 8) return '•'.repeat(v.length);
  return `${v.slice(0, 4)}${'•'.repeat(Math.min(16, v.length - 8))}${v.slice(-4)}`;
}

/** 银行卡 / 收款账号：保留后 4 位：`**** 6612`。 */
export function maskAccount(v: string | null | undefined, empty = '-'): string {
  if (!v) return empty;
  const s = v.replace(/\s+/g, '');
  if (s.includes('@')) return maskEmail(s);
  if (s.length <= 4) return s;
  return `**** ${s.slice(-4)}`;
}

/** 姓名：`陈立` → `陈*`，`欧阳娜娜` → `欧**娜`。 */
export function maskName(v: string | null | undefined, empty = '-'): string {
  if (!v) return empty;
  const chars = Array.from(v);
  if (chars.length <= 1) return v;
  if (chars.length === 2) return `${chars[0]}*`;
  return `${chars[0]}${'*'.repeat(chars.length - 2)}${chars[chars.length - 1]}`;
}

/** 长串居中省略：`o7Lq3t…X2wQ`（买家账号、openid）。 */
export function ellipsisMiddle(v: string | null | undefined, head = 6, tail = 4, empty = '-'): string {
  if (!v) return empty;
  if (v.length <= head + tail + 1) return v;
  return `${v.slice(0, head)}…${v.slice(-tail)}`;
}
