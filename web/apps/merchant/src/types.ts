/**
 * 商户中心接口的数据形状（docs/CONSOLE_API_MERCHANT.md）。
 * 金额是「元」字符串、费率是百分比字符串、时间是 RFC 3339；字段名与后端一致（snake_case）。
 */

/** 4.1 订单对象 */
export interface Order {
  trade_no: string;
  out_trade_no: string;
  api_trade_no: string;
  /** 0 API 订单 2 余额充值 3 收款码 9 测试支付 */
  biz_type: number;
  pay_type_id: number;
  pay_type: string;
  pay_type_name: string;
  name: string;
  amount: string;
  pay_amount: string;
  merchant_amount: string;
  refunded: string;
  rate_bp: string;
  /** 0 未支付 1 已支付 2 已退款 3 已冻结 */
  status: number;
  closed: boolean;
  notify_url: string;
  return_url: string;
  param: string;
  client_ip: string;
  device: string;
  buyer: string;
  created_at: string;
  paid_at: string | null;
  closed_at: string | null;
  expire_at: string | null;
}

export interface OrderSummary {
  count: number;
  amount: string;
  pay_amount: string;
  merchant_amount: string;
  refunded: string;
}

/** 4.2 / 5.4 异步通知任务 */
export interface NotifyTask {
  id: number;
  trade_no: string;
  /** 0 待投递 1 成功 2 已放弃 */
  status: number;
  attempts: number;
  next_at: string | null;
  last_at: string | null;
  last_code: number;
  last_error: string;
  created_at: string;
}

/** 5.1 退款单 */
export interface Refund {
  refund_no: string;
  out_refund_no: string;
  trade_no: string;
  amount: string;
  deduct_amount: string;
  /** 0 处理中 1 成功 2 失败 */
  status: number;
  /** 0 API 1 商户后台 2 管理后台 3 系统 */
  source: number;
  err_msg: string;
  created_at: string;
  finished_at: string | null;
}

export interface OrderDetail {
  order: Order;
  fee_amount: string;
  notify: NotifyTask | null;
  refunds: Refund[];
  refundable: string;
  can_refund: boolean;
  refund_disabled_reason: string;
  can_renotify: boolean;
}

export interface RefundDetail {
  refund: Refund;
  order: Order;
}

/** 5.3 资金明细 */
export interface BalanceRecord {
  id: number;
  /** 1 收入 2 支出 */
  direction: number;
  amount: string;
  balance_before: string;
  balance_after: string;
  biz_type: string;
  biz_type_name: string;
  trade_no: string;
  remark: string;
  created_at: string;
}

/** 6.1 结算规则与试算 */
export interface SettleConfig {
  settle_open: number;
  manual_open: boolean;
  auto_open: boolean;
  min_amount: string;
  rate_bp: string;
  fee_min: string;
  fee_max: string;
  allowed_types: number[];
  balance: string;
  amount: string;
  fee: string;
  real_amount: string;
  settle_type: number;
  account: string;
  name: string;
  can_apply: boolean;
  reason: string;
  settle_status: number;
  account_types: number[];
  pending_count: number;
  pending_amount: string;
  has_password: boolean;
  account_filled: boolean;
  merchant_status: number;
}

/** 6.4 结算单 */
export interface Settlement {
  id: number;
  auto: boolean;
  settle_type: number;
  account: string;
  name: string;
  amount: string;
  fee: string;
  real_amount: string;
  /** 0 待结算 1 已完成 2 处理中 3 已驳回 */
  status: number;
  result: string;
  created_at: string;
  finished_at: string | null;
}

export interface DictOption<V = number> {
  value: V;
  label: string;
}

/** 7.1 代付配置 */
export interface TransferConfig {
  transfer_open: boolean;
  transfer_enabled: boolean;
  available: boolean;
  min_amount: string;
  max_amount: string;
  pay_types: DictOption<string>[];
  balance: string;
  has_password: boolean;
  rate_bp: string;
  fee_min: string;
  amount?: string;
  fee?: string;
  cost_amount?: string;
}

