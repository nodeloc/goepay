'use strict';

// 签名与验签。规则（V1、V2 共用）：
//   1. 去掉 sign、sign_type、值为空字符串的参数、数组型参数（键名带 [ 或值不是标量）；
//   2. 按键名的字节序升序；
//   3. 以 k=v 用 & 连接，值保持原样，不做 URL 编码。
// V1：md5(待签名串 + 商户密钥) 的小写十六进制。
// V2：SHA256withRSA（PKCS#1 v1.5），标准 Base64。

const crypto = require('node:crypto');
const { GoePayError } = require('./errors');

/** 把一个参数值转成参与签名的文本；不参与签名的返回 null。 */
function scalar(v) {
  if (typeof v === 'string') return v;
  if (typeof v === 'number' && Number.isSafeInteger(v)) return String(v);
  if (typeof v === 'bigint') return v.toString();
  return null;
}

/**
 * 生成待签名串。
 * @param {Record<string, unknown>} params 字符串或整数的参数表
 * @returns {string}
 */
function signContent(params) {
  const keys = [];
  for (const k of Object.keys(params)) {
    if (k === 'sign' || k === 'sign_type' || k.includes('[')) continue;
    const v = scalar(params[k]);
    if (v === null || v === '') continue;
    keys.push(k);
  }
  keys.sort((a, b) => Buffer.compare(Buffer.from(a, 'utf8'), Buffer.from(b, 'utf8')));
  return keys.map((k) => `${k}=${scalar(params[k])}`).join('&');
}

/** V1 签名。 */
function md5Sign(params, key) {
  if (typeof key !== 'string' || key === '') throw new GoePayError('未提供商户密钥（key）');
  return crypto.createHash('md5').update(signContent(params) + key, 'utf8').digest('hex');
}

/** 校验 V1 签名（常数时间比较）。签名取自 params.sign，协议约定为 32 位小写十六进制。 */
function md5Verify(params, key) {
  const got = params.sign;
  if (typeof got !== 'string' || got.length !== 32 || typeof key !== 'string' || key === '') return false;
  const want = Buffer.from(md5Sign(params, key), 'utf8');
  const have = Buffer.from(got, 'utf8');
  return want.length === have.length && crypto.timingSafeEqual(want, have);
}

function derOrPem(text) {
  const s = String(text).trim();
  if (s.includes('-----BEGIN')) return { pem: s };
  return { der: Buffer.from(s.replace(/\s+/g, ''), 'base64') };
}

/** 依次尝试几种解析方式，返回第一个成功的结果。 */
function firstOf(...attempts) {
  let last;
  for (const attempt of attempts) {
    try {
      return attempt();
    } catch (err) {
      last = err;
    }
  }
  throw last;
}

function parsePrivate(k) {
  return k.pem ? crypto.createPrivateKey(k.pem) : firstOf(
    () => crypto.createPrivateKey({ key: k.der, format: 'der', type: 'pkcs8' }),
    () => crypto.createPrivateKey({ key: k.der, format: 'der', type: 'pkcs1' }),
  );
}

/**
 * 解析 RSA 私钥：Base64 编码的 PKCS#8 DER（商户中心给出的格式），或完整的 PEM；兼容 PKCS#1。
 * @param {string|crypto.KeyObject} key
 * @returns {crypto.KeyObject}
 */
function loadPrivateKey(key) {
  if (key instanceof crypto.KeyObject) return key;
  if (typeof key !== 'string' || key.trim() === '') throw new GoePayError('未提供商户 RSA 私钥（privateKey）');
  try {
    const obj = parsePrivate(derOrPem(key));
    if (obj.asymmetricKeyType !== 'rsa') throw new Error('not rsa');
    return obj;
  } catch {
    // 不带上原始错误：其中可能包含密钥内容
    throw new GoePayError('商户 RSA 私钥格式不正确：需要 Base64 编码的 PKCS#8 DER 或 PEM');
  }
}

/**
 * 解析 RSA 公钥：Base64 编码的 X.509（SubjectPublicKeyInfo）DER，或完整的 PEM；兼容 PKCS#1。
 * @param {string|crypto.KeyObject} key
 * @returns {crypto.KeyObject}
 */
