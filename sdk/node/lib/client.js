'use strict';

const { GoePayError, ApiError, ResponseError, SignatureError } = require('./errors');
const { md5Sign, md5Verify, rsaSign, rsaVerify, loadPrivateKey, loadPublicKey, parseResponse } = require('./sign');

/** 通知处理成功后应当原样输出的响应体。 */
const NOTIFY_SUCCESS = 'success';

// 金额：元，字符串，最多两位小数。SDK 不做任何金额运算，只检查格式。
const MONEY_RE = /^[0-9]+(\.[0-9]{1,2})?$/;

/**
 * GoePay 商户接口客户端。
 *
 * 方法的参数与返回值都使用协议里的字段名（out_trade_no、notify_url……），SDK 负责补上 pid、timestamp、sign、sign_type，
 * 并在 V2 接口成功时用平台公钥校验响应签名。金额一律传字符串（例如 '1.00'）。
 */
class Client {
  #key;
  #privateKey;
  #platformPublicKey;
  #fetch;

  /**
   * @param {object} options
   * @param {string} options.baseUrl 接口根地址，例如 https://pay.example.com/
   * @param {string|number} options.pid 商户 ID
   * @param {string} [options.key] 商户 MD5 密钥（V1 接口、V1 通知验签）
   * @param {string} [options.privateKey] 商户 RSA 私钥：Base64(PKCS#8 DER) 或 PEM（V2 接口）
   * @param {string} [options.platformPublicKey] 平台公钥：Base64(X.509 DER) 或 PEM（V2 响应与通知验签）
   * @param {number} [options.timeoutMs=10000] 单次请求的超时（毫秒）
   * @param {number} [options.responseMaxSkewSeconds=300] V2 响应时间戳允许的最大偏差（秒），0 表示不检查
   * @param {typeof fetch} [options.fetch] 自定义 fetch（测试或代理用）
   */
  constructor(options) {
    const o = options || {};
    if (typeof o.baseUrl !== 'string' || !/^https?:\/\//i.test(o.baseUrl)) {
      throw new GoePayError('baseUrl 必须是 http(s):// 开头的接口根地址');
    }
    this.baseUrl = o.baseUrl.endsWith('/') ? o.baseUrl : o.baseUrl + '/';
    this.pid = String(o.pid ?? '');
    if (!/^[0-9]+$/.test(this.pid)) throw new GoePayError('pid 必须是数字形式的商户 ID');
    this.timeoutMs = o.timeoutMs ?? 10000;
    this.responseMaxSkewSeconds = o.responseMaxSkewSeconds ?? 300;
    this.#key = o.key ? String(o.key) : '';
    // 密钥在构造时解析：格式不对立刻报错，而不是等到第一笔通知进来
    this.#privateKey = o.privateKey ? loadPrivateKey(o.privateKey) : null;
    this.#platformPublicKey = o.platformPublicKey ? loadPublicKey(o.platformPublicKey) : null;
    this.#fetch = o.fetch || globalThis.fetch;
    if (typeof this.#fetch !== 'function') throw new GoePayError('当前运行环境没有 fetch，请使用 Node.js 22 及以上版本');
  }

  // ------------------------------------------------------------ 参数与签名

  #clean(params) {
    const out = {};
    for (const [k, v] of Object.entries(params || {})) {
      if (v === undefined || v === null) continue;
      if (k === 'money') {
        if (typeof v !== 'string' || !MONEY_RE.test(v)) {
          throw new GoePayError("金额(money)必须是字符串，单位元，最多两位小数，例如 '1.00'");
        }
        out[k] = v;
      } else if (typeof v === 'string') {
        out[k] = v;
      } else if (typeof v === 'number' && Number.isSafeInteger(v)) {
        out[k] = String(v);
      } else {
        throw new GoePayError(`参数 ${k} 必须是字符串或整数`);
      }
    }
    delete out.sign;
    delete out.sign_type;
    return out;
  }

