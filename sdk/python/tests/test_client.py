"""用一个本地的假平台检验客户端：请求的形状与签名、响应验签、错误处理。"""

import json
import socket
import threading
import time
import unittest
import urllib.error
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit

import goepay

from .test_sign import BASE, HAS_CRYPTOGRAPHY, MD5_KEY, MERCHANT, PLATFORM, needs_rsa


def platform_sign(fields):
    flat = {k: v for k, v in fields.items() if isinstance(v, (str, int)) and not isinstance(v, bool)}
    return goepay.rsa_sign(flat, PLATFORM["private_key"])


class FakePlatform:
    """handler(path, params, raw_path) 返回 dict：json / sign / ts / status / headers / body。"""

    def __init__(self, test, handler):
        self.seen = []
        outer = self

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def do_POST(self):
                raw = self.rfile.read(int(self.headers.get("Content-Length") or 0)).decode("utf-8")
                url = urlsplit(self.path)
                params = goepay.params_from_query(raw)
                outer.seen.append({
                    "method": "POST", "path": url.path, "query": goepay.params_from_query(url.query),
                    "params": params, "content_type": self.headers.get("Content-Type"),
                })
                out = handler(url.path, params, self.path)
                body = out.get("body", "")
                if "json" in out:
                    data = dict(out["json"])
                    if out.get("sign"):
                        data["timestamp"] = str(out.get("ts") or int(time.time()))
                        data["sign_type"] = "RSA"
                        data["sign"] = platform_sign(data)
                    body = json.dumps(data, ensure_ascii=False)
                payload = body.encode("utf-8")
                self.send_response(out.get("status", 200))
                self.send_header("Content-Type", "application/json; charset=utf-8")
                self.send_header("Content-Length", str(len(payload)))
                for k, v in out.get("headers", {}).items():
                    self.send_header(k, v)
                self.end_headers()
                self.wfile.write(payload)

        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        test.addCleanup(self.server.server_close)
        test.addCleanup(self.server.shutdown)
        self.base_url = "http://127.0.0.1:%d" % self.server.server_address[1]

    def client(self, **kwargs):
        opts = {"key": MD5_KEY, "timeout": 2}
        if HAS_CRYPTOGRAPHY:
            opts.update(private_key=MERCHANT["private_key"], platform_public_key=PLATFORM["public_key"])
        opts.update(kwargs)
        return goepay.Client(self.base_url, 1000, **opts)


