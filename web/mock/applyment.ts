/**
 * 进件 mock（仅开发）：后台与商户端共用一份内存数据。数据全部虚构。
 * 覆盖：进件渠道 / 插件、表单 schema（含全部字段类型）、上传、银行 / 支行 / 地区、申请列表与详情、管控记录。
 * 说明：mock 中间件只会返回 JSON，`/applyments/files/{id}` 无法给出真实图片，预览会显示为破图。
 */
import { fail, ok, paginate, str, type MockHandler, type MockRequest, type MockResponse, type MockRoutes } from './plugin.ts';

type Handler = (req: MockRequest, merchantId: number) => MockResponse;
/** 把处理器包成「需要登录」的路由；merchantId 为当前商户（后台为 0，表示不限）。 */
export type Wrap = (h: Handler) => MockHandler;
/** 二次验证登录密码（商户端）；不通过时抛出由 wrap 处理的异常。 */
export type Verify = (req: MockRequest, merchantId: number) => void;

const now = Date.now();
const iso = (ms: number) => new Date(ms).toISOString();
const HOUR = 3_600_000;

const MCH_TYPES = [
  { value: 'SUBJECT_TYPE_INDIVIDUAL', label: '个体工商户' },
  { value: 'SUBJECT_TYPE_ENTERPRISE', label: '企业' },
];

const PLUGINS = [
  {
    name: 'mock',
    title: '演示进件（mock）',
    channel_plugins: ['mock', 'wxpayn'],
    note: '演示插件：可走完整状态机，不会请求任何上游。',
    mch_types: MCH_TYPES,
    inputs: [
      { key: 'sp_mchid', label: '服务商商户号', type: 'input', required: true, secret: false, note: '示例：1900000001' },
      { key: 'api_key', label: 'APIv3 密钥', type: 'input', required: true, secret: true },
      { key: 'mode', label: '运行模式', type: 'select', required: true, secret: false, default: '0', options: [{ value: '0', label: '自动通过' }, { value: '1', label: '人工审核' }] },
      { key: 'notify_note', label: '人工审核备注', type: 'textarea', required: false, secret: false, show_if: 'mode=1' },
    ],
  },
];

interface ApplyChannelRow {
  id: number;
  plugin: string;
  plugin_title: string;
  channel_id: number;
  channel_name: string;
  name: string;
  description: string;
  price: string;
  sort: number;
  group_ids: number[];
  status: number;
  config: Record<string, string>;
  created_at: string;
  updated_at: string;
}

let channelSeq = 2;
const CHANNELS: ApplyChannelRow[] = [
  {
    id: 1,
    plugin: 'mock',
    plugin_title: '演示进件（mock）',
    channel_id: 1,
    channel_name: '演示通道',
    name: '演示特约商户进件',
    description: '提交主体、经营与结算资料，审核通过并签约后即可使用独立子商户号收款。',
    price: '10.00',
    sort: 0,
    group_ids: [],
    status: 1,
    config: { sp_mchid: '1900000001', api_key: 'mock-api-key-000000', mode: '0', notify_note: '' },
    created_at: iso(now - 30 * 24 * HOUR),
    updated_at: iso(now - 2 * 24 * HOUR),
  },
  {
    id: 2,
    plugin: 'mock',
    plugin_title: '演示进件（mock）',
    channel_id: 1,
    channel_name: '演示通道',
    name: '演示快速授权',
    description: '免费渠道：只需填写少量信息。',
    price: '0.00',
    sort: 1,
    group_ids: [],
    status: 1,
    config: { sp_mchid: '1900000002', api_key: 'mock-api-key-111111', mode: '1', notify_note: '' },
    created_at: iso(now - 20 * 24 * HOUR),
    updated_at: iso(now - 20 * 24 * HOUR),
  },
];

const ACCOUNT_TYPES = [
  { value: 'ACCOUNT_TYPE_BUSINESS', label: '对公银行账户' },
  { value: 'ACCOUNT_TYPE_PRIVATE', label: '经营者个人银行卡' },
];

