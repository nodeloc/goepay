# GoePay Go SDK

GoePay 商户接口的 Go 客户端，兼容易支付协议的两套接口：V1（MD5 签名）与 V2（RSA-SHA256 签名）。只依赖标准库。

- 运行环境：Go 1.21 及以上
- 能力：页面跳转支付、API 下单、查单、退款、退款查询、关单、商户信息、订单列表、代付（提交 / 查询 / 余额）、通知验签、V2 响应验签

## 安装

SDK 是一个只依赖标准库的独立 Go module（`sdk/go/go.mod`）：

```
go get github.com/nodeloc/goepay/sdk/go
```

```go
import goepay "github.com/nodeloc/goepay/sdk/go"
```

仓库为私有时需先设置 `GOPRIVATE=github.com/nodeloc/*`；也可以用 `replace github.com/nodeloc/goepay/sdk/go => /path/to/goepay/sdk/go` 指向本地目录。
SDK 的版本标签形如 `sdk/go/v0.1.0`（嵌套模块的 Go 约定）。

## 准备

| 配置项 | 用途 | 从哪里获得 |
| --- | --- | --- |
| `BaseURL` | 接口根地址，如 `https://pay.example.com/` | 平台提供 |
| `PID` | 商户 ID | 商户中心「API 密钥」页 |
| `PrivateKey` | 商户 RSA 私钥（V2 接口） | 自己生成，公钥登记到商户中心 |
| `PlatformPublicKey` | 平台公钥（校验 V2 响应与通知） | 商户中心「API 密钥」页 |
| `Key` | 商户 MD5 密钥（V1 接口与 V1 通知） | 商户中心「API 密钥」页 |

密钥接受 Base64 编码的 DER（私钥 PKCS#8、公钥 X.509，商户中心展示的就是这种格式），也接受完整的 PEM 与 PKCS#1。
生成密钥对：

```bash
openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out private.pem
openssl pkcs8 -topk8 -nocrypt -in private.pem -outform DER | base64 | tr -d '\n' > private_key.txt
openssl pkey -in private.pem -pubout -outform DER | base64 | tr -d '\n' > public_key.txt   # 登记到商户中心
```

密钥只放在服务器上（环境变量或密钥管理服务），不要写进代码仓库或日志。只用 V2 的商户不要配置 `Key`：这样 MD5 签名的通知会被直接拒绝。

## 最小示例

```go
client, err := goepay.New(goepay.Config{
	BaseURL:           "https://pay.example.com/",
	PID:               "1000",
	PrivateKey:        os.Getenv("GOEPAY_PRIVATE_KEY"),
	PlatformPublicKey: os.Getenv("GOEPAY_PLATFORM_PUBLIC_KEY"),
})
if err != nil {
	log.Fatal(err) // 配置或密钥格式错误
}

// 统一下单（V2）。参数名就是协议里的字段名；金额是字符串
res, err := client.Create(ctx, goepay.Params{
	"method":       "web",
	"device":       "pc",
	"type":         "alipay",
	"out_trade_no": "ORDER20260101120000001",
	"notify_url":   "https://shop.example.com/pay/notify",
	"return_url":   "https://shop.example.com/pay/return",
	"name":         "VIP会员",
	"money":        "1.00",
	"clientip":     "203.0.113.8",
})
if err != nil {
	return err
}
// pay_type 决定怎么用 pay_info：jump 跳转、qrcode 生成二维码、jsapi 交给 JS 接口……
fmt.Println(res.Str("trade_no"), res.Str("pay_type"), res.Str("pay_info"))

// 查单 / 退款 / 退款查询
order, err := client.Query(ctx, goepay.Params{"out_trade_no": "ORDER20260101120000001"}) // order.Str("status") == "1" 已支付
_, err = client.Refund(ctx, goepay.Params{"out_trade_no": "ORDER20260101120000001", "money": "1.00", "out_refund_no": "REFUND0001"})
refund, err := client.RefundQuery(ctx, goepay.Params{"out_refund_no": "REFUND0001"}) // refund.Str("status") == "1" 退款成功
```

