# GoePay 与易支付协议的兼容性说明

本文写给从易支付迁移到 GoePay 的商户与对接开发者：哪些地方完全一致、哪些地方 GoePay 有意做得不同，以及需要你检查的代码。

- 接口逐个字段的定义见 [`openapi.yaml`](openapi.yaml)；平台站点的 `/doc` 也有同样内容的开发文档。
- 平台侧的数据迁移（导入器、密钥对、上游回调地址）见 [`migration-from-epay.md`](migration-from-epay.md)。
- 文中「易支付」指公开发行版易支付的行为及其公开的接口文档。各分支、各版本之间可能有出入；对易支付一侧没有逐一核实的地方，文中写明「未验证」。
- GoePay 一侧的每一条都对照过网关源码与测试，并在本地自测环境里实际调用确认过（下文标注了依据）。

## 结论

绝大多数商户**不需要改代码**：接口地址、参数名、签名算法、返回字段、成功码与错误码的形状都与易支付一致。
下面「有意不同」一节列出的情况，只有用到相应写法的商户才需要调整，迁移前请逐条自查（文末有清单）。

## 1. 保持一致的部分

| 项目 | 说明 |
| --- | --- |
| 接口地址 | V1：`/submit.php`、`/mapi.php`、`/api.php?act=query\|settle\|order\|orders\|refund`；V2：`/api/pay/submit\|create\|query\|refund\|refundquery\|close`、`/api/merchant/info\|orders`、`/api/transfer/submit\|query\|balance` |
| 签名 | 去掉 `sign`、`sign_type` 和空值，按参数名 ASCII 升序，`k=v` 用 `&` 连接、值不做 URL 编码；MD5 为 `md5(串 + 商户密钥)` 小写；RSA 为 SHA256withRSA + Base64，请求用商户私钥，响应与通知用平台私钥 |
| 成功码 | V1 成功 `code=1`（`/api.php?act=refund` 成功为 `0`）；V2 成功 `code=0`，成功响应带 `timestamp`、`sign_type`、`sign` |
| 错误形状 | `{"code": 负数, "msg": "中文提示"}`，HTTP 状态码 200（限速除外，见 2.4）。`-1` 业务失败、`-3` 签名错误、`-4` 未传参数 / `No Route`、`-5` `No Act!` |
| 参数校验文案 | 必填项与格式错误的提示沿用易支付的写法，如「订单号(out_trade_no)不能为空」「金额不合法」 |
| 商户订单号 | 只能由字母、数字和 `. _ - \|` 组成；同一商户重复提交：未支付且参数一致返回原订单，已支付拒绝，参数有变化拒绝 |
| 商品名称 | 超过 127 字节自动截断（GoePay 不会截断半个汉字） |
| 页面跳转支付 | 不传 `type` 进入收银台；完全没有 `pid` 时输出「你还未配置支付接口商户！」 |
| `/mapi.php` 返回 | `payurl`、`qrcode`、`urlscheme` 三者只返回一个；`device=jump` 只返回 `payurl` |
| `/api.php` | `pid` + 商户密钥直接鉴权；`act=query` 字段为 `orders` / `orders_today` / `orders_lastday`（与易支付程序的实际输出一致）；没有结算记录时 `act=settle` 返回 `code=-1` |
| 只收 POST 的接口 | 用 GET 访问 V2 接口返回 `{"code":-4,"msg":"未传入任何参数"}`；`/api/*` 下不存在的路径返回 `{"code":-4,"msg":"No Route"}` |
| 支付结果通知 | GET 请求商户的 `notify_url`，参数拼在地址后；V1 字段为 `pid, trade_no, out_trade_no, type, name, money, trade_status, param, sign, sign_type`，V2 另有 `api_trade_no, buyer, addtime, endtime, timestamp`；`trade_status` 固定为 `TRADE_SUCCESS`（订单之后被退款也一样，见 2.19） |
| 商户直清通道的手续费 | 订单走「商户直清」通道（货款直接进商户自己的收款账户，平台从商户余额扣手续费）时，商户余额不足以支付这笔订单的手续费就拒绝下单：`{"code":-1,"msg":"当前商户余额不足，无法完成支付，请商户登录用户中心充值余额"}`（判定规则与文案同易支付）。下单接口与收银台选择支付方式时都会检查 |
| 通知重试 | 立即、1 分钟、9 分钟、40 分钟、1 小时，共 5 次（平台可调低次数）；之后可在后台或商户中心手动重发 |
| 同步跳转 | 买家付款后带着与异步通知相同的参数跳回 `return_url` |

## 2. 有意不同之处

每条按「易支付 → GoePay → 你需要做什么」说明。

### 2.1 通知里的 `money` 固定两位小数