function loadPublicKey(key) {
  if (key instanceof crypto.KeyObject) return key;
  if (typeof key !== 'string' || key.trim() === '') throw new GoePayError('未提供平台公钥（platformPublicKey）');
  try {
    const k = derOrPem(key);
    // Node 会从私钥里推导出公钥；这里明确拒绝，避免把私钥误配到公钥的位置
    let isPrivate = true;
    try {
      parsePrivate(k);
    } catch {
      isPrivate = false;
    }
    if (isPrivate) throw new Error('private key given');
    const obj = k.pem ? crypto.createPublicKey(k.pem) : firstOf(
      () => crypto.createPublicKey({ key: k.der, format: 'der', type: 'spki' }),
      () => crypto.createPublicKey({ key: k.der, format: 'der', type: 'pkcs1' }),
    );
    if (obj.asymmetricKeyType !== 'rsa') throw new Error('not rsa');
    return obj;
  } catch {
    throw new GoePayError('平台公钥格式不正确：需要 Base64 编码的 X.509 DER 或 PEM');
  }
}

/** V2 签名：用商户私钥对待签名串做 SHA256withRSA，返回 Base64。 */
function rsaSign(params, privateKey) {
  return crypto.sign('sha256', Buffer.from(signContent(params), 'utf8'), loadPrivateKey(privateKey)).toString('base64');
}

/** 用平台公钥校验平台的通知或响应。签名取自 params.sign。 */
function rsaVerify(params, platformPublicKey) {
  const key = loadPublicKey(platformPublicKey);
  let sig = params.sign;
  if (typeof sig !== 'string' || sig === '') return false;
  // 经 URL 传递时 Base64 里的 + 可能被还原成空格
  sig = sig.trim().replace(/ /g, '+');
  if (!/^[A-Za-z0-9+/]+={0,2}$/.test(sig)) return false;
  return crypto.verify('sha256', Buffer.from(signContent(params), 'utf8'), key, Buffer.from(sig, 'base64'));
}

/**
 * 把查询串（或 URLSearchParams）转成参数表：同名参数取最后一个。
 * 用于处理通知：paramsFromQuery(new URL(req.url, 'http://x').search)
 * @param {string|URLSearchParams} query
 * @returns {Record<string, string>}
 */
function paramsFromQuery(query) {
  const sp = typeof query === 'string' ? new URLSearchParams(query.startsWith('?') ? query.slice(1) : query) : query;
  const out = {};
  for (const [k, v] of sp) out[k] = v;
  return out;
}

/**
 * 解析 V2 接口的 JSON 响应，并取出参与签名的字段：顶层的字符串与数字（数字取 JSON 里的原文），
 * null、数组、对象、布尔不参与。
 * @param {string} body
 * @returns {{ data: Record<string, any>, signParams: Record<string, string> }}
 */
function parseResponse(body) {
  const sources = new WeakMap();
  const data = JSON.parse(body, function reviver(key, value, context) {
    if (typeof value === 'number' && context && typeof context.source === 'string') {
      let m = sources.get(this);
      if (!m) sources.set(this, (m = {}));
      m[key] = context.source;
    }
    return value;
  });
  if (data === null || typeof data !== 'object' || Array.isArray(data)) throw new SyntaxError('响应不是 JSON 对象');
  const literal = sources.get(data) || {};
  const signParams = {};
  for (const [k, v] of Object.entries(data)) {
    if (typeof v === 'string') signParams[k] = v;
    else if (typeof v === 'number') signParams[k] = literal[k] ?? String(v);
  }
  return { data, signParams };
}

/**
 * 校验一份 V2 成功响应的平台签名。
 * @param {string} body 响应体原文
 * @param {string|crypto.KeyObject} platformPublicKey
 * @returns {boolean}
 */
function verifyResponse(body, platformPublicKey) {
  let parsed;
  try {
    parsed = parseResponse(body);
  } catch {
    return false;
  }
  if (parsed.signParams.sign_type !== 'RSA') return false;
  return rsaVerify(parsed.signParams, platformPublicKey);
}

module.exports = {
  signContent, md5Sign, md5Verify, rsaSign, rsaVerify, loadPrivateKey, loadPublicKey,
  paramsFromQuery, parseResponse, verifyResponse,
};
