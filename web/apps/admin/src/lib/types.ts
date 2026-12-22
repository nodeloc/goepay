/**
 * 管理后台 API 的数据类型（字段以 docs/CONSOLE_API_ADMIN.md 与实际响应为准）。
 * 金额为元字符串、费率为百分比字符串、时间为 RFC3339；后端可能追加字段，类型里只列页面用到的。
 */
import type { Paged } from '@goepay/ui';

/** 列表接口的附加字段（summary / status_counts / range）。 */
export type PagedExtra<T, E = object> = Paged<T> & E;

export interface Metrics {
  order_count: number;
  paid_count: number;
  paid_amount: string;
  merchant_amount: string;
  profit: string;
  refund_count: number;
  refund_amount: string;
  success_rate: string;
  avg_amount: string;
}

export interface MoneySummary {
  count: number;
  amount: string;
  fee: string;
  real_amount: string;
}

export interface Trend {
  days: string[];
  total: (Metrics & { day: string })[];
  series: { pay_type_id: number; name: string; show_name: string; paid_amount: string[]; paid_count: number[]; profit: string[] }[];
}

export interface ShareRow extends Metrics {
  id: number;
  name: string;
  label: string;
  share: string;
}

export interface Todo {
  complaints: number;
  merchants: number;
  settlements: number;
  transfers: number;
  refunds: number;
  domains: number;
}

export interface RecentOrder {
  trade_no: string;
  out_trade_no: string;
  merchant_id: number;
  merchant_name: string;
  name: string;
  amount: string;
  pay_amount: string;
  pay_type_id: number;
  pay_type_name: string;
  pay_type_show_name: string;
  channel_id: number;
  status: number;
  closed: boolean;
  created_at: string;
  paid_at: string | null;
}

export interface Dashboard {
  today: Metrics;
  yesterday: Metrics;
  amount_change: string;
  rate_change: string;
  merchant_count: number;
  balance_total: string;
  pending_settle: MoneySummary;
  settled_today: MoneySummary;
  todo: Todo;
  trend: Trend;
  pay_types: ShareRow[];
  channels: ShareRow[];
  merchants: ShareRow[];
  recent_orders: RecentOrder[];
  order_status: { paid: number; unpaid: number };
  generated_at: string;
}

// ---------- 订单 ----------

export interface Order {
  trade_no: string;
  out_trade_no: string;
  api_trade_no: string;
  merchant_id: number;
  biz_type: number;
  pay_type_id: number;
  channel_id: number;
  sub_channel_id?: number;
  name: string;
  amount: string;
  pay_amount: string;
  merchant_amount: string;
  profit: string;
  refunded: string;
  rate_bp: string;
  channel_mode: number;
  status: number;
  notify_url: string;
  return_url: string;
  param: string;
  sign_version: number;
  client_ip: string;
  device: string;
  domain: string;
  buyer: string;
  ext: Record<string, unknown> | null;
  created_at: string;
  expire_at: string | null;
  paid_at: string | null;
  closed_at: string | null;
  trade_date: string;
  closed: boolean;
  status_text: string;
  refundable: string;
  merchant_name: string;
  pay_type_name: string;
  pay_type_show_name: string;
  channel_name: string;
  plugin: string;
}

export interface OrderSummary {
  count: number;
  amount: string;
  pay_amount: string;
  merchant_amount: string;
  refunded: string;
}

export interface NotifyTask {
  id: number;
  trade_no: string;
  merchant_id: number;
  status: number;
  attempts: number;
  next_at: string | null;
  last_at: string | null;
  last_code: number;
  last_error: string;
  created_at: string;
  status_text?: string;
  merchant_name?: string;
}

export interface Refund {
  refund_no: string;
  out_refund_no: string;
  trade_no: string;
  merchant_id: number;
  amount: string;
  deduct_amount: string;
  status: number;
  api_refund_no: string;
  source: number;
  operator: string;
  err_msg: string;
  created_at: string;
  finished_at: string | null;
  status_text?: string;
  source_text?: string;
  merchant_name?: string;
}