- **易支付**：通知里的 `money` 是订单表里存的金额。
- **GoePay**：`money` 一律格式化为两位小数。下单时传 `money=5`，通知里是 `money=5.00`；传 `1.5`，通知里是 `1.50`。
- **你需要做什么**：如果核对金额时拿通知里的字符串和自己下单时传的字符串直接比较，请下单时就传两位小数（`"5.00"`），或者比较前把两边都规整成两位小数。不要转成浮点数比较。
- 依据：`internal/service/trade/notify.go`（`NotifyParams`）；本地自测实际收到的通知。

### 2.2 V1 / V2 通知的字段不同，空值字段不发送

- **GoePay**：通知用哪一套字段和签名，取决于**下单请求用的签名算法**，而不是调用的接口路径：MD5 签名的请求 → V1 通知（MD5，商户密钥）；RSA 签名的请求 → V2 通知（RSA，平台私钥）。
  V2 通知比 V1 多出 `api_trade_no`、`buyer`、`addtime`、`endtime`、`timestamp`；其中 `api_trade_no`、`buyer`、`param` 为空时不出现在通知里。
- 与易支付文档对 V2 通知的字段描述一致；这里单独列出，是因为在 V1 / V2 之间切换签名方式的商户最容易在这里出错。
- **你需要做什么**：验签时把收到的**全部**参数交给签名函数，不要按固定的字段白名单取值——平台今后可能增加字段。
  另外，`notify_url` 不要自带查询参数（`?a=b`）：这些参数不在签名范围内，带着它们验签会失败；需要透传数据请用 `param`。这一点两边相同。
  （查询参数恰好与接口参数同名时，下单请求本身会被拒绝，见 2.15。）
- 依据：`internal/service/trade/notify.go`；网关测试 `TestVerifyErrors`（V1 接口用 RSA 签名时订单回调走 V2，反之亦然）。

### 2.3 金额最多两位小数，多了直接拒绝

- **易支付**：只检查金额是正数且由数字和小数点组成，`1.001` 这样的金额可以下单，入库时被舍入。
- **GoePay**：下单、退款、代付的金额超过两位小数一律拒绝，返回 `{"code":-1,"msg":"金额不合法"}`（退款为「金额输入错误」，代付为「转账金额输入不规范」）。`1`、`1.5`、`1.50` 都可以。
- **你需要做什么**：确认传给平台的金额不会出现三位及以上小数（常见于按折扣计算后没有取整）。
- 依据：`internal/money`（`Parse`）、`internal/api/gateway/v1.go`（`parseOrderParams`）；本地自测 `/mapi.php` 与 `/api/pay/create` 传 `1.001` 均返回「金额不合法」。

### 2.4 限速：验签失败过多的来源返回 HTTP 429

- **易支付**：商户接口没有这一层限速（未验证所有版本）。
- **GoePay**（「来源」指 IPv4 地址或 IPv6 的 /64 网段）：
  - **验签失败按来源计数**：同一来源每分钟没有通过验签的请求（签名错误、商户不存在、缺参数、时间戳超出范围等）超过上限
    （后台「风控设置」`api_fail_limit_ip_per_minute`，默认 120）后，该来源本分钟内的请求一律返回 HTTP **429**，响应头带 `Retry-After`（秒），
    JSON 接口的响应体是 `{"code":-1,"msg":"请求过于频繁，请稍后再试"}`；页面跳转接口返回同样提示的 HTML 页。
    验签通过的请求不计数，正常业务量再大也不会因此被挡。`/api.php`（明文密钥接口）单独统计商户 ID / 密钥错误（`api_key_limit_ip_per_minute`，默认 120）。
  - 按商户超限（验签通过之后才计数，伪造请求不会占用你的额度；`api_limit_pid_per_minute`，默认 3000）：HTTP 200，`code=-1`，提示同上。
  - 验签前按来源的总量限速（`api_limit_ip_per_minute`）默认关闭（0）：它会把合法请求也计入，容易误伤共用出口 IP 的商户；平台确有需要时可以打开。
  - 上游支付机构的回调（`/pay/notify/...`、进件回调）同样只对**验签失败或订单不存在**的请求按来源计数（`notify_limit_ip_per_minute`，默认 120），
    超限返回 HTTP 429、响应体 `fail`，上游会按自己的重试策略再次通知；真实回调不计数，不会因为量大被挡。
  - 上限在平台后台配置，0 表示不限。
