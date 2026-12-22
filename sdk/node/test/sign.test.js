'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const sdk = require('..');

const vectors = JSON.parse(fs.readFileSync(path.join(__dirname, '..', '..', 'testdata', 'vectors.json'), 'utf8'));
const { merchant, platform } = vectors.rsa;

test('待签名串、MD5、RSA 与共用向量一致', () => {
  assert.ok(vectors.sign_cases.length >= 10);
  for (const c of vectors.sign_cases) {
    assert.equal(sdk.signContent(c.params), c.content, c.name);
    const key = c.md5_key || vectors.md5_key;
    assert.equal(sdk.md5Sign(c.params, key), c.md5, c.name);
    assert.equal(sdk.md5Verify({ ...c.params, sign: c.md5 }, key), true, c.name);
    assert.equal(sdk.rsaSign(c.params, merchant.private_key), c.rsa, c.name);
    assert.equal(sdk.rsaVerify({ ...c.params, sign: c.rsa }, merchant.public_key), true, c.name);
  }
});

test('PEM、PKCS#1 与 Base64(PKCS#8 / X.509 DER) 几种密钥写法等价', () => {
  const c = vectors.sign_cases[0];
  assert.equal(sdk.rsaSign(c.params, vectors.rsa.merchant_private_pem), c.rsa);
  assert.equal(sdk.rsaSign(c.params, vectors.rsa.merchant_private_pkcs1), c.rsa);
  const n = vectors.notify_cases.find((x) => x.name === 'V2 通知');
  assert.equal(sdk.rsaVerify(sdk.paramsFromQuery(n.query), vectors.rsa.platform_public_pem), true);
  assert.equal(sdk.rsaVerify(sdk.paramsFromQuery(n.query), vectors.rsa.platform_public_pkcs1), true);
  // 公钥、私钥不能互换
  assert.throws(() => sdk.loadPrivateKey(merchant.public_key), sdk.GoePayError);
  assert.throws(() => sdk.loadPublicKey(vectors.rsa.merchant_private_pkcs1), sdk.GoePayError);
  assert.throws(() => sdk.loadPublicKey(merchant.private_key), sdk.GoePayError);
  assert.throws(() => sdk.loadPublicKey(vectors.rsa.merchant_private_pem), sdk.GoePayError);
});

test('整数与字符串等价，非标量不参与签名', () => {
  assert.equal(sdk.signContent({ pid: 1000, status: 0, data: [1, 2], obj: { a: 1 }, n: null, u: undefined, b: true, f: 1.5 }), 'pid=1000&status=0');
});

test('验签拒绝被篡改的数据', () => {
  const c = vectors.sign_cases[1];
  const key = vectors.md5_key;
  assert.equal(sdk.md5Verify({ ...c.params, money: '0.01', sign: c.md5 }, key), false);
  assert.equal(sdk.md5Verify({ ...c.params, sign: c.md5 }, key + 'x'), false);
  assert.equal(sdk.md5Verify({ ...c.params, sign: c.md5.slice(0, 31) }, key), false);
  assert.equal(sdk.md5Verify({ ...c.params }, key), false);
  assert.equal(sdk.rsaVerify({ ...c.params, money: '0.01', sign: c.rsa }, merchant.public_key), false);
  assert.equal(sdk.rsaVerify({ ...c.params, sign: 'not base64!' }, merchant.public_key), false);
  assert.equal(sdk.rsaVerify({ ...c.params, sign: c.rsa }, platform.public_key), false);
});

test('通知验签（V1 MD5 / V2 RSA）', () => {
  const client = new sdk.Client({ baseUrl: 'https://pay.example.com', pid: 1000, key: vectors.md5_key, platformPublicKey: platform.public_key });
  for (const c of vectors.notify_cases) {
    assert.equal(client.verifyNotify(sdk.paramsFromQuery(c.query)), c.valid, c.name);
  }
  // 没有配置对应密钥时一律不通过，也不抛异常
  const rsaOnly = new sdk.Client({ baseUrl: 'https://pay.example.com', pid: 1000, platformPublicKey: platform.public_key });
  const md5Only = new sdk.Client({ baseUrl: 'https://pay.example.com', pid: 1000, key: vectors.md5_key });
  for (const c of vectors.notify_cases) {
    const p = sdk.paramsFromQuery(c.query);
    assert.equal(rsaOnly.verifyNotify(p), c.valid && p.sign_type === 'RSA', c.name);
    assert.equal(md5Only.verifyNotify(p), c.valid && p.sign_type === 'MD5', c.name);
  }
  // 平台密钥由所有商户共用：发给别的商户的真实通知不能通过
  const other = new sdk.Client({ baseUrl: 'https://pay.example.com', pid: 1001, key: vectors.md5_key, platformPublicKey: platform.public_key });
  for (const c of vectors.notify_cases) assert.equal(other.verifyNotify(sdk.paramsFromQuery(c.query)), false, c.name);
  assert.equal(client.verifyNotify(null), false);
  assert.equal(client.verifyNotify({}), false);
});

test('响应验签（V2）', () => {
  for (const c of vectors.response_cases) {
    assert.equal(sdk.signContent(sdk.parseResponse(c.body).signParams), c.content, c.name);
    assert.equal(sdk.verifyResponse(c.body, platform.public_key), c.valid, c.name);
  }
  assert.equal(sdk.verifyResponse('not json', platform.public_key), false);
  assert.equal(sdk.verifyResponse('[]', platform.public_key), false);
});

test('密钥格式错误在构造时报出，且错误信息不含密钥内容', () => {
  const bad = 'AAAASECRETSECRETSECRET';
  for (const opt of [{ privateKey: bad }, { platformPublicKey: bad }]) {
    assert.throws(() => new sdk.Client({ baseUrl: 'https://pay.example.com', pid: 1000, ...opt }), (e) => e instanceof sdk.GoePayError && !e.message.includes(bad));
  }
  assert.throws(() => new sdk.Client({ baseUrl: 'pay.example.com', pid: 1000 }), sdk.GoePayError);
  assert.throws(() => new sdk.Client({ baseUrl: 'https://pay.example.com', pid: 'abc' }), sdk.GoePayError);
});
