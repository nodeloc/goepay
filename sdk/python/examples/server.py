"""最小的商户站点示例：下单 + 接收支付结果通知。只依赖标准库与本 SDK（V2 接口另需 cryptography）。

    GOEPAY_BASE_URL=https://pay.example.com/ GOEPAY_PID=1000 \
    GOEPAY_PRIVATE_KEY=<商户私钥 Base64> GOEPAY_PLATFORM_PUBLIC_KEY=<平台公钥 Base64> \
    GOEPAY_KEY=<MD5 密钥，可选，仅 V1 接口需要> \
    SHOP_LISTEN=127.0.0.1:8080 SHOP_PUBLIC_URL=https://shop.example.com \
    python examples/server.py

    GET /create?api=v2&money=1.00   服务端下单，返回支付参数（JSON）；api=v1 走 mapi.php
    GET /submit?api=v2&money=1.00   跳转到平台收银台（页面跳转支付）
    GET /notify                     异步通知：验签 → 核对 → 幂等入账 → 输出 success
    GET /return                     同步跳转：验签后展示结果（不作为发货依据）
    GET /orders                     查看本示例内存里的订单

订单保存在内存里，重启即丢失——真实系统请换成数据库，并用事务或唯一约束保证「只发货一次」。
"""

import json
import os
import secrets
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))

import goepay  # noqa: E402

env = os.environ
client = goepay.Client(
    env.get("GOEPAY_BASE_URL", "https://pay.example.com/"),
    env.get("GOEPAY_PID", "1000"),
    key=env.get("GOEPAY_KEY"),
    private_key=env.get("GOEPAY_PRIVATE_KEY"),
    platform_public_key=env.get("GOEPAY_PLATFORM_PUBLIC_KEY"),
)
LISTEN = env.get("SHOP_LISTEN", "127.0.0.1:8080")
PUBLIC_URL = env.get("SHOP_PUBLIC_URL", "http://" + LISTEN).rstrip("/")

orders = {}  # out_trade_no -> {"money": "1.00", "api": "v2", "paid": False, "trade_no": ""}
lock = threading.Lock()


def new_order(api, money):
    out_trade_no = "DEMO" + time.strftime("%Y%m%d%H%M%S") + secrets.token_hex(4)
    with lock:
        orders[out_trade_no] = {"money": money, "api": api, "paid": False}
    return {
        "type": "alipay",
        "out_trade_no": out_trade_no,
        "notify_url": PUBLIC_URL + "/notify",
        "return_url": PUBLIC_URL + "/return",
        "name": "示例商品",
        "money": money,  # 金额始终是字符串
    }


class Handler(BaseHTTPRequestHandler):
    def send(self, status, body, content_type="text/plain; charset=utf-8", headers=None):
        payload = body.encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(payload)))
        for k, v in (headers or {}).items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(payload)

    def do_GET(self):
        try:
            self.route()
        except goepay.ApiError as err:
            self.send(502, "平台返回失败：%s（code=%d）" % (err.msg, err.code))
        except Exception as err:  # 示例里统一兜底；注意不要把密钥、签名串写进日志
            print("%s: %s" % (type(err).__name__, err), file=sys.stderr)
            self.send(500, "内部错误")

    def route(self):
        url = urlsplit(self.path)
        q = goepay.params_from_query(url.query)
        api = "v1" if q.get("api") == "v1" else "v2"
        money = q.get("money") or "1.00"

        if url.path == "/create":
            order = dict(new_order(api, money), clientip=self.client_address[0])
            if api == "v1":
                result = client.v1_create(order)
            else:
                result = client.create(dict(order, method="web", device="pc"))
            with lock:
                orders[order["out_trade_no"]]["trade_no"] = result.get("trade_no")
            body = json.dumps({"out_trade_no": order["out_trade_no"], "result": result}, ensure_ascii=False)
            return self.send(200, body, "application/json; charset=utf-8")

        if url.path == "/submit":
            order = new_order(api, money)
            target = client.v1_submit_url(order) if api == "v1" else client.submit_url(order)
            return self.send(302, "", headers={"Location": target})

        if url.path == "/notify":
            # 1. 验签：传入收到的全部参数
            if not client.verify_notify(q):
                return self.send(400, "fail")
            # 2. 只有 TRADE_SUCCESS 表示支付成功
            if q.get("trade_status") != "TRADE_SUCCESS":
                return self.send(200, goepay.NOTIFY_SUCCESS)
            with lock:
                # 3. 核对订单与金额（字符串比较，不做浮点运算）
                order = orders.get(q.get("out_trade_no"))
                if order is None or order["money"] != q.get("money"):
                    return self.send(400, "fail")
                # 4. 幂等：同一笔订单的通知可能到达多次
                if not order["paid"]:
                    order["paid"] = True
                    order["trade_no"] = q.get("trade_no")
                    print("订单 %s 已支付，平台订单号 %s" % (q.get("out_trade_no"), q.get("trade_no")), flush=True)
            # 5. 原样输出 success
            return self.send(200, goepay.NOTIFY_SUCCESS)

        if url.path == "/return":
            if not client.verify_notify(q):
                return self.send(400, "验签失败")
            with lock:
                order = orders.get(q.get("out_trade_no"))
                paid = bool(order and order["paid"])
            return self.send(200, "支付成功" if paid else "支付结果确认中，请稍后刷新")

        if url.path == "/orders":
            with lock:
                return self.send(200, json.dumps(orders, ensure_ascii=False), "application/json; charset=utf-8")

        if url.path == "/":
            page = '<a href="/submit?api=v2">去收银台支付 1.00 元（V2）</a> · <a href="/create?api=v2">API 下单（V2）</a> · <a href="/orders">订单</a>'
            return self.send(200, page, "text/html; charset=utf-8")
        return self.send(404, "not found")


if __name__ == "__main__":
    host, port = LISTEN.rsplit(":", 1)
    server = ThreadingHTTPServer((host, int(port)), Handler)
    print("示例商户站点已启动：http://%s（对外地址 %s）" % (LISTEN, PUBLIC_URL), flush=True)
    server.serve_forever()