- **你需要做什么**：HTTP 客户端遇到 429 时不要当成「响应解析失败」，按 `Retry-After` 稍后重试；签名一直出错时先修正签名，否则同一出口 IP 上的其它请求也会被暂时拒绝。官方 SDK 已把 429 作为接口错误抛出，并带上 `Retry-After` 的秒数。
- 依据：`internal/api/gateway/gateway.go`（`failGuard`、`limitIP`、`allowPID`）；网关测试 `TestRateLimit`、`TestAPIFailGuard`、`TestUpstreamNotifyOnlyFailuresCounted`。

### 2.5 通知成功的判定

- **易支付**：商户的响应体里**包含** `success`、`SUCCESS` 或 `Success` 之一就算成功（区分这三种写法，不看 HTTP 状态码）。
- **GoePay**：默认与易支付**相同**：响应体包含 `success`、`SUCCESS` 或 `Success` 即成功，不看 HTTP 状态码。`success`、` SUCCESS\n`、`success<br>`、`{"result":"success"}`、`<p>SUCCESS</p>` 都算成功；`ok`、`fail`、`sUcCeSs` 这类大小写混写不算，会进入重试。
  注意这也意味着 `unsuccess`、错误页里恰好出现的 `success` 字样同样会被当作成功（与易支付一致）。
  平台可在后台「系统设置 → 订单与回调 → 回调成功判定」（`notify_success_match`）改为**严格模式**：响应体去掉 UTF-8 BOM 与首尾空白后以 `success` 开头（不区分大小写）才算成功，`unsuccess`、HTML / JSON 里夹带的 `success` 不算。
- **你需要做什么**：通知处理成功后直接输出 `success`。这样两种判定方式下都能被正确识别；处理失败时不要输出任何含 `success` 字样的内容。
- 依据：`internal/worker/jobs_trade.go`（`isSuccessAck`）；worker 测试 `TestIsSuccessAck`、`TestNotifyHostCircuitBreaker`。

### 2.6 同一个 `out_refund_no` 换了金额会被拒绝

- **易支付**：`out_refund_no` 已存在时直接返回那笔已有退款（`code=0`），不管这次请求的金额是多少；单号长度不超过 5 个字符时不做去重。
- **GoePay**：`out_refund_no` 是严格的幂等键：
  - 同一单号、同一订单、同一金额：返回已有的那笔退款（`code=0`），不会重复退款；
  - 同一单号但金额不同：`{"code":-1,"msg":"商户退款单号已存在，但退款金额与本次请求不一致"}`；
  - 同一单号用在另一笔订单上：`code=-1`「商户退款单号已被其它订单使用」；
  - 同一单号重试一笔**已失败**的退款：`code=-1`，提示更换单号；
  - 任何长度的单号都参与去重。
- **你需要做什么**：每一笔新的退款用新的 `out_refund_no`；只在「同一笔退款的重试」时复用旧单号。
- 依据：`internal/service/trade/refund.go`（`existingRefund`）、`internal/api/gateway/v2.go`（`v2Refund`）；本地自测四种 SDK 均实测到换金额被拒。

### 2.7 POST 带了请求体时只取请求体

- **易支付**：页面跳转支付优先读取地址里的参数（查询串里有 `pid` 时只看查询串），否则读表单。
- **GoePay**：POST 请求带了请求体参数时**只取请求体**，地址里的参数被忽略；请求体为空时才取地址里的参数。两者不合并，因为签名覆盖的是「一次请求里的那一组参数」。例外：`/api.php` 会把请求体里没有的参数（通常是 `act`）从地址里补进来。
- **你需要做什么**：不要把一部分参数放在提交地址上、另一部分放在表单里。最常见的写法——表单 `action` 指向 `/submit.php`、所有参数都是隐藏字段——不受影响。
- 依据：`internal/api/gateway/gateway.go`（`readParams`）；本地自测请求体与查询串给出不同的 `out_trade_no` 时，网关按请求体查单。

### 2.8 `channel_id`、`cert_no` 等扩展参数被忽略

- **易支付**：`channel_id`（指定子通道）、`merchant_id`（进件商户）、`cert_no` / `cert_name` / `min_age`（限制买家实名或年龄，仅部分支付宝接口）会影响选路或传给上游。
- **GoePay**：商户接口不读取这些参数，传了也不报错，订单按商户组规则正常选路；实名、年龄限制不会生效。
- **你需要做什么**：依赖「指定通道」的商户，请让平台在后台用商户组规则（指定通道 / 轮询组）实现；依赖买家实名或年龄限制的业务，迁移前请与平台确认替代方案。
- 依据：`internal/api/gateway/v1.go`（`parseOrderParams` 只读取协议列出的字段）；本地自测带 `channel_id=999` 下单，订单实际走了规则选出的通道。

### 2.9 通知地址不能指向内网