  #signV1(params) {
    if (!this.#key) throw new GoePayError('V1 接口需要商户密钥（key）');
    const p = { ...this.#clean(params), pid: this.pid };
    p.sign = md5Sign(p, this.#key);
    p.sign_type = 'MD5';
    return p;
  }

  #signV2(params) {
    if (!this.#privateKey) throw new GoePayError('V2 接口需要商户 RSA 私钥（privateKey）');
    const p = { ...this.#clean(params), pid: this.pid, timestamp: String(Math.floor(Date.now() / 1000)) };
    p.sign = rsaSign(p, this.#privateKey);
    p.sign_type = 'RSA';
    return p;
  }

  #url(path, params) {
    const qs = params ? '?' + new URLSearchParams(params).toString() : '';
    return this.baseUrl + path + qs;
  }

  // ------------------------------------------------------------ HTTP

  async #post(path, form, okCode, signed) {
    const res = await this.#fetch(this.baseUrl + path, {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' },
      body: new URLSearchParams(form).toString(),
      redirect: 'manual',
      signal: AbortSignal.timeout(this.timeoutMs),
    });
    const text = await res.text();
    let parsed;
    try {
      parsed = parseResponse(text);
    } catch {
      throw new ResponseError(`GoePay 返回了无法解析的响应（HTTP ${res.status}）`, res.status, text.slice(0, 200));
    }
    const { data, signParams } = parsed;
    const code = typeof data.code === 'number' ? data.code : Number.NaN;
    if (!Number.isInteger(code)) {
      throw new ResponseError(`GoePay 的响应缺少 code（HTTP ${res.status}）`, res.status, text.slice(0, 200));
    }
    if (code !== okCode || !res.ok) {
      const ra = Number.parseInt(res.headers.get('retry-after') ?? '', 10);
      throw new ApiError(code, typeof data.msg === 'string' ? data.msg : '', res.status, Number.isNaN(ra) ? null : ra, data);
    }
    if (signed) this.#verifyResponse(signParams);
    return data;
  }