export interface BalanceRecord {
  id: number;
  merchant_id: number;
  direction: number;
  amount: string;
  balance_before: string;
  balance_after: string;
  biz_type: string;
  trade_no: string;
  remark: string;
  created_at: string;
  biz_type_text?: string;
  merchant_name?: string;
  /** 所属记账凭证（账本启用前的历史流水为 null） */
  entry_id?: number | null;
}

export interface TimelineItem {
  at: string;
  kind: 'created' | 'paid' | 'closed' | 'refund' | 'notify' | 'operate' | string;
  title: string;
  detail: string;
}

export interface OrderDetail {
  order: Order;
  merchant: { id: number; name: string; email: string | null; phone: string | null; group_id: number; status: number; balance: string } | null;
  channel: { id: number; name: string; plugin: string; mode: number; status: number; rate_bp: string; cost_bp: string } | null;
  notify: NotifyTask | null;
  refunds: Refund[];
  balance_records: BalanceRecord[];
  timeline: TimelineItem[];
  actions: { refund: boolean; sync: boolean; renotify: boolean; freeze: boolean; unfreeze: boolean; close: boolean; change_channel: boolean };
  pay_url: string;
}

export interface RefundDetail {
  refund: Refund;
  order: Order | null;
  can_sync: boolean;
  /** 异常待人工（status=3）的退款可人工标记成功 / 确认失败 */
  can_resolve: boolean;
}

// ---------- 商户 ----------

export interface Merchant {
  id: number;
  group_id: number;
  parent_id: number;
  key_type: number;
  public_key: string;
  email: string | null;
  phone: string | null;
  qq: string;
  site_url: string;
  balance: string;
  settle_type: number;
  settle_account: string;
  settle_name: string;
  status: number;
  pay_status: number;
  settle_status: number;
  refund_enabled: boolean;
  transfer_enabled: boolean;
  key_login: boolean;
  fee_mode: number;
  pay_min: string | null;
  pay_max: string | null;
  totp_enabled: boolean;
  settings: Record<string, unknown>;
  remark: string;
  last_login_at: string | null;
  created_at: string;
  updated_at: string;
  name: string;
  group_name: string;
  status_text: string;
  has_password: boolean;
  has_key: boolean;
}

export interface AuditLog {
  id: number;
  actor_type: number;
  actor_id: number;
  action: string;
  target: string;
  detail: Record<string, unknown> | null;
  ip: string;
  created_at: string;
  actor_type_name?: string;
  actor_name?: string;
}

export interface MerchantDomain {
  id: number;
  merchant_id: number;
  domain: string;
  status: number;
  created_at: string;
  status_text?: string;
  merchant_name?: string;
}

export interface MerchantDetail {
  merchant: Merchant;
  api_key_masked: string;
  stats: { today: Metrics; yesterday: Metrics; month: Metrics; last_month: Metrics; total: Metrics; trend: (Metrics & { day: string })[] };
  recent_orders: RecentOrder[];
  domains: MerchantDomain[];
  pending_settle: MoneySummary;
  pay_code_url: string;
  balance_records?: BalanceRecord[];
  login_logs: AuditLog[];
  /** 读取会话失败（Redis 故障）时后端不返回该字段 */
  session_count?: number;
}

export interface Group {
  id: number;
  name: string;
  remark: string;
  sort: number;
  settings: Record<string, string>;
  created_at: string;
  merchant_count: number;
  is_default: boolean;
}

export interface GroupRule {
  pay_type_id: number;
  pay_type_name: string;
  pay_type_show_name: string;
  mode: number;
  mode_text: string;
  channel_id: number | null;
  channel_name: string;
  roll_id: number | null;
  roll_name: string;
  rate_bp: string | null;
  explicit: boolean;
}

export interface InviteCode {
  id: number;
  code: string;
  status: number;
  used_by: number | null;
  created_at: string;
  used_at: string | null;
}

// ---------- 通道 ----------

export interface PluginInput {
  key: string;
  label: string;
  type: 'input' | 'textarea' | 'select' | 'radio' | string;
  required: boolean;
  secret: boolean;
  default?: string;
  note?: string;
  options?: { value: string; label: string }[];
  show_if?: string;
}

export interface Capabilities {
  query: boolean;
  refund: boolean;
  close: boolean;
  transfer: boolean;
  complaint: boolean;
  profit_share: boolean;
}