- **GoePay**：投递通知前检查目标地址解析出的 IP，回环、内网、链路本地和保留地址一律拒绝（直接放弃，不重试），也不会跟随重定向到这类地址。只允许 `http` / `https`。第一次投递默认超时 3 秒、重试默认 10 秒（平台可调），只读取响应体前 4 KB，请求头 `User-Agent: GoePay-Notify/1.0`。
  同一个回调主机连续无响应、超时或返回 5xx 时会被短暂熔断（默认连续 5 次后暂停 30 秒，再失败则逐次加倍，最长 10 分钟）：熔断期间发往该主机的通知不发请求、**不计入重试次数**，熔断结束后自动继续。单个商户同时在途的通知数也有上限，一个商户的地址很慢不会拖慢其他商户的通知。
- **易支付**：没有这类限制（未验证所有版本）。
- **你需要做什么**：`notify_url` 必须是平台能从公网访问的地址，并在 3 秒内应答（耗时的业务处理放到应答之后异步进行；超时的那次会按重试间隔再通知）。确实部署在同一内网的私有化场景，由平台管理员评估后开启 `GOEPAY_ALLOW_PRIVATE_NOTIFY`（仅建议开发测试使用）。
- 依据：`internal/worker/jobs_trade.go`、`internal/httpx`（`SafeClient`）。

### 2.10 退款查询的 `status`

- **易支付文档**：`status` 为 0 表示失败，1 表示成功。
- **GoePay**：`status=1` 成功；**处理中和失败都是 0**，用 `msg` 区分（「退款处理中」/「退款失败：原因」）。退款接口本身在上游仍处理中时也返回 `code=0`，`msg` 为「退款已受理，正在处理中……」。
  上游返回「退款异常」（如微信支付的 `ABNORMAL` / `CHANGE`）或通道无法确认结果时，平台把退款转为人工处理，对外（V1 / V2 的退款与退款查询）同样显示为处理中，平台人工核对后再变为成功或失败。
- **你需要做什么**：`status=0` 时不要立即判定失败，看 `msg`，或稍后再查。
- 依据：`internal/api/gateway/v2.go`（`v2RefundQuery`）。

### 2.11 V1 退款（`/api.php?act=refund`）上游处理中也返回成功码

- **GoePay**：V1 退款没有商户退款单号，无法安全重试；为了避免商户把「处理中」当成失败而重复提交造成多退，上游仍在处理时同样返回 `code=0`，`msg` 为「退款已受理，正在处理中，退款金额¥…」，最终结果由平台的查询任务收敛。该接口必须用 POST。
- **你需要做什么**：需要确切的退款结果与幂等保护，请改用 V2 的 `/api/pay/refund` + `out_refund_no`，再用 `/api/pay/refundquery` 查询。

### 2.12 V2 接口的时间戳与防重放

- **易支付**：V2 只校验 `timestamp` 在时间窗内，同一份已签名的请求在时间窗内可以被原样重放（未验证所有版本）。
- **GoePay**：
  - **V2 接口（`/api/...`）的全部请求都必须带 `timestamp`**，不论签名类型（`sign_type=MD5` 也一样），与服务器时间相差不超过 300 秒；
    缺少返回 `{"code":-3,"msg":"时间戳(timestamp)字段不能为空"}`，超出范围返回 `code=-3`「时间戳(timestamp)超出允许范围」。
  - 下单 `/api/pay/create`、关单 `/api/pay/close`、退款 `/api/pay/refund`、代付提交 `/api/transfer/submit` 这四个写接口，同一份签名在 660 秒内
    （覆盖整个 ±300 秒时间窗）**只执行一次**：同一签名再次到达时不再执行业务，而是原样返回第一次的响应（响应头带 `X-GoePay-Replayed: 1`）。
    第一次仍在处理中时返回 `{"code":-1,"msg":"请求正在处理中，请稍后重试"}`；第一次因平台内部错误（系统繁忙）失败时不缓存，可以重试。
    同一签名被用在另一个接口上返回 `code=-3`「签名已被使用（重复的请求），请更新 timestamp 后重新签名」。查询类接口不受影响。
    「同一份签名」按**签名覆盖的内容**（商户号 + 待签名串）识别，而不是按 `sign` 字段的原文：把 MD5 签名改成大写、
    给 RSA 签名的 Base64 加上换行或空白、换一种 `sign_type` 的写法，得到的仍是同一次请求。
  - V2 退款 `/api/pay/refund` **必须带 `out_refund_no`**，V2 代付 `/api/transfer/submit` **必须带 `out_biz_no`**（缺少返回 `code=-1`
    「商户退款单号(out_refund_no)不能为空」/「商户代付单号(out_biz_no)不能为空」）：签名缓存过期后的重试由这两个幂等键保证不会重复退款 / 付款。