  #verifyResponse(signParams) {
    if (!this.#platformPublicKey) throw new GoePayError('V2 接口需要平台公钥（platformPublicKey）来校验响应');
    if (signParams.sign_type !== 'RSA' || !rsaVerify(signParams, this.#platformPublicKey)) {
      throw new SignatureError('平台响应验签失败');
    }
    if (this.responseMaxSkewSeconds > 0) {
      const ts = /^[0-9]{1,12}$/.test(signParams.timestamp || '') ? Number(signParams.timestamp) : Number.NaN;
      if (Number.isNaN(ts) || Math.abs(Date.now() / 1000 - ts) > this.responseMaxSkewSeconds) {
        throw new SignatureError('平台响应的时间戳超出允许范围');
      }
    }
  }

  #v2(path, params) {
    if (!this.#platformPublicKey) throw new GoePayError('V2 接口需要平台公钥（platformPublicKey）来校验响应');
    return this.#post(path, this.#signV2(params), 0, true);
  }

  #v1Api(act, params, okCode = 1) {
    if (!this.#key) throw new GoePayError('V1 接口需要商户密钥（key）');
    // 密钥放在请求体里，不出现在地址（访问日志）中
    return this.#post('api.php?act=' + act, { ...this.#clean(params), pid: this.pid, key: this.#key }, okCode, false);
  }

  // ------------------------------------------------------------ V1（MD5）

  /** 页面跳转支付的表单参数（已签名）。把它们作为隐藏字段 POST 到 v1SubmitEndpoint。 */
  v1SubmitParams(order) { return this.#signV1(order); }

  /** V1 页面跳转支付的提交地址。 */
  get v1SubmitEndpoint() { return this.baseUrl + 'submit.php'; }

  /** 页面跳转支付的完整地址（GET 跳转用）。 */
  v1SubmitUrl(order) { return this.#url('submit.php', this.#signV1(order)); }

  /** API 下单（mapi.php）。返回 trade_no 以及 payurl / qrcode / urlscheme 三者之一。 */
  v1Create(order) { return this.#post('mapi.php', this.#signV1(order), 1, false); }

  /** 查询商户信息（api.php?act=query）。 */
  v1MerchantInfo() { return this.#v1Api('query', {}); }

  /** 查询结算记录（act=settle）。可选 limit、page 或 offset。没有记录时平台返回失败码。 */
  v1Settlements(params = {}) { return this.#v1Api('settle', params); }

  /** 查询单个订单（act=order）。传 trade_no 或 out_trade_no。 */
  v1QueryOrder(params) { return this.#v1Api('order', params); }

  /** 批量查询订单（act=orders）。可选 limit（最大 50）、page。 */
  v1Orders(params = {}) { return this.#v1Api('orders', params); }

  /** 订单退款（act=refund）。传 trade_no 或 out_trade_no，以及 money。没有退款单号，不能安全重试。 */
  v1Refund(params) { return this.#v1Api('refund', params, 0); }

  // ------------------------------------------------------------ V2（RSA）

  /** 页面跳转支付的表单参数（已签名，含 timestamp；请在生成后 5 分钟内提交）。 */
  submitParams(order) { return this.#signV2(order); }

  /** V2 页面跳转支付的提交地址。 */
  get submitEndpoint() { return this.baseUrl + 'api/pay/submit'; }

  /** 页面跳转支付的完整地址（GET 跳转用）。 */
  submitUrl(order) { return this.#url('api/pay/submit', this.#signV2(order)); }

  /** 统一下单。返回 trade_no、pay_type、pay_info。 */
  create(order) { return this.#v2('api/pay/create', order); }

  /** 订单查询。传 trade_no 或 out_trade_no。 */
  query(params) { return this.#v2('api/pay/query', params); }

  /** 订单退款。传 trade_no 或 out_trade_no、money，建议带 out_refund_no（幂等键）。 */
  refund(params) { return this.#v2('api/pay/refund', params); }

  /** 退款查询。传 refund_no 或 out_refund_no。status 为 1 才是退款成功。 */
  refundQuery(params) { return this.#v2('api/pay/refundquery', params); }

  /** 关闭未支付的订单。传 trade_no 或 out_trade_no。 */
  close(params) { return this.#v2('api/pay/close', params); }

  /** 查询商户信息。 */
  merchantInfo() { return this.#v2('api/merchant/info', {}); }

  /** 查询订单列表。可选 offset、limit（最大 50）、status。 */
  merchantOrders(params = {}) { return this.#v2('api/merchant/orders', params); }

  /** 发起代付。type、account、money 必填，建议带 out_biz_no（幂等键）。status 为 0 表示处理中，不是失败。 */
  transferSubmit(params) { return this.#v2('api/transfer/submit', params); }

  /** 查询代付。传 biz_no 或 out_biz_no。 */
  transferQuery(params) { return this.#v2('api/transfer/query', params); }

  /** 查询可用于代付的余额。 */
  transferBalance() { return this.#v2('api/transfer/balance', {}); }

  // ------------------------------------------------------------ 通知

  /**
   * 校验支付结果通知（异步通知与同步跳转通用）。
   *
   * 传入收到的**全部**查询参数。按 sign_type 选择算法：RSA 用平台公钥，MD5 用商户密钥；
   * 没有配置对应密钥、sign_type 不认识、签名不对都返回 false，不会抛出异常。
   * 验签通过后仍需判断 trade_status === 'TRADE_SUCCESS' 并核对订单金额。
   *
   * @param {Record<string, string>} params
   * @returns {boolean}
   */
  verifyNotify(params) {
    if (!params || typeof params !== 'object') return false;
    // 平台的 RSA 密钥由所有商户共用：别的商户收到的真实通知签名同样有效，必须核对 pid
    if (String(params.pid ?? '') !== this.pid) return false;
    if (params.sign_type === 'RSA') {
      return this.#platformPublicKey ? rsaVerify(params, this.#platformPublicKey) : false;
    }
    if (params.sign_type === 'MD5') {
      return this.#key ? md5Verify(params, this.#key) : false;
    }
    return false;
  }
}

module.exports = { Client, NOTIFY_SUCCESS };