返回值 `goepay.Result` 是接口返回的 JSON 对象：`Str(key)` 取文本（数字取字面量），`Int(key)` 取整数，`List(key)` 取对象数组（如订单列表的 `data`）。

页面跳转支付（买家浏览器直接去平台收银台）：

```go
target, err := client.SubmitURL(order) // GET 跳转
http.Redirect(w, r, target, http.StatusFound)
// 或者输出一个自动提交的表单：action = client.SubmitEndpoint()，隐藏字段 = client.SubmitParams(order)
```

V1（MD5）接口的方法以 `V1` 开头，需要配置 `Key`：

```go
r, err := client.V1Create(ctx, goepay.Params{"type": "alipay", "out_trade_no": "ORDER2", "notify_url": "https://shop.example.com/pay/notify", "name": "VIP会员", "money": "1.00", "clientip": "203.0.113.8"})
// r.Str("payurl") / r.Str("qrcode") / r.Str("urlscheme") 三者只会有一个
```

## 处理支付结果通知

平台用 GET 请求访问下单时的 `notify_url`（异步通知）；买家付完款后浏览器跳回 `return_url`（同步跳转），两者参数相同。
只有异步通知能作为发货依据。

```go
func notifyHandler(w http.ResponseWriter, r *http.Request) {
	params := goepay.ParamsFromValues(r.URL.Query()) // 收到的全部参数
	if !client.VerifyNotify(params) {                // 1. 验签
		http.Error(w, "fail", http.StatusBadRequest)
		return
	}
	if params["trade_status"] == "TRADE_SUCCESS" { // 2. 确认状态
		order := findOrder(params["out_trade_no"]) // 3. 核对订单与金额（字符串比较）
		if order == nil || order.Money != params["money"] {
			http.Error(w, "fail", http.StatusBadRequest)
			return
		}
		markPaidOnce(order, params["trade_no"]) // 4. 幂等：通知可能重复到达
	}
	fmt.Fprint(w, goepay.NotifySuccess) // 5. 原样输出 success
}
```

要点：

- `VerifyNotify` 按通知里的 `sign_type` 选择算法：`RSA` 用平台公钥，`MD5` 用商户密钥。没有配置对应的密钥、签名不对、`sign_type` 不认识都返回 `false`。
- `VerifyNotify` 同时核对通知里的 `pid` 是不是你配置的商户 ID：平台公钥由所有商户共用，别的商户收到的真实通知签名同样有效。早于 0.1.2 的 SDK 没有这项检查，请升级；自己写验签代码的，请自行加上 `pid` 核对。
- 把收到的**全部**参数交给它，不要只挑文档里列出的字段——平台今后可能增加字段。
- `notify_url` / `return_url` 不要自带查询参数（`?a=b`）：平台的签名不覆盖它们，带着它们验签会失败。需要透传数据请用 `param`。
- 没有输出 `success` 时平台会重试：立即、约 1 分钟、9 分钟、40 分钟、1 小时后，共 5 次。每次等待 10 秒，请尽快应答。
- 金额以两位小数的字符串给出（`"1.00"`）。订单里的金额也请按同样的格式保存再比较，不要转成浮点数。

## 错误处理

| 错误 | 含义 | 建议 |
| --- | --- | --- |
| `*goepay.APIError` | 平台明确返回失败。`Code`（协议错误码）、`Msg`（可展示的提示）、`HTTPStatus`、`RetryAfter` | 按 `Msg` 修正；`HTTPStatus == 429` 时等 `RetryAfter` 秒再试 |
| `goepay.ErrSignature` | V2 响应的平台签名不对，或时间戳偏差超过 300 秒 | 不要信任这份响应；检查平台公钥与服务器时钟 |
| `*goepay.ResponseError` | 响应不是协议形状的 JSON（网关错误页等） | 结果未知，见下 |
| `goepay.ErrConfig` / `goepay.ErrInvalidParam` | 配置或参数错误（缺少密钥、金额格式不对等），请求没有发出 | 修正代码 |
| 其它（`*url.Error`、`context.DeadlineExceeded` 等） | 超时与网络错误 | 结果未知，见下 |

