'use strict';

// 用一个本地的假平台检验客户端：请求的形状与签名、响应验签、错误处理。
const test = require('node:test');
const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');

const sdk = require('..');

const vectors = JSON.parse(fs.readFileSync(path.join(__dirname, '..', '..', 'testdata', 'vectors.json'), 'utf8'));
const { merchant, platform } = vectors.rsa;

function platformSign(fields) {
  const flat = {};
  for (const [k, v] of Object.entries(fields)) if (typeof v === 'string' || typeof v === 'number') flat[k] = String(v);
  const key = crypto.createPrivateKey({ key: Buffer.from(platform.private_key, 'base64'), format: 'der', type: 'pkcs8' });
  return crypto.sign('sha256', Buffer.from(sdk.signContent(flat), 'utf8'), key).toString('base64');
}

/** 启动假平台。handler(path, params, req) 返回 { status?, headers?, body } 或 { json, sign?: boolean, ts? }。 */
async function fakePlatform(t, handler) {
  const seen = [];
  const server = http.createServer((req, res) => {
    let raw = '';
    req.on('data', (c) => { raw += c; });
    req.on('end', () => {
      const url = new URL(req.url, 'http://x');
      const params = sdk.paramsFromQuery(raw);
      seen.push({ method: req.method, path: url.pathname, query: sdk.paramsFromQuery(url.search), params, contentType: req.headers['content-type'] });
      const out = handler(url.pathname, params, req);
      if (out.json) {
        const body = { ...out.json };
        if (out.sign !== false) {
          body.timestamp = String(out.ts ?? Math.floor(Date.now() / 1000));
          body.sign_type = 'RSA';
          body.sign = platformSign(body);
        }
        res.writeHead(out.status || 200, { 'Content-Type': 'application/json; charset=utf-8', ...out.headers });
        res.end(JSON.stringify(body));
      } else {
        res.writeHead(out.status || 200, out.headers || {});
        res.end(out.body || '');
      }
    });
  });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  t.after(() => server.close());
  const baseUrl = `http://127.0.0.1:${server.address().port}`;
  const client = new sdk.Client({ baseUrl, pid: 1000, key: vectors.md5_key, privateKey: merchant.private_key, platformPublicKey: platform.public_key, timeoutMs: 2000 });
  return { client, seen, baseUrl };
}

test('V2：请求带 pid / timestamp / RSA 签名，成功响应通过验签', async (t) => {
  const { client, seen } = await fakePlatform(t, (p, params) => {
    assert.equal(sdk.rsaVerify(params, merchant.public_key), true, '请求签名应能用商户公钥验证');
    return { json: { code: 0, trade_no: '2026010112000012345', pay_type: 'qrcode', pay_info: 'https://qr.example.com/abc' } };
  });
  const r = await client.create({
    method: 'web', type: 'alipay', out_trade_no: 'T1', notify_url: 'https://shop.example.com/notify', name: '测试 A+B&C', money: '1.00', clientip: '192.0.2.10', param: undefined,
  });
  assert.equal(r.trade_no, '2026010112000012345');
  assert.equal(r.pay_type, 'qrcode');
  const req = seen[0];
  assert.equal(req.method, 'POST');
  assert.equal(req.path, '/api/pay/create');
  assert.equal(req.contentType, 'application/x-www-form-urlencoded');
  assert.equal(req.params.pid, '1000');
  assert.equal(req.params.sign_type, 'RSA');
  assert.equal(req.params.name, '测试 A+B&C');
  assert.ok(Math.abs(Number(req.params.timestamp) - Date.now() / 1000) < 5);
  assert.ok(!('param' in req.params));
});

