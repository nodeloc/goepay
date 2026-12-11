// 生成 sdk/testdata/vectors.json —— 四种语言的 SDK 共用的签名测试向量。
//
// 用法：node sdk/testdata/generate.mjs
//
// 这里的签名实现是独立写的（不引用任何一个 SDK），SDK 的单元测试拿它的输出做对照。
// vectors.json 已存在时沿用其中的密钥，只重算签名；不存在时现生成两对 2048 位 RSA 密钥。
// 文件里的密钥、商户号、域名全部是虚构的测试值，仅供测试，切勿用于任何真实环境。
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const file = path.join(path.dirname(fileURLToPath(import.meta.url)), 'vectors.json');
const old = fs.existsSync(file) ? JSON.parse(fs.readFileSync(file, 'utf8')) : null;

function newPair() {
  const { privateKey, publicKey } = crypto.generateKeyPairSync('rsa', { modulusLength: 2048 });
  return {
    private_key: privateKey.export({ format: 'der', type: 'pkcs8' }).toString('base64'),
    public_key: publicKey.export({ format: 'der', type: 'spki' }).toString('base64'),
  };
}
// 同一把密钥的 PKCS#1 写法（OpenSSL 3 的 `openssl pkey -outform DER` 输出的就是它），SDK 也要能识别
const pkcs1Private = (b64) => crypto.createPrivateKey({ key: Buffer.from(b64, 'base64'), format: 'der', type: 'pkcs8' }).export({ format: 'der', type: 'pkcs1' }).toString('base64');
const pkcs1Public = (b64) => crypto.createPublicKey({ key: Buffer.from(b64, 'base64'), format: 'der', type: 'spki' }).export({ format: 'der', type: 'pkcs1' }).toString('base64');
const pem = (b64, label) => `-----BEGIN ${label}-----\n${b64.match(/.{1,64}/g).join('\n')}\n-----END ${label}-----\n`;

const md5Key = 'SdkTestOnlyKey0000000000000000Z9';
const merchant = old?.rsa?.merchant ?? newPair();
const platform = old?.rsa?.platform ?? newPair();