@needs_rsa
class V2Test(unittest.TestCase):
    def test_create(self):
        def handler(path, params, raw):
            self.assertTrue(goepay.rsa_verify(params, MERCHANT["public_key"]), "请求签名应能用商户公钥验证")
            return {"sign": True, "json": {"code": 0, "trade_no": "2026010112000012345", "pay_type": "qrcode", "pay_info": "https://qr.example.com/abc"}}

        fake = FakePlatform(self, handler)
        res = fake.client().create({
            "method": "web", "type": "alipay", "out_trade_no": "T1", "notify_url": "https://shop.example.com/notify",
            "name": "测试 A+B&C", "money": "1.00", "clientip": "192.0.2.10", "param": None,
        })
        self.assertEqual(res["trade_no"], "2026010112000012345")
        self.assertEqual(res["pay_type"], "qrcode")
        req = fake.seen[0]
        self.assertEqual(req["path"], "/api/pay/create")
        self.assertEqual(req["content_type"], "application/x-www-form-urlencoded")
        self.assertEqual(req["params"]["pid"], "1000")
        self.assertEqual(req["params"]["sign_type"], "RSA")
        self.assertEqual(req["params"]["name"], "测试 A+B&C")
        self.assertLess(abs(int(req["params"]["timestamp"]) - time.time()), 5)
        self.assertNotIn("param", req["params"])

    def test_paths(self):
        fake = FakePlatform(self, lambda *a: {"sign": True, "json": {"code": 0, "msg": "ok", "data": []}})
        c = fake.client()
        c.query({"out_trade_no": "T1"})
        c.refund({"trade_no": "1", "money": "1.00", "out_refund_no": "R1"})
        c.refund_query({"out_refund_no": "R1"})
        c.close({"trade_no": "1"})
        c.merchant_info()
        c.merchant_orders({"offset": 0, "limit": 50, "status": 1})
        c.transfer_submit({"type": "alipay", "account": "payee@example.com", "money": "2.00", "out_biz_no": "B1"})
        c.transfer_query({"out_biz_no": "B1"})
        c.transfer_balance()
        self.assertEqual([s["path"] for s in fake.seen], [
            "/api/pay/query", "/api/pay/refund", "/api/pay/refundquery", "/api/pay/close", "/api/merchant/info",
            "/api/merchant/orders", "/api/transfer/submit", "/api/transfer/query", "/api/transfer/balance",
        ])
        self.assertEqual(fake.seen[5]["params"]["limit"], "50")
        self.assertEqual(fake.seen[5]["params"]["status"], "1")

    def test_response_verification(self):
        mode = ["tamper"]

        def handler(path, params, raw):
            if mode[0] == "unsigned":
                return {"json": {"code": 0, "status": 1}}
            if mode[0] == "stale":
                return {"sign": True, "ts": int(time.time()) - 3600, "json": {"code": 0, "status": 1}}
            data = {"code": 0, "status": 0, "money": "1.00", "timestamp": str(int(time.time())), "sign_type": "RSA"}
            data["sign"] = platform_sign(data)
            data["status"] = 1  # 签名之后被改动
            return {"json": data}

        fake = FakePlatform(self, handler)
        for m in ("tamper", "unsigned", "stale"):
            mode[0] = m
            with self.assertRaises(goepay.SignatureError, msg=m):
                fake.client().query({"trade_no": "1"})

    def test_submit_url(self):
        c = goepay.Client(BASE, 1000, private_key=MERCHANT["private_key"])
        order = {"type": "alipay", "out_trade_no": "T1", "notify_url": "https://shop.example.com/notify", "return_url": "https://shop.example.com/return", "name": "测试 A+B", "money": "1.00"}
        url = urlsplit(c.submit_url(order))
        p = goepay.params_from_query(url.query)
        self.assertEqual(url.path, "/api/pay/submit")
        self.assertEqual(p["sign_type"], "RSA")
        self.assertEqual(p["name"], "测试 A+B")
        self.assertTrue(goepay.rsa_verify(p, MERCHANT["public_key"]))
        self.assertEqual(c.submit_endpoint, "https://pay.example.com/api/pay/submit")
        self.assertEqual(c.submit_params(order)["pid"], "1000")

    def test_repr_has_no_keys(self):
        c = goepay.Client(BASE, 1000, key=MD5_KEY, private_key=MERCHANT["private_key"])
        self.assertNotIn(MD5_KEY, repr(c) + str(c))