test('V2：各接口的路径', async (t) => {
  const { client, seen } = await fakePlatform(t, () => ({ json: { code: 0, msg: 'ok', data: [] } }));
  await client.query({ out_trade_no: 'T1' });
  await client.refund({ trade_no: '1', money: '1.00', out_refund_no: 'R1' });
  await client.refundQuery({ out_refund_no: 'R1' });
  await client.close({ trade_no: '1' });
  await client.merchantInfo();
  await client.merchantOrders({ offset: 0, limit: 50, status: 1 });
  await client.transferSubmit({ type: 'alipay', account: 'payee@example.com', money: '2.00', out_biz_no: 'B1' });
  await client.transferQuery({ out_biz_no: 'B1' });
  await client.transferBalance();
  assert.deepEqual(seen.map((s) => s.path), [
    '/api/pay/query', '/api/pay/refund', '/api/pay/refundquery', '/api/pay/close', '/api/merchant/info', '/api/merchant/orders',
    '/api/transfer/submit', '/api/transfer/query', '/api/transfer/balance',
  ]);
  assert.equal(seen[5].params.limit, '50');
  assert.equal(seen[5].params.status, '1');
});

test('V2：响应签名不对、缺失或时间戳过旧时抛 SignatureError', async (t) => {
  let mode = 'tamper';
  const { client } = await fakePlatform(t, () => {
    if (mode === 'unsigned') return { json: { code: 0, status: 1 }, sign: false };
    if (mode === 'stale') return { json: { code: 0, status: 1 }, ts: Math.floor(Date.now() / 1000) - 3600 };
    const json = { code: 0, status: 0, money: '1.00', timestamp: String(Math.floor(Date.now() / 1000)), sign_type: 'RSA' };
    json.sign = platformSign(json);
    json.status = 1; // 签名之后被改动
    return { json, sign: false };
  });
  for (mode of ['tamper', 'unsigned', 'stale']) {
    await assert.rejects(client.query({ trade_no: '1' }), sdk.SignatureError, mode);
  }
});

test('失败响应抛 ApiError，带 code / msg / HTTP 状态 / Retry-After', async (t) => {
  let limited = false;
  const { client } = await fakePlatform(t, () => (limited
    ? { status: 429, headers: { 'Retry-After': '60' }, json: { code: -1, msg: '请求过于频繁，请稍后再试' }, sign: false }
    : { json: { code: -3, msg: 'RSA签名校验失败' }, sign: false }));
  await assert.rejects(client.query({ trade_no: '1' }), (e) => e instanceof sdk.ApiError && e.code === -3 && e.msg === 'RSA签名校验失败' && e.httpStatus === 200 && e.retryAfter === null);
  limited = true;
  await assert.rejects(client.v1Create({ money: '1.00' }), (e) => e instanceof sdk.ApiError && e.code === -1 && e.httpStatus === 429 && e.retryAfter === 60);
});

test('非 JSON 响应抛 ResponseError', async (t) => {
  const { client } = await fakePlatform(t, () => ({ status: 502, body: '<html>Bad Gateway</html>' }));
  await assert.rejects(client.merchantInfo(), (e) => e instanceof sdk.ResponseError && e.httpStatus === 502);
});

test('V1：mapi.php 用 MD5 签名；api.php 的密钥在请求体里，退款成功码为 0', async (t) => {
  const { client, seen } = await fakePlatform(t, (p, params, req) => {
    if (p === '/mapi.php') {
      assert.equal(sdk.md5Verify(params, vectors.md5_key), true);
      return { json: { code: 1, trade_no: '2026010112000012345', qrcode: 'https://qr.example.com/abc' }, sign: false };
    }
    assert.ok(!req.url.includes(vectors.md5_key), '密钥不应出现在地址里');
    assert.equal(params.key, vectors.md5_key);
    if (req.url.endsWith('act=refund')) return { json: { code: 0, msg: '退款成功！退款金额¥1.00' }, sign: false };
    return { json: { code: 1, msg: 'succ', status: 1 }, sign: false };
  });
  const r = await client.v1Create({ type: 'alipay', out_trade_no: 'T1', notify_url: 'https://shop.example.com/notify', name: '测试', money: '1.00', clientip: '192.0.2.10' });
  assert.equal(r.qrcode, 'https://qr.example.com/abc');
  assert.equal(seen[0].params.sign_type, 'MD5');
  assert.equal((await client.v1QueryOrder({ out_trade_no: 'T1' })).status, 1);
  assert.equal((await client.v1Refund({ out_trade_no: 'T1', money: '1.00' })).code, 0);
  await client.v1MerchantInfo();
  await client.v1Orders({ limit: 10, page: 2 });
  assert.deepEqual(seen.slice(1).map((s) => s.query.act), ['order', 'refund', 'query', 'orders']);
});

