'use strict';

/** SDK 抛出的全部错误的基类（配置错误、参数错误也直接用它）。 */
class GoePayError extends Error {
  constructor(message, options) {
    super(message, options);
    this.name = this.constructor.name;
  }
}

/** 平台明确返回了失败：code 不是成功码。msg 可直接展示，但不要拿它的文字做程序判断。 */
class ApiError extends GoePayError {
  /**
   * @param {number} code 协议错误码（负数）
   * @param {string} msg 平台返回的提示
   * @param {number} httpStatus HTTP 状态码（限速时为 429）
   * @param {number|null} retryAfter 响应头 Retry-After 的秒数，没有则为 null
   * @param {object} response 完整的响应对象
   */
  constructor(code, msg, httpStatus, retryAfter, response) {
    super(`GoePay 接口返回失败（code=${code}）：${msg}`);
    this.code = code;
    this.msg = msg;
    this.httpStatus = httpStatus;
    this.retryAfter = retryAfter;
    this.response = response;
  }
}

/** 响应不是预期的 JSON（网关错误页、被截断等）。结果未知：下单、退款、转账请用原单号重试或查询。 */
class ResponseError extends GoePayError {
  constructor(message, httpStatus, body) {
    super(message);
    this.httpStatus = httpStatus;
    this.body = body;
  }
}

/** 平台响应的签名校验失败（或时间戳超出允许范围）。不要信任这份响应。 */
class SignatureError extends GoePayError {}

module.exports = { GoePayError, ApiError, ResponseError, SignatureError };