/** 覆盖全部字段类型的演示表单。 */
function formSchema(mchType: string) {
  const enterprise = mchType === 'SUBJECT_TYPE_ENTERPRISE';
  return {
    steps: [
      {
        title: '主体信息',
        note: '请上传清晰、完整的证件照片，信息需与证件一致。',
        fields: [
          { key: 't_license', label: '营业执照', type: 'title' },
          { key: 'license_copy', label: '营业执照照片', type: 'image', required: true, note: '彩色原件或加盖公章的复印件' },
          { key: 'license_number', label: '统一社会信用代码', type: 'text', required: true, max_len: 18, pattern: '^[0-9A-Z]{18}$', pattern_msg: '应为 18 位数字或大写字母' },
          { key: 'merchant_name', label: '商户名称', type: 'text', required: true, max_len: 64, placeholder: '与营业执照一致' },
          { key: 'legal_person', label: '经营者 / 法人姓名', type: 'text', required: true, max_len: 32 },
          { key: 't_id', label: '经营者证件', type: 'title' },
          { key: 'id_card_copy', label: '身份证人像面', type: 'image', required: true },
          { key: 'id_card_national', label: '身份证国徽面', type: 'image', required: true },
          { key: 'id_card_number', label: '身份证号码', type: 'text', required: true, sensitive: true, pattern: '^\\d{17}[\\dX]$', pattern_msg: '请输入 18 位身份证号码' },
          { key: 'id_card_period', label: '证件有效期', type: 'idcard_valid_period', required: true },
          ...(enterprise ? [{ key: 'ubo_tips', label: '企业需填写最终受益人信息，如与法人一致可勾选下方选项。', type: 'tips' }, { key: 'ubo_same', label: '受益人', type: 'checkbox', options: [{ value: '1', label: '最终受益人与法人一致' }] }] : []),
        ],
      },
      {
        title: '经营信息',
        fields: [
          { key: 'short_name', label: '商户简称', type: 'text', required: true, max_len: 20, note: '在支付完成页向买家展示' },
          { key: 'service_phone', label: '客服电话', type: 'text', required: true, pattern: '^[0-9-]{7,20}$', pattern_msg: '请输入正确的电话号码' },
          { key: 'scene', label: '经营场景', type: 'radio', required: true, options: [{ value: 'store', label: '线下门店' }, { value: 'web', label: '网站' }, { value: 'mini', label: '小程序' }] },
          { key: 'store_address', label: '门店地址', type: 'region', levels: 3, required: true, show_if: { field: 'scene', values: ['store'] } },
          { key: 'store_street', label: '详细地址', type: 'textarea', max_len: 128, required: true, show_if: { field: 'scene', values: ['store'] } },
          { key: 'store_photos', label: '门店照片', type: 'images', max_count: 3, required: true, show_if: { field: 'scene', values: ['store'] } },
          { key: 'web_url', label: '网站地址', type: 'text', required: true, placeholder: 'https://shop.example.com', show_if: { field: 'scene', values: ['web'] } },
          { key: 'category', label: '经营类目', type: 'select', required: true, options: [{ value: '1', label: '餐饮' }, { value: '2', label: '零售' }, { value: '3', label: '生活服务' }] },
          { key: 'qualification', label: '特殊资质', type: 'file', note: '经营类目需要特殊资质时上传，支持 pdf', show_if: { field: 'category', values: ['1'] } },
          { key: 'open_date', label: '开业日期', type: 'date' },
          { key: 'staff', label: '员工人数', type: 'number', max_len: 6 },
        ],
      },
      {
        title: '结算账户',
        fields: [
          { key: 'account_type', label: '账户类型', type: 'radio', required: true, options: enterprise ? ACCOUNT_TYPES.slice(0, 1) : ACCOUNT_TYPES },
          { key: 'account_name', label: '开户名称', type: 'text', required: true, max_len: 64 },
          { key: 'account_bank', label: '开户银行', type: 'bank', required: true, account_type_field: 'account_type' },
          { key: 'bank_region', label: '开户银行省市', type: 'region', levels: 2, required: true },
          { key: 'bank_branch', label: '开户支行', type: 'branch', required: true, bank_field: 'account_bank', region_field: 'bank_region' },
          { key: 'account_number', label: '银行账号', type: 'text', required: true, sensitive: true, pattern: '^\\d{8,30}$', pattern_msg: '请输入 8–30 位数字' },
          { key: 'contact_tips', label: '提交后，超级管理员会收到签约通知，请确保手机号可用。', type: 'tips' },
          { key: 'contact_phone', label: '超级管理员手机号', type: 'text', required: true, sensitive: true, pattern: '^1\\d{10}$', pattern_msg: '请输入 11 位手机号' },
        ],
      },
    ],
  };
}

