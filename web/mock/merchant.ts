/**
 * 商户中心 mock（仅开发，`GOEPAY_MOCK=1 pnpm --filter @goepay/merchant dev`）。
 * 路由与字段形状对照 docs/CONSOLE_API_MERCHANT.md（共 59 条）；数据全部虚构、只存在内存里，重启即还原。
 * 13–15 节的扩展功能（站内转账、会员等级、保证金、邀请返利、实名、分账、子通道、消息通知）与短信 / 快捷登录
 * 只模拟「平台未开放」的只读状态：菜单里不显示这些入口，直接打开页面会看到「未开放」提示。
 *
 * 演示账号（均为虚构数据）：
 *   密码登录：demo@example.com / demo1234（商户 1000，带订单、退款、结算、代付、投诉等演示数据）
 *   密钥登录：商户 ID 1000 / 密钥 mock-key-1000
 *   二次验证：totp@example.com / demo1234，动态码固定 123456（商户 1001，没有业务数据，用来看空状态）
 *   邮箱验证码固定 246810；绑定二次验证时的动态码同样是 123456
 *   需要「二次验证登录密码」的操作（退款、查看密钥、代付…）输入当前登录密码即可
 */
import { applymentRoutes } from './applyment.ts';
import { createSessions, fail, newToken, ok, paginate, str, type MockHandler, type MockRequest, type MockResponse, type MockRoutes, type MockSession } from './plugin.ts';

// ---------- 常量 ----------

const EMAIL_CODE = '246810';
/** 找回密码的邮箱验证码是 8 位（其余场景 6 位）。 */
const RESET_CODE = '24681012';
const TOTP_CODE = '123456';
const TOTP_SECRET = 'MOCKSECRETMOCKSECRETMOCKSECRET23';
const EMAIL_RE = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;
const BIZ_NO_RE = /^[A-Za-z0-9_\-|.:@]{1,64}$/;
const SITE_NAME = 'GoePay 演示';
const SITE_URL = 'https://pay.example.com/';
const CONFIG = {
  site_name: SITE_NAME,
  reg_open: true,
  reg_invite_required: false,
  reg_email_verify: true,
  reg_need_review: false,
  key_login_open: true,
  mail_ready: true,
  // 14.1 扩展字段：只开放邮箱注册，不提供短信与快捷登录
  reg_mode: 'email',
  sms_ready: false,
  sms_login_open: false,
  oauth_wechat: false,
  oauth_alipay: false,
  oauth_unbound_mode: 'bind',
};

const HOUR = 3_600_000;
const DAY = 24 * HOUR;
const TZ = 8 * HOUR; // 业务日按 Asia/Shanghai

const PAY_TYPES = [
  { id: 1, name: 'alipay', show_name: '支付宝', device: 0, status: 1 },
  { id: 2, name: 'wxpay', show_name: '微信支付', device: 0, status: 1 },
  { id: 3, name: 'qqpay', show_name: 'QQ钱包', device: 0, status: 1 },
  { id: 4, name: 'bank', show_name: '银联支付', device: 0, status: 0 },
];

const BALANCE_BIZ: Record<string, string> = {
  order_income: '订单收入',
  order_fee: '订单手续费',
  refund: '订单退款',
  refund_fee_return: '退款返还手续费',
  settle: '结算',
  settle_return: '结算退回',
  transfer: '代付',
  transfer_return: '代付退回',
  recharge: '余额充值',
  adjust: '人工调整',
};

const TRANSFER_TYPES = [
  { value: 'alipay', label: '支付宝' },
  { value: 'wxpay', label: '微信' },
  { value: 'bank', label: '银行卡' },
];

const SETTLE = { open: 3, min: 1000, rateBP: 50, feeMin: 10, feeMax: 2000, types: [1, 2, 4] };
const TRANSFER = { min: 100, max: 500_000, rateBP: 10, feeMin: 10 };
const TOOLS = { testMax: 10_000, rechargeMin: 100, rechargeMax: 0 };
const MAX_DOMAINS = 20;

// ---------- 小工具 ----------

/** 抛出后由 `authed()` 转成对应的失败响应，省得每个校验都写一遍 return。 */
class Reject extends Error {
  readonly res: MockResponse;
  constructor(res: MockResponse) {
    super(res.msg ?? 'rejected');
    this.res = res;
  }
}
function reject(status: number, msg: string, code: number = status, data?: unknown): never {
  throw new Reject(fail(status, msg, data, code));
}

const pad = (n: number, len: number) => String(n).padStart(len, '0');
/** 毫秒时间戳 → RFC 3339（+08:00）。 */
const iso = (ms: number) => `${new Date(ms + TZ).toISOString().slice(0, 19)}+08:00`;
/** 毫秒时间戳 → 业务日 `YYYY-MM-DD`。 */
const dayOf = (ms: number) => new Date(ms + TZ).toISOString().slice(0, 10);
/** 毫秒时间戳 → `YYYYMMDDHHmmss`（拼单号用）。 */
const stamp = (ms: number) => new Date(ms + TZ).toISOString().slice(0, 19).replace(/\D/g, '');
const ts = (v: string | null) => (v ? Date.parse(v) : 0);

/** 分 → 元字符串。 */
const yuan = (cents: number) => `${cents < 0 ? '-' : ''}${Math.floor(Math.abs(cents) / 100)}.${pad(Math.abs(cents) % 100, 2)}`;
/** 元（字符串或数字，最多两位小数）→ 分；格式不对返回 null。 */
function cents(v: unknown): number | null {
  const s = str(v);
  const m = /^(\d{1,9})(?:\.(\d{1,2}))?$/.exec(s);
  if (!m) return null;
  return Number(m[1]) * 100 + Number((m[2] ?? '').padEnd(2, '0'));
}
const c = (v: string) => cents(v) ?? 0;
const percent = (part: number, total: number) => (total > 0 ? ((part / total) * 100).toFixed(2) : '0.00');
const bp = (v: number) => (v / 100).toFixed(2);
const has = (req: MockRequest, key: string) => Object.prototype.hasOwnProperty.call(req.body, key);

/** 请求体里的可选金额：没传或为 0 返回 0，格式不对 400。 */
function amountOf(req: MockRequest, key = 'amount'): number {
  if (!has(req, key) || str(req.body[key]) === '') return 0;
  const n = cents(req.body[key]);
  if (n === null) return reject(400, '金额格式不正确，最多两位小数');
  return n;
}

/** 固定种子的伪随机数：每次启动生成的演示数据一致。 */
function rng(seed: number): () => number {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(s, 1664525) + 1013904223) >>> 0;
    return s / 2 ** 32;
  };
}

/** 占位二维码：很小的内联 SVG（mock 不生成真正的二维码）。 */
function placeholderQR(label: string): string {
  const eye = (x: number, y: number) => `<rect x="${x}" y="${y}" width="28" height="28" fill="#111"/><rect x="${x + 6}" y="${y + 6}" width="16" height="16" fill="#fff"/><rect x="${x + 10}" y="${y + 10}" width="8" height="8" fill="#111"/>`;
  const svg = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 120 120" width="240" height="240"><rect width="120" height="120" fill="#fff"/>${eye(8, 8)}${eye(84, 8)}${eye(8, 84)}<text x="60" y="64" font-size="12" font-family="sans-serif" text-anchor="middle" fill="#111">${label}</text><text x="78" y="104" font-size="8" font-family="sans-serif" text-anchor="middle" fill="#666">mock</text></svg>`;
  return `data:image/svg+xml;utf8,${encodeURIComponent(svg)}`;
}

/** 解析时间参数（文档 1.4）：RFC 3339、`YYYY-MM-DD HH:mm:ss`、`YYYY-MM-DD`（后两种按 Asia/Shanghai）。 */
function parseTime(v: string, end: boolean): number {
  let t = NaN;
  if (/^\d{4}-\d{2}-\d{2}$/.test(v)) t = Date.parse(`${v}T00:00:00+08:00`) + (end ? DAY : 0);
  else if (/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$/.test(v)) t = Date.parse(`${v.replace(' ', 'T')}+08:00`) + (end ? 1000 : 0);
  else if (/^\d{4}-\d{2}-\d{2}T/.test(v)) t = Date.parse(v) + (end ? 1 : 0);
  if (Number.isNaN(t)) return reject(400, '时间格式不正确');
  return t;
}

/** `created_from` / `created_to` → 判断函数。`big` 为 true 的大表默认查最近 90 天、跨度不超过 366 天。 */
function timeRange(q: URLSearchParams, big = false): (createdAt: string) => boolean {
  const rawFrom = q.get('created_from') ?? '';
  const rawTo = q.get('created_to') ?? '';
  let from = rawFrom ? parseTime(rawFrom, false) : -Infinity;
  const to = rawTo ? parseTime(rawTo, true) : Infinity;
  if (big && !rawFrom && !rawTo) from = Date.now() - 90 * DAY;
  if (from > to) reject(400, '开始时间不能晚于结束时间');
  if (big && Number.isFinite(from) && Number.isFinite(to) && to - from > 367 * DAY) reject(400, '查询的时间跨度不能超过 366 天');
  return (createdAt) => {
    const t = Date.parse(createdAt);
    return t >= from && t < to;
  };
}

/** 整数查询参数；没传返回 null，不是整数 400。 */
function intParam(q: URLSearchParams, key: string): number | null {
  const v = q.get(key);
  if (v === null || v === '') return null;
  if (!/^-?\d+$/.test(v)) return reject(400, `参数 ${key} 格式不正确`);
  return Number(v);
}

/** 排序：`field` 或 `-field`，只允许 allowed 里的字段。 */
function sorter<T>(q: URLSearchParams, allowed: Record<string, (row: T) => number>, fallback: string): (a: T, b: T) => number {
  const raw = q.get('sort') || fallback;
  const desc = raw.startsWith('-');
  const pick = allowed[desc ? raw.slice(1) : raw];
  if (!pick) return reject(400, '不支持的排序字段');
  return (a, b) => (desc ? pick(b) - pick(a) : pick(a) - pick(b));
}

// ---------- 数据模型 ----------

interface Account {
  id: number;
  email: string | null;
  phone: string | null;
  /** 空串表示尚未设置登录密码 */
  password: string;
  key: string;
  status: number;
  /** 余额（分） */
  balance: number;
  group_id: number;
  totp_enabled: boolean;
  /** 已调用 totp/setup、等待输入动态码确认 */
  totp_pending: boolean;
  key_login: boolean;
  key_type: number;
  public_key: string;
  refund_enabled: boolean;
  transfer_enabled: boolean;
  qq: string;
  site_url: string;
  pay_status: number;
  settle_status: number;
  settle_type: number;
  settle_account: string;
  settle_name: string;
  fee_mode: number;
  last_login_at: string | null;
  created_at: string;
}

