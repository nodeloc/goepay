'use strict';

// 最小的商户站点示例：下单 + 接收支付结果通知。只依赖 Node.js 内置模块。
//
//   GOEPAY_BASE_URL=https://pay.example.com/ GOEPAY_PID=1000 \
//   GOEPAY_PRIVATE_KEY=<商户私钥 Base64> GOEPAY_PLATFORM_PUBLIC_KEY=<平台公钥 Base64> \
//   GOEPAY_KEY=<MD5 密钥，可选，仅 V1 接口需要> \
//   SHOP_LISTEN=127.0.0.1:8080 SHOP_PUBLIC_URL=https://shop.example.com \
//   node examples/server.js
//
//   GET /create?api=v2&money=1.00   服务端下单，返回支付参数（JSON）；api=v1 走 mapi.php
//   GET /submit?api=v2&money=1.00   跳转到平台收银台（页面跳转支付）
//   GET /notify                     异步通知：验签 → 核对 → 幂等入账 → 输出 success
//   GET /return                     同步跳转：验签后展示结果（不作为发货依据）
//   GET /orders                     查看本示例内存里的订单
//
// 订单保存在内存里，重启即丢失——真实系统请换成数据库，并用事务或唯一约束保证「只发货一次」。

const http = require('node:http');
const crypto = require('node:crypto');
const { Client, ApiError, NOTIFY_SUCCESS, paramsFromQuery } = require('..');

const env = process.env;
const client = new Client({
  baseUrl: env.GOEPAY_BASE_URL || 'https://pay.example.com/',
  pid: env.GOEPAY_PID || '1000',
  key: env.GOEPAY_KEY,
  privateKey: env.GOEPAY_PRIVATE_KEY,
  platformPublicKey: env.GOEPAY_PLATFORM_PUBLIC_KEY,
});
const listen = env.SHOP_LISTEN || '127.0.0.1:8080';
const publicUrl = (env.SHOP_PUBLIC_URL || `http://${listen}`).replace(/\/+$/, '');

/** @type {Map<string, {money: string, api: string, paid: boolean, trade_no?: string}>} */
const orders = new Map();

function newOrder(api, money) {
  const outTradeNo = 'DEMO' + Date.now() + crypto.randomInt(1000, 9999);
  orders.set(outTradeNo, { money, api, paid: false });
  return {
    type: 'alipay',
    out_trade_no: outTradeNo,
    notify_url: publicUrl + '/notify',
    return_url: publicUrl + '/return',
    name: '示例商品',
    money, // 金额始终是字符串
  };
}

function send(res, status, body, type = 'text/plain; charset=utf-8') {
  res.writeHead(status, { 'Content-Type': type });
  res.end(body);
}

async function handle(req, res) {
  const url = new URL(req.url, 'http://localhost');
  const q = paramsFromQuery(url.search);
  const api = q.api === 'v1' ? 'v1' : 'v2';
  const money = q.money || '1.00';

  if (url.pathname === '/create') {
    const order = { ...newOrder(api, money), clientip: req.socket.remoteAddress.replace(/^::ffff:/, '') };
    const result = api === 'v1' ? await client.v1Create(order) : await client.create({ ...order, method: 'web', device: 'pc' });
    orders.get(order.out_trade_no).trade_no = result.trade_no;
    return send(res, 200, JSON.stringify({ out_trade_no: order.out_trade_no, result }), 'application/json; charset=utf-8');
  }

  if (url.pathname === '/submit') {
    const order = newOrder(api, money);
    res.writeHead(302, { Location: api === 'v1' ? client.v1SubmitUrl(order) : client.submitUrl(order) });
    return res.end();
  }

  if (url.pathname === '/notify') {
    // 1. 验签：传入收到的全部参数
    if (!client.verifyNotify(q)) return send(res, 400, 'fail');
    // 2. 只有 TRADE_SUCCESS 表示支付成功
    if (q.trade_status !== 'TRADE_SUCCESS') return send(res, 200, NOTIFY_SUCCESS);
    // 3. 核对订单与金额（字符串比较，不做浮点运算）
    const order = orders.get(q.out_trade_no);
    if (!order || order.money !== q.money) return send(res, 400, 'fail');
    // 4. 幂等：同一笔订单的通知可能到达多次
    if (!order.paid) {
      order.paid = true;
      order.trade_no = q.trade_no;
      console.log(`订单 ${q.out_trade_no} 已支付，平台订单号 ${q.trade_no}`);
    }
    // 5. 原样输出 success
    return send(res, 200, NOTIFY_SUCCESS);
  }

  if (url.pathname === '/return') {
    if (!client.verifyNotify(q)) return send(res, 400, '验签失败');
    const order = orders.get(q.out_trade_no);
    return send(res, 200, order && order.paid ? '支付成功' : '支付结果确认中，请稍后刷新');
  }

  if (url.pathname === '/orders') {
    return send(res, 200, JSON.stringify(Object.fromEntries(orders)), 'application/json; charset=utf-8');
  }

  if (url.pathname === '/') {
    return send(res, 200, '<a href="/submit?api=v2">去收银台支付 1.00 元（V2）</a> · <a href="/create?api=v2">API 下单（V2）</a> · <a href="/orders">订单</a>', 'text/html; charset=utf-8');
  }
  return send(res, 404, 'not found');
}

const [host, port] = listen.split(':');
http.createServer((req, res) => {
  handle(req, res).catch((err) => {
    if (err instanceof ApiError) return send(res, 502, `平台返回失败：${err.msg}（code=${err.code}）`);
    console.error(err.name + ': ' + err.message);
    return send(res, 500, '内部错误');
  });
}).listen(Number(port), host, () => console.log(`示例商户站点已启动：http://${listen}（对外地址 ${publicUrl}）`));