const BANKS = ['示例银行', '演示商业银行', '测试农村商业银行', '样例城市银行', '虚构储蓄银行', '模拟发展银行', '范例邮政银行', '示范村镇银行', '假想信用社', '演示合作银行', '示例国际银行', '演示民生银行'].map((n, i) => ({
  value: `B${String(i + 1).padStart(3, '0')}`,
  label: n,
  extra: { need_branch: true },
}));

const REGIONS: Record<string, { value: string; label: string }[]> = {
  '': [
    { value: '110000', label: '示例省' },
    { value: '120000', label: '演示省' },
  ],
  '110000': [
    { value: '110100', label: '示例市' },
    { value: '110200', label: '样例市' },
  ],
  '120000': [{ value: '120100', label: '演示市' }],
  '110100': [
    { value: '110101', label: '东区' },
    { value: '110102', label: '西区' },
  ],
  '110200': [{ value: '110201', label: '新区' }],
  '120100': [{ value: '120101', label: '中心区' }],
};

interface ApplyRow {
  id: number;
  apply_no: string;
  apply_channel_id: number;
  merchant_id: number;
  mch_type: string;
  mch_name: string;
  third_id: string;
  sub_mchid: string;
  status: number;
  submitting: boolean;
  paid: boolean;
  reason: string;
  remark: string;
  sign_url: string;
  sub_channel_id: number | null;
  pay_enabled: boolean | null;
  ext: Record<string, unknown>;
  info: Record<string, unknown>;
  refresh_at: string | null;
  created_at: string;
  updated_at: string;
}

const STATUS_TEXT = ['草稿', '审核中', '待账户验证', '待签约', '已完成', '已驳回', '已取消', '已冻结'];
let applySeq = 4;
let fileSeq = 1;

const sampleInfo = (name: string) => ({
  license_copy: 'mockfile-1',
  license_number: '91000000MA0000000X',
  merchant_name: name,
  legal_person: '张示例',
  id_card_copy: 'mockfile-2',
  id_card_national: 'mockfile-3',
  id_card_number: '1100**********001X',
  id_card_period: { begin: '2020-01-01', end: '长期' },
  short_name: '示例小店',
  service_phone: '010-00000000',
  scene: 'web',
  web_url: 'https://shop.example.com',
  category: '2',
  account_type: 'ACCOUNT_TYPE_BUSINESS',
  account_name: name,
  account_bank: BANKS[0],
  bank_region: { codes: ['110000', '110100'], names: ['示例省', '示例市'] },
  bank_branch: { value: 'BR0001', label: '示例银行示例市分行' },
  account_number: '6222********0000',
  contact_phone: '138****0000',
});