- **你需要做什么**：V2 请求一律带上当前的 `timestamp`；退款、代付带上商户单号。网络超时后可以直接原样重发同一份已签名的请求（在时间窗内会拿到首次的结果），
  也可以重新签名后用同一个商户单号重试。官方 SDK 每次调用都会带 `timestamp` 并重新签名。
- 依据：`internal/api/gateway/verify.go`（`verify`、`onceBegin`、`onceFinish`）、`internal/api/gateway/v2.go`（`v2Refund`、`v2TransferSubmit`）；
  网关测试 `TestV2WriteReplayReturnsFirstResponse`、`TestV2ReplayIgnoresSignatureEncoding`、`TestV2RequiresTimestampForMD5`、`TestV2RefundAndTransferRequireMerchantNo`。

### 2.12.1 V1 接口的已知风险（保持易支付兼容，未收紧）

V1 接口（`/mapi.php`、`/submit.php`、`/api.php`）为了与易支付商户代码保持兼容，行为没有改变：

- 使用 MD5 签名时**不要求 `timestamp`**，也没有签名防重放：截获的一份已签名请求可以被重复提交。下单有商户订单号去重，影响有限；
  `/api.php?act=refund` 没有商户退款单号，重放可能造成重复退款请求（金额受订单可退余额限制）。
- `/api.php` 的查询 / 退款以明文密钥鉴权，密钥会随每次请求传输。
- V1 通知（MD5）的待签名串不转义，存在参数被重新切分的歧义，见 2.15。
- **建议**：新接入或能改代码的商户尽量改用 V2 接口与 RSA 签名，退款使用 `/api/pay/refund` + `out_refund_no`；只用 V1 的商户务必全程 HTTPS，
  并在不需要时关闭商户的「API 退款」开关。平台可把商户设置为「仅 RSA」，此时 MD5 与 `/api.php` 一律拒绝。

### 2.13 对接上游易支付通道（epay 插件）的要求

这一节针对平台把**另一家易支付**接为上游通道的情形，与商户接入无关：

- **接口地址必须是 https**：通道参数 `apiurl` 只接受 `https://`（仅在非生产环境 `GOEPAY_ENV` 不是 `prod` 时允许 `http://`），否则下单、查单、退款都报「接口地址必须使用 https://」。易支付 V1 的 MD5 签名不覆盖传输层，明文 http 可被篡改与重放。
- **商品名里的 `&`、`=` 会被替换为空格**后再提交上游：V1 签名串不做转义，这两个字符会让签名串被重新切分（参数拼接攻击）。
- **上游异步通知中任何参数值含 `&`、参数名含 `&` 或 `=` 时一律拒绝**（不入账，按验签失败处理）。
- **主动查单不再只看状态**：上游查单响应缺少金额、金额与订单金额不一致、或订单号不一致时不入账（报错，等待上游通知或人工处理）。
- 依据：`internal/channel/epay`（`loadConfig`、`sanitizeValue`、`parse`、`query.go`）；测试 `TestNotifyRejectsResplitSignature`、`TestSubmitSanitizesName`、`TestAPIURLRequiresHTTPS`。

### 2.14 V2 的退款与代付接口只接受 RSA 签名

- **易支付**：V2 接口同时接受 MD5 与 RSA 签名（`sign_type` 缺省按 MD5），退款、代付也不例外；只有个别接口强制 RSA（返回「该接口只能使用RSA签名类型」）。
- **GoePay**：`/api/pay/refund`、`/api/transfer/submit`、`/api/transfer/query`、`/api/transfer/balance` 这四个资金接口**默认只接受 RSA 签名**，
  用 `sign_type=MD5` 调用返回 `{"code":-3,"msg":"该接口只能使用RSA签名类型"}`。其它 V2 接口（下单、查询、关单、商户信息、订单列表）照旧接受 MD5。
  原因：MD5 密钥是一个到处配置的对称密钥——V1 下单、通知验签、`/api.php` 明文鉴权用的都是它，常被写进建站程序、插件和发卡系统的配置里；
  只凭它就能把商户余额代付出去或发起退款，泄露的代价过大。RSA 私钥只留在商户自己的服务器上，平台只保存公钥。
- 平台确有只会 MD5 的存量对接时，超级管理员可以在后台「风控设置」打开「V2 退款 / 代付接口允许 MD5 签名」（`api_v2_funds_allow_md5`，默认关闭），恢复易支付的行为。
  V1 的 `/api.php?act=refund`（明文密钥）不受这个开关影响，由商户的「API 退款」开关与「仅 RSA」设置控制（见 2.12.1）。
