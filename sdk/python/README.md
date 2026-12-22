# GoePay Python SDK

GoePay 商户接口的 Python 客户端，兼容易支付协议的两套接口：V1（MD5 签名）与 V2（RSA-SHA256 签名）。

- 运行环境：Python 3.8 及以上
- 依赖：只用标准库。V2 接口的 RSA 签名与验签需要 [`cryptography`](https://pypi.org/project/cryptography/)（标准库没有 RSA）；只用 V1 时可以不装
- 能力：页面跳转支付、API 下单、查单、退款、退款查询、关单、商户信息、订单列表、代付（提交 / 查询 / 余额）、通知验签、V2 响应验签

## 安装

SDK 目前随 GoePay 仓库发布，从本地目录安装：

```bash
pip install /path/to/goepay/sdk/python            # 只用 V1（MD5）
pip install "/path/to/goepay/sdk/python[rsa]"     # V2：同时安装 cryptography
```

没有安装 `cryptography` 时调用 V2 相关功能会抛出 `GoePayError`，提示安装方法。

## 准备

| 配置项 | 用途 | 从哪里获得 |
| --- | --- | --- |
| `base_url` | 接口根地址，如 `https://pay.example.com/` | 平台提供 |
| `pid` | 商户 ID | 商户中心「API 密钥」页 |
| `private_key` | 商户 RSA 私钥（V2 接口） | 自己生成，公钥登记到商户中心 |
| `platform_public_key` | 平台公钥（校验 V2 响应与通知） | 商户中心「API 密钥」页 |
| `key` | 商户 MD5 密钥（V1 接口与 V1 通知） | 商户中心「API 密钥」页 |

密钥接受 Base64 编码的 DER（私钥 PKCS#8、公钥 X.509，商户中心展示的就是这种格式），也接受完整的 PEM 与 PKCS#1。
生成密钥对：

```bash
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out private.pem
openssl pkcs8 -topk8 -nocrypt -in private.pem -outform DER | base64 | tr -d '\n' > private_key.txt
openssl pkey -in private.pem -pubout -outform DER | base64 | tr -d '\n' > public_key.txt   # 登记到商户中心
```

密钥只放在服务器上（环境变量或密钥管理服务），不要写进代码仓库或日志。只用 V2 的商户不要配置 `key`：这样 MD5 签名的通知会被直接拒绝。

## 最小示例

```python
import os
import goepay

client = goepay.Client(
    "https://pay.example.com/",
    pid="1000",
    private_key=os.environ["GOEPAY_PRIVATE_KEY"],
    platform_public_key=os.environ["GOEPAY_PLATFORM_PUBLIC_KEY"],
)

# 统一下单（V2）。参数名就是协议里的字段名；金额必须是字符串
res = client.create({
    "method": "web",
    "device": "pc",
    "type": "alipay",
    "out_trade_no": "ORDER20260101120000001",
    "notify_url": "https://shop.example.com/pay/notify",
    "return_url": "https://shop.example.com/pay/return",
    "name": "VIP会员",
    "money": "1.00",
    "clientip": "203.0.113.8",
})
# pay_type 决定怎么用 pay_info：jump 跳转、qrcode 生成二维码、jsapi 交给 JS 接口……
print(res["trade_no"], res["pay_type"], res["pay_info"])

# 查单 / 退款 / 退款查询
order = client.query({"out_trade_no": "ORDER20260101120000001"})        # order["status"] == 1 已支付
client.refund({"out_trade_no": "ORDER20260101120000001", "money": "1.00", "out_refund_no": "REFUND0001"})
refund = client.refund_query({"out_refund_no": "REFUND0001"})            # refund["status"] == 1 退款成功
```

页面跳转支付（买家浏览器直接去平台收银台）：

```python
url = client.submit_url(order)      # GET 跳转到这个地址
# 或者输出一个自动提交的表单：action = client.submit_endpoint，隐藏字段 = client.submit_params(order)
```

V1（MD5）接口的方法以 `v1_` 开头，需要配置 `key`：

```python
v1 = goepay.Client("https://pay.example.com/", pid="1000", key=os.environ["GOEPAY_KEY"])
r = v1.v1_create({"type": "alipay", "out_trade_no": "ORDER2", "notify_url": "https://shop.example.com/pay/notify", "name": "VIP会员", "money": "1.00", "clientip": "203.0.113.8"})
# r 里的 payurl / qrcode / urlscheme 三者只会有一个
```

## 处理支付结果通知

平台用 GET 请求访问下单时的 `notify_url`（异步通知）；买家付完款后浏览器跳回 `return_url`（同步跳转），两者参数相同。
只有异步通知能作为发货依据。下面以标准库的 `http.server` 为例，换成 Flask / Django 时把「全部查询参数」转成 `dict` 传入即可（如 `request.args.to_dict()`）。

```python
from http.server import BaseHTTPRequestHandler
from urllib.parse import urlsplit

class NotifyHandler(BaseHTTPRequestHandler):
    def do_GET(self):
        params = goepay.params_from_query(urlsplit(self.path).query)   # 收到的全部参数
        if not client.verify_notify(params):                           # 1. 验签
            return self.reply(400, "fail")
        if params.get("trade_status") == "TRADE_SUCCESS":              # 2. 确认状态
            order = find_order(params["out_trade_no"])                 # 3. 核对订单与金额（字符串比较）
            if order is None or order.money != params["money"]:
                return self.reply(400, "fail")
            mark_paid_once(order, params["trade_no"])                  # 4. 幂等：通知可能重复到达
        self.reply(200, goepay.NOTIFY_SUCCESS)                         # 5. 原样输出 success

    def reply(self, status, body):
        self.send_response(status)
        self.end_headers()
        self.wfile.write(body.encode())
```

要点：

- `verify_notify` 按通知里的 `sign_type` 选择算法：`RSA` 用平台公钥，`MD5` 用商户密钥。没有配置对应的密钥、签名不对、`sign_type` 不认识都返回 `False`，不会抛异常。
- `verify_notify` 同时核对通知里的 `pid` 是不是你配置的商户 ID：平台公钥由所有商户共用，别的商户收到的真实通知签名同样有效。早于 0.1.2 的 SDK 没有这项检查，请升级；自己写验签代码的，请自行加上 `pid` 核对。
- 把收到的**全部**参数交给它，不要只挑文档里列出的字段——平台今后可能增加字段。
- `notify_url` / `return_url` 不要自带查询参数（`?a=b`）：平台的签名不覆盖它们，带着它们验签会失败。需要透传数据请用 `param`。
- 没有输出 `success` 时平台会重试：立即、约 1 分钟、9 分钟、40 分钟、1 小时后，共 5 次。每次等待 10 秒，请尽快应答。
- 金额以两位小数的字符串给出（`"1.00"`）。订单里的金额也请按同样的格式保存再比较（或者用 `decimal.Decimal`），不要转成 `float`。

## 错误处理

| 异常 | 含义 | 建议 |
| --- | --- | --- |
| `goepay.ApiError` | 平台明确返回失败。`code`（协议错误码）、`msg`（可展示的提示）、`http_status`、`retry_after` | 按 `msg` 修正；`http_status == 429` 时等 `retry_after` 秒再试 |
| `goepay.SignatureError` | V2 响应的平台签名不对，或时间戳偏差超过 300 秒 | 不要信任这份响应；检查平台公钥与服务器时钟 |
| `goepay.ResponseError` | 响应不是协议形状的 JSON（网关错误页等），带 `http_status` 与 `body` 片段 | 结果未知，见下 |
| `goepay.GoePayError` | 以上三者的基类；配置或参数错误（缺少密钥、金额不是字符串等）也直接抛它 | 修正代码 |
| `urllib.error.URLError` / `TimeoutError` | 网络错误与超时 | 结果未知，见下 |

```python
try:
    client.refund({"trade_no": trade_no, "money": "1.00", "out_refund_no": refund_no})
except goepay.ApiError as err:
    print("退款被拒绝：%s（code=%d）" % (err.msg, err.code))
```

**结果未知时怎么办**：超时、网络错误、`ResponseError`、`SignatureError` 都不代表请求没有生效。
下单用原来的 `out_trade_no` 重试；退款带着原来的 `out_refund_no` 重试或调用 `refund_query`；代付带着原来的 `out_biz_no` 调用 `transfer_query`。
V1 的退款（`v1_refund`）没有退款单号，不能安全重试，需要这项保护请用 V2。

常见的协议错误码：`-1` 业务失败，`-2` 上游通道失败，`-3` 签名或凭据错误，`-4` 没有传参数 / 接口不存在，`-5` `api.php` 的 `act` 不正确。
限速有两种：按 IP 超限时 HTTP 状态为 429 并带 `Retry-After`；按商户超限时 HTTP 状态仍是 200、协议码为 `-1`（提示「请求过于频繁」）。两种都稍后重试即可。
从易支付迁移时需要注意的差异（金额格式、通知应答、退款单号幂等等）见仓库里的 `docs/api-compat.md`。
请不要依赖 `msg` 的具体文字做程序判断。

## 方法一览

| V2（RSA） | V1（MD5） | 说明 |
| --- | --- | --- |
| `submit_params` / `submit_url` / `submit_endpoint` | `v1_submit_params` / `v1_submit_url` / `v1_submit_endpoint` | 页面跳转支付 |
| `create` | `v1_create` | API 下单 |
| `query` | `v1_query_order` | 查单 |
| `refund` | `v1_refund` | 退款 |
| `refund_query` | — | 退款查询 |
| `close` | — | 关单 |
| `merchant_info` | `v1_merchant_info` | 商户信息 |
| `merchant_orders` | `v1_orders` | 订单列表 |
| — | `v1_settlements` | 结算记录 |
| `transfer_submit` / `transfer_query` / `transfer_balance` | — | 代付 |
| `verify_notify` | 同左 | 通知验签（两种签名通用） |

底层函数也已导出：`sign_content`、`md5_sign`、`md5_verify`、`rsa_sign`、`rsa_verify`、`verify_response`、`params_from_query`。
各接口的字段见仓库里的 `docs/openapi.yaml`，或平台站点的 `/doc` 开发文档。

其它约定：

- 金额必须是字符串（`"1.00"`），传 `float` / `int` 会抛 `GoePayError`。SDK 不做任何金额运算。
- 其余参数可以是字符串或整数；值为 `None` 的参数不会发送。
- 请求超时默认 10 秒（`timeout`）。不跟随重定向。
- `repr(client)` 不会输出密钥。
- V1 的 `api.php` 接口用 `pid` + 密钥直接鉴权；SDK 把密钥放在 POST 请求体里，不会出现在地址中。请只在 HTTPS 下使用。

## 测试

```bash
cd sdk/python && python -m unittest discover -s tests -t .
```

签名用例读取 `sdk/testdata/vectors.json`，Go / PHP / Python / Node 四个 SDK 共用同一份向量。其中的密钥仅供测试。
没有安装 `cryptography` 时，RSA 相关的用例会被跳过（MD5 用例照常运行）。

## 运行示例

`examples/server.py` 是一个最小的商户站点（下单 + 收通知），用环境变量配置，说明见文件开头：

```bash
GOEPAY_BASE_URL=https://pay.example.com/ GOEPAY_PID=1000 \
GOEPAY_PRIVATE_KEY=... GOEPAY_PLATFORM_PUBLIC_KEY=... \
SHOP_LISTEN=127.0.0.1:8080 SHOP_PUBLIC_URL=https://shop.example.com \
python examples/server.py
```