test('页面跳转支付：表单参数与跳转地址', () => {
  const client = new sdk.Client({ baseUrl: 'https://pay.example.com', pid: 1000, key: vectors.md5_key, privateKey: merchant.private_key });
  const order = { type: 'alipay', out_trade_no: 'T1', notify_url: 'https://shop.example.com/notify', return_url: 'https://shop.example.com/return', name: '测试 A+B', money: '1.00' };

  const p1 = client.v1SubmitParams(order);
  assert.equal(p1.sign, sdk.md5Sign({ ...order, pid: '1000' }, vectors.md5_key));
  assert.equal(client.v1SubmitEndpoint, 'https://pay.example.com/submit.php');
  const u1 = new URL(client.v1SubmitUrl(order));
  assert.equal(u1.origin + u1.pathname, 'https://pay.example.com/submit.php');
  assert.equal(sdk.md5Verify(sdk.paramsFromQuery(u1.search), vectors.md5_key), true);

  const u2 = new URL(client.submitUrl(order));
  assert.equal(u2.pathname, '/api/pay/submit');
  const p2 = sdk.paramsFromQuery(u2.search);
  assert.equal(p2.sign_type, 'RSA');
  assert.equal(p2.name, '测试 A+B');
  assert.equal(sdk.rsaVerify(p2, merchant.public_key), true);
  assert.equal(client.submitEndpoint, 'https://pay.example.com/api/pay/submit');
});

test('金额必须是字符串；缺少密钥时给出明确的错误', async () => {
  const client = new sdk.Client({ baseUrl: 'https://pay.example.com', pid: 1000, key: vectors.md5_key });
  for (const money of [1, 1.5, '1.234', '-1', '1e2', ' 1.00', '']) {
    assert.throws(() => client.v1SubmitParams({ money }), sdk.GoePayError, String(money));
  }
  assert.throws(() => client.v1SubmitParams({ money: '1.00', flag: true }), sdk.GoePayError);
  assert.throws(() => client.submitParams({ money: '1.00' }), /privateKey/);
  assert.throws(() => client.query({ trade_no: '1' }), /platformPublicKey/);
  const noKey = new sdk.Client({ baseUrl: 'https://pay.example.com', pid: 1000 });
  assert.throws(() => noKey.v1SubmitParams({ money: '1.00' }), /key/);
  assert.throws(() => noKey.v1MerchantInfo(), /key/);
});

test('请求超时', async (t) => {
  const server = http.createServer(() => { /* 不应答 */ });
  await new Promise((r) => server.listen(0, '127.0.0.1', r));
  t.after(() => { server.closeAllConnections(); server.close(); });
  const client = new sdk.Client({ baseUrl: `http://127.0.0.1:${server.address().port}`, pid: 1000, key: vectors.md5_key, timeoutMs: 200 });
  await assert.rejects(client.v1MerchantInfo(), (e) => e.name === 'TimeoutError' || e.name === 'AbortError');
});

test('密钥不会随对象被打印出来', () => {
  const client = new sdk.Client({ baseUrl: 'https://pay.example.com', pid: 1000, key: vectors.md5_key, privateKey: merchant.private_key });
  const dump = require('node:util').inspect(client, { depth: 5, showHidden: true }) + JSON.stringify(client);
  assert.ok(!dump.includes(vectors.md5_key));
  assert.ok(!dump.includes(merchant.private_key.slice(0, 40)));
});