/** 7.3 代付单 */
export interface Transfer {
  biz_no: string;
  out_biz_no: string;
  pay_type: string;
  account: string;
  name: string;
  amount: string;
  cost_amount: string;
  /** 0 处理中 1 成功 2 失败 */
  status: number;
  /** 0 API 1 商户后台 2 管理后台 3 结算打款 */
  source: number;
  remark: string;
  result: string;
  created_at: string;
  paid_at: string | null;
}

/** 8.1 投诉 */
export interface Complaint {
  id: number;
  trade_no: string;
  third_id: string;
  kind: string;
  title: string;
  content: string;
  phone: string;
  amount: string;
  /** 0 待处理 1 处理中 2 已完成 */
  status: number;
  created_at: string;
  updated_at: string;
}

export interface ComplaintReply {
  id: number;
  /** 0 系统 1 平台 2 商户 3 投诉人 */
  author_type: number;
  author: string;
  content: string;
  images: string[];
  created_at: string;
}

export interface ComplaintDetail {
  complaint: Complaint;
  replies: ComplaintReply[];
  can_reply: boolean;
}

/** 9.1 接入信息 */
export interface DeveloperInfo {
  merchant_id: number;
  api_url: string;
  endpoints: Record<string, string>;
  /** 0 MD5 与 RSA 均可 1 仅 RSA */
  key_type: number;
  api_key_masked: string;
  public_key: string;
  has_public_key: boolean;
  platform_public_key: string;
  platform_public_key_pem: string;
  key_login: boolean;
  key_login_open: boolean;
  refund_enabled: boolean;
  transfer_enabled: boolean;
  fee_mode: number;
  pay_min: string | null;
  pay_max: string | null;
  has_password: boolean;
  domain_check: boolean;
}

export interface DeveloperPayType {
  pay_type_id: number;
  name: string;
  show_name: string;
  device: number;
  available: boolean;
  rate_min: string;
  rate_max: string;
  fee_rate_min: string;
  fee_rate_max: string;
}

export interface DeveloperPayTypes {
  fee_mode: number;
  items: DeveloperPayType[];
}

/** 9.8 授权域名 */
export interface Domain {
  id: number;
  domain: string;
  /** 0 待审核 1 已通过 2 已拒绝 */
  status: number;
  created_at: string;
}

export interface DomainList {
  items: Domain[];
  max: number;
  domain_check: boolean;
}

/** 10.1 收款工具配置 */
export interface ToolsConfig {
  test_pay_open: boolean;
  test_pay_max_amount: string;
  recharge_open: boolean;
  recharge_min_amount: string;
  recharge_max_amount: string;
  pay_types: { name: string; show_name: string }[];
  balance: string;
  active: boolean;
}

export interface PayOrderResult {
  trade_no: string;
  amount: string;
  pay_url: string;
}

export interface PayCode {
  url: string;
  qrcode: string;
  qrcode_url: string;
  pay_status: number;
  site_name: string;
}

/** 11.1 商户资料 */
export interface Profile {
  id: number;
  group_id: number;
  group_name: string;
  email: string | null;
  phone: string | null;
  qq: string;
  site_url: string;
  balance: string;
  status: number;
  pay_status: number;
  settle_status: number;
  settle_type: number;
  settle_account: string;
  settle_name: string;
  key_type: number;
  key_login: boolean;
  refund_enabled: boolean;
  transfer_enabled: boolean;
  fee_mode: number;
  pay_min: string | null;
  pay_max: string | null;
  totp_enabled: boolean;
  has_password: boolean;
  last_login_at: string | null;
  created_at: string;
}

export interface LoginLog {
  id: number;
  action: string;
  success: boolean;
  method: string;
  reason: string;
  ip: string;
  created_at: string;
}

export interface SessionItem {
  id: string;
  ip: string;
  ua: string;
  created_at: string;
  expires_at: string;
  current: boolean;
}

export interface TotpSetup {
  secret: string;
  otpauth_url: string;
  qrcode: string;
  expires_in: number;
}

