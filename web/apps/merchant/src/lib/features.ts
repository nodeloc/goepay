import type { MenuGroup, Paged } from '@goepay/ui';
import { useMemo } from 'react';
import type { DepositView, GroupOverview, InnerTransferConfig, InviteOverview, NoticeConfig, PSOrder, PSReceiver, RealnameState, SubChannel, SubChannelConfig } from '../types';
import { isZeroAmount } from './format';
import { useGet } from './query';

/** 扩展功能的读接口缓存 5 分钟；页面用同一个 queryKey（`useGet(path)`），写操作后 invalidate 即同步刷新菜单。 */
const STALE = 5 * 60_000;

/**
 * 扩展功能的菜单项是否显示（menu.ts 里的 key → 是否显示）。
 *
 * 平台没有开放、本商户也没有历史数据的功能不显示入口（13 节「读接口带 open 字段，前端据此隐藏入口」、
 * 15 节「没有开启时不需要展示入口」）。直接打开页面地址时页面仍可访问，并会提示「未开放」。
 * 接口还没返回时先不显示；接口出错时按显示处理（不因为网络问题把入口藏起来）。
 *
 * `pending` 为 true（账号待审核）时只查实名认证：其余接口后端一律 403，不必请求，对应入口也不显示。
 */
export function useFeatureMenu(menu: MenuGroup[], pending = false): MenuGroup[] {
  const opt = { staleTime: STALE, enabled: !pending };
  const inner = useGet<InnerTransferConfig>('/inner-transfer/config', undefined, opt);
  const group = useGet<GroupOverview>('/group', undefined, opt);
  const deposit = useGet<DepositView>('/deposit', undefined, opt);
  const invite = useGet<InviteOverview>('/invite', undefined, opt);
  const realname = useGet<RealnameState>('/realname', undefined, { staleTime: STALE });
  const psReceivers = useGet<{ items: PSReceiver[]; receiver_open: boolean }>('/profit-share/receivers', undefined, opt);
  const psOrders = useGet<Paged<PSOrder>>('/profit-share/orders', { page: 1, page_size: 1 }, opt);
  const subs = useGet<{ items: SubChannel[] }>('/sub-channels', undefined, opt);
  const subCfg = useGet<SubChannelConfig>('/sub-channels/config', undefined, opt);
  const notice = useGet<NoticeConfig>('/notice/config', undefined, opt);

  // 每个键：undefined = 还不知道（隐藏）；出错 = 显示（待审核时没有发请求，一律隐藏）
  const show = (q: { isError: boolean }, v: boolean | undefined, off = pending) => (off ? false : q.isError ? true : v === true);
  const visible: Record<string, boolean> = {
    'inner-transfers': show(inner, inner.data?.open),
    level: show(group, group.data ? group.data.open || group.data.current.purchased : undefined),
    deposit: show(deposit, deposit.data ? deposit.data.open || !isZeroAmount(deposit.data.required) || !isZeroAmount(deposit.data.balance) : undefined),
    invite: show(invite, invite.data ? invite.data.rules.open || invite.data.code_quota > 0 || invite.data.invitee_count > 0 : undefined),
    certification: show(realname, realname.data ? realname.data.open || realname.data.latest != null || realname.data.require_pay || realname.data.require_settle : undefined, false),
    'ps-receivers': show(psReceivers, psReceivers.data ? psReceivers.data.receiver_open || psReceivers.data.items.length > 0 : undefined),
    'ps-records': show(psOrders, psOrders.data && psReceivers.data ? psOrders.data.total > 0 || psReceivers.data.receiver_open || psReceivers.data.items.length > 0 : undefined),
    'dev-sub-channels': show(subs, subs.data && subCfg.data ? subs.data.items.length > 0 || subCfg.data.self_service : undefined),
    notifications: show(notice, notice.data?.open),
  };
  const key = JSON.stringify(visible);

  return useMemo(() => {
    const v = JSON.parse(key) as Record<string, boolean>;
    return menu
      .map((g) => (g.items ? { ...g, items: g.items.filter((l) => v[l.key] !== false) } : g))
      .filter((g) => !g.items || g.items.length > 0);
  }, [menu, key]);
}