const APPLYMENTS: ApplyRow[] = [
  {
    id: 1, apply_no: 'AP2026120100000001', apply_channel_id: 1, merchant_id: 1000, mch_type: 'SUBJECT_TYPE_ENTERPRISE', mch_name: '示例科技有限公司', third_id: 'MOCK-TP-0001', sub_mchid: '1900000101',
    status: 4, submitting: false, paid: true, reason: '', remark: '', sign_url: '', sub_channel_id: 12, pay_enabled: true, ext: {}, info: sampleInfo('示例科技有限公司'),
    refresh_at: iso(now - 5 * HOUR), created_at: iso(now - 10 * 24 * HOUR), updated_at: iso(now - 5 * HOUR),
  },
  {
    id: 2, apply_no: 'AP2026120500000002', apply_channel_id: 1, merchant_id: 1000, mch_type: 'SUBJECT_TYPE_INDIVIDUAL', mch_name: '示例便利店', third_id: 'MOCK-TP-0002', sub_mchid: '',
    status: 5, submitting: false, paid: true, reason: '营业执照照片不清晰；银行账号与开户名称不一致', remark: '已电话通知商户', sign_url: '', sub_channel_id: null, pay_enabled: null,
    ext: { audit_detail: [{ field: 'license_copy', field_name: '营业执照照片', reject_reason: '照片模糊，无法识别' }, { field: 'account_number', field_name: '银行账号', reject_reason: '与开户名称不一致' }] },
    info: { ...sampleInfo('示例便利店'), account_type: 'ACCOUNT_TYPE_PRIVATE' }, refresh_at: iso(now - 26 * HOUR), created_at: iso(now - 6 * 24 * HOUR), updated_at: iso(now - 26 * HOUR),
  },
  {
    id: 3, apply_no: 'AP2026120900000003', apply_channel_id: 1, merchant_id: 1000, mch_type: 'SUBJECT_TYPE_ENTERPRISE', mch_name: '演示贸易有限公司', third_id: 'MOCK-TP-0003', sub_mchid: '',
    status: 3, submitting: false, paid: true, reason: '', remark: '', sign_url: 'https://pay.example.com/sign/mock-0003', sub_channel_id: null, pay_enabled: null,
    ext: { account_validation: { account_name: '演示贸易有限公司', pay_amount: '0.03', destination_account_number: '0000000000000000', destination_account_name: '示例收款账户', destination_account_bank: '示例银行', deadline: iso(now + 3 * 24 * HOUR) } },
    info: sampleInfo('演示贸易有限公司'), refresh_at: iso(now - HOUR), created_at: iso(now - 2 * 24 * HOUR), updated_at: iso(now - HOUR),
  },
  {
    id: 4, apply_no: 'AP2026121000000004', apply_channel_id: 2, merchant_id: 1001, mch_type: 'SUBJECT_TYPE_INDIVIDUAL', mch_name: '', third_id: '', sub_mchid: '',
    status: 0, submitting: false, paid: false, reason: '', remark: '', sign_url: '', sub_channel_id: null, pay_enabled: null, ext: {}, info: { short_name: '草稿小店' },
    refresh_at: null, created_at: iso(now - 3 * HOUR), updated_at: iso(now - 3 * HOUR),
  },
];

const RISKS = [
  {
    id: 1, channel_id: 1, channel_name: '演示通道', merchant_id: 1000, merchant_name: 'demo@example.com', sub_mchid: '1900000101', mch_name: '示例科技有限公司', third_id: 'MOCK-RISK-0001',
    risk_type: '交易异常', risk_desc: '近期交易存在异常集中退款', punish_type: '限制收款', punish_desc: '单日收款上限 1000 元', punish_at: iso(now - 3 * 24 * HOUR),
    recover_way: '提交经营说明与交易凭证', recover_url: 'https://pay.example.com/recover/mock-0001', status: 0, status_text: '处理中', created_at: iso(now - 3 * 24 * HOUR), updated_at: iso(now - 3 * 24 * HOUR),
  },
  {
    id: 2, channel_id: 1, channel_name: '演示通道', merchant_id: 1000, merchant_name: 'demo@example.com', sub_mchid: '1900000101', mch_name: '示例科技有限公司', third_id: 'MOCK-RISK-0002',
    risk_type: '信息不符', risk_desc: '经营内容与登记类目不符', punish_type: '暂停支付权限', punish_desc: '', punish_at: iso(now - 20 * 24 * HOUR),
    recover_way: '变更经营类目', recover_url: '', status: 1, status_text: '已解除', created_at: iso(now - 20 * 24 * HOUR), updated_at: iso(now - 15 * 24 * HOUR),
  },
];

const channelOf = (id: number) => CHANNELS.find((c) => c.id === id);
const mchTypeText = (v: string) => MCH_TYPES.find((t) => t.value === v)?.label ?? v;