- **你需要做什么**：调用 V2 退款 / 代付接口的商户，在商户中心「API 接入」里登记 RSA 公钥，改用 RSA 签名（官方 SDK 的 V2 客户端默认就是 RSA）。
- 依据：`internal/api/gateway/verify.go`（`verify` 的 `forceRSA`、`fundsForceRSA`）、`internal/api/gateway/gateway.go`（路由）；网关测试 `TestV2FundsEndpointsRequireRSA`。
  易支付一侧依据公开发行版的 `ApiHelper::api_verify`（`$forceRsa` 分支）。

### 2.15 下单参数的值里不能出现「&参数名=」；V1 通知签名的局限

- **背景**：待签名串是把参数按名排序后以 `k=v` 用 `&` 连接，**值不做任何转义**。于是「某个值里带着 `&out_trade_no=A`」与「多出一个 `out_trade_no=A` 参数」
  得到的是同一个串、同一个签名。买家只要能影响下单请求里某一个参与签名的值（商品名、`param`，或浏览器里能看到的 `/submit.php` 地址），
  就可以在不知道密钥的情况下把参数重新切分成另一组——例如换掉 `out_trade_no` 或 `notify_url`——而签名照样通过。这是协议本身的性质，易支付同样存在。
- **GoePay**：所有验签的接口（下单、查询、退款、关单、代付等）拒绝以下请求，返回 `code=-1`（页面跳转接口为提示页）：
  - 任何参数的**值**里出现 `&<接口参数名>=`（如 `&out_trade_no=`、`&money=`、`&notify_url=`、`&param=`、`&trade_status=`）：
    「参数(name)的值中含有「&out_trade_no=」，与接口参数同名会造成签名歧义，请去掉或更换该字段名」；
  - 任何参数**名**里带 `&` 或 `=`：「参数名不能包含 & 或 =」。

  名单是下单请求与支付结果通知里参与签名的参数名：`pid, type, out_trade_no, notify_url, return_url, name, money, param, clientip, device, timestamp, method, auth_code, sub_openid, sub_appid, is_applet, fee_mode, trade_no, trade_status, api_trade_no, buyer, addtime, endtime`，以及退款与代付的单号 `out_refund_no, refund_no, out_biz_no, biz_no`。
  普通的 `&`、`=` 不受影响：`name=A&B 套餐`、`param=uid=1&sku=2`、`return_url=https://shop.example/back?a=b&c=d` 都可以；
  `sign`、`sign_type` 不参与签名，回调地址里自带 `&sign=` 也不受影响。只有查询参数恰好与接口参数同名（如回调地址里的 `&type=1`、`&name=x`）才会被拒绝。
- **下单签名不能用于其它接口**：签名不包含接口路径，买家在浏览器里能看到页面跳转支付的签名。因此下单以外的 V2 接口拒绝带 `notify_url` 或 `return_url` 的请求：
  「该接口不接受下单参数(notify_url / return_url)」。`out_refund_no` 的字符集与 `out_trade_no` 相同（字母、数字与 `. _ - |`，最长 64），其它写法返回「格式不正确」。
- **这项检查的边界**：它保证订单号、金额、回调地址等接口参数不能被换成「串里另一处」的内容。值仍可能在原位置被截短或加长——
  例如商户签名的 `notify_url=https://shop.example/n?a=1&o=2` 可以被改写成 `notify_url=https://shop.example/n?a=1` 外加一个平台不读取的参数 `o=2`
  （要求 `o` 不是接口参数，且按参数名排序恰好落在 `notify_url` 与下一个参数之间）。这只是在相邻字段之间挪动商户自己签过的文本，
  换不出新的订单号、金额或地址；要彻底消除只能拒绝一切未知参数，会破坏与易支付商户代码的兼容。
- **仍然存在的局限（V1 通知）**：平台发给商户的 V1 通知（MD5）用同样的规则签名。经过上面的检查，由 GoePay 受理的订单其 `name`、`param` 里不会再有
  `&<通知字段名>=`，一条真实通知无法被重新切分成另一笔订单的通知；但规则本身没有变——只按字段白名单取值、或者自己再拼接参数验签的商户代码仍可能被绕过，
  协议也无法阻止值里的其它 `&`。V2 通知（RSA）带 `timestamp`、由平台私钥签名，但待签名串的拼接规则相同。
