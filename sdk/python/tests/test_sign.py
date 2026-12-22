"""签名向量测试：与 Go / PHP / Node SDK 共用 sdk/testdata/vectors.json（其中的密钥仅供测试）。"""

import json
import os
import unittest

import goepay

try:
    import cryptography  # noqa: F401

    HAS_CRYPTOGRAPHY = True
except ImportError:
    HAS_CRYPTOGRAPHY = False

needs_rsa = unittest.skipUnless(HAS_CRYPTOGRAPHY, "未安装 cryptography，跳过 RSA 用例")

with open(os.path.join(os.path.dirname(__file__), "..", "..", "testdata", "vectors.json"), encoding="utf-8") as f:
    VECTORS = json.load(f)
MD5_KEY = VECTORS["md5_key"]
MERCHANT = VECTORS["rsa"]["merchant"]
PLATFORM = VECTORS["rsa"]["platform"]
BASE = "https://pay.example.com"


class SignVectorTest(unittest.TestCase):
    def test_content_and_md5(self):
        self.assertGreaterEqual(len(VECTORS["sign_cases"]), 10)
        for c in VECTORS["sign_cases"]:
            key = c.get("md5_key") or MD5_KEY
            self.assertEqual(goepay.sign_content(c["params"]), c["content"], c["name"])
            self.assertEqual(goepay.md5_sign(c["params"], key), c["md5"], c["name"])
            self.assertTrue(goepay.md5_verify(dict(c["params"], sign=c["md5"]), key), c["name"])

    @needs_rsa
    def test_rsa(self):
        for c in VECTORS["sign_cases"]:
            self.assertEqual(goepay.rsa_sign(c["params"], MERCHANT["private_key"]), c["rsa"], c["name"])
            self.assertTrue(goepay.rsa_verify(dict(c["params"], sign=c["rsa"]), MERCHANT["public_key"]), c["name"])

    @needs_rsa
    def test_key_formats(self):
        c = VECTORS["sign_cases"][0]
        self.assertEqual(goepay.rsa_sign(c["params"], VECTORS["rsa"]["merchant_private_pem"]), c["rsa"])
        goepay.load_public_key(VECTORS["rsa"]["platform_public_pem"])
        # PKCS#1（OpenSSL 3 的 openssl pkey -outform DER 输出的格式）
        self.assertEqual(goepay.rsa_sign(c["params"], VECTORS["rsa"]["merchant_private_pkcs1"]), c["rsa"])
        goepay.load_public_key(VECTORS["rsa"]["platform_public_pkcs1"])
        b64 = PLATFORM["public_key"]
        goepay.load_public_key(" " + b64[:64] + "\n" + b64[64:] + "\r\n")
        bad = "AAAASECRETSECRETSECRET"
        for loader in (goepay.load_private_key, goepay.load_public_key):
            for text in ("", bad, "-----BEGIN PRIVATE KEY-----\n" + bad + "\n-----END PRIVATE KEY-----"):
                with self.assertRaises(goepay.GoePayError) as ctx:
                    loader(text)
                self.assertNotIn(bad, str(ctx.exception))
                self.assertIsNone(ctx.exception.__cause__)
        with self.assertRaises(goepay.GoePayError):
            goepay.load_private_key(MERCHANT["public_key"])
        with self.assertRaises(goepay.GoePayError):
            goepay.load_public_key(MERCHANT["private_key"])

    def test_scalars(self):
        params = {"pid": 1000, "status": 0, "data": [1, 2], "obj": {"a": 1}, "n": None, "b": True, "f": 1.5}
        self.assertEqual(goepay.sign_content(params), "pid=1000&status=0")

    def test_md5_rejects_tampering(self):
        c = VECTORS["sign_cases"][1]
        good = dict(c["params"], sign=c["md5"])
        self.assertFalse(goepay.md5_verify(dict(good, money="0.01"), MD5_KEY))
        self.assertFalse(goepay.md5_verify(good, MD5_KEY + "x"))
        self.assertFalse(goepay.md5_verify(good, ""))
        self.assertFalse(goepay.md5_verify(dict(good, sign=c["md5"][:31]), MD5_KEY))
        self.assertFalse(goepay.md5_verify(dict(good, sign=c["md5"].upper()), MD5_KEY))
        self.assertFalse(goepay.md5_verify(dict(good, sign="签" * 32), MD5_KEY))
        self.assertFalse(goepay.md5_verify(c["params"], MD5_KEY))

    @needs_rsa
    def test_rsa_rejects_tampering(self):
        c = VECTORS["sign_cases"][1]
        good = dict(c["params"], sign=c["rsa"])
        self.assertFalse(goepay.rsa_verify(dict(good, money="0.01"), MERCHANT["public_key"]))
        self.assertFalse(goepay.rsa_verify(dict(good, sign="not base64!"), MERCHANT["public_key"]))
        self.assertFalse(goepay.rsa_verify(good, PLATFORM["public_key"]))
        self.assertFalse(goepay.rsa_verify(c["params"], MERCHANT["public_key"]))


class NotifyVectorTest(unittest.TestCase):
    def test_md5_notify(self):
        client = goepay.Client(BASE, 1000, key=MD5_KEY)
        for c in VECTORS["notify_cases"]:
            p = goepay.params_from_query(c["query"])
            self.assertEqual(client.verify_notify(p), c["valid"] and p.get("sign_type") == "MD5", c["name"])
        self.assertFalse(client.verify_notify({}))
        self.assertFalse(client.verify_notify(None))

    @needs_rsa
    def test_notify(self):
        both = goepay.Client(BASE, 1000, key=MD5_KEY, platform_public_key=PLATFORM["public_key"])
        rsa_only = goepay.Client(BASE, 1000, platform_public_key=PLATFORM["public_key"])
        # 平台密钥由所有商户共用：发给别的商户的真实通知不能通过
        other = goepay.Client(BASE, 1001, key=MD5_KEY, platform_public_key=PLATFORM["public_key"])
        for c in VECTORS["notify_cases"]:
            self.assertFalse(other.verify_notify(goepay.params_from_query(c["query"])), c["name"])
        for c in VECTORS["notify_cases"]:
            p = goepay.params_from_query(c["query"])
            self.assertEqual(both.verify_notify(p), c["valid"], c["name"])
            # 没有配置对应密钥时一律不通过，也不抛异常
            self.assertEqual(rsa_only.verify_notify(p), c["valid"] and p.get("sign_type") == "RSA", c["name"])


class ResponseVectorTest(unittest.TestCase):
    def test_content(self):
        for c in VECTORS["response_cases"]:
            _, sign_params = goepay.parse_response(c["body"])
            self.assertEqual(goepay.sign_content(sign_params), c["content"], c["name"])

    @needs_rsa
    def test_verify(self):
        for c in VECTORS["response_cases"]:
            self.assertEqual(goepay.verify_response(c["body"], PLATFORM["public_key"]), c["valid"], c["name"])
        for body in ("not json", "[]", "null", ""):
            self.assertFalse(goepay.verify_response(body, PLATFORM["public_key"]))


if __name__ == "__main__":
    unittest.main()