function view(a: ApplyRow, admin: boolean) {
  const c = channelOf(a.apply_channel_id);
  const { info: _info, remark, ...rest } = a;
  return {
    ...rest,
    apply_channel_name: c?.name ?? '-',
    plugin: c?.plugin ?? '',
    mch_type_text: mchTypeText(a.mch_type),
    status_text: STATUS_TEXT[a.status] ?? String(a.status),
    price: c?.price ?? '0.00',
    ...(admin ? { remark, merchant_name: a.merchant_id === 1000 ? 'demo@example.com' : `商户 ${a.merchant_id}` } : {}),
  };
}

function detail(a: ApplyRow, admin: boolean) {
  const operations = [
    ...(a.status === 3 && a.sign_url ? [{ key: 'sign', label: '打开签约页', type: 'link', url: a.sign_url }] : []),
    ...(a.status === 3 ? [{ key: 'auth_link', label: '重新获取授权链接', type: 'action' }] : []),
    ...(a.status === 1 || a.status === 2 || a.status === 3 ? [{ key: 'cancel', label: '撤销申请', type: 'action', confirm: '撤销后需要重新提交申请。' }] : []),
  ];
  return { applyment: view(a, admin), form: formSchema(a.mch_type), info: a.info, operations };
}

const findApply = (id: string, mid: number) => APPLYMENTS.find((a) => String(a.id) === id && (mid === 0 || a.merchant_id === mid));
const num = (v: unknown) => (typeof v === 'number' ? v : Number(str(v)) || 0);

function channelView(c: ApplyChannelRow) {
  const { config: _c, ...rest } = c;
  return rest;
}

function save(a: ApplyRow, body: Record<string, unknown>): MockResponse | null {
  if (body.mch_type) a.mch_type = str(body.mch_type);
  if (body.info && typeof body.info === 'object') a.info = body.info as Record<string, unknown>;
  a.mch_name = str(a.info.merchant_name) || a.mch_name;
  a.updated_at = new Date().toISOString();
  if (body.submit === true) return submit(a);
  return null;
}

function submit(a: ApplyRow): MockResponse | null {
  if (a.status !== 0 && a.status !== 5) return fail(422, '当前状态不能提交');
  if (!str(a.info.merchant_name)) return fail(422, '请先完整填写资料后再提交', { field: 'merchant_name', id: a.id });
  a.paid = true;
  a.status = 1;
  a.reason = '';
  a.ext = {};
  a.third_id = `MOCK-TP-${String(a.id).padStart(4, '0')}`;
  a.updated_at = new Date().toISOString();
  return null;
}