interface Order {
  trade_no: string;
  out_trade_no: string;
  api_trade_no: string;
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

interface Refund {
  refund_no: string;
  out_refund_no: string;
  trade_no: string;
  amount: string;
  deduct_amount: string;
  status: number;
  source: number;
  err_msg: string;
  created_at: string;
  finished_at: string | null;
}

interface BalanceRecord {
  id: number;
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

interface NotifyTask {
  id: number;
  trade_no: string;
  status: number;
  attempts: number;
  next_at: string | null;
  last_at: string | null;
  last_code: number;
  last_error: string;
  created_at: string;
}

interface Settlement {
  id: number;
  auto: boolean;
  settle_type: number;
  account: string;
  name: string;
  amount: string;
  fee: string;
  real_amount: string;
  status: number;
  result: string;
  created_at: string;
  finished_at: string | null;
}

interface Transfer {
  biz_no: string;
  out_biz_no: string;
  pay_type: string;
  account: string;
  name: string;
  amount: string;
  cost_amount: string;
  status: number;
  source: number;
  remark: string;
  result: string;
  created_at: string;
  paid_at: string | null;
}

interface Complaint {
  id: number;
  trade_no: string;
  third_id: string;
  kind: string;
  title: string;
  content: string;
  phone: string;
  amount: string;
  status: number;
  created_at: string;
  updated_at: string;
}

interface Reply {
  id: number;
  author_type: number;
  author: string;
  content: string;
  images: string[];
  created_at: string;
}

interface ComplaintRow {
  complaint: Complaint;
  replies: Reply[];
  /** 所在通道是否支持在线处理（false 时 can_reply 恒为 false） */
  online: boolean;
}

interface Domain {
  id: number;
  domain: string;
  status: number;
  created_at: string;
}

interface LoginLog {
  id: number;
  action: 'login' | 'login_fail';
  success: boolean;
  method: string;
  reason: string;
  ip: string;
  created_at: string;
}

interface SessionRow {
  id: string;
  merchant_id: number;
  ip: string;
  ua: string;
  created_at: string;
  expires_at: string;
}

/** 一个商户名下的全部业务数据。 */
interface Store {
  orders: Order[];
  refunds: Refund[];
  records: BalanceRecord[];
  notifies: NotifyTask[];
  settlements: Settlement[];
  transfers: Transfer[];
  complaints: ComplaintRow[];
  domains: Domain[];
  logs: LoginLog[];
  /** 自增序号（单号、主键） */
  seq: number;
}

// ---------- 账号 ----------

const now0 = Date.now();

function newAccount(id: number, patch: Partial<Account>): Account {
  return {
    id,
    email: null,
    phone: null,
    password: '',
    key: `mock-key-${id}`,
    status: 1,
    balance: 0,
    group_id: 0,
    totp_enabled: false,
    totp_pending: false,
    key_login: false,
    key_type: 0,
    public_key: '',
    refund_enabled: true,
    transfer_enabled: false,
    qq: '',
    site_url: '',
    pay_status: 1,
    settle_status: 1,
    settle_type: 1,
    settle_account: '',
    settle_name: '',
    fee_mode: 0,
    last_login_at: null,
    created_at: iso(now0),
    ...patch,
  };
}

const ACCOUNTS: Account[] = [
  newAccount(1000, {
    email: 'demo@example.com',
    phone: '13800000000',
    password: 'demo1234',
    key_login: true,
    transfer_enabled: true,
    qq: '10001',
    site_url: 'https://shop.example.com',
    settle_account: 'payee@example.com',
    settle_name: '张三',
    last_login_at: iso(now0 - 26 * HOUR),
    created_at: iso(now0 - 200 * DAY),
  }),
  newAccount(1001, { email: 'totp@example.com', phone: '13800000001', password: 'demo1234', totp_enabled: true, created_at: iso(now0 - 90 * DAY) }),
];

const displayName = (m: Account) => m.email || m.phone || String(m.id);

// ---------- 会话 ----------

interface SessUser {
  /** 商户 ID */
  id: number;
  /** SESSION_ROWS 里对应记录的 id（会话管理页展示用） */
  sess: string;
}

export const sessions = createSessions<SessUser>('goepay_mock_merchant');

/** 会话管理页的数据；演示商户预置两条「其它设备」的会话。 */
let SESSION_ROWS: SessionRow[] = [
  { id: 'mock0000000000a1', merchant_id: 1000, ip: '203.0.113.24', ua: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15', created_at: iso(now0 - 26 * HOUR), expires_at: iso(now0 + 6 * DAY) },
  { id: 'mock0000000000b2', merchant_id: 1000, ip: '198.51.100.7', ua: 'Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Mobile Safari/537.36', created_at: iso(now0 - 3 * DAY), expires_at: iso(now0 + 4 * DAY) },
];

const clientIP = (req: MockRequest) => {
  const fwd = req.headers['x-forwarded-for'];
  return (Array.isArray(fwd) ? fwd[0] : fwd)?.split(',')[0]?.trim() || '192.0.2.10';
};

function sessionData(m: Account, csrf: string) {
  return {
    merchant: {
      id: m.id,
      name: displayName(m),
      email: m.email,
      phone: m.phone,
      status: m.status,
      balance: yuan(m.balance),
      group_id: m.group_id,
      totp_enabled: m.totp_enabled,
      has_password: m.password !== '',
      key_login: m.key_login,
      refund_enabled: m.refund_enabled,
      transfer_enabled: m.transfer_enabled,
    },
    permissions: [],
    csrf_token: csrf,
  };
}

type AuthedHandler = (req: MockRequest, m: Account, s: MockSession<SessUser>) => MockResponse | Promise<MockResponse>;

/** 需要登录的路由：校验会话与 CSRF（sessions.authed），取出当前商户，并把 Reject 转成失败响应。 */
function authed(handler: AuthedHandler): MockHandler {
  return sessions.authed(async (req, s) => {
    const m = ACCOUNTS.find((a) => a.id === s.user.id);
    if (!m || !SESSION_ROWS.some((r) => r.id === s.user.sess)) return fail(401, '未登录或登录已失效');
    if (m.status === 0) return fail(401, '账号已被停用');
    try {
      return await handler(req, m, s);
    } catch (e) {
      if (e instanceof Reject) return e.res;
      throw e;
    }
  });
}

/** 二次验证登录密码（文档 1.5）：空 400、未设置密码 422/1102、错误 422/1101。 */
function checkPassword(req: MockRequest, m: Account): void {
  const pw = typeof req.body.password === 'string' ? req.body.password : '';
  if (!pw) reject(400, '请输入登录密码');
  if (m.password === '') reject(422, '账号尚未设置登录密码，请先到「安全设置」设置密码', 1102);
  if (pw !== m.password) reject(422, '登录密码不正确', 1101);
}

/** 下线该商户除 keep 之外的全部会话，返回下线数量。 */
function revokeOthers(m: Account, keep: string): number {
  const before = SESSION_ROWS.length;
  SESSION_ROWS = SESSION_ROWS.filter((r) => r.merchant_id !== m.id || r.id === keep);
  return before - SESSION_ROWS.length;
}

// ---------- 业务数据 ----------

const STORES = new Map<number, Store>();

const emptyStore = (): Store => ({ orders: [], refunds: [], records: [], notifies: [], settlements: [], transfers: [], complaints: [], domains: [], logs: [], seq: 100 });

function storeOf(m: Account): Store {
  let s = STORES.get(m.id);
  if (!s) {
    s = m.id === 1000 ? seedDemo(m) : emptyStore();
    STORES.set(m.id, s);
  }
  return s;
}

const nextSeq = (st: Store) => ++st.seq;
const newNo = (st: Store, at: number) => `${stamp(at)}${pad(nextSeq(st) % 100_000, 5)}`;

/** 记一笔资金流水并更新余额。 */
function addRecord(st: Store, m: Account, direction: 1 | 2, amount: number, biz: string, tradeNo: string, remark: string, at: number): void {
  if (amount === 0) return;
  const before = m.balance;
  m.balance += direction === 1 ? amount : -amount;
  st.records.unshift({
    id: nextSeq(st),
    direction,
    amount: yuan(amount),
    balance_before: yuan(before),
    balance_after: yuan(m.balance),
    biz_type: biz,
    biz_type_name: BALANCE_BIZ[biz] ?? biz,
    trade_no: tradeNo,
    remark,
    created_at: iso(at),
  });
}

function settleFee(amount: number): number {
  if (amount <= 0) return 0;
  const fee = Math.round((amount * SETTLE.rateBP) / 10_000);
  return Math.min(Math.max(fee, SETTLE.feeMin), SETTLE.feeMax, amount);
}

function transferFee(amount: number): number {
  if (amount <= 0) return 0;
  return Math.max(Math.round((amount * TRANSFER.rateBP) / 10_000), TRANSFER.feeMin);
}

/** 演示商户的初始数据：约 60 笔订单以及由它们派生的退款、流水、通知、结算、代付、投诉。 */
function seedDemo(m: Account): Store {
  const st = emptyStore();
  const rand = rng(20260102);
  const now = Date.now();
  const products = ['演示商品：标准版月付', '演示商品：专业版年付', '演示商品：流量包 100G', '演示商品：年度会员', '演示商品：加油包', '演示商品：企业版席位'];
  const amounts = [990, 2900, 4900, 12800, 100, 19900, 6800, 59900, 1500, 29800];

  // —— 订单 ——
  for (let i = 0; i < 60; i++) {
    const created = Math.floor((now - (i < 6 ? 0.4 + i * 1.3 : (i - 5) * 12.7 + rand() * 3) * HOUR) / 1000) * 1000;
    const kind = i % 10;
    let status = 1;
    if (i === 0 || kind === 6 || kind === 7) status = 0;
    else if (kind === 9 && i % 20 === 9) status = 3;
    const paid = status !== 0;
    const closed = !paid && i !== 0;
    const bizType = i === 22 ? 2 : i % 13 === 4 ? 3 : i % 17 === 5 ? 9 : 0;
    const pt = !paid && i % 20 === 7 ? null : i % 11 === 10 ? PAY_TYPES[2] : i % 3 === 1 ? PAY_TYPES[1] : PAY_TYPES[0];
    const amount = amounts[(i + Math.floor(i / 10)) % amounts.length];
    const merchantAmount = Math.round(amount * 0.994);
    const api = bizType === 0;
    const tradeNo = `${stamp(created)}${pad(i + 1, 5)}`;
    st.orders.push({
      trade_no: tradeNo,
      out_trade_no: api ? `DEMO-${pad(10_001 + i, 5)}` : tradeNo,
      api_trade_no: paid ? `MOCK${stamp(created)}${pad(i + 1, 6)}` : '',
      biz_type: bizType,
      pay_type_id: pt?.id ?? 0,
      pay_type: pt?.name ?? '',
      pay_type_name: pt?.show_name ?? '',
      name: bizType === 2 ? '余额充值' : bizType === 9 ? '测试支付' : bizType === 3 ? '收款码收款' : products[i % products.length],
      amount: yuan(amount),
      pay_amount: yuan(amount),
      merchant_amount: yuan(bizType === 2 ? amount : merchantAmount),
      refunded: '0.00',
      rate_bp: bizType === 2 ? '100.00' : '99.40',
      status,
      closed,
      notify_url: api ? 'https://shop.example.com/pay/notify' : '',
      return_url: api ? 'https://shop.example.com/pay/return' : '',
      param: i % 7 === 0 ? 'attach' : '',
      client_ip: `203.0.113.${10 + i}`,
      device: i % 2 === 0 ? 'pc' : 'mobile',
      buyer: !paid ? '' : pt?.name === 'alipay' ? `buyer${pad(i, 2)}@example.com` : `mock-openid-${pad(i, 4)}`,
      created_at: iso(created),
      paid_at: paid ? iso(created + 20_000 + Math.floor(rand() * 70) * 1000) : null,
      closed_at: closed ? iso(created + 30 * 60_000) : null,
      expire_at: paid ? null : iso(created + 30 * 60_000),
    });
  }

  // —— 通知任务（API 订单支付后才有）——
  st.orders
    .filter((o) => o.paid_at && o.notify_url)
    .forEach((o, i) => {
      const paidAt = ts(o.paid_at);
      const abandoned = i % 9 === 4;
      const pending = i === 1;
      st.notifies.push({
        id: nextSeq(st),
        trade_no: o.trade_no,
        status: pending ? 0 : abandoned ? 2 : 1,
        attempts: pending ? 1 : abandoned ? 5 : i % 6 === 3 ? 2 : 1,
        next_at: pending ? iso(now + 5 * 60_000) : null,
        last_at: iso(paidAt + (abandoned ? 2 * HOUR : 1000)),
        last_code: pending ? 502 : abandoned ? 500 : 200,
        last_error: pending ? 'HTTP 502' : abandoned ? '商户服务器返回 HTTP 500' : '',
        created_at: o.paid_at ?? o.created_at,
      });
    });

  // —— 按时间顺序回放：订单收入、退款、结算、代付，得到流水与最终余额 ——
  const events: { at: number; run: () => void }[] = [];
  for (const o of st.orders) {
    if (!o.paid_at) continue;
    const at = ts(o.paid_at);
    events.push({ at, run: () => addRecord(st, m, 1, c(o.merchant_amount), o.biz_type === 2 ? 'recharge' : 'order_income', o.trade_no, `${o.biz_type === 2 ? '余额充值' : '订单收入'} ${o.trade_no}`, at) });
  }

  const seedRefund = (o: Order, amount: number, status: number, delay: number, source: number, err = '') => {
    const at = ts(o.paid_at) + delay;
    const full = amount >= c(o.pay_amount);
    const deduct = full ? c(o.merchant_amount) : amount;
    const refund: Refund = {
      refund_no: `${stamp(at)}${pad(90_000 + st.refunds.length + 1, 5)}`,
      out_refund_no: source === 0 ? `RF-${pad(10_001 + st.refunds.length, 5)}` : '',
      trade_no: o.trade_no,
      amount: yuan(amount),
      deduct_amount: yuan(status === 2 ? 0 : deduct),
      status,
      source,
      err_msg: err,
      created_at: iso(at),
      finished_at: status === 0 ? null : iso(at + 2000),
    };
    st.refunds.push(refund);
    if (status === 2) return;
    events.push({
      at,
      run: () => {
        addRecord(st, m, 2, deduct, 'refund', o.trade_no, `订单退款 ${refund.refund_no}`, at);
        if (status === 1) {
          o.refunded = yuan(c(o.refunded) + amount);
          o.status = 2;
        }
      },
    });
  };
  const refundTargets = st.orders.filter((_, i) => i % 10 === 8);
  refundTargets.forEach((o, i) => {
    const pay = c(o.pay_amount);
    if (i === 0) seedRefund(o, 300, 1, 2 * HOUR, 1);
    else if (i === 2) seedRefund(o, 300, 0, 40 * 60_000, 0); // 处理中：再次退款会得到 409
    else if (i === 4) {
      seedRefund(o, pay, 2, HOUR, 0, '上游通道返回：交易状态不允许退款');
      seedRefund(o, 500, 1, 3 * HOUR, 1);
    } else seedRefund(o, pay, 1, 5 * HOUR, i % 2 === 0 ? 2 : 0);
  });

  const seedSettle = (daysAgo: number, status: number, result: string, auto: boolean) => {
    const at = now - daysAgo * DAY;
    let amount = 0;
    let id = 0;
    events.push({
      at,
      run: () => {
        amount = Math.floor(m.balance / 2 / 100) * 100;
        if (amount < SETTLE.min) {
          amount = 0;
          return;
        }
        const fee = settleFee(amount);
        id = st.settlements.length + 1;
        st.settlements.unshift({ id, auto, settle_type: m.settle_type, account: m.settle_account, name: m.settle_name, amount: yuan(amount), fee: yuan(fee), real_amount: yuan(amount - fee), status, result, created_at: iso(at), finished_at: status === 1 || status === 3 ? iso(at + 9 * HOUR) : null });
        addRecord(st, m, 2, amount, 'settle', '', `申请结算 #${id}`, at);
      },
    });
    // 驳回：金额在处理时退回余额
    if (status === 3) events.push({ at: at + 9 * HOUR, run: () => addRecord(st, m, 1, amount, 'settle_return', '', `结算驳回退回 #${id}`, at + 9 * HOUR) });
  };
  seedSettle(21, 1, '已打款', true);
  seedSettle(12, 3, '收款账号与姓名不符，请核对后重新申请', false);
  seedSettle(7, 1, '已打款', false);
  seedSettle(1.5, 0, '', false);

  const seedTransfer = (daysAgo: number, status: number, payType: string, account: string, name: string, amount: number, result: string, source: number) => {
    const at = Math.floor((now - daysAgo * DAY) / 1000) * 1000;
    events.push({
      at,
      run: () => {
        const cost = amount + transferFee(amount);
        if (m.balance < cost) return;
        const n = st.transfers.length + 1;
        const bizNo = `${stamp(at)}${pad(80_000 + n, 5)}`;
        st.transfers.unshift({ biz_no: bizNo, out_biz_no: source === 0 ? `TF-${pad(10_000 + n, 5)}` : `M${stamp(at)}${pad(n, 4)}`, pay_type: payType, account, name, amount: yuan(amount), cost_amount: yuan(cost), status, source, remark: n % 2 === 1 ? '货款' : '', result, created_at: iso(at), paid_at: status === 1 ? iso(at + 3000) : null });
        addRecord(st, m, 2, cost, 'transfer', bizNo, `代付 ${bizNo}`, at);
        if (status === 2) addRecord(st, m, 1, cost, 'transfer_return', bizNo, `代付失败退回 ${bizNo}`, at + 5000);
      },
    });
  };
  seedTransfer(9, 1, 'alipay', 'payee@example.com', '张三', 5000, '', 1);
  seedTransfer(5, 2, 'bank', '6200000000000001', '李四', 8000, '收款账户信息有误', 1);
  seedTransfer(3, 1, 'wxpay', 'mock-openid-0001', '王五', 2600, '', 0);
  seedTransfer(0.1, 0, 'alipay', 'supplier@example.net', '赵六', 3000, '', 1);

  events.sort((a, b) => a.at - b.at).forEach((e) => e.run());

  // —— 投诉 ——
  const paidOrders = st.orders.filter((o) => o.status === 1 && o.biz_type === 0).slice(2);
  const complaintSeeds: { status: number; kind: string; title: string; content: string; online: boolean; hours: number }[] = [
    { status: 0, kind: '交易纠纷', title: '付款后未收到商品', content: '已付款两天仍未发货，申请退款。', online: true, hours: 5 },
    { status: 0, kind: '服务态度', title: '客服长时间无人回复', content: '咨询售后问题一直没有人处理。', online: true, hours: 20 },
    { status: 1, kind: '交易纠纷', title: '商品与描述不符', content: '收到的套餐与页面描述不一致，要求更换或退款。', online: true, hours: 52 },
    { status: 1, kind: '其它', title: '重复扣款', content: '同一笔订单被扣了两次，请核实。', online: false, hours: 80 },
    { status: 2, kind: '交易纠纷', title: '申请退款', content: '不想要了，申请退款。', online: true, hours: 190 },
    { status: 2, kind: '其它', title: '发票问题', content: '需要补开发票。', online: true, hours: 300 },
  ];
  complaintSeeds.forEach((seed, i) => {
    const o = paidOrders[i * 3];
    const at = now - seed.hours * HOUR;
    const replies: Reply[] = [{ id: nextSeq(st), author_type: 3, author: '投诉人', content: seed.content, images: [], created_at: iso(at) }];
    if (seed.status >= 1) {
      replies.push({ id: nextSeq(st), author_type: 2, author: String(m.id), content: '您好，已收到您的反馈，正在核实处理。', images: [], created_at: iso(at + 2 * HOUR) });
      replies.push({ id: nextSeq(st), author_type: 1, author: '平台客服', content: '请商户在 24 小时内给出处理结果。', images: [], created_at: iso(at + 3 * HOUR) });
    }
    if (seed.status === 2) replies.push({ id: nextSeq(st), author_type: 0, author: '系统', content: '投诉已处理完成。', images: [], created_at: iso(at + 6 * HOUR) });
    st.complaints.push({
      complaint: {
        id: i + 1,
        trade_no: i === 5 || !o ? '' : o.trade_no,
        third_id: `2000000000${pad(i + 1, 8)}`,
        kind: seed.kind,
        title: seed.title,
        content: seed.content,
        phone: i % 2 === 0 ? `1390000${pad(i + 1, 4)}` : '',
        amount: o ? o.pay_amount : '0.00',
        status: seed.status,
        created_at: iso(at),
        updated_at: replies[replies.length - 1].created_at,
      },
      replies,
      online: seed.online,
    });
  });

  // —— 授权域名、登录日志 ——
  st.domains = [
    { id: 1, domain: 'shop.example.com', status: 1, created_at: iso(now - 120 * DAY) },
    { id: 2, domain: 'pay.shop.example.com', status: 0, created_at: iso(now - 2 * DAY) },
    { id: 3, domain: 'old.example.net', status: 2, created_at: iso(now - 60 * DAY) },
  ];
  const reasons = ['bad_password', 'bad_totp', 'bad_key'];
  for (let i = 0; i < 12; i++) {
    const failed = i % 4 === 2;
    st.logs.push({
      id: nextSeq(st),
      action: failed ? 'login_fail' : 'login',
      success: !failed,
      method: failed ? '' : i % 5 === 3 ? 'key' : 'password',
      reason: failed ? reasons[i % reasons.length] : '',
      ip: i % 3 === 0 ? '203.0.113.24' : i % 3 === 1 ? '198.51.100.7' : '192.0.2.77',
      created_at: iso(now - (26 + i * 31) * HOUR),
    });
  }
  return st;
}

function addLoginLog(m: Account, req: MockRequest, success: boolean, method: string, reason: string): void {
  const st = storeOf(m);
  st.logs.unshift({ id: nextSeq(st), action: success ? 'login' : 'login_fail', success, method: success ? method : '', reason, ip: clientIP(req), created_at: iso(Date.now()) });
}

// ---------- 订单相关的派生信息 ----------

const findOrder = (st: Store, tradeNo: string): Order => st.orders.find((o) => o.trade_no === tradeNo) ?? reject(404, '订单不存在');

function refundableOf(st: Store, o: Order): number {
  if (o.status !== 1 && o.status !== 2) return 0;
  const pending = st.refunds.filter((r) => r.trade_no === o.trade_no && r.status === 0).reduce((sum, r) => sum + c(r.amount), 0);
  return Math.max(0, c(o.pay_amount) - c(o.refunded) - pending);
}

/** 当前不能在商户中心退款的原因；可以退款时返回空串。 */
function refundBlock(st: Store, m: Account, o: Order): string {
  if (!m.refund_enabled) return '当前账号未开通退款功能';
  if (m.status !== 1) return '账号状态异常，暂时不能发起退款';
  if (o.status === 0) return '订单尚未支付';
  if (o.status === 3) return '订单已被冻结，不能退款';
  if (o.biz_type === 2) return '余额充值订单不支持退款';
  if (c(o.refunded) >= c(o.pay_amount)) return '订单已全额退款';
  if (st.refunds.some((r) => r.trade_no === o.trade_no && r.status === 0)) return '该订单有退款正在处理';
  return '';
}

function orderDetail(st: Store, m: Account, o: Order) {
  const reason = refundBlock(st, m, o);
  return {
    order: o,
    fee_amount: yuan(Math.max(0, c(o.pay_amount) - c(o.merchant_amount))),
    notify: st.notifies.find((n) => n.trade_no === o.trade_no) ?? null,
    refunds: st.refunds.filter((r) => r.trade_no === o.trade_no).sort((a, b) => ts(b.created_at) - ts(a.created_at)),
    refundable: yuan(refundableOf(st, o)),
    can_refund: reason === '',
    refund_disabled_reason: reason,
    can_renotify: o.paid_at !== null && o.notify_url !== '',
  };
}

function filterOrders(st: Store, q: URLSearchParams): Order[] {
  const exact = Boolean(q.get('trade_no') || q.get('out_trade_no') || q.get('api_trade_no'));
  const inRange = exact && !q.get('created_from') && !q.get('created_to') ? () => true : timeRange(q, true);
  const payTypeID = intParam(q, 'pay_type_id');
  const status = intParam(q, 'status');
  const bizType = intParam(q, 'biz_type');
  const closed = q.get('closed') ?? '';
  if (closed !== '' && closed !== '0' && closed !== '1') reject(400, '参数 closed 只能是 0 或 1');
  const name = (q.get('name') ?? '').trim().toLowerCase();
  const buyer = (q.get('buyer') ?? '').trim();
  const min = q.get('amount_min') ? cents(q.get('amount_min')) : null;
  const max = q.get('amount_max') ? cents(q.get('amount_max')) : null;
  if ((q.get('amount_min') && min === null) || (q.get('amount_max') && max === null)) reject(400, '金额格式不正确');
  const rows = st.orders.filter(
    (o) =>
      inRange(o.created_at) &&
      (!q.get('trade_no') || o.trade_no === q.get('trade_no')) &&
      (!q.get('out_trade_no') || o.out_trade_no === q.get('out_trade_no')) &&
      (!q.get('api_trade_no') || o.api_trade_no === q.get('api_trade_no')) &&
      (payTypeID === null || o.pay_type_id === payTypeID) &&
      (status === null || o.status === status) &&
      (bizType === null || o.biz_type === bizType) &&
      (closed === '' || o.closed === (closed === '1')) &&
      (!name || o.name.toLowerCase().includes(name)) &&
      (!buyer || o.buyer === buyer) &&
      (min === null || c(o.amount) >= min) &&
      (max === null || c(o.amount) <= max),
  );
  return rows.sort(sorter<Order>(q, { created_at: (o) => ts(o.created_at), paid_at: (o) => ts(o.paid_at), amount: (o) => c(o.amount) }, '-created_at'));
}

// ---------- 概览 ----------

interface DayStat {
  order_count: number;
  paid_count: number;
  paid_amount: string;
  merchant_amount: string;
  refund_count: number;
  refund_amount: string;
  success_rate: string;
}

/** 统计 [from, to) 内创建的订单与退款。 */
function statOf(st: Store, from: number, to: number): DayStat {
  const orders = st.orders.filter((o) => ts(o.created_at) >= from && ts(o.created_at) < to);
  const paid = orders.filter((o) => o.paid_at);
  const refunds = st.refunds.filter((r) => r.status === 1 && ts(r.created_at) >= from && ts(r.created_at) < to);
  return {
    order_count: orders.length,
    paid_count: paid.length,
    paid_amount: yuan(paid.reduce((s, o) => s + c(o.pay_amount), 0)),
    merchant_amount: yuan(paid.reduce((s, o) => s + c(o.merchant_amount), 0)),
    refund_count: refunds.length,
    refund_amount: yuan(refunds.reduce((s, r) => s + c(r.amount), 0)),
    success_rate: percent(paid.length, orders.length),
  };
}

const ANNOUNCEMENTS = [
  { id: 2, content: '本周六 02:00–04:00 进行例行维护，期间下单与回调可能出现短暂延迟。', color: '#d4380d', created_at: iso(now0 - 2 * DAY) },
  { id: 1, content: '商户中心已支持二次验证，建议在「安全设置」中开启。', color: '', created_at: iso(now0 - 15 * DAY) },
];

/** 统计页的日期区间（YYYY-MM-DD，北京时间），返回 [from, to) 毫秒与日期文本。 */
function statRange(q: URLSearchParams) {
  const today = Date.parse(`${dayOf(Date.now())}T00:00:00+08:00`);
  const parse = (k: string) => {
    const v = q.get(k);
    if (!v) return null;
    const t = Date.parse(`${v}T00:00:00+08:00`);
    if (!/^\d{4}-\d{2}-\d{2}$/.test(v) || Number.isNaN(t)) reject(400, `日期参数 ${k} 应为 YYYY-MM-DD`);
    return t;
  };
  const to = parse('to') ?? today;
  const from = parse('from') ?? to - 29 * DAY;
  if (to < from) reject(400, '结束日期不能早于开始日期');
  if ((to - from) / DAY + 1 > 366) reject(400, '统计范围不能超过 366 天');
  return { from, to: to + DAY, fromText: dayOf(from), toText: dayOf(to) };
}

const withNet = (s: DayStat) => ({ ...s, net_amount: yuan(c(s.paid_amount) - c(s.refund_amount)) });

function statsDaily(m: Account, q: URLSearchParams) {
  const st = storeOf(m);
  const r = statRange(q);
  const items = [];
  for (let d = r.from; d < r.to; d += DAY) items.push({ day: dayOf(d), ...withNet(statOf(st, d, d + DAY)) });
  return { from: r.fromText, to: r.toText, total: withNet(statOf(st, r.from, r.to)), items };
}

/** mock 订单没有记录省份：按订单号散列到几个虚构的省份，仅用于页面展示。 */
const MOCK_PROVINCES: [number, string][] = [
  [44, '广东'],
  [33, '浙江'],
  [31, '上海'],
  [11, '北京'],
  [51, '四川'],
  [0, '未知'],
];

function statsRegion(m: Account, q: URLSearchParams) {
  const st = storeOf(m);
  const r = statRange(q);
  const total = statOf(st, r.from, r.to);
  const provinceOf = (tradeNo: string) => MOCK_PROVINCES[[...tradeNo].reduce((s, ch) => s + ch.charCodeAt(0), 0) % MOCK_PROVINCES.length];
  const items = MOCK_PROVINCES.map(([code, name]) => {
    const sub: Store = { ...st, orders: st.orders.filter((o) => provinceOf(o.trade_no)[0] === code), refunds: st.refunds.filter((x) => provinceOf(x.trade_no)[0] === code) };
    const s = statOf(sub, r.from, r.to);
    return { province: code, name, share: percent(c(s.paid_amount), c(total.paid_amount)), ...withNet(s) };
  })
    .filter((x) => x.order_count > 0 || x.refund_count > 0)
    .sort((a, b) => c(b.paid_amount) - c(a.paid_amount) || a.province - b.province);
  return { from: r.fromText, to: r.toText, total: withNet(total), items };
}

function overview(m: Account, days: number) {
  const st = storeOf(m);
  const now = Date.now();
  const today = Date.parse(`${dayOf(now)}T00:00:00+08:00`);
  const rangeFrom = today - (days - 1) * DAY;
  const trend = Array.from({ length: days }, (_, i) => {
    const from = rangeFrom + i * DAY;
    return { day: dayOf(from), ...statOf(st, from, from + DAY) };
  });
  const paid = st.orders.filter((o) => o.paid_at && ts(o.created_at) >= rangeFrom);
  const total = paid.reduce((s, o) => s + c(o.pay_amount), 0);
  const payTypes = PAY_TYPES.map((pt) => {
    const rows = paid.filter((o) => o.pay_type_id === pt.id);
    const amount = rows.reduce((s, o) => s + c(o.pay_amount), 0);
    return { pay_type_id: pt.id, name: pt.name, show_name: pt.show_name, paid_count: rows.length, amount };
  })
    .filter((p) => p.paid_count > 0)
    .sort((a, b) => b.amount - a.amount)
    .map(({ amount, ...p }) => ({ ...p, paid_amount: yuan(amount), percent: percent(amount, total) }));
  const pendingSettle = st.settlements.filter((s) => s.status === 0 || s.status === 2);
  const abandoned = st.notifies.filter((n) => n.status === 2 && ts(n.created_at) >= now - 7 * DAY);
  return {
    balance: yuan(m.balance),
    status: m.status,
    today: statOf(st, today, today + DAY),
    yesterday: statOf(st, today - DAY, today),
    last_7_days: statOf(st, today - 6 * DAY, today + DAY),
    trend,
    pay_types: payTypes,
    recent_orders: [...st.orders].sort((a, b) => ts(b.created_at) - ts(a.created_at)).slice(0, 8),
    announcements: ANNOUNCEMENTS,
    todo: {
      complaints_pending: st.complaints.filter((x) => x.complaint.status === 0).length,
      settle_pending_count: pendingSettle.length,
      settle_pending_amount: yuan(pendingSettle.reduce((s, x) => s + c(x.real_amount), 0)),
      domains_pending: st.domains.filter((d) => d.status === 0).length,
      notify_abandoned: abandoned.length,
      need_password: m.password === '',
      need_settle_account: m.settle_account === '',
      need_email: m.email === null,
      totp_disabled: !m.totp_enabled,
      pending_review: m.status === 2,
    },
    generated_at: iso(now),
  };
}

const opts = (dict: Record<string | number, string>, numeric = true) => Object.entries(dict).map(([value, label]) => ({ value: numeric ? Number(value) : value, label }));

const DICT = {
  order_status: opts({ 0: '未支付', 1: '已支付', 2: '已退款', 3: '已冻结' }),
  biz_type: opts({ 0: 'API 订单', 2: '余额充值', 3: '收款码', 9: '测试支付' }),
  refund_status: opts({ 0: '处理中', 1: '退款成功', 2: '退款失败' }),
  refund_source: opts({ 0: 'API', 1: '商户后台', 2: '管理后台', 3: '系统' }),
  notify_status: opts({ 0: '待投递', 1: '通知成功', 2: '已放弃' }),
  merchant_status: opts({ 0: '已封禁', 1: '正常', 2: '待审核' }),
  settle_type: opts({ 1: '支付宝', 2: '微信', 3: 'QQ 钱包', 4: '银行卡' }),
  settle_status: opts({ 0: '待结算', 1: '已完成', 2: '处理中', 3: '已驳回' }),
  transfer_status: opts({ 0: '处理中', 1: '转账成功', 2: '转账失败' }),
  transfer_source: opts({ 0: 'API', 1: '商户后台', 2: '管理后台', 3: '结算打款' }),
  transfer_pay_type: opts({ alipay: '支付宝', wxpay: '微信', qqpay: 'QQ 钱包', bank: '银行卡' }, false),
  complaint_status: opts({ 0: '待处理', 1: '处理中', 2: '已完成' }),
  domain_status: opts({ 0: '待审核', 1: '已通过', 2: '已拒绝' }),
  fee_mode: opts({ 0: '商户承担', 1: '买家承担' }),
  direction: opts({ 1: '收入', 2: '支出' }),
  key_type: opts({ 0: 'MD5 / RSA', 1: '仅 RSA' }),
  balance_biz_type: opts(BALANCE_BIZ, false),
  pay_device: opts({ 0: '全部设备', 1: '仅 PC', 2: '仅移动端' }),
  pay_types: PAY_TYPES,
};

// ---------- 结算 / 代付 / 资料 ----------

function settleConfig(m: Account, amount: number) {
  const st = storeOf(m);
  const filled = m.settle_account !== '' && m.settle_name !== '';
  const target = amount > 0 ? amount : m.balance;
  const fee = settleFee(target);
  let reason = '';
  if (m.status !== 1) reason = '账号状态异常，暂时不能申请结算';
  else if (m.settle_status !== 1) reason = '当前账号的结算功能已被关闭，请联系平台';
  else if (!filled) reason = '请先设置结算账号';
  else if (m.balance < SETTLE.min) reason = `余额不足最低结算金额 ${yuan(SETTLE.min)} 元`;
  const pending = st.settlements.filter((s) => s.status === 0 || s.status === 2);
  return {
    settle_open: SETTLE.open,
    manual_open: true,
    auto_open: true,
    min_amount: yuan(SETTLE.min),
    rate_bp: bp(SETTLE.rateBP),
    fee_min: yuan(SETTLE.feeMin),
    fee_max: yuan(SETTLE.feeMax),
    allowed_types: SETTLE.types,
    balance: yuan(m.balance),
    amount: yuan(target),
    fee: yuan(fee),
    real_amount: yuan(target - fee),
    settle_type: m.settle_type,
    account: m.settle_account,
    name: m.settle_name,
    can_apply: reason === '',
    reason,
    settle_status: m.settle_status,
    account_types: SETTLE.types,
    pending_count: pending.length,
    pending_amount: yuan(pending.reduce((s, x) => s + c(x.real_amount), 0)),
    has_password: m.password !== '',
    account_filled: filled,
    merchant_status: m.status,
  };
}

/** 校验结算账号格式（文档 6.2），返回规整后的账号。 */
function settleAccountOf(type: number, raw: string): string {
  const v = raw.trim();
  const okFormat =
    type === 1 ? EMAIL_RE.test(v) || /^1\d{10}$/.test(v) : type === 2 ? /^[A-Za-z0-9_-]{5,64}$/.test(v) : type === 3 ? /^\d{5,12}$/.test(v) : /^\d{8,30}$/.test(v);
  if (!okFormat) reject(400, ['', '支付宝账号应为手机号或邮箱', '微信号格式不正确', 'QQ 号应为 5–12 位数字', '银行卡号应为 8–30 位数字'][type] ?? '收款账号格式不正确');
  return v;
}

function profileOf(m: Account) {
  return {
    id: m.id,
    group_id: m.group_id,
    group_name: '默认用户组',
    email: m.email,
    phone: m.phone,
    qq: m.qq,
    site_url: m.site_url,
    balance: yuan(m.balance),
    status: m.status,
    pay_status: m.pay_status,
    settle_status: m.settle_status,
    settle_type: m.settle_type,
    settle_account: m.settle_account,
    settle_name: m.settle_name,
    key_type: m.key_type,
    key_login: m.key_login,
    refund_enabled: m.refund_enabled,
    transfer_enabled: m.transfer_enabled,
    fee_mode: m.fee_mode,
    pay_min: null,
    pay_max: null,
    totp_enabled: m.totp_enabled,
    has_password: m.password !== '',
    last_login_at: m.last_login_at,
    created_at: m.created_at,
  };
}

function complaintDetail(row: ComplaintRow) {
  return { complaint: row.complaint, replies: row.replies, can_reply: row.online && row.complaint.status !== 2 };
}

function findComplaint(st: Store, id: string): ComplaintRow {
  return st.complaints.find((x) => String(x.complaint.id) === id) ?? reject(404, '投诉不存在');
}

/** 把用户粘贴的地址规整成小写主机名（文档 9.8）。 */
function normalizeDomain(raw: string): string {
  let host = raw.trim().toLowerCase();
  if (!host) reject(400, '请输入域名');
  host = host.replace(/^[a-z][a-z0-9+.-]*:\/\//, '').replace(/[/?#].*$/, '').replace(/^[^@]*@/, '').replace(/:\d+$/, '');
  if (host.includes('*')) reject(400, '不支持通配符域名');
  if (/^\d{1,3}(\.\d{1,3}){3}$/.test(host) || host.includes(':')) reject(400, '请填写域名，不能是 IP 地址');
  if (host.length > 253 || !/^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$/.test(host)) reject(400, '域名格式不正确');
  return host;
}

const MOCK_PLATFORM_KEY = Buffer.from('mock-platform-public-key/for-demo-only/'.repeat(7)).toString('base64');
const toPEM = (b64: string) => `-----BEGIN PUBLIC KEY-----\n${(b64.match(/.{1,64}/g) ?? []).join('\n')}\n-----END PUBLIC KEY-----\n`;
const maskKey = (key: string) => (key.length <= 8 ? '****' : `${key.slice(0, 4)}****${key.slice(-4)}`);

/** 测试支付 / 余额充值下单：生成一笔未支付订单并返回收银台地址。 */
function createToolOrder(m: Account, req: MockRequest, bizType: 2 | 9): MockResponse {
  if (m.status !== 1) reject(403, '账号当前状态不能使用该功能');
  const amount = cents(req.body.amount);
  if (amount === null || amount <= 0) return reject(400, '请输入正确的金额');
  if (bizType === 9 && amount > TOOLS.testMax) reject(422, `测试支付金额不能超过 ${yuan(TOOLS.testMax)} 元`);
  if (bizType === 2 && amount < TOOLS.rechargeMin) reject(422, `充值金额不能低于 ${yuan(TOOLS.rechargeMin)} 元`);
  if (bizType === 2 && TOOLS.rechargeMax > 0 && amount > TOOLS.rechargeMax) reject(422, `充值金额不能超过 ${yuan(TOOLS.rechargeMax)} 元`);
  const name = str(req.body.pay_type);
  const pt = name ? PAY_TYPES.find((p) => p.name === name && p.status === 1 && p.id <= 2) : undefined;
  if (name && !pt) reject(422, '该支付方式暂不可用');
  const st = storeOf(m);
  const now = Date.now();
  const tradeNo = newNo(st, now);
  st.orders.unshift({
    trade_no: tradeNo,
    out_trade_no: tradeNo,
    api_trade_no: '',
    biz_type: bizType,
    pay_type_id: pt?.id ?? 0,
    pay_type: pt?.name ?? '',
    pay_type_name: pt?.show_name ?? '',
    name: bizType === 2 ? '余额充值' : '测试支付',
    amount: yuan(amount),
    pay_amount: yuan(amount),
    merchant_amount: yuan(bizType === 2 ? amount : Math.round(amount * 0.994)),
    refunded: '0.00',
    rate_bp: bizType === 2 ? '100.00' : '99.40',
    status: 0,
    closed: false,
    notify_url: '',
    return_url: '',
    param: '',
    client_ip: clientIP(req),
    device: 'pc',
    buyer: '',
    created_at: iso(now),
    paid_at: null,
    closed_at: null,
    expire_at: iso(now + 30 * 60_000),
  });
  return ok({ trade_no: tradeNo, amount: yuan(amount), pay_url: `${SITE_URL}pay/submit/${tradeNo}/mock${newToken(8)}` });
}

// ---------- 路由 ----------

export const merchantMock: MockRoutes = {
  // —— 2. 登录与注册 ——
  'GET /auth/config': () => ok(CONFIG),

  'POST /auth/login': (req) => {
    const byKey = has(req, 'pid') || has(req, 'key');
    let found: Account | undefined;
    if (byKey) {
      const pid = str(req.body.pid);
      const key = str(req.body.key);
      if (!pid || !key) return fail(400, '请输入商户 ID 和密钥');
      if (!CONFIG.key_login_open) return fail(403, '系统未开放密钥登录');
      found = ACCOUNTS.find((m) => String(m.id) === pid);
      if (!found || found.key !== key) {
        if (found) addLoginLog(found, req, false, 'key', 'bad_key');
        return fail(401, '商户 ID 或密钥错误');
      }
      if (!found.key_login || found.key_type === 1) {
        addLoginLog(found, req, false, 'key', 'key_login_disabled');
        return fail(403, '该商户未开启密钥登录');
      }
    } else {
      const account = str(req.body.account).toLowerCase();
      const password = typeof req.body.password === 'string' ? req.body.password : '';
      if (!account || !password) return fail(400, '请输入账号和密码');
      found = ACCOUNTS.find((m) => m.email === account || m.phone === account);
      if (!found || found.password === '' || found.password !== password) {
        if (found) addLoginLog(found, req, false, 'password', 'bad_password');
        return fail(401, '账号或密码错误');
      }
    }
    if (found.status === 0) {
      addLoginLog(found, req, false, byKey ? 'key' : 'password', 'banned');
      return fail(403, '账号已被停用');
    }
    if (found.totp_enabled) {
      const code = str(req.body.totp_code);
      if (!code) return fail(401, '请输入动态验证码', { totp_required: true }, 1002);
      if (code !== TOTP_CODE) {
        addLoginLog(found, req, false, byKey ? 'key' : 'password', 'bad_totp');
        return fail(401, '动态验证码错误', { totp_required: true }, 1002);
      }
    }
    const now = Date.now();
    const row: SessionRow = { id: newToken(8), merchant_id: found.id, ip: clientIP(req), ua: String(req.headers['user-agent'] ?? ''), created_at: iso(now), expires_at: iso(now + 7 * DAY) };
    SESSION_ROWS.unshift(row);
    addLoginLog(found, req, true, byKey ? 'key' : 'password', '');
    found.last_login_at = iso(now);
    const { session, cookie } = sessions.start({ id: found.id, sess: row.id });
    return ok(sessionData(found, session.csrf), { cookies: [cookie] });
  },

  'GET /auth/session': authed((_req, m, s) => ok(sessionData(m, s.csrf))),

  'POST /auth/logout': (req) => {
    const s = sessions.get(req);
    if (s) {
      if (req.headers['x-csrf-token'] !== s.csrf) return fail(403, 'CSRF 校验失败，请刷新页面后重试');
      SESSION_ROWS = SESSION_ROWS.filter((r) => r.id !== s.user.sess);
    }
    return ok(null, { cookies: [sessions.end(req)] });
  },

  'POST /auth/send-code': (req) => {
    const email = str(req.body.email).toLowerCase();
    const scene = str(req.body.scene);
    if (!EMAIL_RE.test(email)) return fail(400, '邮箱地址格式不正确');
    if (scene !== 'register' && scene !== 'reset' && scene !== 'bind') return fail(400, '不支持的验证码场景');
    if (scene === 'register' && !CONFIG.reg_open) return fail(422, '系统暂未开放注册');
    if (scene === 'bind') {
      const s = sessions.get(req);
      const m = s && ACCOUNTS.find((a) => a.id === s.user.id);
      if (!s || !m) return fail(401, '未登录或登录已失效');
      if (req.headers['x-csrf-token'] !== s.csrf) return fail(403, 'CSRF 校验失败，请刷新页面后重试');
      if (m.email === email) return fail(400, '新邮箱不能与当前邮箱相同');
    }
    return ok({ expires_in: 300 }, { msg: `mock：验证码为 ${scene === 'reset' ? RESET_CODE : EMAIL_CODE}` });
  },

  'POST /auth/register': (req) => {
    const email = str(req.body.email).toLowerCase();
    const password = typeof req.body.password === 'string' ? req.body.password : '';
    if (!CONFIG.reg_open) return fail(422, '系统暂未开放注册');
    if (!EMAIL_RE.test(email)) return fail(400, '邮箱地址格式不正确');
    if (password.length < 8 || password.length > 128) return fail(400, '密码长度应为 8–128 个字符');
    if (CONFIG.reg_invite_required && !str(req.body.invite_code)) return fail(400, '请填写邀请码');
    if (CONFIG.reg_email_verify && str(req.body.email_code) !== EMAIL_CODE) return fail(422, '邮箱验证码错误或已过期', undefined, 1103);
    if (ACCOUNTS.some((m) => m.email === email)) return fail(409, '该邮箱已注册');
    const id = 1000 + ACCOUNTS.length;
    const status = CONFIG.reg_need_review ? 2 : 1;
    ACCOUNTS.push(newAccount(id, { email, password, status, created_at: iso(Date.now()) }));
    return ok({ id, status });
  },

  'POST /auth/reset-password': (req) => {
    const email = str(req.body.email).toLowerCase();
    const password = typeof req.body.password === 'string' ? req.body.password : '';
    if (!EMAIL_RE.test(email)) return fail(400, '邮箱地址格式不正确');
    if (password.length < 8 || password.length > 128) return fail(400, '密码长度应为 8–128 个字符');
    const found = ACCOUNTS.find((m) => m.email === email);
    if (!found || str(req.body.email_code) !== RESET_CODE) return fail(422, '邮箱验证码错误或已过期', undefined, 1103);
    found.password = password;
    revokeOthers(found, '');
    // 重设密码后仍然有效的其它登录方式（真实后端按账号实际情况返回）
    return ok({ bindings: [], key_login: found.key_login, reclaimed: false });
  },

  // —— 3. 概览与字典 ——
  'GET /overview': authed((req, m) => {
    const days = req.query.get('days') || '7';
    if (days !== '7' && days !== '30') reject(400, '参数 days 只能是 7 或 30');
    return ok(overview(m, Number(days)));
  }),
  'GET /announcements': authed(() => ok({ items: ANNOUNCEMENTS })),
  'GET /dict': authed(() => ok(DICT)),
  // 交易统计（每日 / 地区），区间默认最近 30 天
  'GET /stats/daily': authed((req, m) => ok(statsDaily(m, req.query))),
  'GET /stats/region': authed((req, m) => ok(statsRegion(m, req.query))),

  // —— 4. 订单 ——
  'GET /orders': authed((req, m) => {
    const rows = filterOrders(storeOf(m), req.query);
    const sum = (pick: (o: Order) => string) => yuan(rows.reduce((s, o) => s + c(pick(o)), 0));
    const summary = { count: rows.length, amount: sum((o) => o.amount), pay_amount: sum((o) => o.pay_amount), merchant_amount: sum((o) => o.merchant_amount), refunded: sum((o) => o.refunded) };
    return ok({ ...paginate(rows, req.query), summary });
  }),

  // 必须排在 `/orders/:trade_no` 之前。mock 中间件只会返回 JSON 信封，没法模拟 CSV 下载
  'GET /orders/export': authed((req, m) => {
    filterOrders(storeOf(m), req.query);
    return fail(422, 'mock 环境不支持导出');
  }),

  'GET /orders/:trade_no': authed((req, m) => {
    const st = storeOf(m);
    return ok(orderDetail(st, m, findOrder(st, req.params.trade_no)));
  }),

  'POST /orders/:trade_no/refund': authed((req, m) => {
    const st = storeOf(m);
    const o = findOrder(st, req.params.trade_no);
    const reason = str(req.body.reason);
    const outNo = str(req.body.out_refund_no);
    let amount = amountOf(req);
    if (Array.from(reason).length > 200) reject(400, '退款原因最多 200 个字符');
    if (outNo && !BIZ_NO_RE.test(outNo)) reject(400, '商户退款单号格式不正确');
    checkPassword(req, m);
    // 幂等：同一个 out_refund_no 返回同一张退款单
    const dup = outNo ? st.refunds.find((r) => r.out_refund_no === outNo) : undefined;
    if (dup) return dup.trade_no === o.trade_no ? ok(dup) : reject(409, '该商户退款单号已用于其它订单');
    if (st.refunds.some((r) => r.trade_no === o.trade_no && r.status === 0)) reject(409, '该订单有退款正在处理，请稍后再试');
    const block = refundBlock(st, m, o);
    if (block) reject(422, block);
    const refundable = refundableOf(st, o);
    if (amount === 0) amount = refundable;
    if (amount > refundable) reject(422, `退款金额超过可退金额 ${yuan(refundable)} 元`);
    const full = amount === c(o.pay_amount);
    const deduct = full ? c(o.merchant_amount) : amount;
    if (m.balance < deduct) reject(422, '余额不足，无法退款', 1001);
    const now = Date.now();
    const refund: Refund = { refund_no: newNo(st, now), out_refund_no: outNo, trade_no: o.trade_no, amount: yuan(amount), deduct_amount: yuan(deduct), status: 1, source: 1, err_msg: '', created_at: iso(now), finished_at: iso(now + 1000) };
    st.refunds.unshift(refund);
    o.refunded = yuan(c(o.refunded) + amount);
    o.status = 2;
    addRecord(st, m, 2, deduct, 'refund', o.trade_no, `订单退款 ${refund.refund_no}${reason ? `（${reason}）` : ''}`, now);
    return ok(refund);
  }),

  'POST /orders/:trade_no/renotify': authed((req, m) => {
    const st = storeOf(m);
    const o = findOrder(st, req.params.trade_no);
    if (!o.paid_at) reject(422, '订单尚未支付，不能重发通知');
    if (!o.notify_url) reject(422, '订单没有通知地址');
    const now = Date.now();
    const task = st.notifies.find((n) => n.trade_no === o.trade_no);
    if (task) Object.assign(task, { status: 0, attempts: 0, next_at: iso(now), last_error: '' });
    else st.notifies.unshift({ id: nextSeq(st), trade_no: o.trade_no, status: 0, attempts: 0, next_at: iso(now), last_at: null, last_code: 0, last_error: '', created_at: iso(now) });
    return ok(null);
  }),

  // —— 5. 退款、资金明细、通知记录 ——
  'GET /refunds': authed((req, m) => {
    const q = req.query;
    const exact = Boolean(q.get('refund_no') || q.get('out_refund_no') || q.get('trade_no'));
    const inRange = exact && !q.get('created_from') && !q.get('created_to') ? () => true : timeRange(q, true);
    const status = intParam(q, 'status');
    const rows = storeOf(m).refunds.filter(
      (r) => inRange(r.created_at) && (!q.get('refund_no') || r.refund_no === q.get('refund_no')) && (!q.get('out_refund_no') || r.out_refund_no === q.get('out_refund_no')) && (!q.get('trade_no') || r.trade_no === q.get('trade_no')) && (status === null || r.status === status),
    );
    rows.sort(sorter<Refund>(q, { created_at: (r) => ts(r.created_at), finished_at: (r) => ts(r.finished_at), amount: (r) => c(r.amount) }, '-created_at'));
    return ok(paginate(rows, q));
  }),

  'GET /refunds/:refund_no': authed((req, m) => {
    const st = storeOf(m);
    const refund = st.refunds.find((r) => r.refund_no === req.params.refund_no) ?? reject(404, '退款单不存在');
    return ok({ refund, order: st.orders.find((o) => o.trade_no === refund.trade_no) ?? null });
  }),

  'GET /balance-records': authed((req, m) => {
    const q = req.query;
    const inRange = q.get('trade_no') && !q.get('created_from') && !q.get('created_to') ? () => true : timeRange(q, true);
    const direction = intParam(q, 'direction');
    const biz = q.get('biz_type') ?? '';
    const ranged = storeOf(m).records.filter((r) => inRange(r.created_at));
    const rows = ranged.filter((r) => (!biz || r.biz_type === biz) && (direction === null || r.direction === direction) && (!q.get('trade_no') || r.trade_no === q.get('trade_no')));
    rows.sort((a, b) => ts(b.created_at) - ts(a.created_at) || b.id - a.id);
    const total = (dir: number) => yuan(ranged.filter((r) => r.direction === dir).reduce((s, r) => s + c(r.amount), 0));
    return ok({ ...paginate(rows, q), summary: { income: total(1), expense: total(2) } });
  }),

  'GET /notify-tasks': authed((req, m) => {
    const q = req.query;
    const inRange = q.get('trade_no') && !q.get('created_from') && !q.get('created_to') ? () => true : timeRange(q, true);
    const status = intParam(q, 'status');
    const rows = storeOf(m).notifies.filter((n) => inRange(n.created_at) && (!q.get('trade_no') || n.trade_no === q.get('trade_no')) && (status === null || n.status === status));
    rows.sort((a, b) => ts(b.created_at) - ts(a.created_at));
    return ok(paginate(rows, q));
  }),

  // —— 6. 结算 ——
  'GET /settle/config': authed((req, m) => {
    const raw = req.query.get('amount');
    const amount = raw ? cents(raw) : 0;
    if (amount === null) return reject(400, '金额格式不正确');
    return ok(settleConfig(m, amount));
  }),

  'PUT /settle/account': authed((req, m) => {
    const type = Number(str(req.body.settle_type));
    const name = str(req.body.settle_name);
    if (!SETTLE.types.includes(type)) reject(400, '不支持的收款方式');
    const account = settleAccountOf(type, str(req.body.settle_account));
    if (!name) reject(400, '请输入收款人姓名');
    if (Array.from(name).length > 32) reject(400, '收款人姓名最多 32 个字符');
    checkPassword(req, m);
    Object.assign(m, { settle_type: type, settle_account: account, settle_name: name });
    return ok({ settle_type: type, settle_account: account, settle_name: name });
  }),

  'POST /settle/apply': authed((req, m) => {
    const st = storeOf(m);
    let amount = amountOf(req);
    checkPassword(req, m);
    const cfg = settleConfig(m, amount);
    if (!cfg.can_apply) reject(422, cfg.reason);
    if (amount === 0) amount = m.balance;
    if (amount < SETTLE.min) reject(422, `结算金额不能低于 ${yuan(SETTLE.min)} 元`);
    if (amount > m.balance) reject(422, '结算金额超过可用余额', 1001);
    const now = Date.now();
    const fee = settleFee(amount);
    const row: Settlement = { id: st.settlements.reduce((max, s) => Math.max(max, s.id), 0) + 1, auto: false, settle_type: m.settle_type, account: m.settle_account, name: m.settle_name, amount: yuan(amount), fee: yuan(fee), real_amount: yuan(amount - fee), status: 0, result: '', created_at: iso(now), finished_at: null };
    st.settlements.unshift(row);
    addRecord(st, m, 2, amount, 'settle', '', `申请结算 #${row.id}`, now);
    return ok(row);
  }),

  'GET /settlements': authed((req, m) => {
    const inRange = timeRange(req.query);
    const status = intParam(req.query, 'status');
    const rows = storeOf(m).settlements.filter((s) => inRange(s.created_at) && (status === null || s.status === status));
    rows.sort((a, b) => ts(b.created_at) - ts(a.created_at));
    return ok(paginate(rows, req.query));
  }),

  'GET /settlements/:id': authed((req, m) => ok(storeOf(m).settlements.find((s) => String(s.id) === req.params.id) ?? reject(404, '结算单不存在'))),

  // —— 7. 代付转账 ——
  // 必须排在 `/transfers/:biz_no` 之前
  'GET /transfers/config': authed((req, m) => {
    const raw = req.query.get('amount');
    const amount = raw ? cents(raw) : null;
    if (raw && amount === null) reject(400, '金额格式不正确');
    const trial = amount === null ? {} : { amount: yuan(amount), fee: yuan(transferFee(amount)), cost_amount: yuan(amount + transferFee(amount)) };
    return ok({
      transfer_open: true,
      transfer_enabled: m.transfer_enabled,
      available: m.transfer_enabled && m.status === 1,
      min_amount: yuan(TRANSFER.min),
      max_amount: yuan(TRANSFER.max),
      pay_types: TRANSFER_TYPES,
      balance: yuan(m.balance),
      has_password: m.password !== '',
      rate_bp: bp(TRANSFER.rateBP),
      fee_min: yuan(TRANSFER.feeMin),
      ...trial,
    });
  }),

  'GET /transfers': authed((req, m) => {
    const q = req.query;
    const exact = Boolean(q.get('biz_no') || q.get('out_biz_no'));
    const inRange = exact && !q.get('created_from') && !q.get('created_to') ? () => true : timeRange(q, true);
    const status = intParam(q, 'status');
    const rows = storeOf(m).transfers.filter(
      (t) => inRange(t.created_at) && (!q.get('biz_no') || t.biz_no === q.get('biz_no')) && (!q.get('out_biz_no') || t.out_biz_no === q.get('out_biz_no')) && (!q.get('pay_type') || t.pay_type === q.get('pay_type')) && (status === null || t.status === status),
    );
    rows.sort((a, b) => ts(b.created_at) - ts(a.created_at));
    return ok(paginate(rows, q));
  }),

  'POST /transfers': authed((req, m) => {
    const st = storeOf(m);
    const payType = str(req.body.pay_type);
    const account = str(req.body.account);
    const name = str(req.body.name);
    const remark = str(req.body.remark);
    const outNo = str(req.body.out_biz_no);
    const amount = cents(req.body.amount);
    if (!['alipay', 'wxpay', 'qqpay', 'bank'].includes(payType)) reject(400, '请选择代付方式');
    if (!account || account.length > 128) reject(400, '请输入收款账号（最长 128 个字符）');
    if (!name || Array.from(name).length > 64) reject(400, '请输入收款人姓名（最长 64 个字符）');
    if (amount === null || amount <= 0) return reject(400, '请输入正确的转账金额');
    if (Array.from(remark).length > 200) reject(400, '备注最多 200 个字符');
    if (outNo && !BIZ_NO_RE.test(outNo)) reject(400, '商户转账单号格式不正确');
    checkPassword(req, m);
    if (!m.transfer_enabled) reject(422, '当前账号未开通代付功能');
    if (m.status !== 1) reject(422, '账号状态异常，暂时不能发起代付');
    // 幂等：同一个 out_biz_no 返回同一张代付单
    const dup = outNo ? st.transfers.find((t) => t.out_biz_no === outNo) : undefined;
    if (dup) return ok(dup);
    if (!TRANSFER_TYPES.some((t) => t.value === payType)) reject(422, '该代付方式暂无可用通道');
    if (amount < TRANSFER.min) reject(422, `单笔转账金额不能低于 ${yuan(TRANSFER.min)} 元`);
    if (TRANSFER.max > 0 && amount > TRANSFER.max) reject(422, `单笔转账金额不能超过 ${yuan(TRANSFER.max)} 元`);
    const cost = amount + transferFee(amount);
    if (m.balance < cost) reject(422, '余额不足', 1001);
    const now = Date.now();
    const bizNo = newNo(st, now);
    // 一半直接成功，一半停在「处理中」，便于演示「查询结果」
    const done = Math.random() < 0.5;
    const row: Transfer = { biz_no: bizNo, out_biz_no: outNo || `M${bizNo}`, pay_type: payType, account, name, amount: yuan(amount), cost_amount: yuan(cost), status: done ? 1 : 0, source: 1, remark, result: '', created_at: iso(now), paid_at: done ? iso(now + 1000) : null };
    st.transfers.unshift(row);
    addRecord(st, m, 2, cost, 'transfer', bizNo, `代付 ${bizNo}`, now);
    return ok(row);
  }),

  'GET /transfers/:biz_no': authed((req, m) => ok(storeOf(m).transfers.find((t) => t.biz_no === req.params.biz_no) ?? reject(404, '代付单不存在'))),

  'POST /transfers/:biz_no/query': authed((req, m) => {
    const row = storeOf(m).transfers.find((t) => t.biz_no === req.params.biz_no) ?? reject(404, '代付单不存在');
    if (row.status === 0) Object.assign(row, { status: 1, paid_at: iso(Date.now()) });
    return ok(row);
  }),

  // —— 8. 投诉 ——
  'GET /complaints': authed((req, m) => {
    const q = req.query;
    const inRange = timeRange(q);
    const status = intParam(q, 'status');
    const all = storeOf(m).complaints.map((x) => x.complaint);
    const rows = all.filter((x) => inRange(x.created_at) && (status === null || x.status === status) && (!q.get('trade_no') || x.trade_no === q.get('trade_no')));
    rows.sort((a, b) => ts(b.created_at) - ts(a.created_at));
    return ok({ ...paginate(rows, q), pending: all.filter((x) => x.status === 0).length });
  }),

  'GET /complaints/:id': authed((req, m) => ok(complaintDetail(findComplaint(storeOf(m), req.params.id)))),

  'POST /complaints/:id/reply': authed((req, m) => {
    const st = storeOf(m);
    const row = findComplaint(st, req.params.id);
    const content = str(req.body.content);
    const images = Array.isArray(req.body.images) ? req.body.images.map((x) => str(x)) : [];
    if (!content) reject(400, '请输入回复内容');
    if (Array.from(content).length > 1000) reject(400, '回复内容最多 1000 个字');
    if (images.length > 9 || images.some((u) => !/^https?:\/\//.test(u))) reject(400, '图片最多 9 张，且必须是 http(s) 地址');
    if (row.complaint.status === 2) reject(422, '投诉已处理完成，不能再回复');
    if (!row.online) reject(422, '该投诉所在的通道不支持在线回复，请到上游平台处理');
    const at = iso(Date.now());
    row.replies.push({ id: nextSeq(st), author_type: 2, author: String(m.id), content, images, created_at: at });
    if (row.complaint.status === 0) row.complaint.status = 1;
    row.complaint.updated_at = at;
    return ok(complaintDetail(row));
  }),

  'POST /complaints/:id/finish': authed((req, m) => {
    const st = storeOf(m);
    const row = findComplaint(st, req.params.id);
    if (row.complaint.status !== 2) {
      if (!row.online) reject(422, '该投诉所在的通道不支持在线处理，请到上游平台处理');
      const at = iso(Date.now());
      row.replies.push({ id: nextSeq(st), author_type: 0, author: '系统', content: '商户已将投诉标记为处理完成。', images: [], created_at: at });
      row.complaint.status = 2;
      row.complaint.updated_at = at;
    }
    return ok(complaintDetail(row));
  }),

  // —— 9. API 接入 ——
  'GET /developer/info': authed((_req, m) =>
    ok({
      merchant_id: m.id,
      api_url: SITE_URL,
      endpoints: {
        submit: `${SITE_URL}submit.php`,
        mapi: `${SITE_URL}mapi.php`,
        api: `${SITE_URL}api.php`,
        v2_submit: `${SITE_URL}api/pay/submit`,
        v2_create: `${SITE_URL}api/pay/create`,
        v2_query: `${SITE_URL}api/pay/query`,
        v2_refund: `${SITE_URL}api/pay/refund`,
      },
      key_type: m.key_type,
      api_key_masked: maskKey(m.key),
      public_key: m.public_key,
      has_public_key: m.public_key !== '',
      platform_public_key: MOCK_PLATFORM_KEY,
      platform_public_key_pem: toPEM(MOCK_PLATFORM_KEY),
      key_login: m.key_login,
      key_login_open: CONFIG.key_login_open,
      refund_enabled: m.refund_enabled,
      transfer_enabled: m.transfer_enabled,
      fee_mode: m.fee_mode,
      pay_min: null,
      pay_max: null,
      has_password: m.password !== '',
      domain_check: false,
    }),
  ),

  'GET /developer/pay-types': authed((_req, m) =>
    ok({
      fee_mode: m.fee_mode,
      items: [
        { pay_type_id: 1, name: 'alipay', show_name: '支付宝', device: 0, available: true, rate_min: '99.40', rate_max: '99.40', fee_rate_min: '0.60', fee_rate_max: '0.60' },
        { pay_type_id: 2, name: 'wxpay', show_name: '微信支付', device: 0, available: true, rate_min: '99.00', rate_max: '99.40', fee_rate_min: '0.60', fee_rate_max: '1.00' },
        { pay_type_id: 3, name: 'qqpay', show_name: 'QQ钱包', device: 0, available: false, rate_min: '99.00', rate_max: '99.00', fee_rate_min: '1.00', fee_rate_max: '1.00' },
      ],
    }),
  ),

  'POST /developer/key/reveal': authed((req, m) => {
    checkPassword(req, m);
    return ok({ api_key: m.key });
  }),

  'POST /developer/key/reset': authed((req, m, s) => {
    checkPassword(req, m);
    m.key = `mock-key-${m.id}-${newToken(8)}`;
    revokeOthers(m, s.user.sess);
    return ok({ api_key: m.key });
  }),

  'PUT /developer/key-type': authed((req, m) => {
    const keyType = Number(str(req.body.key_type));
    if (keyType !== 0 && keyType !== 1) reject(400, '不支持的签名方式');
    checkPassword(req, m);
    if (keyType === 1 && m.public_key === '') reject(422, '请先配置 RSA 公钥，再切换为「仅 RSA」');
    m.key_type = keyType;
    return ok({ key_type: keyType });
  }),

  'PUT /developer/public-key': authed((req, m) => {
    const raw = typeof req.body.public_key === 'string' ? req.body.public_key : '';
    const key = raw.replace(/-----[A-Z ]+-----/g, '').replace(/\s+/g, '');
    // mock 不解析 DER，只做粗略的格式检查：2048 位 RSA 公钥的 base64 约 392 个字符
    if (key !== '' && (!/^[A-Za-z0-9+/]+={0,2}$/.test(key) || key.length < 360)) reject(400, '公钥格式不正确，需要不低于 2048 位的 RSA 公钥');
    checkPassword(req, m);
    if (key === '' && m.key_type === 1) reject(422, '签名方式为「仅 RSA」时不能清除公钥');
    m.public_key = key;
    return ok({ public_key: key, has_public_key: key !== '' });
  }),

  'PUT /developer/key-login': authed((req, m) => {
    if (typeof req.body.enabled !== 'boolean') reject(400, '参数 enabled 必须是布尔值');
    checkPassword(req, m);
    m.key_login = req.body.enabled === true;
    return ok({ key_login: m.key_login });
  }),

  'GET /developer/domains': authed((_req, m) => ok({ items: storeOf(m).domains, max: MAX_DOMAINS, domain_check: false })),

  'POST /developer/domains': authed((req, m) => {
    const st = storeOf(m);
    const domain = normalizeDomain(str(req.body.domain));
    if (st.domains.some((d) => d.domain === domain)) reject(409, '该域名已添加');
    if (st.domains.length >= MAX_DOMAINS) reject(422, `最多添加 ${MAX_DOMAINS} 个域名`);
    const row: Domain = { id: st.domains.reduce((max, d) => Math.max(max, d.id), 0) + 1, domain, status: 0, created_at: iso(Date.now()) };
    st.domains.push(row);
    return ok(row);
  }),

  'DELETE /developer/domains/:id': authed((req, m) => {
    const st = storeOf(m);
    const i = st.domains.findIndex((d) => String(d.id) === req.params.id);
    if (i < 0) reject(404, '域名不存在');
    st.domains.splice(i, 1);
    return ok(null);
  }),

  // —— 10. 收款工具 ——
  'GET /tools/config': authed((_req, m) =>
    ok({
      test_pay_open: true,
      test_pay_max_amount: yuan(TOOLS.testMax),
      recharge_open: true,
      recharge_min_amount: yuan(TOOLS.rechargeMin),
      recharge_max_amount: yuan(TOOLS.rechargeMax),
      pay_types: PAY_TYPES.filter((p) => p.id <= 2).map((p) => ({ name: p.name, show_name: p.show_name })),
      balance: yuan(m.balance),
      active: m.status === 1,
    }),
  ),
  'POST /tools/test-pay': authed((req, m) => createToolOrder(m, req, 9)),
  'POST /tools/recharge': authed((req, m) => createToolOrder(m, req, 2)),

  'GET /tools/paycode': authed((_req, m) =>
    ok({
      url: `${SITE_URL}paypage/${m.id}/mock${pad(m.id, 16)}`,
      qrcode: placeholderQR(`商户 ${m.id}`),
      qrcode_url: '/merchant/api/tools/paycode.png',
      pay_status: m.pay_status,
      site_name: SITE_NAME,
    }),
  ),
  // mock 中间件只会返回 JSON，给不出 PNG；页面上的二维码请用 `/tools/paycode` 返回的 `qrcode`
  'GET /tools/paycode.png': authed(() => fail(422, 'mock 环境不提供收款码图片')),

  // —— 11. 账户设置 ——
  'GET /account/profile': authed((_req, m) => ok(profileOf(m))),

  'PUT /account/profile': authed((req, m) => {
    const patch: Partial<Account> = {};
    if (has(req, 'qq')) {
      const qq = str(req.body.qq);
      if (qq !== '' && !/^\d{5,12}$/.test(qq)) reject(400, 'QQ 号应为 5–12 位数字');
      patch.qq = qq;
    }
    if (has(req, 'site_url')) {
      const url = str(req.body.site_url);
      if (url !== '' && (!/^https?:\/\/[^\s/]+/.test(url) || url.length > 255)) reject(400, '网站地址应以 http:// 或 https:// 开头');
      patch.site_url = url;
    }
    if (has(req, 'phone')) {
      const phone = str(req.body.phone);
      if (phone !== '' && !/^\+?\d{6,15}$/.test(phone)) reject(400, '手机号格式不正确');
      if (phone !== (m.phone ?? '')) {
        checkPassword(req, m);
        if (phone === '' && m.email === null) reject(422, '没有绑定邮箱的账号不能清空手机号');
        if (phone !== '' && ACCOUNTS.some((a) => a.id !== m.id && a.phone === phone)) reject(409, '该手机号已被其它账号使用');
        patch.phone = phone === '' ? null : phone;
      }
    }
    Object.assign(m, patch);
    return ok(profileOf(m));
  }),

  'POST /account/email': authed((req, m, s) => {
    const email = str(req.body.email).toLowerCase();
    if (!EMAIL_RE.test(email)) reject(400, '邮箱地址格式不正确');
    if (email === m.email) reject(400, '新邮箱不能与当前邮箱相同');
    checkPassword(req, m);
    if (str(req.body.email_code) !== EMAIL_CODE) reject(422, '邮箱验证码错误或已过期', 1103);
    if (ACCOUNTS.some((a) => a.id !== m.id && a.email === email)) reject(409, '该邮箱已被其它账号使用');
    m.email = email;
    revokeOthers(m, s.user.sess);
    return ok({ email });
  }),

  'POST /account/password': authed((req, m, s) => {
    const next = typeof req.body.new_password === 'string' ? req.body.new_password : '';
    if (next.length < 8 || next.length > 128) reject(400, '新密码长度应为 8–128 个字符');
    if (m.password === '') {
      // 尚未设置密码的账号：凭发往绑定邮箱 / 已验证手机号的验证码（scene=reset）首次设置，商户密钥不能作为凭据
      if (!m.email && !m.phone) reject(422, '账号没有绑定邮箱或已验证的手机号，无法自助设置登录密码，请联系平台重置登录密码');
      const code = str(req.body.email_code) || str(req.body.sms_code);
      if (!code) reject(400, '账号尚未设置登录密码：请先获取发往绑定邮箱或手机号的验证码，再设置密码（商户密钥不能作为凭据）');
      if (code !== EMAIL_CODE) reject(422, '验证码错误或已过期', 1103);
    } else {
      const old = typeof req.body.old_password === 'string' ? req.body.old_password : '';
      if (!old) reject(400, '请输入原密码');
      if (old !== m.password) reject(422, '原密码不正确', 1101);
      if (next === old) reject(400, '新密码不能与原密码相同');
    }
    m.password = next;
    revokeOthers(m, s.user.sess);
    return ok(null);
  }),

  'POST /account/totp/setup': authed((req, m) => {
    checkPassword(req, m);
    if (m.totp_enabled) reject(422, '已开启二次验证，如需更换请先解绑');
    m.totp_pending = true;
    const label = encodeURIComponent(`${SITE_NAME}:${displayName(m)}`);
    return ok({ secret: TOTP_SECRET, otpauth_url: `otpauth://totp/${label}?secret=${TOTP_SECRET}&issuer=${encodeURIComponent(SITE_NAME)}`, qrcode: placeholderQR('TOTP'), expires_in: 600 });
  }),

  'POST /account/totp/enable': authed((req, m, s) => {
    if (m.totp_enabled) reject(422, '已开启二次验证');
    if (!m.totp_pending) reject(422, '绑定已过期，请重新开始');
    if (str(req.body.code) !== TOTP_CODE) reject(422, '动态验证码错误');
    Object.assign(m, { totp_enabled: true, totp_pending: false });
    revokeOthers(m, s.user.sess);
    return ok({ totp_enabled: true });
  }),

  'POST /account/totp/disable': authed((req, m, s) => {
    checkPassword(req, m);
    if (!m.totp_enabled) reject(422, '尚未开启二次验证');
    if (str(req.body.code) !== TOTP_CODE) reject(422, '动态验证码错误');
    m.totp_enabled = false;
    revokeOthers(m, s.user.sess);
    return ok({ totp_enabled: false });
  }),

  'GET /account/login-logs': authed((req, m) => {
    const action = req.query.get('action') ?? '';
    if (action !== '' && action !== 'login' && action !== 'login_fail') reject(400, '参数 action 只能是 login 或 login_fail');
    return ok(paginate(storeOf(m).logs.filter((l) => !action || l.action === action), req.query));
  }),

  'GET /account/sessions': authed((_req, m, s) =>
    ok({
      items: SESSION_ROWS.filter((r) => r.merchant_id === m.id)
        .map(({ merchant_id: _mid, ...r }) => ({ ...r, current: r.id === s.user.sess }))
        .sort((a, b) => Number(b.current) - Number(a.current) || ts(b.created_at) - ts(a.created_at)),
    }),
  ),

  'POST /account/sessions/revoke-others': authed((_req, m, s) => ok({ revoked: revokeOthers(m, s.user.sess) })),

  'DELETE /account/sessions/:id': authed((req, m, s) => {
    if (req.params.id === s.user.sess) reject(422, '不能下线当前会话，请使用退出登录');
    const i = SESSION_ROWS.findIndex((r) => r.merchant_id === m.id && r.id === req.params.id);
    if (i < 0) reject(404, '会话不存在');
    SESSION_ROWS.splice(i, 1);
    return ok(null);
  }),
  // —— 13–15. 扩展功能：一律「平台未开放」、没有历史数据 ——
  'GET /inner-transfer/config': authed((_req, m) =>
    ok({ open: false, min: '1.00', max: '0.00', day_limit: '0.00', rate_bp: '0.00', day_used: '0.00', day_left: null, balance: yuan(m.balance), has_password: true }),
  ),
  'GET /inner-transfers': authed((req) => ok(paginate([], req.query))),
  'GET /group': authed(() => ok({ open: false, max_periods: 12, current: { group_id: 0, name: '默认等级', purchased: false, expire_at: null }, plans: [] })),
  'GET /group/orders': authed((req) => ok(paginate([], req.query))),
  'GET /deposit': authed((_req, m) =>
    ok({ open: false, required: '0.00', balance: '0.00', shortfall: '0.00', rate_bp: '0.00', available_balance: yuan(m.balance), restricted: [], has_password: true }),
  ),
  'GET /deposit/records': authed((req) => ok(paginate([], req.query))),
  'GET /invite': authed((_req, m) =>
    ok({
      rules: { open: false, rate_bp: '0.00', base: 'profit', cap_profit: true, valid_days: 0, cap_amount: '0.00', settle_days: 0, group_rate_bp: '0.00' },
      code: `DEMO${m.id}`,
      link: `${SITE_URL}merchant/register?ref=DEMO${m.id}`,
      invitee_count: 0,
      rebate_pending: '0.00',
      rebate_settled: '0.00',
      code_required: false,
      code_quota: 0,
      code_unused: 0,
    }),
  ),
  'GET /invite/codes': authed(() => ok({ items: [] })),
  'GET /invite/invitees': authed((req) => ok(paginate([], req.query))),
  'GET /invite/rebates': authed((req) => ok({ ...paginate([], req.query), summary: { pending: '0.00', settled: '0.00', reversed: '0.00' } })),
  'GET /realname': authed(() =>
    ok({ open: false, corp_open: false, require_pay: false, require_settle: false, verified: false, current: null, latest: null, restricted: [], has_password: true }),
  ),
  'GET /profit-share/config': authed(() => ok({ receiver_open: false, channels: [] })),
  'GET /profit-share/receivers': authed(() => ok({ items: [], receiver_open: false })),
  'GET /profit-share/orders': authed((req) =>
    ok({ ...paginate([], req.query), summary: { count: 0, amount: '0.00', success_count: 0, success_amount: '0.00', returned_amount: '0.00', failed_count: 0, pending_count: 0 } }),
  ),
  'GET /sub-channels': authed(() => ok({ items: [] })),
  'GET /sub-channels/config': authed(() => ok({ self_service: false, review: true, channels: [] })),
  'GET /notice/config': authed(() => ok({ open: false, kinds: [], events: [], receiver_limit: 0, max_attempts: 6 })),
  'GET /notice/receivers': authed(() => ok({ items: [] })),
  'GET /notice/subscriptions': authed(() => ok({ items: [] })),
  'GET /notice/deliveries': authed((req) => ok(paginate([], req.query))),
  'GET /account/phone': authed((_req, m) => ok({ phone: m.phone, phone_verified: false, sms_ready: false, sms_login_open: false })),
  'GET /account/oauth': authed(() =>
    ok({
      items: [
        { provider: 'wechat', title: '微信', enabled: false, bound: false, nickname: '', bound_at: null },
        { provider: 'alipay', title: '支付宝', enabled: false, bound: false, nickname: '', bound_at: null },
      ],
    }),
  ),
  // 商户进件（mock/applyment.ts）
  ...applymentRoutes(
    'merchant',
    (h) => authed((req, m) => h(req, m.id)),
    (req, id) => {
      const m = ACCOUNTS.find((a) => a.id === id);
      if (m) checkPassword(req, m);
    },
  ),
};