class V1Test(unittest.TestCase):
    def test_v1(self):
        def handler(path, params, raw):
            if path == "/mapi.php":
                self.assertTrue(goepay.md5_verify(params, MD5_KEY))
                return {"json": {"code": 1, "trade_no": "2026010112000012345", "qrcode": "https://qr.example.com/abc"}}
            self.assertNotIn(MD5_KEY, raw, "密钥不应出现在地址里")
            self.assertEqual(params["key"], MD5_KEY)
            if raw.endswith("act=refund"):
                return {"json": {"code": 0, "msg": "退款成功！退款金额¥1.00"}}
            return {"json": {"code": 1, "msg": "succ", "status": 1}}

        fake = FakePlatform(self, handler)
        c = fake.client()
        res = c.v1_create({"type": "alipay", "out_trade_no": "T1", "notify_url": "https://shop.example.com/notify", "name": "测试", "money": "1.00", "clientip": "192.0.2.10"})
        self.assertEqual(res["qrcode"], "https://qr.example.com/abc")
        self.assertEqual(fake.seen[0]["params"]["sign_type"], "MD5")
        self.assertEqual(c.v1_query_order({"out_trade_no": "T1"})["status"], 1)
        self.assertEqual(c.v1_refund({"out_trade_no": "T1", "money": "1.00"})["code"], 0)
        c.v1_merchant_info()
        c.v1_orders({"limit": 10, "page": 2})
        c.v1_settlements()
        self.assertEqual([s["query"]["act"] for s in fake.seen[1:]], ["order", "refund", "query", "orders", "settle"])

    def test_api_error_and_response_error(self):
        mode = ["biz"]

        def handler(path, params, raw):
            if mode[0] == "limited":
                return {"status": 429, "headers": {"Retry-After": "60"}, "json": {"code": -1, "msg": "请求过于频繁，请稍后再试"}}
            if mode[0] == "html":
                return {"status": 502, "body": "<html>Bad Gateway</html>"}
            return {"json": {"code": -3, "msg": "商户密钥错误"}}

        fake = FakePlatform(self, handler)
        c = fake.client()
        with self.assertRaises(goepay.ApiError) as ctx:
            c.v1_merchant_info()
        e = ctx.exception
        self.assertEqual((e.code, e.msg, e.http_status, e.retry_after), (-3, "商户密钥错误", 200, None))
        mode[0] = "limited"
        with self.assertRaises(goepay.ApiError) as ctx:
            c.v1_create({"money": "1.00"})
        e = ctx.exception
        self.assertEqual((e.code, e.http_status, e.retry_after), (-1, 429, 60))
        mode[0] = "html"
        with self.assertRaises(goepay.ResponseError) as ctx:
            c.v1_merchant_info()
        self.assertEqual(ctx.exception.http_status, 502)

    def test_submit_params_and_url(self):
        c = goepay.Client(BASE, 1000, key=MD5_KEY)
        order = {"type": "alipay", "out_trade_no": "T1", "notify_url": "https://shop.example.com/notify", "return_url": "https://shop.example.com/return", "name": "测试 A+B", "money": "1.00"}
        p = c.v1_submit_params(order)
        self.assertEqual(p["sign"], goepay.md5_sign(dict(order, pid="1000"), MD5_KEY))
        self.assertNotIn("sign", order, "不应修改调用方传入的参数表")
        self.assertEqual(c.v1_submit_endpoint, "https://pay.example.com/submit.php")
        url = urlsplit(c.v1_submit_url(order))
        self.assertEqual(url.path, "/submit.php")
        self.assertTrue(goepay.md5_verify(goepay.params_from_query(url.query), MD5_KEY))

    def test_param_and_config_errors(self):
        c = goepay.Client(BASE, 1000, key=MD5_KEY)
        for money in (1, 1.5, "1.234", "-1", "1e2", " 1.00", "", "1.", "１.00", "1.00\n"):
            with self.assertRaises(goepay.GoePayError, msg=repr(money)):
                c.v1_submit_params({"money": money})
        for money in ("1", "1.5", "1.50", "0.01"):
            c.v1_submit_params({"money": money})
        with self.assertRaises(goepay.GoePayError):
            c.v1_submit_params({"money": "1.00", "flag": True})
        with self.assertRaisesRegex(goepay.GoePayError, "private_key"):
            c.submit_params({"money": "1.00"})
        with self.assertRaisesRegex(goepay.GoePayError, "platform_public_key"):
            c.query({"trade_no": "1"})
        no_key = goepay.Client(BASE, 1000)
        with self.assertRaisesRegex(goepay.GoePayError, "key"):
            no_key.v1_submit_params({"money": "1.00"})
        with self.assertRaisesRegex(goepay.GoePayError, "key"):
            no_key.v1_merchant_info()
        with self.assertRaises(goepay.GoePayError):
            goepay.Client("pay.example.com", 1000)
        with self.assertRaises(goepay.GoePayError):
            goepay.Client(BASE, "abc")

    def test_timeout(self):
        sock = socket.socket()
        sock.bind(("127.0.0.1", 0))
        sock.listen(1)  # 接受连接但从不应答
        self.addCleanup(sock.close)
        c = goepay.Client("http://127.0.0.1:%d" % sock.getsockname()[1], 1000, key=MD5_KEY, timeout=0.3)
        start = time.time()
        with self.assertRaises((TimeoutError, socket.timeout, urllib.error.URLError)):
            c.v1_merchant_info()
        self.assertLess(time.time() - start, 3)

    def test_redirect_not_followed(self):
        hits = []
        target = FakePlatform(self, lambda *a: hits.append(1) or {"json": {"code": 1}})
        redir = FakePlatform(self, lambda *a: {"status": 307, "headers": {"Location": target.base_url + "/api.php"}, "body": ""})
        with self.assertRaises(goepay.ResponseError):
            redir.client().v1_merchant_info()
        self.assertEqual(hits, [])


if __name__ == "__main__":
    unittest.main()
