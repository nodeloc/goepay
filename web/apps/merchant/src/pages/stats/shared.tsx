import { formatDate, presetRange, type DateRange } from '@goepay/ui';
import { useSearchParams } from 'react-router';

/** 统计页的日期区间：保存在 URL（from / to），默认最近 30 天；后端单次最多 366 天。 */
export function useStatRange(): [DateRange, (r: DateRange) => void] {
  const [sp, setSp] = useSearchParams();
  const def = presetRange('last30');
  const range = { from: sp.get('from') || def.from, to: sp.get('to') || def.to };
  const set = (r: DateRange) =>
    setSp(
      (prev) => {
        const out = new URLSearchParams(prev);
        for (const k of ['from', 'to'] as const) {
          if (r[k] && r[k] !== def[k]) out.set(k, r[k]);
          else out.delete(k);
        }
        return out;
      },
      { replace: true },
    );
  return [range, set];
}

export const today = () => formatDate(new Date());

/** 商户可见的统计指标（不含平台利润）。 */
export interface MerchantMetrics {
  order_count: number;
  paid_count: number;
  success_rate: string;
  paid_amount: string;
  merchant_amount: string;
  refund_count: number;
  refund_amount: string;
  net_amount: string;
}

/** 纵轴金额刻度（与概览页一致：万以上缩写）。 */
export function axisMoney(n: number): string {
  const abs = Math.abs(n);
  if (abs >= 10_000) return `${(n / 10_000).toFixed(abs >= 100_000 ? 0 : 1)}万`;
  return n.toFixed(abs > 0 && abs < 10 ? 2 : 0).replace(/\.00$/, '');
}