- **你需要做什么**：
  - 透传数据（`param`）和回调地址里不要使用与接口参数同名的字段；需要结构化数据时用 JSON 或 Base64 编码后再放进 `param`；
  - 验签通过之后，**以自己系统里该 `out_trade_no` 的订单为准核对 `money`**，并确认 `pid` 是自己的商户 ID、`trade_status` 为 `TRADE_SUCCESS`，不要只信任通知里带回的字段；
  - **V2 通知必须核对 `pid`**：平台私钥由所有商户共用，发给别的商户的真实通知用同一把公钥验签也会通过。不核对时，别人可以用自己商户号下的
    同单号、同金额订单付款，再把收到的通知转发给你。0.1.2 起四种语言的 SDK 在验签方法里自动核对，旧版 SDK 与自写代码请补上；
  - 能改代码的商户改用 V2（RSA）下单：此时通知由平台私钥签名，商户密钥不参与，伪造与重放都更难；配合上一条核对金额。
- 依据：`internal/api/gateway/resplit.go`（`resplitRisk`）、`internal/api/gateway/v1.go`（`parseOrderParams`）；网关测试 `TestOrderParamsRejectResplit`
  （构造了一份签名相同、参数被重新切分的请求）。对接上游易支付通道时的同类处理见 2.13。

### 2.16 冻结中的订单不能通过商户接口退款

- **易支付**：已冻结的订单（`status=3`）也可以发起退款，此时不扣商户余额（冻结时已经扣回）。
- **GoePay**：订单被平台冻结期间，商户接口（V1 `/api.php?act=refund`、V2 `/api/pay/refund`）与商户中心发起的退款一律拒绝：
  `{"code":-1,"msg":"订单已被平台冻结，暂不能退款，请联系平台处理"}`。冻结订单的退款不扣商户余额、也不检查余额，放开给商户等于让平台垫付；
  冻结通常意味着订单有争议，是否退款由平台在管理后台决定（后台退款不受影响）。订单解冻后商户接口恢复可用。
- **你需要做什么**：退款返回这条提示时不要重试，联系平台处理。
- 依据：`internal/service/trade/refund.go`（`refundableStatus`）；测试 `TestFrozenOrderRefundRejectedOnMerchantAPI`、`TestRefundFrozenOrderIsPlatformOnly`、`TestRefundFrozenOrderByAdmin`。

### 2.17 商户发起的代付受结算开关与门禁约束

- **GoePay**：商户通过 `/api/transfer/submit` 或商户中心发起的代付，除了平台与商户的代付开关，还要求商户的**结算开关是打开的**，
  并且没有被系统门禁（平台启用「未实名 / 保证金未缴足时关闭结算与代付」时）限制——代付与结算一样是把余额转出本商户。
  结算被关闭时返回 `code=-1`「该商户的结算功能已关闭，暂不能转出资金」；门禁命中时提示完成实名认证或缴足保证金。每次发起都实时判断。
- **易支付**：代付只检查代付权限与余额（未验证所有版本）。
- **你需要做什么**：一般无需调整；代付返回上述提示时，登录商户中心查看结算状态、实名与保证金。
- 依据：`internal/service/payout/transfer.go`（`checkOutflow`）、`internal/service/growth/gate.go`（`CheckOutflow`）；测试 `TestMerchantTransferRespectsSettleGate`。

### 2.18 「商户已被封禁」在验签通过之后才提示

- **GoePay**：被封禁的商户调用接口时，只有签名（或 `/api.php` 的密钥）正确才会得到 `{"code":-1,"msg":"商户已被封禁"}`；
  签名不对时得到的是与正常商户完全相同的签名错误。封禁与否不是公开信息，不应该让任何人凭商户号探测出来。
  （「商户不存在」沿用易支付的行为，仍在验签之前返回。）
- **你需要做什么**：无。错误码与文案没有变化，只是检查顺序不同。
- 依据：`internal/api/gateway/verify.go`（`verify`、`checkKey`）；网关测试 `TestBannedMerchantNotEnumerable`。

### 2.19 已退款订单的通知仍是 `TRADE_SUCCESS`

- **两边相同**：支付结果通知与同步跳转的 `trade_status` 固定为 `TRADE_SUCCESS`，表示「这笔订单支付成功过」，不反映之后的退款。
  订单被部分或全额退款之后重发的通知（后台 / 商户中心手动重发、自动重试）内容与第一次完全一样；易支付的 `creat_callback` 同样写死 `TRADE_SUCCESS`。
- **不同之处**：易支付在订单已退款（`status=2`）后，买家再打开支付页会被带到平台的错误页而不是商户的 `return_url`；
  GoePay 仍会带着签名参数跳回 `return_url`（参数与付款当时的跳转完全相同，不包含新的信息）。
- **你需要做什么**：通知与同步跳转只用来确认「已支付」，并做好幂等（同一 `trade_no` 只发货一次）；需要订单当前状态（是否已退款、已退金额）时调用订单查询接口，
  看 `status`（2 为已退款，含部分退款）与 `refundmoney`。
- 依据：`internal/service/trade/notify.go`（`NotifyParams`）；易支付一侧依据公开发行版的 `creat_callback` 与 `getshop.php`。