/** 3.1 概览 */
export interface DayStat {
  day?: string;
  order_count: number;
  paid_count: number;
  paid_amount: string;
  merchant_amount: string;
  refund_count: number;
  refund_amount: string;
  success_rate: string;
}

export interface Announcement {
  id: number;
  content: string;
  color: string;
  created_at: string;
}

export interface Overview {
  balance: string;
  status: number;
  today: DayStat;
  yesterday: DayStat;
  last_7_days: DayStat;
  trend: (DayStat & { day: string })[];
  pay_types: { pay_type_id: number; name: string; show_name: string; paid_count: number; paid_amount: string; percent: string }[];
  recent_orders: Order[];
  announcements: Announcement[];
  todo: {
    complaints_pending: number;
    settle_pending_count: number;
    settle_pending_amount: string;
    domains_pending: number;
    notify_abandoned: number;
    need_password: boolean;
    need_settle_account: boolean;
    need_email: boolean;
    totp_disabled: boolean;
    pending_review: boolean;
  };
  generated_at: string;
}

/** 3.3 字典里的支付方式 */
export interface DictPayType {
  id: number;
  name: string;
  show_name: string;
  device: number;
  status: number;
}

export interface Dict {
  pay_types: DictPayType[];
  balance_biz_type: DictOption<string>[];
  transfer_pay_type: DictOption<string>[];
  [key: string]: DictOption<number | string>[] | DictPayType[];
}

/** 2.1 登录 / 注册页的公开开关 */
export interface AuthConfig {
  site_name: string;
  reg_open: boolean;
  reg_invite_required: boolean;
  reg_email_verify: boolean;
  reg_need_review: boolean;
  key_login_open: boolean;
  mail_ready: boolean;
  /** 14.1 注册方式：email / phone / both */
  reg_mode?: 'email' | 'phone' | 'both';
  /** 短信验证码是否可用 */
  sms_ready?: boolean;
  /** 是否显示「短信验证码登录」（已含 sms_ready） */
  sms_login_open?: boolean;
  oauth_wechat?: boolean;
  oauth_alipay?: boolean;
  /** 第三方账号未绑定时：bind 只能绑定已有账号；register 还允许直接注册 */
  oauth_unbound_mode?: 'bind' | 'register';
}

// ---------------------------------------------------------------- 第 13 节 商户增值

/** 13 被平台规则自动关闭的功能 */
export interface Restriction {
  /** pay 收款 / settle 结算 / transfer 代付 */
  feature: string;
  /** realname 未实名 / deposit 保证金未缴足 */
  reasons: string[];
  since: string;
}

/** 13.1 站内转账规则 */
export interface InnerTransferConfig {
  open: boolean;
  min: string;
  /** "0.00" 表示不限 */
  max: string;
  day_limit: string;
  rate_bp: string;
  day_used: string;
  /** day_limit 不限时为 null */
  day_left: string | null;
  balance: string;
  has_password: boolean;
}

export interface InnerTransferPayee {
  id: number;
  name: string;
  account: string;
}

export interface InnerTransfer {
  transfer_no: string;
  direction: 'out' | 'in';
  counterparty_id: number;
  counterparty_name: string;
  amount: string;
  fee: string;
  total: string;
  remark: string;
  created_at: string;
  replayed: boolean;
}

/** 13.2 用户组 */
export interface GroupQuote {
  /** 1 购买 2 续费 3 更换 */
  kind: number;
  kind_name: string;
  group_id: number;
  periods: number;
  unit_price: string;
  duration_days: number;
  total: string;
  credit: string;
  amount: string;
  expire_before: string | null;
  expire_after: string | null;
}

export interface GroupPlan {
  group_id: number;
  name: string;
  price: string;
  /** 0 表示永久 */
  duration_days: number;
  sort: number;
  description: string;
  rates: { pay_type: string; show_name: string; rate_bp: string }[] | null;
  current: boolean;
  quote: GroupQuote | null;
  unavailable: string;
}

export interface GroupOverview {
  open: boolean;
  max_periods: number;
  current: { group_id: number; name: string; purchased: boolean; expire_at: string | null };
  plans: GroupPlan[];
}

