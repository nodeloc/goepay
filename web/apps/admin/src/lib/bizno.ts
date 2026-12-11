/**
 * 生成前端幂等键：`前缀-时间-随机`（字母数字与 `-`，符合后端单号规则）。
 * 在打开弹窗时生成一次，弹窗内重试复用同一个，避免网络超时后重复提交造成重复退款 / 重复调账。
 */
export function newBizNo(prefix: string): string {
  const d = new Date();
  const p = (n: number, w = 2) => String(n).padStart(w, '0');
  const ts = `${d.getFullYear()}${p(d.getMonth() + 1)}${p(d.getDate())}${p(d.getHours())}${p(d.getMinutes())}${p(d.getSeconds())}`;
  const rnd = new Uint32Array(1);
  crypto.getRandomValues(rnd);
  return `${prefix}-${ts}-${rnd[0].toString(36).padStart(7, '0')}`;
}