// ---- 独立的参考实现 ----
function content(params) {
  const keys = Object.keys(params).filter((k) => k !== 'sign' && k !== 'sign_type' && params[k] !== '' && !k.includes('['));
  keys.sort((a, b) => Buffer.compare(Buffer.from(a, 'utf8'), Buffer.from(b, 'utf8')));
  return keys.map((k) => `${k}=${params[k]}`).join('&');
}
const md5 = (params, key) => crypto.createHash('md5').update(content(params) + key, 'utf8').digest('hex');
function rsa(text, privB64) {
  const key = crypto.createPrivateKey({ key: Buffer.from(privB64, 'base64'), format: 'der', type: 'pkcs8' });
  return crypto.sign('sha256', Buffer.from(text, 'utf8'), key).toString('base64');
}
// 与平台拼接通知地址的编码方式一致：按键名排序，空格编码为 +，其余保留字符全部百分号编码
const esc = (s) => encodeURIComponent(s).replace(/[!'()*]/g, (c) => '%' + c.charCodeAt(0).toString(16).toUpperCase()).replace(/%20/g, '+');
const query = (params) => Object.keys(params).sort().map((k) => `${esc(k)}=${esc(params[k])}`).join('&');

// ---- 待签名串 / MD5 / RSA（商户私钥）----
const signInputs = [
  ['文档示例（MD5 密钥与期望值取自开发文档「签名规则」页）', {
    pid: '1001', type: 'alipay', out_trade_no: '20260101120000001', notify_url: 'https://shop.example.com/pay/notify',
    return_url: 'https://shop.example.com/pay/return', name: 'VIP会员', money: '1.00', param: '',
  }, 'DocsExampleKey000000000000000001'],
  ['剔除 sign、sign_type 与空值', { pid: '1000', money: '9.90', param: '', sign: 'ignored', sign_type: 'MD5', name: '测试商品' }],
  ['0、0.00 与单个空格不是空值', { a: '0', b: '0.00', c: ' ', d: '' }],
  ['值不做 URL 编码', { name: '加购 A+B 100% & more', notify_url: 'https://shop.example.com/n?x=1&y=2', param: 'uid=42&from=首页', pid: '1000' }],
  ['键名按字节序：大写 < 下划线 < 小写，前缀短者在前', { b: '1', B: '2', _x: '3', a: '4', ab: '5', abc: '6', A1: '7' }],
  ['纯数字键名同样按字节序（不是数值序）', { 10: 'ten', 9: 'nine', '1a': 'x', pid: '1000' }],
  ['数组型键名（带 [）不参与签名', { 'a[]': '1', 'b[k]': '2', c: '3' }],
  ['Sign 等大小写不同的键名照常参与', { Sign: 'x', SIGN_TYPE: 'y', sign: 'z', sign_type: 'RSA' }],
  ['全部被剔除时待签名串为空', { sign: 'abc', sign_type: 'MD5', empty: '' }],
  ['四字节 UTF-8 字符与换行', { name: '礼包🎁', remark: 'line1\nline2', pid: '1000' }],
  ['V2 统一下单请求', {
    pid: '1000', method: 'web', device: 'pc', type: 'alipay', out_trade_no: 'SDK20260101120000001',
    notify_url: 'https://shop.example.com/pay/notify', return_url: 'https://shop.example.com/pay/return',
    name: '测试商品', money: '10.00', clientip: '192.0.2.10', param: 'uid=42', timestamp: '1767240000',
  }],
  ['V2 退款请求', { pid: '1000', trade_no: '2026010112000012345', money: '3.00', out_refund_no: 'R-0001', timestamp: '1767240100' }],
];
const sign_cases = signInputs.map(([name, params, key]) => {
  const c = { name, params, content: content(params), md5: md5(params, key ?? md5Key), rsa: rsa(content(params), merchant.private_key) };
  if (key) c.md5_key = key;
  return c;
});
if (sign_cases[0].md5 !== '97349d875342edb89cd7543794cf9c1f') throw new Error('文档示例的 MD5 与开发文档不一致');

// ---- 支付结果通知（平台 → 商户）----
const v1Notify = {
  pid: '1000', trade_no: '2026010112000012345', out_trade_no: 'SDK20260101120000001', type: 'alipay',
  name: '测试商品 A+B', money: '10.00', trade_status: 'TRADE_SUCCESS', param: 'uid=42&from=首页',
};
const v1Signed = { ...v1Notify, sign: md5(v1Notify, md5Key), sign_type: 'MD5' };
const v2Notify = {
  ...v1Notify, api_trade_no: 'MOCK2026010112000012345', buyer: 'buyer@example.com',
  addtime: '2026-01-01 12:00:00', endtime: '2026-01-01 12:00:35', timestamp: '1767240036',
};
// 挑一个 Base64 里含 + 的签名，用来覆盖「+ 经 URL 传递被还原成空格」的容错
let v2Signed;
for (let i = 0; ; i++) {
  const p = { ...v2Notify, timestamp: String(1767240036 + i) };
  const s = rsa(content(p), platform.private_key);
  if (s.includes('+')) { v2Signed = { ...p, sign: s, sign_type: 'RSA' }; break; }
}
const notify_cases = [
  { name: 'V1 通知', query: query(v1Signed), valid: true },
  { name: 'V1 通知：金额被篡改', query: query({ ...v1Signed, money: '0.01' }), valid: false },
  { name: 'V1 通知：多出一个未签名的参数', query: query({ ...v1Signed, extra: '1' }), valid: false },
  { name: 'V1 通知：签名为大写（协议约定小写）', query: query({ ...v1Signed, sign: v1Signed.sign.toUpperCase() }), valid: false },
  { name: 'V1 通知：缺少 sign', query: query({ ...v1Notify, sign_type: 'MD5' }), valid: false },
  { name: 'V2 通知', query: query(v2Signed), valid: true },
  { name: 'V2 通知：sign 里的 + 未编码，被解析成了空格', query: query({ ...v2Signed, sign: '' }).replace('sign=', 'sign=' + v2Signed.sign.replace(/\//g, '%2F').replace(/=/g, '%3D')), valid: true },
  { name: 'V2 通知：金额被篡改', query: query({ ...v2Signed, money: '0.01' }), valid: false },
  { name: 'V2 通知：sign_type 被改成 MD5', query: query({ ...v2Signed, sign_type: 'MD5' }), valid: false },
  { name: 'V2 通知：用商户私钥（而非平台私钥）签名', query: query({ ...v2Notify, sign: rsa(content(v2Notify), merchant.private_key), sign_type: 'RSA' }), valid: false },
  { name: '未知的 sign_type', query: query({ ...v1Signed, sign_type: 'SHA1' }), valid: false },
  { name: '缺少 sign_type', query: query({ ...v1Notify, sign: v1Signed.sign }), valid: false },
];

// ---- V2 接口响应（平台私钥签名；只有顶层的字符串与整数参与，null / 数组 / 对象 / 空串不参与）----
function signedBody(fields) {
  const flat = {};
  for (const [k, v] of Object.entries(fields)) {
    if (typeof v === 'string') flat[k] = v;
    else if (typeof v === 'number') flat[k] = String(v);
  }
  const c = content(flat);
  return { body: JSON.stringify({ ...fields, sign_type: 'RSA', sign: rsa(c, platform.private_key) }), content: c };
}
const order = {
  code: 0, trade_no: '2026010112000012345', out_trade_no: 'SDK20260101120000001', api_trade_no: null, type: 'alipay', status: 0,
  pid: 1000, addtime: '2026-01-01 12:00:00', endtime: null, name: '测试商品 A+B', money: '10.00', param: null, buyer: '',
  clientip: '192.0.2.10', timestamp: '1767240001',
};
const row = { trade_no: '2026010112000012345', out_trade_no: 'SDK20260101120000001', status: 1, money: '10.00', param: null };
const r1 = signedBody(order);
const r2 = signedBody({ code: 0, data: [row, { ...row, trade_no: '2026010112000012346' }], timestamp: '1767240002' });
const r3 = signedBody({ code: 0, msg: '退款成功！退款金额¥3.00', refund_no: '2026010112300054321', out_refund_no: 'R-0001', trade_no: '2026010112000012345', money: '3.00', reducemoney: '2.97', timestamp: '1767240003' });
const response_cases = [
  { name: '订单查询（含 null 与空串）', ...r1, valid: true },
  { name: '订单列表（数组不参与签名）', ...r2, valid: true },
  { name: '退款', ...r3, valid: true },
  { name: '订单查询：status 被篡改', body: r1.body.replace('"status":0', '"status":1'), content: r1.content.replace('status=0', 'status=1'), valid: false },
  { name: '退款：金额被篡改', body: r3.body.replace('"money":"3.00"', '"money":"300.00"'), content: r3.content.replace('money=3.00', 'money=300.00'), valid: false },
  { name: '缺少 sign', body: JSON.stringify(order), content: r1.content, valid: false },
];

const out = {
  note: 'GoePay SDK 签名测试向量，由 generate.mjs 生成。其中的密钥、商户号、域名全部是虚构的测试值，仅供测试，切勿用于任何真实环境。',
  md5_key: md5Key,
  rsa: {
    note: '仅供测试的 RSA 密钥对（2048 位）。merchant 模拟商户密钥，platform 模拟平台密钥；*_key 为 Base64(DER)：私钥 PKCS#8、公钥 X.509；*_pem 为等价的 PEM，*_pkcs1 为同一把密钥的 PKCS#1 DER（Base64）。',
    merchant: { private_key: merchant.private_key, public_key: merchant.public_key },
    platform: { private_key: platform.private_key, public_key: platform.public_key },
    merchant_private_pem: pem(merchant.private_key, 'PRIVATE KEY'),
    platform_public_pem: pem(platform.public_key, 'PUBLIC KEY'),
    merchant_private_pkcs1: pkcs1Private(merchant.private_key),
    platform_public_pkcs1: pkcs1Public(platform.public_key),
  },
  sign_cases,
  notify_cases,
  response_cases,
};
fs.writeFileSync(file, JSON.stringify(out, null, 2) + '\n');
console.log(`已写入 ${file}：${sign_cases.length} 组签名、${notify_cases.length} 组通知、${response_cases.length} 组响应`);