export interface GroupOrder {
  order_no: string;
  /** 1 购买 2 续费 3 更换 4 到期回落 */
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
  replayed: boolean;
}

/** 13.3 保证金 */
export interface DepositView {
  open: boolean;
  required: string;
  balance: string;
  shortfall: string;
  rate_bp: string;
  available_balance: string;
  restricted: Restriction[];
  has_password: boolean;
}

export interface DepositRecord {
  id: number;
  /** 1 增加 2 减少 */
  direction: number;
  amount: string;
  balance_before: string;
  balance_after: string;
  biz_type: string;
  biz_type_name: string;
  trade_no: string;
  remark: string;
  created_at: string;
}

/** 13.4 邀请返利 */
export interface InviteOverview {
  rules: {
    open: boolean;
    rate_bp: string;
    /** profit / fee / amount */
    base: string;
    cap_profit: boolean;
    valid_days: number;
    cap_amount: string;
    settle_days: number;
    group_rate_bp: string;
  };
  code: string;
  link: string;
  invitee_count: number;
  rebate_pending: string;
  rebate_settled: string;
  code_required: boolean;
  code_quota: number;
  code_unused: number;
}

export interface Invitee {
  id: number;
  account: string;
  status: number;
  registered_at: string;
  bound_at: string;
  rebate_total: string;
}

export interface InviteRebate {
  id: number;
  invitee_id: number;
  /** 1 订单返利 2 用户组购买返利 */
  kind: number;
  kind_name: string;
  rate_bp: string;
  amount: string;
  reversed: string;
  net: string;
  /** 0 待入账 1 已入账 2 已取消 */
  status: number;
  status_name: string;
  settle_at: string | null;
  settled_at: string | null;
  created_at: string;
}

export interface InviteCode {
  id: number;
  code: string;
  status: number;
  used: boolean;
  created_at: string;
  used_at: string | null;
}

/** 13.5 实名认证 */
export interface Realname {
  id: number;
  /** 1 个人 2 企业 9 平台豁免 */
  kind: number;
  kind_name: string;
  name: string;
  /** 1 居民身份证 2 护照 3 其它证件 */
  id_type: number;
  id_no_mask: string;
  corp_name: string;
  corp_no_mask: string;
  /** 0 待审核 1 已通过 2 已驳回 3 已撤回 4 已失效 */
  status: number;
  status_name: string;
  reason: string;
  created_at: string;
  reviewed_at: string | null;
}

export interface RealnameState {
  open: boolean;
  corp_open: boolean;
  require_pay: boolean;
  require_settle: boolean;
  verified: boolean;
  current: Realname | null;
  latest: Realname | null;
  restricted: Restriction[];
  has_password: boolean;
}

// ---------------------------------------------------------------- 第 14 节 账户与触达

export interface PhoneInfo {
  phone: string | null;
  phone_verified: boolean;
  sms_ready: boolean;
  sms_login_open: boolean;
}

export type OAuthProvider = 'wechat' | 'alipay';

/** 14.6 发起快捷登录 / 绑定 */
export interface OAuthStart {
  state: string;
  authorize_url: string;
  qrcode: boolean;
  expires_in: number;
}

/** 14.6 `POST /auth/oauth/finish` */
export interface OAuthFinish {
  status: 'pending' | 'login' | 'totp' | 'unbound' | 'bound' | 'canceled';
  provider: OAuthProvider;
  purpose: 'login' | 'bind';
  next?: string;
  login_ticket?: string;
  bind_ticket?: string;
  nickname?: string;
  can_register?: boolean;
  expires_in?: number;
  message?: string;
  /** status = login 时同登录成功的响应 */
  merchant?: unknown;
  permissions?: string[];
  csrf_token?: string;
}

export interface OAuthBinding {
  provider: OAuthProvider;
  title: string;
  enabled: boolean;
  bound: boolean;
  nickname: string;
  bound_at: string | null;
}

/** 14.7 消息通知 */
export interface NoticeParamDef {
  key: string;
  title: string;
  /** amount / bool / int */
  type: string;
  default: string;
  required: boolean;
  note?: string;
}

