import { M, type SelectOption } from '@goepay/ui';
import type { Dict } from './types';

const ALL = M.common.all;

/**
 * 字典枚举（`GET /dict` 的 enums）→ 下拉选项，值统一为字符串（与 URL 过滤项同步）。
 * `all` 为 true 时最前面加「全部」（空串）；传字符串可自定义文案。
 */
export function enumOptions(dict: Dict | undefined, key: string, all: boolean | string = true): SelectOption[] {
  const list = dict?.enums[key] ?? [];
  const opts = list.map((o) => ({ value: String(o.value), label: o.label }));
  return all ? [{ value: '', label: typeof all === 'string' ? all : ALL }, ...opts] : opts;
}

/** 字典枚举的中文名；未知值原样返回。 */
export function enumLabel(dict: Dict | undefined, key: string, value: string | number | null | undefined): string {
  if (value === null || value === undefined || value === '') return '-';
  const hit = dict?.enums[key]?.find((o) => String(o.value) === String(value));
  return hit ? hit.label : String(value);
}

/** 支付方式下拉（值为 ID 字符串）。 */
export function payTypeOptions(dict: Dict | undefined, all: boolean | string = true): SelectOption[] {
  const opts = (dict?.pay_types ?? []).map((p) => ({ value: String(p.id), label: p.status ? p.show_name : `${p.show_name}（已停用）` }));
  return all ? [{ value: '', label: typeof all === 'string' ? all : ALL }, ...opts] : opts;
}

/** 通道下拉（值为 ID 字符串）；`payTypeId` 限定支付方式。 */
export function channelOptions(dict: Dict | undefined, all: boolean | string = true, payTypeId?: number | string): SelectOption[] {
  const list = (dict?.channels ?? []).filter((c) => payTypeId === undefined || payTypeId === '' || String(c.pay_type_id) === String(payTypeId));
  const opts = list.map((c) => ({ value: String(c.id), label: `#${c.id} ${c.name}${c.status ? '' : '（已关闭）'}` }));
  return all ? [{ value: '', label: typeof all === 'string' ? all : ALL }, ...opts] : opts;
}

/** 商户组下拉（值为 ID 字符串，0 为默认组）。 */
export function groupOptions(dict: Dict | undefined, all: boolean | string = true): SelectOption[] {
  const opts = (dict?.groups ?? []).map((g) => ({ value: String(g.id), label: g.name }));
  return all ? [{ value: '', label: typeof all === 'string' ? all : ALL }, ...opts] : opts;
}

/** 按 ID 取支付方式。 */
export function payTypeOf(dict: Dict | undefined, id: number | null | undefined) {
  return dict?.pay_types.find((p) => p.id === id);
}

/** 按 ID 取通道。 */
export function channelOf(dict: Dict | undefined, id: number | null | undefined) {
  return dict?.channels.find((c) => c.id === id);
}

/** 商户展示：`1012 shop@example.com`。 */
export function merchantText(id: number | null | undefined, name?: string | null): string {
  if (id === null || id === undefined) return '-';
  if (id === 0) return '平台';
  return name && name !== String(id) ? `${id} ${name}` : String(id);
}

/** 资金流水类型的补充名称：字典（GET /dict 的 balance_biz）之外的扩展功能类型。 */
const BALANCE_BIZ_EXTRA: Record<string, string> = {
  order_freeze: '订单冻结',
  order_unfreeze: '订单解冻',
  inner_transfer_out: '站内转账转出',
  inner_transfer_fee: '站内转账手续费',
  inner_transfer_in: '站内转账转入',
  group_buy: '购买用户组',
  deposit_in: '划入保证金',
  deposit_out: '保证金转回',
  invite_rebate: '邀请返利',
  invite_reverse: '邀请返利冲回',
  profit_share: '分账预扣',
  profit_share_return: '分账退回',
};

/** 资金流水类型的中文名：字典 → 补充表 → 原值。 */
export function balanceBizLabel(dict: Dict | undefined, v: string): string {
  const hit = dict?.enums.balance_biz?.find((o) => String(o.value) === v);
  return hit ? hit.label : (BALANCE_BIZ_EXTRA[v] ?? v);
}