/** 进件路由（静态路径在前，`:id` 在后）。 */
export function applymentRoutes(side: 'admin' | 'merchant', wrap: Wrap, verify: Verify = () => undefined): MockRoutes {
  const admin = side === 'admin';
  const routes: MockRoutes = {
    'GET /applyments/form': wrap((req) => {
      const c = channelOf(num(req.query.get('apply_channel_id')));
      if (!c) return fail(404, '进件渠道不存在');
      const id = req.query.get('id');
      const row = id ? APPLYMENTS.find((a) => String(a.id) === id) : undefined;
      const mchType = req.query.get('mch_type') || row?.mch_type || MCH_TYPES[0].value;
      return ok({
        apply_channel: { id: c.id, name: c.name, description: c.description, price: c.price, plugin: c.plugin, plugin_title: c.plugin_title, mch_types: MCH_TYPES },
        mch_types: MCH_TYPES,
        mch_type: mchType,
        form: formSchema(mchType),
        info: row ? row.info : { scene: 'store', staff: '5' },
        price: c.price,
        paid: row?.paid ?? false,
      });
    }),
    'POST /applyments/upload': wrap(() => ok({ id: `mockfile-${100 + fileSeq++}`, name: 'upload.jpg', mime: 'image/jpeg', size: 102400 })),
    'GET /applyments/files/:id': wrap(() => fail(404, 'mock 不提供文件内容')),
    'GET /applyments/banks': wrap((req) => {
      const kw = req.query.get('keyword') ?? '';
      const page = Math.max(1, num(req.query.get('page')) || 1);
      const all = BANKS.filter((b) => !kw || b.label.includes(kw));
      const size = 5;
      return ok({ items: all.slice((page - 1) * size, page * size), more: page * size < all.length });
    }),
    'GET /applyments/branches': wrap((req) => {
      const bank = BANKS.find((b) => b.value === req.query.get('bank'));
      const city = req.query.get('city') ?? '';
      if (!bank || !city) return ok({ items: [], more: false });
      const kw = req.query.get('keyword') ?? '';
      const items = ['营业部', '东区支行', '西区支行', '新区支行', '中心支行'].map((n, i) => ({ value: `${bank.value}-${city}-${i}`, label: `${bank.label}${n}` })).filter((b) => !kw || b.label.includes(kw));
      return ok({ items, more: false });
    }),
    'GET /applyments/regions': wrap((req) => ok({ items: REGIONS[req.query.get('parent') ?? ''] ?? [] })),
    'GET /applyments': wrap((req, mid) => {
      const filterMid = admin ? num(req.query.get('merchant_id')) : mid;
      const ch = num(req.query.get('apply_channel_id'));
      const kw = req.query.get('keyword') ?? '';
      const base = APPLYMENTS.filter((a) => (!filterMid || a.merchant_id === filterMid) && (!ch || a.apply_channel_id === ch) && (!kw || a.apply_no.includes(kw) || a.mch_name.includes(kw) || a.sub_mchid.includes(kw)));
      const counts = Array.from({ length: 8 }, (_, s) => base.filter((a) => a.status === s).length);
      const st = req.query.get('status');
      const rows = base.filter((a) => !st || String(a.status) === st).sort((x, y) => y.id - x.id);
      return ok({ ...paginate(rows.map((a) => view(a, admin)), req.query), status_counts: counts });
    }),
    'POST /applyments': wrap((req, mid) => {
      if (req.body.submit === true) verify(req, mid);
      const c = channelOf(num(req.body.apply_channel_id));
      if (!c) return fail(404, '进件渠道不存在');
      const merchantId = admin ? num(req.body.merchant_id) : mid;
      if (!merchantId) return fail(400, '请填写商户号');
      const id = ++applySeq;
      const t = new Date().toISOString();
      const row: ApplyRow = {
        id, apply_no: `AP20261211${String(id).padStart(8, '0')}`, apply_channel_id: c.id, merchant_id: merchantId, mch_type: str(req.body.mch_type) || MCH_TYPES[0].value, mch_name: '', third_id: '', sub_mchid: '',
        status: 0, submitting: false, paid: false, reason: '', remark: '', sign_url: '', sub_channel_id: null, pay_enabled: null, ext: {}, info: {}, refresh_at: null, created_at: t, updated_at: t,
      };
      APPLYMENTS.push(row);
      const err = save(row, req.body);
      return err ?? ok({ applyment: view(row, admin) });
    }),
  };
  if (!admin) {
    routes['GET /applyments/channels'] = wrap(() =>
      ok({ items: CHANNELS.filter((c) => c.status === 1).sort((a, b) => a.sort - b.sort).map((c) => ({ id: c.id, name: c.name, description: c.description, price: c.price, plugin: c.plugin, plugin_title: c.plugin_title, mch_types: MCH_TYPES })) }),
    );
  }
  Object.assign(routes, {
    'GET /applyments/:id': wrap((req, mid) => {
      const a = findApply(req.params.id, mid);
      return a ? ok(detail(a, admin)) : fail(404, '进件申请不存在');
    }),
    'PUT /applyments/:id': wrap((req, mid) => {
      const a = findApply(req.params.id, mid);
      if (!a) return fail(404, '进件申请不存在');
      if (req.body.submit === true) verify(req, mid);
      if (a.status !== 0 && a.status !== 5) return fail(422, '只有草稿或已驳回的申请可以修改');
      return save(a, req.body) ?? ok({ applyment: view(a, admin) });
    }),
    'POST /applyments/:id/submit': wrap((req, mid) => {
      const a = findApply(req.params.id, mid);
      if (!a) return fail(404, '进件申请不存在');
      verify(req, mid);
      return submit(a) ?? ok({ applyment: view(a, admin) });
    }),
    'POST /applyments/:id/query': wrap((req, mid) => {
      const a = findApply(req.params.id, mid);
      if (!a) return fail(404, '进件申请不存在');
      if (a.status === 1) {
        a.status = 3;
        a.sign_url = `https://pay.example.com/sign/mock-${a.id}`;
      } else if (a.status === 2 || a.status === 3) {
        a.status = 4;
        a.sign_url = '';
        a.sub_mchid = `19000${String(a.id).padStart(5, '0')}`;
        a.sub_channel_id = 100 + a.id;
        a.pay_enabled = true;
      }
      a.refresh_at = new Date().toISOString();
      return ok({ applyment: view(a, admin) });
    }),
    'POST /applyments/:id/op': wrap((req, mid) => {
      const a = findApply(req.params.id, mid);
      if (!a) return fail(404, '进件申请不存在');
      verify(req, mid);
      if (str(req.body.op) === 'auth_link') {
        a.sign_url = `https://pay.example.com/sign/mock-${a.id}-${Date.now()}`;
        return ok({ msg: '已生成新的授权链接', url: a.sign_url });
      }
      if (str(req.body.op) === 'cancel') {
        a.status = 6;
        a.reason = '申请人撤销';
      }
      return ok({ msg: '操作成功' });
    }),
    'POST /applyments/:id/pay-status': wrap((req, mid) => {
      const a = findApply(req.params.id, mid);
      if (!a) return fail(404, '进件申请不存在');
      verify(req, mid);
      if (a.status !== 4 || a.sub_channel_id === null) return fail(422, '只有已完成且已关联子通道的进件可以开关支付');
      a.pay_enabled = req.body.enabled === true;
      return ok({ applyment: view(a, admin) });
    }),
    'DELETE /applyments/:id': wrap((req, mid) => {
      const a = findApply(req.params.id, mid);
      if (!a) return fail(404, '进件申请不存在');
      if (!admin && a.status !== 0 && a.status !== 6) return fail(422, '只能删除草稿或已取消的申请');
      APPLYMENTS.splice(APPLYMENTS.indexOf(a), 1);
      return ok();
    }),
    'GET /mch-risks': wrap((req, mid) => {
      const st = req.query.get('status');
      const kw = req.query.get('keyword') ?? '';
      const filterMid = admin ? num(req.query.get('merchant_id')) : mid;
      const ch = admin ? num(req.query.get('channel_id')) : 0;
      const rows = RISKS.filter((r) => (!st || String(r.status) === st) && (!filterMid || r.merchant_id === filterMid) && (!ch || r.channel_id === ch) && (!kw || r.sub_mchid.includes(kw) || r.mch_name.includes(kw) || r.third_id.includes(kw)));
      const out = admin ? rows : rows.map(({ channel_name: _c, merchant_name: _m, ...r }) => r);
      return ok(paginate(out, req.query));
    }),
  });
  if (admin) {
    Object.assign(routes, {
      'PUT /applyments/:id/remark': wrap((req) => {
        const a = findApply(req.params.id, 0);
        if (!a) return fail(404, '进件申请不存在');
        a.remark = str(req.body.remark);
        return ok({ applyment: view(a, true) });
      }),
      'PUT /applyments/:id/merchant': wrap((req) => {
        const a = findApply(req.params.id, 0);
        if (!a) return fail(404, '进件申请不存在');
        const m = num(req.body.merchant_id);
        if (!m) return fail(400, '请填写商户号');
        a.merchant_id = m;
        return ok({ applyment: view(a, true) });
      }),
      'PUT /applyments/:id/status': wrap((req) => {
        const a = findApply(req.params.id, 0);
        if (!a) return fail(404, '进件申请不存在');
        const s = num(req.body.status);
        if (s < 0 || s > 7) return fail(400, '状态不正确');
        a.status = s;
        a.reason = str(req.body.reason);
        if (s === 4 && a.sub_channel_id === null) {
          a.sub_channel_id = 100 + a.id;
          a.pay_enabled = true;
        }
        if ((s === 6 || s === 7) && a.sub_channel_id !== null) a.pay_enabled = false;
        return ok({ applyment: view(a, true) });
      }),
      'POST /mch-risks/:id/status': wrap((req) => {
        const r = RISKS.find((x) => String(x.id) === req.params.id);
        if (!r) return fail(404, '记录不存在');
        r.status = num(req.body.status) === 1 ? 1 : 0;
        r.status_text = r.status === 1 ? '已解除' : '处理中';
        return ok();
      }),
      'GET /applyment-plugins': wrap(() => ok({ items: PLUGINS })),
      'GET /apply-channels': wrap(() => ok({ items: CHANNELS.map(channelView) })),
      'POST /apply-channels': wrap((req) => {
        const p = PLUGINS.find((x) => x.name === str(req.body.plugin));
        if (!p) return fail(400, '进件插件不存在');
        const t = new Date().toISOString();
        const row: ApplyChannelRow = {
          id: ++channelSeq, plugin: p.name, plugin_title: p.title, channel_id: num(req.body.channel_id), channel_name: `通道 #${num(req.body.channel_id)}`, name: str(req.body.name), description: str(req.body.description),
          price: str(req.body.price) || '0.00', sort: num(req.body.sort), group_ids: Array.isArray(req.body.group_ids) ? (req.body.group_ids as number[]) : [], status: num(req.body.status) ? 1 : 0,
          config: (req.body.config as Record<string, string>) ?? {}, created_at: t, updated_at: t,
        };
        CHANNELS.push(row);
        return ok({ apply_channel: channelView(row) });
      }),
      'GET /apply-channels/:id': wrap((req) => {
        const c = CHANNELS.find((x) => String(x.id) === req.params.id);
        if (!c) return fail(404, '进件渠道不存在');
        const p = PLUGINS.find((x) => x.name === c.plugin);
        const secrets = new Set((p?.inputs ?? []).filter((i) => i.secret).map((i) => i.key));
        const config: Record<string, string> = {};
        const masked: Record<string, string> = {};
        const set: Record<string, boolean> = {};
        for (const [k, v] of Object.entries(c.config)) {
          set[k] = v !== '';
          if (secrets.has(k)) masked[k] = v ? `${v.slice(0, 3)}****${v.slice(-2)}` : '';
          else config[k] = v;
        }
        return ok({ apply_channel: channelView(c), inputs: p?.inputs ?? [], config, config_masked: masked, config_set: set, actions: [{ key: 'register_notify', label: '登记违规通知地址', confirm: '将向上游登记本站的违规通知回调地址。' }] });
      }),
      'PUT /apply-channels/:id': wrap((req) => {
        const c = CHANNELS.find((x) => String(x.id) === req.params.id);
        if (!c) return fail(404, '进件渠道不存在');
        Object.assign(c, {
          channel_id: num(req.body.channel_id) || c.channel_id,
          name: str(req.body.name) || c.name,
          description: str(req.body.description),
          price: str(req.body.price) || c.price,
          sort: num(req.body.sort),
          group_ids: Array.isArray(req.body.group_ids) ? req.body.group_ids : c.group_ids,
          status: num(req.body.status) ? 1 : 0,
          config: { ...c.config, ...((req.body.config as Record<string, string>) ?? {}) },
          updated_at: new Date().toISOString(),
        });
        return ok({ apply_channel: channelView(c) });
      }),
      'POST /apply-channels/:id/status': wrap((req) => {
        const c = CHANNELS.find((x) => String(x.id) === req.params.id);
        if (!c) return fail(404, '进件渠道不存在');
        c.status = req.body.enabled === true ? 1 : 0;
        return ok();
      }),
      'POST /apply-channels/:id/action': wrap(() => ok({ msg: '已向上游登记通知地址（mock）' })),
      'DELETE /apply-channels/:id': wrap((req) => {
        const c = CHANNELS.find((x) => String(x.id) === req.params.id);
        if (!c) return fail(404, '进件渠道不存在');
        if (APPLYMENTS.some((a) => a.apply_channel_id === c.id)) return fail(422, '该渠道已有进件申请，不能删除');
        CHANNELS.splice(CHANNELS.indexOf(c), 1);
        return ok();
      }),
    });
  }
  return routes;
}