export interface Plugin {
  name: string;
  title: string;
  pay_types: string[] | null;
  trans_types: string[] | null;
  inputs: PluginInput[] | null;
  app_types?: { value: string; label: string }[] | null;
  note?: string;
  need_wx_mp?: boolean;
  need_wx_mini?: boolean;
  /** 插件总能给出上游实付金额（金额为 0 视为不一致） */
  reports_amount?: boolean;
  /** 上游只能登记固定的 Webhook 地址：通道使用按通道入口 /pay/notify/ch/{id} */
  webhook_by_channel?: boolean;
  capabilities: Capabilities;
}

export interface Channel {
  id: number;
  pay_type_id: number;
  plugin: string;
  name: string;
  mode: number;
  rate_bp: string;
  cost_bp: string;
  status: number;
  app_types: string[] | null;
  pay_min: string | null;
  pay_max: string | null;
  day_limit: string;
  day_max_orders: number;
  time_start: number | null;
  time_stop: number | null;
  wx_mp_id: number | null;
  wx_mini_id: number | null;
  last_paid_at: string | null;
  created_at: string;
  updated_at: string;
  pay_type_name: string;
  pay_type_show_name: string;
  plugin_title: string;
  plugin_missing: boolean;
  mode_text: string;
  capabilities: Capabilities | null;
  today: Metrics | null;
  total: Metrics | null;
  day_used_amount: string;
  day_used_orders: number;
  /** 分账与子通道开关（文档 22.2） */
  profit_sharing?: boolean;
  sub_required?: boolean;
  sub_self_service?: boolean;
}

export interface ChannelDetail {
  channel: Channel;
  plugin?: Plugin;
  config?: Record<string, string>;
  config_masked?: Record<string, string>;
  config_set?: Record<string, boolean>;
  config_error?: string;
  /** 接口地址、验签公钥 / 证书这类参数的键：改动它们时，已保存的密钥必须在同一次保存里重新填写 */
  trust_inputs?: string[];
  /** 插件 webhook_by_channel 时：本通道的 Webhook 地址，需要登记到上游后台 */
  webhook_url?: string;
  refs?: Record<string, number>;
  in_use: boolean;
}

export interface PayType {
  id: number;
  name: string;
  show_name: string;
  device: number;
  sort: number;
  status: number;
  channel_count?: number;
}

export interface Roll {
  id: number;
  pay_type_id: number;
  pay_type_show_name: string;
  name: string;
  kind: number;
  kind_text: string;
  items: { channel_id: number; weight: number; channel_name?: string; channel_status?: number }[];
  status: number;
}

export interface WxAccount {
  id: number;
  kind: number;
  name: string;
  appid: string;
  status: number;
  created_at: string;
  appsecret_set: boolean;
  appsecret_masked: string;
}

// ---------- 结算与代付 ----------

export interface Settlement {
  id: number;
  merchant_id: number;
  batch_no: string;
  auto: boolean;
  settle_type: number;
  account: string;
  name: string;
  amount: string;
  fee: string;
  real_amount: string;
  status: number;
  transfer_no: string;
  result: string;
  created_at: string;
  finished_at: string | null;
  status_text?: string;
  settle_type_text?: string;
  merchant_name?: string;
}

export interface Transfer {
  biz_no: string;
  out_biz_no: string;
  merchant_id: number;
  pay_type: string;
  channel_id: number;
  account: string;
  name: string;
  amount: string;
  cost_amount: string;
  status: number;
  api_order_no: string;
  source: number;
  remark: string;
  result: string;
  created_at: string;
  paid_at: string | null;
  /** 需要收款人确认的转账（微信商家转账）的确认凭据，只在处理中时有值 */
  confirm_package?: string;
  status_text?: string;
  source_text?: string;
  merchant_name?: string;
  channel_name?: string;
}

export interface SettlementDetail {
  settlement: Settlement;
  transfer?: Transfer;
  balance_records: BalanceRecord[];
  actions: { complete: boolean; reject: boolean; pay: boolean };
}

export interface TransferDetail {
  transfer: Transfer;
  settlement?: Settlement;
  balance_records: BalanceRecord[];
  actions: { sync: boolean; fail: boolean };
}

