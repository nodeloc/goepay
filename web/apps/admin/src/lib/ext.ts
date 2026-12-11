import { M, type SelectOption, type Tone } from '@goepay/ui';
import type { GrowthDict, Opt, PsDict } from './ext-types';
import { useGet } from './query';

/** 商户增值的枚举（`GET /growth/dict`），会话内基本不变。 */
export function useGrowthDict(): GrowthDict | undefined {
  return useGet<GrowthDict>('/growth/dict', undefined, { staleTime: 10 * 60_000 }).data;
}

/** 分账与子通道的枚举（`GET /profit-share/dict`，需要 profitshare.view）。 */
export function usePsDict(enabled = true): PsDict | undefined {
  return useGet<PsDict>('/profit-share/dict', undefined, { staleTime: 10 * 60_000, enabled }).data;
}

/** 枚举 → 下拉选项（值统一为字符串）；`all` 为真时最前面加「全部」。 */
export function optOptions(list: Opt[] | undefined, all: boolean | string = true): SelectOption[] {
  const opts = (list ?? []).map((o) => ({ value: String(o.value), label: o.label }));
  return all ? [{ value: '', label: typeof all === 'string' ? all : M.common.all }, ...opts] : opts;
}

/** 枚举值的中文名；未知值原样返回。 */
export function optLabel(list: Opt[] | undefined, v: string | number | null | undefined): string {
  if (v === null || v === undefined || v === '') return '-';
  return list?.find((o) => String(o.value) === String(v))?.label ?? String(v);
}

/** 实名申请状态：0 待审核 1 已通过 2 已驳回 3 已撤回 4 已失效。 */
export const REALNAME_TONE: Record<number, Tone> = { 0: 'warning', 1: 'success', 2: 'danger', 3: 'neutral', 4: 'neutral' };

/** 子通道状态：0 已停用 1 已启用 2 待审核 3 已驳回。 */
export const SUB_TONE: Record<number, Tone> = { 0: 'neutral', 1: 'success', 2: 'warning', 3: 'danger' };

/** 分账单状态：0 待分账 1 处理中 2 分账成功 3 分账失败 4 已取消 5 已回退。 */
export const PS_TONE: Record<number, Tone> = { 0: 'info', 1: 'info', 2: 'success', 3: 'danger', 4: 'neutral', 5: 'warning' };

/** 分账明细：0 待分账 1 成功 2 失败 3 已取消。 */
export const PS_ITEM_TONE: Record<number, Tone> = { 0: 'info', 1: 'success', 2: 'danger', 3: 'neutral' };

/** 解冻：0 无需解冻 1 待解冻 2 已解冻 3 解冻失败。 */
export const PS_FINISH_TONE: Record<number, Tone> = { 0: 'neutral', 1: 'info', 2: 'success', 3: 'danger' };

/** 返利：0 待入账 1 已入账 2 已取消。 */
export const REBATE_TONE: Record<number, Tone> = { 0: 'info', 1: 'success', 2: 'neutral' };

/** 投递 / 短信：0 投递中 1 成功 2 失败 / 已放弃。 */
export const SEND_TONE: Record<number, Tone> = { 0: 'info', 1: 'success', 2: 'danger' };

/** 门禁关闭的开关：1 收款 2 结算 3 代付。 */
export const GATE_KIND: Record<number, string> = { 1: '收款', 2: '结算', 3: '代付' };

/** 门禁原因（逗号连接）。 */
export function gateReason(r: string): string {
  return r
    .split(',')
    .filter(Boolean)
    .map((x) => (x === 'realname' ? '未实名' : x === 'deposit' ? '保证金未缴足' : x))
    .join('、');
}

/** 金额输入（最多两位小数）。 */
export const MONEY_RE = /^\d+(\.\d{1,2})?$/;

/** 只保留数字（商户号等输入框）。 */
export const digits = (v: string) => v.replace(/\D/g, '');