```go
_, err := client.Refund(ctx, goepay.Params{"trade_no": tradeNo, "money": "1.00", "out_refund_no": refundNo})
var apiErr *goepay.APIError
switch {
case errors.As(err, &apiErr):
	log.Printf("退款被拒绝：%s（code=%d）", apiErr.Msg, apiErr.Code)
case errors.Is(err, goepay.ErrSignature):
	// 响应不可信：用原来的 out_refund_no 查询退款结果
case err != nil:
	// 网络错误或超时：同上
}
```

**结果未知时怎么办**：超时、网络错误、`ResponseError`、`ErrSignature` 都不代表请求没有生效。
下单用原来的 `out_trade_no` 重试；退款带着原来的 `out_refund_no` 重试或调用 `RefundQuery`；代付带着原来的 `out_biz_no` 调用 `TransferQuery`。
V1 的退款（`V1Refund`）没有退款单号，不能安全重试，需要这项保护请用 V2。

常见的协议错误码：`-1` 业务失败，`-2` 上游通道失败，`-3` 签名或凭据错误，`-4` 没有传参数 / 接口不存在，`-5` `api.php` 的 `act` 不正确。
限速有两种：按 IP 超限时 HTTP 状态为 429 并带 `Retry-After`；按商户超限时 HTTP 状态仍是 200、协议码为 `-1`（提示「请求过于频繁」）。两种都稍后重试即可。
从易支付迁移时需要注意的差异（金额格式、通知应答、退款单号幂等等）见仓库里的 `docs/api-compat.md`。
请不要依赖 `Msg` 的具体文字做程序判断。

## 方法一览

| V2（RSA） | V1（MD5） | 说明 |
| --- | --- | --- |
| `SubmitParams` / `SubmitURL` / `SubmitEndpoint` | `V1SubmitParams` / `V1SubmitURL` / `V1SubmitEndpoint` | 页面跳转支付 |
| `Create` | `V1Create` | API 下单 |
| `Query` | `V1QueryOrder` | 查单 |
| `Refund` | `V1Refund` | 退款 |
| `RefundQuery` | — | 退款查询 |
| `Close` | — | 关单 |
| `MerchantInfo` | `V1MerchantInfo` | 商户信息 |
| `MerchantOrders` | `V1Orders` | 订单列表 |
| — | `V1Settlements` | 结算记录 |
| `TransferSubmit` / `TransferQuery` / `TransferBalance` | — | 代付 |
| `VerifyNotify` | 同左 | 通知验签（两种签名通用） |

底层函数也已导出：`SignContent`、`MD5Sign`、`MD5Verify`、`RSASign`、`RSAVerify`、`VerifyResponse`、`ParsePrivateKey`、`ParsePublicKey`、`ParamsFromValues`。
各接口的字段见仓库里的 `docs/openapi.yaml`，或平台站点的 `/doc` 开发文档。

其它约定：

- 金额是字符串（`"1.00"`），格式不对时返回 `ErrInvalidParam`。SDK 不做任何金额运算。
- 值为空串的参数不会发送。
- 请求超时默认 10 秒（`Config.Timeout`），也可以传入自己的 `HTTPClient`。默认客户端不跟随重定向。
- `Client` 可并发使用；打印它不会输出密钥。
- V1 的 `api.php` 接口用 `pid` + 密钥直接鉴权；SDK 把密钥放在 POST 请求体里，不会出现在地址中。请只在 HTTPS 下使用。

## 测试

```bash
cd sdk/go && go test ./...
```

签名用例读取 `sdk/testdata/vectors.json`，Go / PHP / Python / Node 四个 SDK 共用同一份向量。其中的密钥仅供测试。

## 运行示例

`examples/server` 是一个最小的商户站点（下单 + 收通知），用环境变量配置，说明见 `main.go` 开头：

```bash
GOEPAY_BASE_URL=https://pay.example.com/ GOEPAY_PID=1000 \
GOEPAY_PRIVATE_KEY=... GOEPAY_PLATFORM_PUBLIC_KEY=... \
SHOP_LISTEN=127.0.0.1:8080 SHOP_PUBLIC_URL=https://shop.example.com \
go run ./examples/server
```