export interface SettleBatch {
  batch_no: string;
  total_amount: string;
  count: number;
  status: number;
  created_at: string;
}

// ---------- 投诉 / 风控 ----------

export interface ComplaintReply {
  id: number;
  complaint_id: number;
  author_type: number;
  author: string;
  content: string;
  images: string[] | null;
  created_at: string;
}

export interface Complaint {
  id: number;
  channel_id: number;
  merchant_id: number;
  trade_no: string;
  third_id: string;
  kind: string;
  title: string;
  content: string;
  phone: string;
  amount: string;
  status: number;
  detail: Record<string, unknown> | null;
  created_at: string;
  updated_at: string;
  status_text?: string;
  merchant_name?: string;
  channel_name?: string;
}

export interface ComplaintDetail {
  complaint: Complaint & {
    replies: ComplaintReply[];
    channel_name: string;
    plugin: string;
    can_handle: boolean;
    order: { trade_no: string; out_trade_no: string; name: string; amount: string; pay_amount: string; refunded: string; status: number; created_at: string; paid_at: string | null } | null;
  };
  status_text: string;
  merchant_name: string;
  actions: { reply: boolean; complete: boolean };
}

export interface BlacklistItem {
  id: number;
  kind: number;
  content: string;
  remark: string;
  expire_at: string | null;
  created_at: string;
  kind_text: string;
  expired: boolean;
}

export interface RiskEvent {
  id: number;
  merchant_id: number;
  kind: string;
  content: string;
  url: string;
  created_at: string;
  kind_text: string;
  merchant_name: string;
}

// ---------- 系统 ----------

export interface SettingItem {
  key: string;
  group: string;
  title: string;
  type: 'string' | 'text' | 'int' | 'bool' | 'amount' | 'bp' | 'select' | string;
  default: string;
  note?: string;
  secret: boolean;
  hidden: boolean;
  /** 只有超级管理员可以修改（站点地址、审计保留期、资金与登录方式开关、与密钥成对的地址 / 公钥等） */
  super_only?: boolean;
  value: string;
  is_set: boolean;
  min?: number;
  max?: number;
  options?: { value: string; label: string }[];
}

export interface SettingsData {
  groups: { name: string; items: SettingItem[] }[];
}

export interface PlatformKey {
  is_set: boolean;
  public_key: string;
  public_key_pem: string;
  fingerprint: string;
}

export interface Announcement {
  id: number;
  content: string;
  color: string;
  sort: number;
  status: number;
  created_at: string;
}

export interface Job {
  name: string;
  title: string;
  enabled: boolean;
  interval_seconds: number;
  last_run_at: string | null;
  last_duration_ms: number;
  last_status: number;
  last_error: string;
  next_run_at: string | null;
  last_status_name: string;
}

export interface SystemInfo {
  version: string;
  go_version: string;
  os_arch: string;
  started_at: string;
  uptime_seconds: number;
  server_time: string;
  timezone: string;
  site_url: string;
  healthy: boolean;
  postgres: { ok: boolean; latency_ms: number; error?: string };
  redis: { ok: boolean; latency_ms: number; error?: string };
  migrations: { items: { version: string; applied: boolean; applied_at: string | null }[]; pending: number; error: string };
  plugins: Plugin[];
  jobs_total: number;
  jobs_failed: number;
  goroutines: number;
}

export interface AdminUser {
  id: number;
  username: string;
  totp_enabled: boolean;
  is_super: boolean;
  permissions: string[];
  status: number;
  last_login_at: string | null;
  last_login_ip: string | null;
  created_at: string;
  updated_at: string;
  status_name: string;
  session_count: number;
  is_me: boolean;
}

export interface PermItem {
  key: string;
  group: string;
  title: string;
}

export interface SessionItem {
  id: string;
  ip: string;
  ua: string;
  created_at: string;
  expires_at: string;
  current: boolean;
}

// ---------- 字典 ----------

export interface EnumOption {
  value: number | string;
  label: string;
}

export interface Dict {
  enums: Record<string, EnumOption[]>;
  pay_types: { id: number; name: string; show_name: string; status: number }[];
  channels: { id: number; name: string; plugin: string; pay_type_id: number; mode: number; status: number }[];
  groups: { id: number; name: string }[];
}
