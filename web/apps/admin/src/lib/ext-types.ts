/**
 * 扩展功能（docs/CONSOLE_API_ADMIN.md 第 21~23 节）的数据类型：商户增值、分账与子通道、账户与触达。
 * 金额为元字符串、比例为百分比字符串、时间为 RFC3339。只列页面用到的字段。
 */
import type { PluginInput } from './types';

export interface Opt<V = number | string> {
  value: V;
  label: string;
}

// ---------- 商户增值（21） ----------

export interface GrowthDict {
  balance_biz: Opt<string>[];
  group_order_kind: Opt<number>[];
  deposit_biz: Opt<string>[];
  rebate_kind: Opt<number>[];
  rebate_status: Opt<number>[];
  invite_source: Opt<number>[];
  realname_kind: Opt<number>[];
  realname_status: Opt<number>[];
  id_type: Opt<number>[];
  gate_kind: Opt<number>[];
}

export interface InnerTransfer {
  transfer_no: string;
  from_id: number;
  from_name: string;
  to_id: number;
  to_name: string;
  amount: string;
  fee: string;
  remark: string;
  client_ip: string;
  trade_date: string;
  created_at: string;
}

export interface GroupPlan {
  group_id: number;
  group_name: string;
  configured: boolean;
  buyable: boolean;
  price: string;
  duration_days: number;
  sort: number;
  description: string;
  updated_at: string | null;
}

export interface GroupOrder {
  order_no: string;
  merchant_id: number;
  merchant_name: string;
  kind: number;
  kind_name: string;
  group_id: number;
  group_name: string;
  from_group_id: number;
  periods: number;
  unit_price: string;
  duration_days: number;
  credit: string;
  amount: string;
  expire_before: string | null;
  expire_after: string | null;
  created_at: string;
}

export interface GroupTerm {
  merchant_id: number;
  group_id: number;
  fallback_group_id: number;
  unit_price: string;
  unit_days: number;
  started_at: string;
  expire_at: string | null;
  updated_at: string;
}

export interface DepositState {
  open: boolean;
  required: string;
  custom: boolean;
  balance: string;
  shortfall: string;
  rate_bp: string;
}

export interface DepositAccount {
  merchant_id: number;
  merchant_name: string;
  required: string;
  custom: boolean;
  balance: string;
  shortfall: string;
  updated_at: string;
}

export interface DepositRecord {
  id: number;
  merchant_id: number;
  merchant_name: string;
  direction: number;
  amount: string;
  balance_before: string;
  balance_after: string;
  biz_type: string;
  biz_type_text: string;
  trade_no: string;
  remark: string;
  operator: string;
  created_at: string;
}

export interface InviteRelation {
  invitee_id: number;
  invitee_name: string;
  inviter_id: number;
  inviter_name: string;
  status: number;
  registered_at: string;
  source: number;
  source_name: string;
  bound_at: string | null;
  rebate_total: string;
}

export interface InviteRebate {
  id: number;
  inviter_id: number;
  inviter_name: string;
  invitee_id: number;
  invitee_name: string;
  kind: number;
  kind_name: string;
  trade_no: string;
  order_amount: string;
  base_amount: string;
  rate_bp: string;
  amount: string;
  refunded_base: string;
  reversed: string;
  reversed_applied: string;
  net: string;
  status: number;
  status_name: string;
  settle_at: string | null;
  settled_at: string | null;
  remark: string;
  created_at: string;
}

export interface Realname {
  id: number;
  merchant_id: number;
  merchant_name?: string;
  kind: number;
  kind_name: string;
  name: string;
  id_type: number;
  id_no_mask: string;
  corp_name: string;
  corp_no_mask: string;
  status: number;
  status_name: string;
  reason: string;
  reviewer: string;
  reviewed_at: string | null;
  created_at: string;
  same_id_others?: number;
}

export interface Gate {
  kind: number;
  reason: string;
  created_at: string;
}

export interface MerchantGrowth {
  group_term: GroupTerm | null;
  deposit: DepositState;
  realname: { verified: boolean; current: Realname | null; latest: Realname | null };
  inviter: { id: number; name: string } | null;
  invitee_count: number;
  gates: Gate[];
}

export interface Identity {
  provider: 'wechat' | 'alipay' | 'phone' | string;
  app_id: string;
  nickname: string;
  account: string;
  created_at: string;
}

// ---------- 分账与子通道（22） ----------

export interface SubChannel {
  id: number;
  channel_id: number;
  merchant_id: number;
  name: string;
  status: number;
  weight: number;
  pay_min: string | null;
  pay_max: string | null;
  source: number;
  remark: string;
  review_note: string;
  created_at: string;
  updated_at: string;
  status_text: string;
  config: Record<string, string>;
  config_masked: Record<string, string>;
  config_set: Record<string, boolean>;
  config_error?: string;
  merchant_name: string;
  channel_name: string;
  channel_plugin: string;
  channel_mode: number;
  pay_type_name: string;
  pay_type_show_name: string;
  source_text: string;
}

export type SubInput = PluginInput & { sub?: boolean };

export interface SubInputs {
  channel_id: number;
  channel_name: string;
  plugin: string;
  mode: number;
  sub_required: boolean;
  sub_self_service: boolean;
  inputs: SubInput[];
}