export interface NoticeConfig {
  open: boolean;
  kinds: { kind: string; title: string; note: string }[];
  events: { key: string; title: string; scope: string; params: NoticeParamDef[] }[];
  receiver_limit: number;
  max_attempts: number;
}

export interface NoticeReceiver {
  id: number;
  kind: string;
  name: string;
  hint: string;
  /** 0 停用 1 启用 */
  status: number;
  chat_id?: string;
  last_at: string | null;
  last_error: string;
  created_at: string;
}

export interface NoticeSubscription {
  event: string;
  title: string;
  enabled: boolean;
  receiver_ids: number[];
  params: Record<string, string>;
  param_defs: NoticeParamDef[];
  updated_at: string | null;
}

export interface NoticeDelivery {
  id: number;
  event: string;
  event_title: string;
  receiver_id: number;
  kind: string;
  title: string;
  content: string;
  /** 0 投递中 1 成功 2 已放弃 */
  status: number;
  attempts: number;
  next_at: string | null;
  last_at: string | null;
  last_error: string;
  created_at: string;
}

// ---------------------------------------------------------------- 第 15 节 分账与子通道

export interface SubChannelInput {
  key: string;
  label: string;
  /** input / textarea / select / radio */
  type: string;
  required: boolean;
  secret: boolean;
  note?: string;
  default?: string;
  options?: { value: string; label: string }[];
  /** 形如 "sign_type=1" 的显示条件 */
  show_if?: string;
}

export interface SubChannel {
  id: number;
  channel_id: number;
  channel_name: string;
  pay_type: string;
  pay_type_name: string;
  name: string;
  /** 0 已停用 1 已启用 2 待审核 3 已驳回 */
  status: number;
  status_text: string;
  weight: number;
  pay_min: string | null;
  pay_max: string | null;
  config: Record<string, string>;
  config_masked: Record<string, string>;
  config_set: Record<string, boolean>;
  config_error?: string;
  /** 0 平台添加 1 自助添加 */
  source: number;
  editable: boolean;
  remark: string;
  review_note: string;
  created_at: string;
  updated_at: string;
}

export interface SubChannelConfig {
  self_service: boolean;
  review: boolean;
  channels: { id: number; name: string; pay_type: string; pay_type_name: string; inputs: SubChannelInput[] }[];
}

export interface PSChannel {
  id: number;
  name: string;
  pay_type_name: string;
  max_rate: string;
  account_types: { value: string; label: string }[];
}

export interface PSReceiver {
  id: number;
  channel_id: number;
  channel_name: string;
  sub_channel_id: number;
  account_type: string;
  account_type_text: string;
  account_mask: string;
  name_mask: string;
  relation: string;
  rate: string;
  min_amount: string;
  status: number;
  status_text: string;
  remark: string;
  created_at: string;
  updated_at: string;
}

export interface PSOrderItem {
  receiver_id: number;
  owner: number;
  owner_text: string;
  bearer: number;
  bearer_text: string;
  account_type: string;
  account_type_text: string;
  account_mask: string;
  name_mask: string;
  rate: string;
  amount: string;
  reserved: string;
  returned: string;
  status: number;
  status_text: string;
  err_msg: string;
}

export interface PSReturn {
  return_no: string;
  amount: string;
  status: number;
  status_text: string;
  source_text: string;
  err_msg: string;
  created_at: string;
  finished_at: string | null;
}

export interface PSOrder {
  share_no: string;
  trade_no: string;
  sub_channel_id: number;
  order_amount: string;
  amount: string;
  reserved: string;
  returned: string;
  /** 0 待分账 1 处理中 2 分账成功 3 分账失败 4 已取消 5 已回退 */
  status: number;
  status_text: string;
  finish_status: number;
  finish_status_text: string;
  err_msg: string;
  due_at: string | null;
  finished_at: string | null;
  created_at: string;
  items: PSOrderItem[];
  returns?: PSReturn[];
}

export interface PSOrderSummary {
  count: number;
  amount: string;
  success_count: number;
  success_amount: string;
  returned_amount: string;
  failed_count: number;
  pending_count: number;
}