## 3. GoePay 额外支持或更严格的地方（一般无需调整）

| 项目 | 说明 |
| --- | --- |
| JSON 请求体 | 除表单外，接口也接受 `Content-Type: application/json` 的 JSON 对象（数字按原文、布尔转 `1` / `0`，嵌套对象与数组忽略） |
| 签名算法与接口路径解耦 | V1 接口接受 `sign_type=RSA`（带 `timestamp`）的请求；V2 接口接受 `sign_type=MD5` 的请求（退款与代付接口除外，默认只接受 RSA，见 2.14）。商户设置为「仅 RSA」时一律拒绝 MD5，也不能使用 `/api.php` |
| MD5 签名大小写 | 请求里的 MD5 签名大小写都接受；平台发出的签名始终是小写 |
| 时间戳 | RSA 签名的请求、以及 V2 接口的全部请求（含 MD5 签名）必须带 `timestamp`，与服务器时间相差不超过 300 秒（易支付一侧未验证；见 2.12） |
| 回调地址校验 | `notify_url`、`return_url` 必须是 `http://` 或 `https://` 开头的地址，否则下单失败 |
| 商户订单号长度 | 最长 64 个字符 |
| `/api.php` 鉴权 | 密钥用常数时间比较；SDK 把密钥放在 POST 请求体里，避免出现在访问日志中 |
| 订单列表 | `/api/merchant/orders` 的 `offset`、`limit` 可省略（默认 0 / 10，`limit` 最大 50），也接受 `page`；`status` 可过滤 0–3 |
| 响应签名范围 | V2 响应只对顶层的字符串与数字字段签名；`null`、数组（如订单列表的 `data`）、对象不参与 |

## 4. 暂未支持

| 项目 | 说明 |
| --- | --- |
| `pay_type` 为 `html`、`wxplugin`、`wxapp` | 统一下单只会返回 `jump`、`qrcode`、`urlscheme`、`jsapi`、`app`、`scan`。上游返回表单（如支付宝电脑网站支付）时与易支付一样返回 `jump`，`pay_info` 是平台支付页地址 |
| 订单状态 4（预授权） | 订单状态只有 0 未支付、1 已支付、2 已退款（含部分）、3 已冻结 |
| 代付凭证接口 | `/api/transfer/proof` 不存在，返回 `No Route` |
| 买家实名 / 年龄限制 | 见 2.8 |

## 5. 迁移自查清单

- [ ] 下单金额总是不超过两位小数，最好直接传两位小数的字符串（2.1、2.3）。
- [ ] 通知处理成功后直接输出 `success`；处理失败时不要输出含 `success` 字样的内容（2.5）。
- [ ] 验签使用收到的全部参数；`notify_url` 不带自己的查询参数（2.2）。
- [ ] 每笔新退款使用新的 `out_refund_no`；退款查询 `status=0` 时看 `msg`（2.6、2.10）。
- [ ] 表单提交时参数都在请求体里，没有拆到地址上（2.7）。
- [ ] 没有依赖 `channel_id`、`cert_no`、`min_age` 等扩展参数（2.8）。
- [ ] 通知地址可以从公网访问，不是内网地址（2.9）。
- [ ] HTTP 客户端能处理 429 并按 `Retry-After` 重试（2.4）。
- [ ] V2 请求都带 `timestamp`（MD5 签名也要）；V2 退款带 `out_refund_no`、代付带 `out_biz_no`（2.12）。
- [ ] V2 退款、代付接口使用 RSA 签名，已在商户中心登记公钥（2.14）。
- [ ] `name`、`param`、回调地址里没有 `&out_trade_no=`、`&money=`、`&type=` 这类与接口参数同名的片段；验签后以自己系统里的订单核对金额（2.15）。
- [ ] 验签后核对通知里的 `pid` 等于自己的商户 ID（2.15）。
- [ ] 通知与同步跳转只用来确认「已支付」；是否已退款以订单查询为准（2.19）。

官方 SDK（仓库 `sdk/` 目录，Go / PHP / Python / Node.js）已经按上述规则实现：金额只接受两位小数以内的字符串、验签使用全部参数、通知处理示例只输出 `success`、429 作为接口错误抛出并带重试秒数。

## 6. 未验证的事项

- 易支付各分支（尤其是闭源版本）在时间戳校验、限速、通知地址限制上的具体行为没有逐一核实，上文已标注「未验证」。
- 部分易支付文档把 `act=query` 的字段写作 `order_today` / `order_lastday`；GoePay 输出的是易支付程序实际使用的 `orders_today` / `orders_lastday`。如果你的代码是照着这类文档写的，请核对字段名。