export interface PsDict {
  ps_status: Opt<number>[];
  ps_item: Opt<number>[];
  ps_finish: Opt<number>[];
  ps_return: Opt<number>[];
  ps_owner: Opt<number>[];
  ps_bearer: Opt<number>[];
  account_type: Opt<string>[];
  sub_status: Opt<number>[];
  sub_source: Opt<number>[];
}

export interface PsChannel {
  id: number;
  name: string;
  plugin: string;
  mode: number;
  mode_text: string;
  status: number;
  pay_type_name: string;
  pay_type_show_name: string;
  profit_sharing: boolean;
  max_rate: string;
  account_types: Opt<string>[];
}

export interface PsReceiver {
  id: number;
  channel_id: number;
  sub_channel_id: number;
  merchant_id: number;
  owner: number;
  bearer: number;
  account_type: string;
  account_mask: string;
  name_mask: string;
  relation: string;
  rate_bp: string;
  min_amount: string;
  status: number;
  remark: string;
  created_at: string;
  updated_at: string;
  account_type_text: string;
  owner_text: string;
  bearer_text: string;
  status_text: string;
  channel_name: string;
  merchant_name: string;
}

export interface PsItem {
  id: number;
  receiver_id: number;
  owner: number;
  bearer: number;
  account_type: string;
  account_mask: string;
  name_mask: string;
  relation: string;
  rate_bp: string;
  amount: string;
  reserved: string;
  returned: string;
  in_return: string;
  /** 退款失败后仍欠接收方、挂在分账待付的金额 */
  owed: string;
  /** 已登记在系统外补付给接收方的金额 */
  resettled: string;
  status: number;
  err_msg: string;
  account_type_text: string;
  owner_text: string;
  bearer_text: string;
  status_text: string;
}

export interface PsReturn {
  return_no: string;
  share_no: string;
  item_id: number;
  trade_no: string;
  amount: string;
  status: number;
  status_text: string;
  source: number;
  source_text: string;
  api_return_no: string;
  err_msg: string;
  operator: string;
  created_at: string;
  finished_at: string | null;
}

export interface PsOrder {
  share_no: string;
  trade_no: string;
  merchant_id: number;
  channel_id: number;
  sub_channel_id: number;
  channel_mode: number;
  order_amount: string;
  amount: string;
  reserved: string;
  returned: string;
  status: number;
  status_text: string;
  attempt: number;
  request_no: string;
  api_share_no: string;
  finish_status: number;
  finish_status_text: string;
  finish_attempts: number;
  err_msg: string;
  operator: string;
  due_at: string | null;
  submitted_at: string | null;
  checked_at: string | null;
  finished_at: string | null;
  created_at: string;
  updated_at: string;
  merchant_name: string;
  channel_name: string;
  items: PsItem[] | null;
  returns?: PsReturn[] | null;
}

export interface PsSummary {
  count: number;
  amount: string;
  success_count: number;
  success_amount: string;
  returned_amount: string;
  failed_count: number;
  pending_count: number;
}

// ---------- 账户与触达（23） ----------

export interface SmsProvider {
  name: string;
  title: string;
  key_id_label: string;
  secret_label: string;
  need_app_id: boolean;
  region_note: string;
  template_note: string;
}

export interface SmsStatus {
  provider: string;
  ready: boolean;
  today_sent: number;
  daily_limit: number;
  providers: SmsProvider[];
}

export interface SmsLog {
  id: number;
  provider: string;
  scene: string;
  phone_mask: string;
  template_id: string;
  merchant_id: number;
  status: number;
  error: string;
  request_id: string;
  ip: string;
  created_at: string;
}

export interface NoticeKind {
  kind: string;
  title: string;
  note: string;
}

export interface NoticeParamDef {
  key: string;
  title: string;
  type: 'amount' | 'bool' | 'int' | string;
  default: string;
  required: boolean;
  note?: string;
}

export interface NoticeEvent {
  key: string;
  title: string;
  scope: 'merchant' | 'platform';
  note?: string;
  vars: { name: string; title: string }[];
  params: NoticeParamDef[];
  default_title: string;
  default_content: string;
}

export interface NoticeConfig {
  open: boolean;
  kinds: NoticeKind[];
  merchant_kinds: NoticeKind[];
  events: NoticeEvent[];
  max_attempts: number;
}

export interface NoticeReceiver {
  id: number;
  kind: string;
  name: string;
  hint: string;
  status: number;
  last_at: string | null;
  last_error: string;
  created_at: string;
  chat_id?: string;
}

export interface NoticeSubscription {
  event: string;
  title: string;
  note?: string;
  enabled: boolean;
  receiver_ids: number[];
  params: Record<string, string>;
  param_defs: NoticeParamDef[];
  updated_at: string | null;
}

export interface NoticeTemplate {
  event: string;
  event_title: string;
  scope: string;
  title: string;
  content: string;
  custom: boolean;
  default_title: string;
  default_content: string;
  vars: { name: string; title: string }[];
  updated_at: string | null;
}

export interface NoticeDelivery {
  id: number;
  event: string;
  event_title: string;
  event_id: number;
  merchant_id: number;
  receiver_id: number;
  kind: string;
  title: string;
  content: string;
  status: number;
  attempts: number;
  next_at: string | null;
  last_at: string | null;
  last_error: string;
  created_at: string;
  payload?: unknown;
}
