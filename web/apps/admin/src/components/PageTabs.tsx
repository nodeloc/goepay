import { Tabs, type TabItem } from '@goepay/ui';
import type { ReactNode } from 'react';
import { useSearchParams } from 'react-router';

/**
 * 同一功能下的几张表（如「保证金账户 / 保证金流水」）：页签写在 URL 的 `tab` 上，可刷新、可分享。
 * 切换页签时清掉其它查询参数（各表的筛选项互不相同）。返回当前页签与页签条。
 */
export function usePageTab<K extends string>(items: TabItem<K>[], label: string): [K, ReactNode, (k: K, params?: Record<string, string>) => void] {
  const [sp, setSp] = useSearchParams();
  const raw = sp.get('tab');
  const cur = (items.find((it) => it.key === raw)?.key ?? items[0].key) as K;
  const go = (k: K, params?: Record<string, string>) => {
    const n = new URLSearchParams(params);
    if (k !== items[0].key) n.set('tab', k);
    setSp(n);
  };
  const bar = <Tabs aria-label={label} items={items} value={cur} onChange={(k) => go(k)} />;
  return [cur, bar, go];
}
