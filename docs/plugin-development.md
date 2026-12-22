# 通道插件开发指南

本文面向想给 GoePay 接入新支付上游、或给现有通道补充能力的开发者。读完之后你应该能够独立写出一个通过评审的通道插件。

全文用两个例子贯穿：

- **`mock`**（`internal/channel/mock`）：仓库自带的测试通道，不连接任何上游，实现了全部可选能力，是最容易读懂的完整参照；
- **`demopay`**：本文专用的精简示例，一个用 HMAC-SHA256 签名的虚构上游，完整代码见[附录](#附录demopay-完整示例)。它不在仓库里，但附录中的代码与测试是可以原样编译、通过的。

写真实通道时，建议再对照 `alipay`（RSA 签名、表单类）和 `wxpayn`（应答头签名、JSON 类）各读一遍。

## 目录

1. [插件模型与生命周期](#1-插件模型与生命周期)
2. [目录与文件约定](#2-目录与文件约定)
3. [Info：元信息、参数表单与子产品](#3-info元信息参数表单与子产品)
4. [Submit：场景矩阵的设计](#4-submit场景矩阵的设计)
5. [Notify / Return：验签与应答](#5-notify--return验签与应答)
6. [可选能力：语义与幂等要求](#6-可选能力语义与幂等要求)
7. [三态错误约定](#7-三态错误约定)
8. [安全红线](#8-安全红线)
9. [chutil 工具一览](#9-chutil-工具一览)
10. [怎样写测试](#10-怎样写测试)
11. [提交 PR 前的检查清单](#11-提交-pr-前的检查清单)

---

## 1. 插件模型与生命周期

### 1.1 一个插件就是一个上游

`internal/channel/channel.go` 定义了全部契约。一个插件对应一个上游（支付宝官方、微信支付 APIv3、PayPal……），必须实现三个方法：

```go
type Plugin interface {
    Info() Info
    Submit(ctx context.Context, req *PayRequest) (*PayResult, error)
    Notify(ctx context.Context, req *NotifyRequest) (*NotifyResult, error)
}
```

除此之外的能力——查单、关单、退款、代付、投诉、分账——都是**可选接口**。插件实现了哪个接口就具备哪种能力，网关用类型断言探测（`channel.CapsOf`），不需要任何额外的声明或配置：

| 可选接口 | 能力 | 详见 |
| --- | --- | --- |
| `Returner` | 解析买家同步跳转回来的参数 | 5.4 |
| `Querier` | 主动查单（补单） | 6.1 |
| `Closer` | 关闭未支付订单 | 6.1 |
| `Refunder` / `RefundQuerier` / `RefundIdempotent` | 原路退款 / 查询退款 / 声明退款可安全重发 | 6.2 |
| `Transferer` | 代付、代付查询、余额 | 6.3 |
| `Complainer` | 交易投诉的拉取与处理 | 6.4 |
| `ProfitSharer` | 订单分账 | 6.5 |

### 1.2 职责边界

插件只做两件事：**与上游通信**、**验证上游的签名**。除此之外的一切都不归插件管：

- 订单状态流转、记账、给商户发回调，由 service 层完成；
- 插件不访问数据库，不读全局配置，不知道「商户」的存在；
- 同一笔通知重复到达、退款重试等幂等处理由上层保证，插件只需要如实地把幂等键送到上游。

这条边界让插件可以脱离整个系统单独测试：给它一个 `*channel.Channel` 和一个假的上游就够了。

### 1.3 生命周期

```text
进程启动
  └─ plugins.RegisterAll(deps, enableMock)        每个插件 New 一次并注册，重名会 panic
       └─ channel.Register(xxx.New(deps))

处理请求（并发）
  └─ channel.Get(通道记录里的插件名)               取到进程内唯一的那个插件实例
       └─ plugin.Submit / Notify / Refund / …      通道参数经 *channel.Channel 逐次传入
```

一个插件实例要同时服务**所有**使用它的通道和**所有**并发请求，所以：

- **插件无状态。** 通道参数（含密钥）每次从 `*channel.Channel.Config` 解析，用完即弃，不得保存在结构体字段、包级变量或任何缓存里。`demopay` 的 `loadConfig` 就是标准写法：每次调用现解析一个局部的 `config`。
- **外部依赖只有 `channel.Deps` 三样：** 出站 HTTP 一律用 `Deps.HTTP`（统一超时与代理，测试时可替换成假上游的客户端；注册时 `plugins.RegisterAll` 会用 `Deps.WithMetrics(插件名)` 给每个插件包一层，按插件记录上游耗时与错误数，见架构说明 4.9）；取当前时间用 `Deps.Now()`（测试可以固定时间）；打日志用 `Deps.Logger`。`New` 里记得调用 `deps.WithDefaults()`。
- **方法必须并发安全。** 无状态的插件天然满足。

无状态有两种被接受的例外，新增时请在包注释里写明理由：

1. **上游签发的、会自动过期的公开材料或临时凭证**，例如 `wxpayn` 缓存的微信支付平台证书、`paypal` 缓存的 OAuth access token。条件是：缓存挂在插件实例上而不是包级变量；按「接口地址 + 商户标识」分键，不同通道互不可见；有明确的有效期；并发安全；缓存的不是商户密钥。
2. **`mock` 的进程内记录**。它没有上游可以查询，只能自己记住投诉回复和分账请求，并且通过 `Replies`、`Share` 等方法把记录暴露给端到端测试做断言。

### 1.4 一笔订单会调用到哪些方法

| 时机 | 调用 | 说明 |
| --- | --- | --- |
| 商户下单 / 买家打开收银台 | `Submit` | 可能因设备变化被多次调用，必须可重入 |
| 上游异步通知 | `Notify` | 可能重复、乱序、被伪造 |
| 买家付款后跳回 | `Return`（可选） | 未实现时网关以数据库里的订单状态为准 |
| 订单迟迟未支付 | `Query`（可选） | 补单；通知丢失时靠它 |
| 订单超时 | `Close`（可选） | 防止买家在平台关单之后才付款 |
| 商户申请退款 | `Refund` → `RefundQuery` | 结果未知或处理中时反复查询 |
| 商户提现 / 代付 | `Transfer` → `TransferQuery` | 同上 |
| 订单需要分账 | `Submit`（带 `ProfitSharing`）→ `ProfitShare` → … | 见 6.5 |

---

## 2. 目录与文件约定

每个插件一个包，放在 `internal/channel/<插件名>/`，包名与 `Info().Name` 相同。文件按职责拆分，各插件保持一致，方便对照：

```text
internal/channel/demopay/
  plugin.go        插件结构体、New、编译期接口断言、Info（参数表单与子产品）
  client.go        通道参数解析（loadConfig）、签名与验签、与上游的 HTTP 往来、错误分类
  submit.go        Submit：场景矩阵
  notify.go        Notify / Return
  query.go         Query / Close
  refund.go        Refund / RefundQuery
  transfer.go      Transfer / TransferQuery / Balance
  profitshare.go   分账
  complaint.go     投诉
  helpers_test.go  测试用的假上游、测试密钥、构造通道与订单的辅助函数
  plugin_test.go   测试（文件多了可以按能力再拆）
```

没有实现的能力就不要建对应的文件。`demopay` 为了便于阅读把所有内容写在了一个文件里，真实插件请按上表拆开。

其它约定：

- **包注释**写在 `plugin.go` 顶部：上游是什么、文件组织、本通道特有的流程（例如「先确认后扣款」）、返回值约定。评审者会先读它。
- **编译期断言**列出打算实现的全部接口（见 `demopay` 的 `var _ channel.Refunder = (*Plugin)(nil)`），漏写方法会直接编译失败，而不是悄悄少一项能力。
- **注册**：在 `internal/channel/plugins/plugins.go` 的 `RegisterAll` 里加一行 `channel.Register(demopay.New(deps))`，并更新 `plugins_test.go` 里期望的插件名列表。
- **新的支付方式**：`Info().PayTypes` 里如果出现了系统里还没有的调用值（例如 `paypal`），需要在 `pay_types` 表补一行种子数据。迁移文件由维护者统一管理，请在 PR 描述里写明需要新增的调用值与显示名，不要自己改迁移。
- **依赖**：只用标准库与仓库内的 `chutil`、`money`。不引入任何第三方支付 SDK——它们通常自带全局状态、浮点金额和不可控的日志。
- **语言**：标识符用英文，注释与面向用户的文案用中文。

---

## 3. Info：元信息、参数表单与子产品

`Info()` 返回插件的静态描述，后台据此渲染「添加通道」表单，网关据此筛选可用通道。它必须是纯函数：不依赖通道参数，每次返回相同内容。

```go
func (p *Plugin) Info() channel.Info {
    return channel.Info{
        Name:     "demopay",                   // 唯一标识，等于包名；一经发布不要改，通道记录里存的是它
        Title:    "示例支付",                   // 后台展示的名称
        PayTypes: []string{"alipay", "wxpay"}, // 能承接哪些支付方式（pay_types 表的调用值）
        Inputs: []channel.Input{
            {Key: "mch_id", Label: "商户号", Type: channel.InputText, Required: true},
            {Key: "key", Label: "商户密钥", Type: channel.InputText, Required: true, Secret: true},
            {Key: "api_base", Label: "接口地址", Type: channel.InputText, Required: true,
                Note: "如 https://api.example.com"},
        },
    }
}
```

### 3.1 Inputs：通道参数

每个 `Input` 是表单里的一项，填写的值以 `Key` 为键保存进 `Channel.Config`，在插件里用 `chutil.Cfg(ch, key)` 读取（已去除首尾空白）。

| 字段 | 写法 |
| --- | --- |
| `Key` | 小写下划线，插件内唯一。发布后不要改名，否则已保存的通道读不到值 |
| `Label` | 尽量使用上游后台里的原始叫法，管理员才知道去哪里找这个值 |
| `Type` | `InputText` 单行；`InputTextarea` 多行（证书、私钥直接粘贴 PEM 文本，系统不做文件上传）；`InputSelect` / `InputRadio` 枚举 |
| `Options` / `Default` | 枚举类必须给出 `Options`，且 `Default` 必须是其中一个选项的值（空串也算，但要有对应的选项） |
| `Required` | 只影响表单校验；插件里仍然要自己检查，缺失时返回 `*channel.Error` |
| `Secret` | 密钥、私钥、Webhook 签名密钥等一律设为 `true`：后台读取时不回显原值 |

`Info` 另有几个能力声明（默认 `false`）：

| 字段 | 含义 |
| --- | --- |
| `ReportsAmount` | 插件保证每个 `PaidInfo` 都带有可核对的实付金额（`Amount` 或 `ForeignAmount`）。声明后网关把「金额为 0」当作不一致而拒绝入账，而不是跳过核对。内置的 `alipay`、`wxpay`、`wxpayn`、`epay`、`stripe`、`paypal` 都已声明；上游的支付结果总是带金额的插件都应当声明，并在金额缺失、不是正数或标价币种不是订单币种时直接返回错误（付款码支付的同步应答无法核对时返回 `ErrPayUnknown`） |
| `WebhookByChannel` | 上游只能为一个账户登记固定的 Webhook 地址（Stripe、PayPal），无法使用带订单号的 `/pay/notify/{trade_no}`。网关为每条通道提供 `/pay/notify/ch/{channel_id}`，后台通道编辑页会显示这个地址供复制。此时 `Notify` 收到的 `req.TradeNo` 为空，**必须**从验签后的报文里取出下单时写入的商户订单号（`Order.TradeNo`）填进 `NotifyResult.TradeNo`；网关再核对该订单确实属于这条通道。与订单无关的事件返回 `TradeNo` 为空、成功应答即可 |
| `GlobalTradeNo` | 上游单号（`PaidInfo.APITradeNo`）在整个上游范围内唯一，而不只是在一个账户内唯一（支付宝、微信、Stripe、PayPal）。同一个上游单号记在两笔已支付订单上时，网关拒绝对它们原路退款、转人工核实；没有声明的插件只在同一条通道、或必填的非密钥参数完全相同的通道之间比较 |
| `ShowIf` | `"另一个 Key=值"`，条件显示。被引用的字段必须定义在它**之前** |
| `Sub` | 可以由「子通道」覆盖（见 3.4）。只标注换一个收款主体需要换的参数；接口地址、网关地址一律不得标注 |
| `SubIdent` | 与 `Sub` 一起标注：这一项只是「替谁收款」的标识（子商户号、子商户 AppID、商户授权令牌），**不参与**回调验签、查单鉴权，也不改变请求发往哪里。平台代收通道下的子通道只能填写其中不改变收款方的参数（见 3.4）。拿不准时不要标——漏标只是让这一项在平台代收通道下不能由子通道填写，错标则会让子通道能够伪造平台的收款结果 |
| `SubPayee` | 与 `SubIdent` 一起标注：换掉这一项，钱会进**另一个账户**（子商户号、商户授权令牌、收款支付宝账号）。只有商户直清通道的子通道能填写。子商户 AppID 这类不影响收款方的不要标；拿不准时要标——漏标会让平台代收的订单既把钱付给商户、又给商户记余额 |
| `Note` | 写清格式、从哪里获取、留空的后果。这是管理员配置时唯一能看到的帮助 |

`alipay` 插件演示了条件显示：`sign_type` 选「密钥」时显示「支付宝公钥」，选「证书」时显示三个证书输入框。

几条经验：

- **宽松地接受输入。** 管理员粘贴的密钥可能带或不带 PEM 头尾、换行被压成一行、多了空格。`chutil.ParseRSAPrivateKey` 等函数已经处理了这些情况，请直接使用。
- **接口地址可配置。** 提供一个可留空的 `api_base`（或 `gateway_url`），用 `chutil.BaseURL(填写值, 默认值)` 取值。这既方便接沙箱，也是测试时把请求引向假上游的唯一入口。
- **地址、验签公钥的命名要让后台认得出来。** 接口地址与验签材料是通道的「信任锚」，后台对它们有额外的保护（见 [8.4](#84-来自外部的数据不能改变请求的去向)）。
  后台按参数名与标题识别它们：地址类用 `api_base`、`*_url`、`gateway*`、`*_host` 这样的 `Key`（或标题里带「地址」「网关」「域名」），
  正式 / 沙箱环境切换用 `mode`、`sandbox`、`env`；验签用的公钥、证书、Webhook 标识用带 `public_key`、`cert`、`webhook_id` 的 `Key`（或标题里带「公钥」「证书」）。
  新增插件后请在 `internal/api/admin/channel_trust_internal_test.go` 的 `TestTrustInputs` 里加一行，把识别结果钉住。
- **解析要分场景。** 验签通知只需要上游的公钥，不应该因为商户私钥填错而失败——否则一个配置失误会让已付款的订单全部掉单。`alipay` 的 `loadConfig(ch, needSign)` 就是为此设计的。

### 3.2 AppTypes：子产品

同一个上游往往有多个需要分别签约的产品（电脑网站支付、手机网站支付、当面付……）。把它们列在 `AppTypes` 里，管理员勾选已签约的产品，勾选结果进入 `Channel.AppTypes`，在 `Submit` 里用 `req.Channel.HasAppType("1")` 判断。

```go
AppTypes: []channel.Option{
    {Value: "1", Label: "电脑网站支付"},
    {Value: "2", Label: "手机网站支付"},
    {Value: "3", Label: "当面付扫码"},
},
```

`Value` 同样一经发布不要改。只有一种产品的上游（`demopay`、`paypal`、`stripe`）不需要 `AppTypes`。

### 3.3 其它字段

- `TransTypes`：实现了 `Transferer` 时填写支持的代付方式（`alipay` / `wxpay` / `bank`）。
- `NeedWxMP` / `NeedWxMini`：通道可以绑定公众号 / 小程序（用于 JSAPI 取 openid）。设置后，绑定的账号会出现在 `Channel.WxMP` / `Channel.WxMini`。
- `Note`：显示在通道表单顶部的整体说明，适合写「只能勾选已签约的产品」这类提示。

`plugins_test.go` 会自动检查所有已注册插件的 `Info`：键不重复、枚举项带选项且默认值合法、`ShowIf` 引用的是前面定义过的字段。

### 3.4 子通道与服务商模式

**子通道**是商户挂在某条平台通道下的自有参数。下单时平台把子通道里非空的 `Sub` 项叠加到通道参数上再调用插件，之后这笔订单的
查单、关单、退款、回调验签、分账都用同一份叠加后的参数——插件看到的仍然只是一个 `*channel.Channel`，不需要知道子通道的存在。

**能覆盖什么取决于通道的资金模式。** 商户直清通道的钱直接进商户自己的账户，子通道可以覆盖全部 `Sub` 项（商户号、密钥、证书）。
平台代收通道的订单记在平台余额上，回调验签与查单必须用平台自己的凭证，所以它的子通道不能覆盖凭证；
钱也必须进平台账户，所以同样不能覆盖会改变收款方的标识（`SubPayee`）。剩下能填的只有标了 `SubIdent` 而没有标 `SubPayee` 的项（如子商户 AppID）：
保存、启用、审核时出现其它键返回 400；载入时发现已有的子通道不符合规则，整条忽略并告警（不会退化成只取其中合规的项）。
规则收紧之前已经落在「改变收款方」的子通道上的订单不能再发起支付，但照常验签、查单、关单、退款。

**凭证必须成套覆盖。** 子通道只要换了任何一项凭证（标了 `Sub` 而没有标 `SubIdent` 的非枚举项，或把枚举项改成与平台不同的值），
其余标了 `Required` 且在当前 `ShowIf` 下显示的凭证都要一起填写；没有填写的选填凭证按空值处理，**不沿用平台通道的**。
否则商户可以只换掉验签公钥、自己签一份「支付成功」通知，再让平台用平台的私钥去退别人的交易。
因此插件里签名与验签必不可少的凭证都要标 `Required`，选填的凭证为空时要能明确报错或走安全的默认方式。
只填标识、完全不碰凭证的服务商模式不受影响。

`plugins_test.go` 里的 `TestSubIdentWhitelist` 列出了全部内置插件的 `SubIdent` 项，新增时需要同步更新并说明理由。

**服务商模式**是子通道最重要的用法：平台以服务商（或支付宝第三方应用）的身份替特约商户收款，资金直接进特约商户的账户。
平台通道填写服务商自己的凭据，每个商户的子通道只填「子商户标识」。各插件约定的键如下（进件完成后自动创建的子通道也使用这些键）：

| 插件 | 开关（平台通道） | 子商户键（`Sub`，一般在子通道填写） | 效果 |
| --- | --- | --- | --- |
| `wxpayn` | `sp_mode` = `1` | `sub_mchid`（必填）、`sub_appid`（可选） | 下单 / 查单 / 关单改走 `/v3/pay/partner/transactions/…`，请求体用 `sp_appid`、`sp_mchid`、`sub_mchid`、`sub_appid`；JSAPI 的 `payer` 按 openid 所属 AppID 用 `sp_openid` 或 `sub_openid`；退款、分账在请求体（查询接口在查询串）带 `sub_mchid`；回调核对 `sp_mchid` 与 `sub_mchid` |
| `wxpay` | 无，填了子商户号即启用 | `sub_mch_id`、`sub_appid`（可选） | 交易类接口的公共参数加 `sub_mch_id` / `sub_appid`，JSAPI 的 openid 属于子商户 AppID 时改用 `sub_openid`；回调核对 `sub_mch_id` |
| `alipay` | 无，填了令牌即启用 | `app_auth_token`（密钥类） | 所有业务请求的公共参数带 `app_auth_token`（参与签名） |
| `mock` | 无 | `sub_mchid`、`app_auth_token` | 原样回显在下单结果里（二维码 / 跳转地址的查询串、表单隐藏字段、JSAPI / APP 调起参数），供端到端测试确认参数送达 |

给插件加服务商模式时请遵守：

- **没填子商户键时，请求必须与原来逐字节一致。** 把路径与身份字段的差异集中到一个文件（`wxpayn/partner.go`），普通模式下每个函数都返回原来的值，
  并让原有测试不经修改地全部通过。
- **只填了子商户键、却没打开开关时拒绝**（返回 `*channel.Error`），不要静默忽略：那会让本该进子商户账户的钱进了服务商自己的账户。
  反过来，开关打开了却没有子商户号时，支付类操作同样返回 `*channel.Error`，请求不发出。
- **回调与查单要核对子商户。** 服务商的签名对它名下所有子商户都有效，所以除了服务商商户号，还要确认报文里的子商户号就是本通道（子通道）的。
- **资金归属相关的判断用子商户号。** 例如分账结果里「解冻给分账方自己」的那一行，账号是子商户号而不是服务商商户号。
- **通道级的操作保持服务商身份。** 投诉同步、商家转账、余额查询按平台通道调用，参数里没有子商户号：
  `wxpayn` 的投诉列表不限定被诉商户，回复 / 完结时先查投诉单详情取得 `complainted_mchid`；商家转账从服务商商户号出款。
- **开关本身不要标 `Sub`**，子商户键的 `ShowIf` 可以引用它。后台的子通道表单会按平台通道的取值替前端求出这类条件：
  条件成立时照常显示，不成立时该项不出现、也不允许保存（例如普通模式的 `wxpayn` 通道不能在子通道里填写子商户号）。
- 服务商模式的通道资金直接进子商户账户，这类通道**必须**设为「商户直清」：平台代收通道的子通道不能填写子商户号 / 授权令牌。

---

## 4. Submit：场景矩阵的设计

`Submit` 是插件里分支最多的方法。它要回答的问题是：**在这个设备上、用这种接口类型、凭这条通道已签约的产品，买家该怎么付钱？**

### 4.1 输入与输出

输入的三个维度：

| 维度 | 取值 | 来源 |
| --- | --- | --- |
| `req.Method` | `web`（通用网页，自动决定）、`jump`（只要跳转链接）、`jsapi`、`app`、`scan`（付款码）、`applet`；空值按 `web` 处理 | 商户调用的接口类型 |
| `req.Device` | `pc`、`mobile`、`wechat`、`alipay`、`qq` | 网关根据买家浏览器判断 |
| `req.Channel.AppTypes` | 插件自己定义的子产品 | 管理员勾选 |

输出是 `PayResult`，按 `Type` 取用不同的字段：

| `Type` | 使用的字段 | 含义 |
| --- | --- | --- |
| `ResultJump` | `URL` | 浏览器跳转到该地址 |
| `ResultHTML` | `HTML` | 一段自动提交的表单（用 `chutil.AutoSubmitForm` 生成，值会被转义） |
| `ResultQRCode` | `QRCode` | 二维码**内容**（不是图片），由前端渲染 |
| `ResultURLScheme` | `URL` | 小程序 scheme |
| `ResultJSAPI` | `Data` | 前端调起支付所需的参数，必须可以 JSON 序列化 |
| `ResultApp` | `Data` 或 `URL` | APP SDK 的调起参数 |
| `ResultScan` | `Paid` | 付款码已同步扣款成功，直接带回支付结果 |

以外币收款的插件（配置了结算货币 / 汇率）应当实现 `channel.Quoter`，并填写 `PayResult.FX`：本次下单的币种（小写）、外币金额（上游接口使用的最小货币单位整数）与汇率原文。网关在调用 `Submit` **之前**用 `Quote` 取得报价并存进订单（`ext.fx`），这样下单超时后才到的支付结果也有报价可核对；`Order.FX` 非空时 `Quote` 与 `Submit` 都必须沿用它，不能按当前汇率重算。之后：

- 通知 / 查单回报的 `PaidInfo.Currency` / `PaidInfo.ForeignAmount` 必须与它完全一致，否则拒绝入账并记风控事件——后台在下单后调整汇率不会影响已下单订单的核对。没有报价、又没有回传可核对的人民币金额时同样拒绝；
- 查单、退款经 `Order.FX` 拿到这份报价；部分退款时网关按下单比例折算好外币金额放在 `RefundRequest.ForeignAmount`（同一退款单号重试时不变，各笔累计不超过实收，累计退满时最后一笔取剩余），插件直接使用它，为 0 时（旧订单）才自行换算。

### 4.2 设计步骤

1. **先把矩阵写成注释，再写代码。** 把「Method × Device × 子产品 → 调用上游哪个接口、返回哪种 Type」写在 `Submit` 的文档注释里。`mock` 的注释是一个很好的样板：

   ```text
   scan   → scan（立即支付成功）
   jsapi  → jsapi（缺 openid 返回 ErrNeedOpenID）
   app    → app
   applet → urlscheme
   jump   → jump
   web    → 微信内：带 openid 返回 jsapi，否则二维码
            手机浏览器：jump；支付宝内：html；其余（电脑、QQ）：qrcode
   ```

2. **`web` 要有降级顺序。** 对每种设备，按「体验最好的产品优先」排出顺序，逐个检查是否签约；都不满足再考虑二维码。例如电脑上：电脑网站支付 > 扫码支付 > 把手机网站支付的入口做成二维码。
3. **当前环境拉不起支付时，用 `req.CashierURL`。** 典型情况：买家在微信里选择了支付宝。此时把 `CashierURL`（平台上「重新发起本订单支付」的页面）作为二维码内容返回，买家用目标 App 扫码后，网关会带着新的 `Device` 再次调用 `Submit`。`CashierURL` 为空表示网关不提供这个页面，那就继续降级或返回 `ErrNotSupported`。
4. **走不通就明说。** 不支持的 `Method`、没有签约对应产品，一律返回 `channel.ErrNotSupported`，不要勉强返回一个大概率付不了款的结果。

### 4.3 Submit 的错误

| 返回 | 含义 | 网关的处理 |
| --- | --- | --- |
| `channel.ErrNotSupported` | 这条通道不支持该场景 | 换通道或提示商户 |
| `channel.ErrNeedOpenID` | 需要买家的 openid（JSAPI 类） | 完成公众号 OAuth 后带着 `SubOpenID` 重新调用 |
| 包装了 `channel.ErrPayUnknown` 的错误 | 请求已到上游但结果未知（付款码支付超时 / 系统错误，查单没有结论且撤销没有成功） | 订单保持未支付，提示「支付结果未知，请稍后查询」，等待异步通知或定时查单；不能当作失败 |
| `*channel.Error` | 可以直接展示给商户或买家的业务错误（配置不完整、上游拒绝下单） | 原样展示 |
| 其它 `error` | 系统错误 | 记录日志，对外显示通用提示 |

`*channel.Error` 的文案会被外人看到，写的时候要注意两点：说人话（「应用私钥格式不正确」而不是 `x509: malformed`），并且不带任何密钥、签名串或内部地址。

### 4.4 几个容易漏掉的细节

- **可重入。** 买家刷新收银台、换设备打开，都会让同一订单再次进入 `Submit`。上游按商户订单号幂等时没有问题；上游用幂等键（`stripe`、`paypal`）时，要保证同一订单每次发出的请求体完全相同——不能包含随当前时间变化的字段。
- **订单过期时间。** 尽量把 `Order.ExpireAt` 传给上游，让上游在平台关单的同时拒绝付款。注意处理零值和已经过去的时间。
- **商品名。** 上游对长度和字符有各自的限制：按**字符**（rune）截断而不是按字节，为空时用订单号兜底。
- **`Order.TradeNo` 是发给上游的商户订单号。** 一般就是平台订单号；管理员设置了「上游订单号前缀」时是「前缀 + 平台订单号」（字母开头，总长不超过 27 个字符，只含字母和数字）。
  插件不需要关心这一点：下单、查单、关单、退款一律用 `Order.TradeNo`，通知里把上游报文中的商户订单号原样填进 `NotifyResult.TradeNo`，
  不要截取、不要假设它是纯数字或固定长度。回调地址、收银台地址由网关生成（其中是平台订单号），原样使用即可。
- **上游在下单时就分配单号的情况。** 有些上游不能按商户订单号反查（PayPal 的订单号、Stripe 的会话号）。把这个单号放进 `PayResult.APITradeNo`，网关会保存它，之后经 `Order.APITradeNo` 传回给 `Query` / `Close`。
- **需要分账的订单。** `req.ProfitSharing` 为 `true` 时，必须在下单参数里要求上游冻结资金，否则钱会直接结算给收款方，之后无法再分账。
- **付款码（`scan`）。** 上游可能返回「等待买家输入密码」「系统错误」，或者应答丢失（超时）。这些都不是失败：要轮询查单（总时长有上限，等待响应 `ctx` 取消，用 `chutil.Sleep`），查到成功即返回已支付；查到非成功的终态、或到时仍无结论，要撤销交易（微信 `/secapi/pay/reverse`、支付宝 `alipay.trade.cancel`，用 `context.WithoutCancel` 派生并加超时，按上游要求重试），避免平台判定失败之后买家才输完密码。撤销成功返回 `*channel.Error`；撤销失败返回包装了 `channel.ErrPayUnknown` 的错误。明确的业务失败（付款码无效、余额不足）直接返回，不必查单。参见 `wxpay/scanpay.go`、`alipay/scanpay.go`。

---

## 5. Notify / Return：验签与应答

异步通知是资金安全的入口：`Notify` 返回 `Paid != nil`，上层就会把订单记为已支付并给商户加款。**任何人都能向通知地址发请求**，所以这里的每一步都要按「对方是攻击者」来写。

### 5.1 处理顺序

`demopay` 的 `Notify` 展示了标准的顺序：

1. 解析通道参数。失败时返回失败应答——让上游稍后重试，给管理员留出修正配置的时间。
2. **验签。** 验签通过之前，不相信、不记录、不依据报文里的任何字段做判断。没有配置验签所需的密钥时必须拒绝，而不是跳过验签。
3. **确认通知属于本通道。** 核对报文里的商户号 / 应用 ID 与通道配置一致，防止用别的商户的合法通知冒充。
4. 判断交易状态。**验签通过但交易未成功**（等待付款、已关闭、其它事件类型）：返回成功应答、`Paid = nil`、`error = nil`。
5. 交易成功：填写 `TradeNo` 与 `Paid`，返回成功应答。

### 5.2 返回值约定

```go
type NotifyResult struct {
    TradeNo string    // 报文里的商户订单号（即下单时的 Order.TradeNo），以通知报文中的为准
    Paid    *PaidInfo // 非 nil 表示交易成功
    Ack     Ack       // 原样返回给上游的应答
}
```

- **验签失败**：返回 `error`，同时尽量返回带失败应答的 `*NotifyResult`（`Ack` 非空）。网关会把 `Ack` 回给上游并记录错误。
- **`Ack` 必须符合上游的要求**：有的上游看应答体（`success`、一段 XML、一段 JSON），有的只看状态码。应答错了，上游会一直重发，或者更糟——认为已送达而不再重发。
- **`TradeNo` 取自验签后的报文**，不要用 `req.TradeNo`（它来自回调 URL 的路径，不在签名保护范围内）。
- **`PaidInfo.Amount`** 填上游确认的实付金额（人民币），上层会与订单金额核对；上游确实不提供、或外币换算不可逆时填 0。以外币收款的插件同时填 `Currency` 与 `ForeignAmount`（上游实收的外币最小单位金额），由网关与下单时的外币报价严格核对。`PaidAt` 取上游的支付时间，没有就留零值。
- **验签失败一定要返回 `error`。** 通知入口只对「验签没通过」的请求按来源 IP 计数限流（真实回调不计数，量再大也不会被挡）：
  `Notify` 返回 `error == nil` 时，上层（`trade.HandleUpstreamNotify`、`trade.HandleChannelNotify`、进件回调）会调用 `channel.MarkVerified(ctx)` 把本次请求标为真实回调。
  插件本身不需要调用它；但如果验签失败却返回了 `error == nil`，伪造的请求就不会被计数。
  平台新增的通知入口（服务层代码）需要挂在网关的通知路由分组里（`failGuard`），并在验签通过后调用 `channel.MarkVerified(ctx)`。

### 5.3 验签要点

- **对原始字节验签。** 签名覆盖的是上游发出的原文。JSON 重新序列化、XML 重新生成、表单重新编码都可能改变字节。`req.Body` 是网关读出的原始请求体，`req.Form` 是已解析好的表单，按上游的签名规则选用。
- **常数时间比较。** HMAC 类用 `hmac.Equal`，不要用 `==` 比较签名字符串。RSA 验签用标准库的 `rsa.VerifyPKCS1v15` 等函数。
- **限制重放窗口。** 上游的签名里带时间戳时（微信支付 APIv3、Stripe），拒绝偏差过大的请求（通常 5 分钟），用 `Deps.Now()` 取当前时间以便测试。
- **加密的通知要验证关联数据。** 例如 AES-GCM 的附加数据必须参与解密，解密失败即拒绝。
- **不要因为通知去访问报文里给出的地址。** 证书地址、回调地址等字段由对方控制，按它发请求就是服务端请求伪造。
- **不相关的通知要安静地忽略。** 同一个上游账户可能有别的系统在用。不带平台订单号的、不是支付类的事件：应答成功、`Paid = nil`，不要报错（报错会让上游不停重试）。

### 5.4 Return（可选）

实现 `Returner` 可以让买家跳回时立即看到结果，而不必等异步通知。规则与 `Notify` 相同，只是不需要 `Ack`。

同步跳转的参数经过买家的浏览器，**除非上游对它签了名并且你验了签，否则不可信**。上游不签名时有两种做法：不实现 `Returner`（网关以数据库状态为准）；或者像 `paypal` 那样，只把回跳参数当作「去上游查询 / 扣款」的线索，结果完全以上游接口的应答为准。扣款这类会让钱移动的动作，执行前还要把回跳参数里的上游单号与 `req.APITradeNo`（下单时保存的上游单号，可能为空）比对，不一致就拒绝。

即使上游签了名，同步跳转参数也可能不带交易状态、可以被重放：`alipay` 的 `Return` 只验签并给出订单号、`Paid` 恒为 `nil`，网关随后主动查单一次（`trade.SyncUpstream`），以查单结果入账。

---

## 6. 可选能力：语义与幂等要求

这一节的所有资金类方法都遵循[第 7 节的三态约定](#7-三态错误约定)，请结合阅读。

### 6.1 Querier / Closer

```go
Query(ctx, ch, order) (*PaidInfo, error)   // 未支付或上游查无此单：返回 (nil, nil)
Close(ctx, ch, order) error                // 上游查无此单或已关闭：返回 nil
```

- `Query` 用于补单。「上游还没有这笔交易」是正常情况（网页支付在买家登录前往往不会创建交易），要识别出对应的错误码并返回 `(nil, nil)`，而不是报错。
- `Query` 返回的 `PaidInfo` 与 `Notify` 的含义完全相同，同样要带回金额供上层核对。
- `Close` 的目标是「此后这笔订单付不了款」。已经达到这个状态就算成功；订单已支付时返回错误。

### 6.2 Refunder / RefundQuerier

```go
Refund(ctx, req)      (*RefundResult, error)   // 以 req.RefundNo 幂等
RefundQuery(ctx, req) (*RefundResult, error)
```

- **幂等键是 `RefundNo`。** 把它作为上游的商户退款单号（或幂等请求头）原样送出。上层在结果未知时会用同一个 `RefundNo` 重试，上游必须能认出这是同一笔退款。绝不能在插件里自己生成退款单号。
- 定位原交易时，优先用上游单号 `Order.APITradeNo`，没有再用平台订单号 `Order.TradeNo`。
- `RefundResult.Status` 四选一：`StatusSuccess`（钱已退出）、`StatusProcessing`（已受理，结果待查）、`StatusFailed`（上游明确拒绝或退款失败，`Msg` 写明原因）、
  `StatusAbnormal`（上游答复「退款异常」，钱既没退出也不会自动退回，需要人工到上游处理，例如微信支付 V3 的 `ABNORMAL`、V2 的 `CHANGE`）。
  `StatusAbnormal` 不会触发补偿，退款单转为「异常待人工」并告警；**不要**把这类状态映射成 `StatusFailed`，否则平台会把钱退回商户余额，而上游之后可能仍把钱退给买家。
- **拿不准就返回处理中。** 例如支付宝重复请求时不会再次标记资金变动，此时不能判成功，返回处理中让 `RefundQuery` 去确认。
- **查不到要说清楚。** `RefundQuery` 在上游明确答复「没有这笔退款」时返回 `StatusFailed` 并置 `RefundResult.NotFound = true`（如支付宝 `TRADE_NOT_EXIST` 或查询结果里没有退款状态、微信 `REFUNDNOTEXIST` / `RESOURCE_NOT_EXISTS`、Stripe 列表里没有这笔）。
  上层对发起不满 5 分钟的「查不到」按处理中处理（上游可能尚未落单），超过后才判失败；不带 `NotFound` 的 `StatusFailed` 按上游明确失败处理。
- 上游不支持按商户退款单号查询时，可以像 `paypal` 那样用相同的幂等键重放退款请求来取得最新状态，但要在注释里讲清楚这样做的含义。
- **没有 `RefundQuery` 的插件**：结果未知的退款，上层默认**不会**再调一次 `Refund`（无法确认上游是否按 `RefundNo` 去重，重发可能重复退款），而是转为「异常待人工」。
  只有上游确实按商户退款单号幂等（同一单号重复提交不会重复出款）时，才实现可选接口 `channel.RefundIdempotent` 并返回 `true`；上层据此用同一个 `RefundNo` 重发取结果，
  重发得到 `StatusFailed` 时也不直接判失败（可能是「单号已存在」之类的拒绝），而是转人工。

```go
// RefundIdempotent 声明上游按退款单号幂等：同一 RefundNo 重复调用 Refund 不会重复退款。
func (p *Plugin) RefundIdempotent() bool { return true }
```

`demopay` 的 `Refund` 是这套规则的最小实现。

### 6.3 Transferer

```go
Transfer(ctx, req)      (*TransferResult, error)   // 以 req.BizNo 幂等
TransferQuery(ctx, req) (*TransferResult, error)
Balance(ctx, ch)        (money.Amount, error)      // 不支持时返回 ErrNotSupported
```

代付是把钱付出去，误判的代价最高。除了与退款相同的幂等要求（幂等键是 `BizNo`）之外：

- **「查无此单」不等于失败。** 请求可能还在路上，或上游的查询有延迟。`TransferQuery` 查不到时返回处理中、`NotFound` 置为 true，并在 `Msg` 里说明，由上层决定何时人工介入
  （后台作废代付单时，`NotFound` 允许管理员核实后作废，而「上游确认仍在处理」一律不允许）。
- 需要收款人确认才能到账的转账，把上游返回的确认凭据放进 `TransferResult.Package`，状态保持处理中；上层会保存它（`transfers.confirm_package`）并在代付详情里返回，到终态时清空。
- 资金类接口常要求双向 TLS：用 `chutil.ClientWithCert` 临时构造带客户端证书的客户端，用完调用返回的 `closeIdle`，不要缓存它。

### 6.4 Complainer

```go
ListComplaints(ctx, ch, since, until) ([]Complaint, error)
ReplyComplaint(ctx, ch, thirdID, content, images) error
CompleteComplaint(ctx, ch, thirdID) error
```

- `ListComplaints` 要自己处理分页和上游对查询跨度的限制（超过限制就拆成多段查询），并给翻页设上限，防止上游分页异常时死循环。
- `Complaint.Status` 归并为三态：0 待处理、1 处理中、2 已完成。遇到不认识的上游状态，归到「处理中」。
- `Complaint.TradeNo` 填上游的「商户订单号」（下单时的 `Order.TradeNo`，网关按它找回订单）；上游的原始状态、图片、交易号等放进 `Detail`。
- 回复内容的长度限制在插件里校验，超限返回 `*channel.Error`，不要悄悄截断用户写的话。

### 6.5 ProfitSharer

```go
AddReceiver(ctx, ch, receiver) error            // 重复登记视为成功
DeleteReceiver(ctx, ch, receiver) error
ProfitShare(ctx, req)       (*ProfitShareResult, error)   // 以 req.ShareNo 幂等
ProfitShareQuery(ctx, req)  (*ProfitShareResult, error)
ProfitShareReturn(ctx, req) (*ProfitShareResult, error)   // 以 req.ReturnNo 幂等
ProfitShareFinish(ctx, ch, order, shareNo) error          // shareNo 是本次完结操作的幂等键
```

完整流程：下单时 `PayRequest.ProfitSharing = true` 冻结资金 → 登记接收方 → 分账 → （需要退款时先回退）→ 完结，解冻剩余资金。

- **整单状态的归并规则**（`ProfitShareResult.Status`）：还有接收方没出结果 → 处理中；全部失败 → 失败；其余 → 成功。一笔分账可能部分成功，所以要尽量填写 `Receivers`，让上层逐个接收方记账。
- 上游返回的明细里常混有「解冻给分账方自己」的记录，它不是接收方的结果，要过滤掉。
- 接收方类型用 `channel.PSMerchant` 等常量表示；收到本上游不支持的类型，返回 `*channel.Error`。
- 回退处于处理中时，上层会用相同的参数再次调用 `ProfitShareReturn` 来取得最新状态，所以它必须是幂等的。
- `mock` 用接收方账号的前缀（`fail…`、`pending…`、`pendingfail…`、`returnfail…`）控制结果，可以用它把上层的分账流程走通之后再接真实通道。

---

## 7. 三态错误约定

这是整套插件接口里最重要的一条约定。退款、代付、分账这些**会让钱移动**的方法，返回值只有三种形态，上层据此决定下一步：

| 返回 | 含义 | 上层的处理 |
| --- | --- | --- |
| `(Result, nil)` | 上游给出了**明确结论**，`Result.Status` 为成功 / 处理中 / 失败 | 按状态记账；处理中的稍后查询 |
| `(nil, *channel.Error)` | **请求没有发出**：参数不完整、通道配置错误 | 可以直接按失败处理，错误文案可展示 |
| `(nil, 其它 error)` | **结果未知**：超时、连接中断、HTTP 5xx、限流、应答验签失败、上游系统繁忙 | 保持处理中，用原单号查询或重试，**绝不能当作失败** |

为什么要分得这么细：把「未知」当成「失败」，上层会把钱退还给商户余额，而上游可能其实已经付出去了——这就是资金损失。反过来，把「未知」留在处理中，最坏的结果只是多查几次。**拿不准的时候，一律归为未知。**

### 7.1 怎样归类

发出请求之后，按下面的顺序判断：

1. **网络层错误** → 未知。`chutil.Do` 及其封装已经把它们包装成 `*chutil.NetError`，直接向上返回即可。
2. **HTTP 5xx、429** → 未知。自己构造一个 `&chutil.NetError{Err: errors.New("…")}`。
3. **应答无法解析，或应答的签名不对** → 未知。不能因为一段来历不明的「成功」就当真，也不能因为一段来历不明的「失败」就放弃。
4. **上游返回了业务错误码：**
   - 属于「系统繁忙 / 请稍后重试 / 银行处理中」这一类 → 未知。每个上游的这类错误码都要逐一查文档列出来（见 `alipay` 的 `apiError.unknownOutcome`）。
   - 其余是明确拒绝（余额不足、订单不存在、参数错误）→ `(Result{Status: StatusFailed, Msg: …}, nil)`。
   - **代付反过来**：只有文档里列明「没有付款」的错误码才算失败，没有错误码或没见过的一律未知（见 `wxpay` 的 `transferRejectCodes`）。
5. **上游返回了状态字段** → 映射到三种状态。**遇到文档里没有的状态值 → 未知**，不要用 `default:` 兜成失败或成功。

`demopay` 的 `Refund` 末尾就是这个判断：

```go
var ce *channel.Error
switch {
case errors.As(err, &ce): // 上游明确拒绝：给出「失败」的明确结论
    return &channel.RefundResult{Status: channel.StatusFailed, Msg: ce.Error()}, nil
case err != nil: // 超时、5xx、验签失败：结果未知，原样返回
    return nil, err
}
```

（示例里的 `post` 把上游的每一种业务错误码都当成明确拒绝，真实通道要像上面第 4 步那样先筛出「系统繁忙」类的错误码。）

### 7.2 其它方法怎样套用

- **只返回 `error` 的方法**（`Close`、`AddReceiver`、`ProfitShareFinish`、`ReplyComplaint` 等）：上游明确拒绝返回 `*channel.Error`，结果未知返回其它 `error`。
- **查询类方法**（`RefundQuery`、`TransferQuery`、`ProfitShareQuery`）：查询本身失败（包括上游报系统错误）一律是未知；只有上游对**这笔单据**给出了状态，才返回 `Result`。「查无此单」如何处理取决于上游的保证，没有把握时返回处理中。
- **`Submit` / `Query`**：不移动资金，没有三态的要求，按 4.3 的错误表返回即可。但 `Query` 遇到网络错误同样应保留 `*chutil.NetError`，方便上层区分。

判断一个错误是不是「未知」，用 `chutil.IsUnknownOutcome(err)`（网络类）或 `errors.As(err, new(*channel.Error))` 取反。

---

## 8. 安全红线

下面每一条都是评审时的否决项。

### 8.1 密钥不进日志，也不进错误

密钥、token、证书与私钥内容、完整的待签名串和签名值，不得出现在任何日志和任何 `error` 文本里。错误会被记录、会被展示给商户、会被带进告警。

- **不要把标准库的网络错误直接向上抛。** `*url.Error` 的文本包含完整 URL，而不少上游把密钥放在查询串里。`chutil.Do` / `Post` / `PostForm` / `Get` 返回的错误已经去掉了 URL，请只用它们发请求。
- **不要回显上游的原始应答。** 需要展示上游的错误描述时，只取描述字段并用 `chutil.TruncateBytes` 截断；鉴权失败类的提示可能带出密钥片段，替换成固定文案（见 `stripe` 的处理）。
- **解析密钥失败时，不要把底层错误拼进文案。** 写「应用私钥格式不正确」就够了。
- 日志里只记录定位问题所需的标识：订单号、上游单号、上游错误码。
- 测试里要有断言：把密钥的片段、`sign=` 这类字样拿去和超时错误的文本比对，确认没有泄露（各真实通道插件都有 `TestTimeoutIsUnknownAndLeaksNothing` 可参考）。

### 8.2 XML 必须安全解析

上游使用 XML 时，一律用 `chutil.ParseFlatXML` 解析：它限制报文大小与字段数，遇到 `DOCTYPE` / `ENTITY` 直接拒绝（杜绝外部实体与实体膨胀），不接受嵌套元素。不要自己用 `encoding/xml` 解到 `map` 里。生成 XML 用 `chutil.BuildFlatXML`。

### 8.3 金额只做定点运算

- 系统内的金额是 `money.Amount`（`int64`，单位：分）。**整个插件里不允许出现 `float32` / `float64`**。
- 上游以「元」为单位：用 `amount.String()` 输出（固定两位小数），用 `money.Parse` 解析。
- 上游以「分」为单位：直接用整数，`strconv.FormatInt(int64(amount), 10)`；解析回来时检查大于 0 且不超过 `money.MaxAmount`。
- 涉及外币：用 `chutil.Rate`（`ParseRate` / `ToForeign` / `ToCNY`），它用大整数做四舍五入，并区分零小数货币。换算不可逆时不要回传 `PaidInfo.Amount`，改为回传 `PaidInfo.Currency` / `ForeignAmount`，并在下单时报告 `PayResult.FX`（见 4.1）。
- 解析 JSON 里的金额数字时，目标字段用 `int64` 或 `json.Number`，不要解到 `float64` 或 `any` 里。

### 8.4 来自外部的数据不能改变请求的去向

- 接口地址用 `chutil.BaseURL` 校验：只允许 http / https、必须带主机名、不能带用户名密码（`user:pass@host`）；
  **生产环境（`Deps.AllowInsecureHTTP` 为 false）只允许 https**——`plugins.RegisterAll` 启动时按运行环境调用 `chutil.RequireHTTPS`，
  插件不需要自己判断。开发 / 测试环境放行 http，便于对接本地的模拟上游。留空时使用插件内置的官方地址，不受影响。
- **出站请求不跟随重定向。** `plugins.RegisterAll`（进件插件同理）交给插件的 `Deps.HTTP` 已经用 `chutil.NoRedirect` 包过：
  上游回 3xx 时插件拿到的就是这个 3xx 应答（按「非预期应答」处理即可）。支付接口不会用重定向应答；跟随重定向会把带密钥、带签名的请求
  重放到应答里指定的任意地址。插件自己另建 `http.Client`（例如带客户端证书）时，请从 `Deps.HTTP` 派生或同样套一层 `chutil.NoRedirect`。
- **信任模型：填写接口地址的人被视为可信。** 平台不拦截指向内网 / 回环地址的接口地址——合规的部署可能把上游代理、专线网关放在内网；
  这也意味着能编辑通道的管理员可以让平台向它所在网络里的任意地址发请求。对应的保护在管理后台而不在插件里：
  编辑通道需要 `channel.edit` 权限并二次验证本人密码；接口地址或验签公钥 / 证书发生变化时，已保存的密钥不会被沿用，
  必须在同一次保存里重新填写（防止「只改地址，让平台把密钥送到新地址」）；测试订单只能记到指定的测试商户名下。
  因此 `Sub`（子通道可覆盖）绝不能标在地址类参数上——商户不在这个信任范围内。
- 把单号拼进路径时用 `url.PathEscape`；单号来自通知、回跳参数或订单记录时，先校验字符集（见 `paypal` 的 `validID`）。
- 把值拼进查询表达式之前校验字符集（见 `stripe` 的 `safeTradeNo`）。
- 上游返回的跳转链接，确认是 http / https 之后才交给前端。
- 返回给浏览器的 HTML 只用 `chutil.AutoSubmitForm` 生成，它会转义所有的值。

### 8.5 上游的应答同样要验证

上游对应答签名时必须验签，验签失败按「结果未知」处理。特别注意**不带签名的成功应答不能接受**：攻击者只要能干扰网络，就可以伪造一个「退款失败」或「下单成功」。

### 8.6 资源上限

- 应答体由 `chutil.Do` 限制在 1 MB 以内；
- 翻页、轮询必须有次数上限；
- 所有等待都要响应 `ctx` 取消（`chutil.Sleep`），不要用 `time.Sleep`；
- 必须不受原请求取消影响的收尾操作（例如付款码超时后的撤销），用 `context.WithoutCancel` 派生并加上自己的超时。

### 8.7 仓库里不能出现真实数据

代码、注释、测试、文档里不得出现真实的商户号、应用 ID、密钥、证书、域名或 IP。测试用的密钥在测试启动时现场生成；示例域名一律用 `*.example.com`；示例 IP 用文档保留地址段（如 `203.0.113.0/24`）。上游官方接口的默认地址属于必要配置，可以作为常量出现。

---

## 9. chutil 工具一览

`internal/channel/chutil` 是插件共用的工具箱，只依赖标准库，不持有任何密钥。写插件之前先看一遍，避免重复造轮子。

| 文件 | 函数 / 类型 | 用途 |
| --- | --- | --- |
| `http.go` | `Do(client, req)` | 执行请求并读取应答体（上限 1 MB），返回的错误已去除 URL |
| | `DoFull(client, req)` | 同上，另外返回应答头（签名放在应答头里的上游需要） |
| | `Post` / `PostForm` / `Get` | 带 `ctx` 的便捷封装 |
| | `NetError`、`IsUnknownOutcome(err)` | 「结果未知」的网络层错误及其判断；`Timeout()` 可区分超时 |
| | `ClientWithCert(base, certPEM, keyPEM)` | 临时构造带客户端证书的客户端（双向 TLS），用完调用 `closeIdle` |
| `form.go` | `SignString(params, skip)` | 「按键名排序、`k=v` 用 `&` 连接」的待签名串，`skip` 决定哪些键值不参与 |
| | `Flatten(values)` | `url.Values` 压平成 `map[string]string` |
| | `AutoSubmitForm(action, method, hint, params)` | 自动提交的表单片段，值已转义 |
| `xml.go` | `ParseFlatXML(data, maxSize)` / `BuildFlatXML(params)` | 单层 XML 的安全解析与生成 |
| `keys.go` | `ParseRSAPrivateKey` / `ParseRSAPublicKey` | 宽松解析后台粘贴的密钥文本（PKCS#1 / PKCS#8 / PKIX，带不带 PEM 头尾均可） |
| | `PEMCertificates` / `RSAPublicKeyFromCert` | 从证书文本取 DER / 公钥 |
| | `DecodeKeyText` | 把粘贴的密钥文本还原成 DER |
| `fx.go` | `Rate`、`ParseRate`、`ToForeign`、`ToCNY` | 人民币与外币之间的定点汇率换算 |
| | `FormatMinor` / `ParseMinor` | 最小货币单位与十进制字符串互转（支持零小数货币） |
| `util.go` | `Cfg(ch, key)` | 读取通道参数（去除首尾空白，`ch` 为 nil 也安全） |
| | `BaseURL(raw, def)` | 校验接口地址（http/https、带主机名、无用户名密码；生产环境仅 https），为空取默认值 |
| | `RequireHTTPS(on)` / `NoRedirect(client)` | 由 `plugins.RegisterAll` 调用：生产环境要求 https 地址；返回不跟随重定向的客户端副本 |
| | `NewNonce(r)` | 生成 32 位十六进制随机串的函数；测试可注入确定性的随机源 |
| | `Beijing`、`ParseBeijing(layout, s)` | 固定的 UTC+8 时区（不依赖系统时区数据）及按它解析时间 |
| | `Sleep(ctx, d)` | 可被 `ctx` 取消的等待 |
| | `TruncateBytes(s, n)` | 按字节截断且不切坏 UTF-8 字符 |
| | `FirstNonEmpty(vals...)` | 取第一个非空字符串 |

如果你写的辅助函数对别的通道也有用，欢迎放进 `chutil`，但要满足两个条件：只依赖标准库；附带测试。

---

## 10. 怎样写测试

插件的测试不连接任何真实上游。标准做法是用 `net/http/httptest` 起一个**假上游**，把通道的接口地址指向它。

### 10.1 假上游的三个职责

1. **独立地验证请求的签名。** 「独立」指不调用插件里发请求的那段代码，最好连签名函数也另写一份（非对称签名则用公钥验证）。这样才能发现「签名和验签一起写错」的问题。验证失败用 `t.Errorf` 报告。
2. **记录收到的请求**，供测试断言路径、参数、幂等键、是否带了客户端证书。
3. **像真上游那样对应答签名**，并提供开关来模拟异常：篡改应答、不带签名、延迟、返回 5xx。

`demopay` 的测试（见附录）用四十行实现了这样一个假上游。真实插件的版本见各包的 `helpers_test.go`。

### 10.2 必须覆盖的内容

| 类别 | 要验证什么 |
| --- | --- |
| 签名与验签 | 用独立的手段核对：已知输入的固定结果，或用另一套实现 / 公钥验证。加密、解密同理 |
| `Submit` 场景矩阵 | 表驱动：每一行是「Method、Device、子产品 → 期望的 Type 或错误」，并断言实际调用了上游的哪个接口 |
| 请求字段 | 金额的单位与格式、订单号、通知地址、过期时间、分账冻结标记 |
| `Notify` | 合法通知通过；**逐一篡改**金额、订单号、签名、时间戳后必须被拒绝；别的商户的通知被拒绝；未支付状态只应答；`Ack` 的内容与状态码正确 |
| 幂等键 | 断言 `RefundNo` / `BizNo` / `ShareNo` 原样到达上游；同一请求调用两次，发往上游的幂等键与金额完全相同 |
| 三态 | 成功、处理中、上游明确拒绝 → 对应的 `Status`；系统繁忙类错误码、**超时**、**HTTP 5xx**、应答被篡改 → 返回的不是 `*channel.Error`，结果为 nil |
| 参数校验 | 缺字段、金额为 0、配置不完整 → `*channel.Error`，并断言**没有请求到达上游** |
| 泄露检查 | 超时等错误的文本里不含密钥片段、签名、请求地址 |
| `Info` 与能力 | 参数键齐全、`Secret` 标记正确、`channel.CapsOf(p)` 与预期一致 |

其中超时的写法是固定的：让假上游延迟应答，把客户端的 `Timeout` 设得更短，然后断言 `chutil.IsUnknownOutcome(err)`。

### 10.3 让测试稳定

- **时间**：通过 `channel.Deps{Now: …}` 注入固定时间，不要在断言里出现真实的当前时间。
- **随机数**：需要断言签名或随机串时，给插件一个可注入的随机源（见 `wxpayn.WithRand`）。
- **等待**：把轮询间隔做成插件结构体上可以在测试里调小的字段（见 `alipay` 的 `scanInterval`）。
- **密钥**：在测试里现场生成（RSA 密钥生成较慢，用 `sync.Once` 全包共享一份），不要提交任何密钥文件。
- **并发**：带缓存的插件要有并发测试，并且始终带 `-race` 运行。

### 10.4 运行

```bash
go test -race -count=1 ./internal/channel/...
go vet ./internal/channel/...
gofmt -l internal/channel        # 不应有任何输出
```

---

## 11. 提交 PR 前的检查清单

**结构**

- [ ] 包名等于 `Info().Name`，文件按第 2 节的约定拆分，包注释说明了上游、流程与返回值约定
- [ ] 编译期断言列出了全部实现的接口
- [ ] 已在 `plugins.RegisterAll` 注册，`plugins_test.go` 的期望名单已更新
- [ ] 需要新增的支付方式（`pay_types`）已在 PR 描述中列出
- [ ] 只依赖标准库、`chutil` 与 `money`

**行为**

- [ ] `Submit` 的场景矩阵写在了注释里，走不通的场景返回 `ErrNotSupported`
- [ ] `Notify` 先验签再读字段；核对了商户号；未支付状态返回 `Paid = nil` 且不报错；`Ack` 符合上游要求
- [ ] 退款、代付、分账以平台单号为幂等键，插件内没有自行生成单号
- [ ] 资金类方法遵守三态约定：超时、5xx、验签失败、系统繁忙、未知状态值都不会被判为失败
- [ ] 「查无此单」的处理有文档依据，没有把握时返回处理中
- [ ] `req.ProfitSharing`、`req.CashierURL`、`PayResult.APITradeNo` 等可选字段，适用的都已处理
- [ ] 只标注了换收款主体需要换的参数为 `Sub`；支持服务商模式的，遵守了 3.4 的约定（未填子商户键时请求不变、回调核对子商户）

**安全**

- [ ] 插件不缓存商户密钥；如有缓存，只缓存上游签发的公开材料或临时凭证，并在包注释中说明
- [ ] 错误文本与日志中没有密钥、token、签名串、证书内容、带查询串的 URL
- [ ] 出站请求全部经过 `chutil.Do` 系列与 `Deps.HTTP`（不跟随重定向）；接口地址经过 `chutil.BaseURL`
- [ ] 地址类、验签公钥 / 证书类参数的命名能被后台识别为信任类输入，并已加进 `TestTrustInputs`
- [ ] XML 用 `chutil.ParseFlatXML` 解析
- [ ] 没有任何浮点数参与金额计算
- [ ] 外部传入的单号在拼进路径或查询之前做了转义或校验
- [ ] 上游的应答做了验签；不带签名的成功应答被拒绝
- [ ] 翻页、轮询有上限；等待可被 `ctx` 取消
- [ ] 代码、注释、测试中没有真实的商户号、密钥、证书、域名、IP

**测试**

- [ ] 假上游独立验证请求签名，并对应答签名
- [ ] 覆盖了 10.2 表中的每一类
- [ ] `go test -race -count=1 ./internal/channel/...` 全部通过
- [ ] `go vet` 与 `gofmt -l` 没有输出
- [ ] PR 描述中列出了哪些接口**只经过模拟测试、未在真实环境验证**

---

## 附录：demopay 完整示例

一个虚构的上游：JSON 接口，请求与应答都用 HMAC-SHA256 签名，金额以分为单位；异步通知是表单，应答 `success`。它实现了 `Plugin` 与 `Refunder`。

### plugin.go

```go
// Package demopay 是《通道插件开发指南》里的精简示例：一个用 HMAC-SHA256 签名的虚构上游。
package demopay

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"goepay/internal/channel"
	"goepay/internal/channel/chutil"
	"goepay/internal/money"
)

// Plugin 不保存任何通道参数：密钥每次都从 *channel.Channel 里取。
type Plugin struct{ deps channel.Deps }

func New(deps channel.Deps) *Plugin { return &Plugin{deps: deps.WithDefaults()} }

// 编译期确认实现了打算实现的接口，漏写方法会直接编译失败。
var (
	_ channel.Plugin   = (*Plugin)(nil)
	_ channel.Refunder = (*Plugin)(nil)
)

func (p *Plugin) Info() channel.Info {
	return channel.Info{
		Name:     "demopay",
		Title:    "示例支付",
		PayTypes: []string{"alipay", "wxpay"},
		Inputs: []channel.Input{
			{Key: "mch_id", Label: "商户号", Type: channel.InputText, Required: true},
			{Key: "key", Label: "商户密钥", Type: channel.InputText, Required: true, Secret: true},
			{Key: "api_base", Label: "接口地址", Type: channel.InputText, Required: true,
				Note: "如 https://api.example.com"},
		},
	}
}

// config 是一次调用内解析出的通道参数，用完即弃。
type config struct{ mchID, key, apiBase string }

func loadConfig(ch *channel.Channel) (*config, error) {
	c := &config{mchID: chutil.Cfg(ch, "mch_id"), key: chutil.Cfg(ch, "key")}
	if c.mchID == "" || c.key == "" {
		return nil, channel.NewError("", "商户号与商户密钥不能为空")
	}
	base, err := chutil.BaseURL(chutil.Cfg(ch, "api_base"), "")
	if err != nil || base == "" {
		return nil, channel.NewError("", "接口地址不正确")
	}
	c.apiBase = base
	return c, nil
}

// sign 对「按键名排序、剔除 sign 与空值后拼成的 k=v&k=v」做 HMAC-SHA256。
func sign(params map[string]string, key string) string {
	content := chutil.SignString(params, func(k, v string) bool { return k == "sign" || v == "" })
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(content))
	return hex.EncodeToString(mac.Sum(nil))
}

// verify 以常数时间比较签名。
func verify(params map[string]string, key string) bool {
	got, err := hex.DecodeString(params["sign"])
	if err != nil || len(got) == 0 {
		return false
	}
	want, _ := hex.DecodeString(sign(params, key))
	return hmac.Equal(got, want)
}

// post 调用上游接口。返回的 error 分两类：
// *channel.Error 表示上游明确拒绝；其它（*chutil.NetError）表示结果未知。
func (p *Plugin) post(ctx context.Context, c *config, path string, params map[string]string) (map[string]string, error) {
	params["mch_id"] = c.mchID
	params["sign"] = sign(params, c.key)
	payload, _ := json.Marshal(params)
	status, body, err := chutil.Post(ctx, p.deps.HTTP, c.apiBase+path, "application/json", payload)
	if err != nil {
		return nil, err // 超时、连接失败：chutil 已经包装成 *chutil.NetError，且错误文本里没有 URL
	}
	if status != http.StatusOK {
		return nil, &chutil.NetError{Err: errors.New("示例支付接口返回 HTTP " + strconv.Itoa(status))}
	}
	var resp map[string]string
	if json.Unmarshal(body, &resp) != nil || !verify(resp, c.key) {
		return nil, &chutil.NetError{Err: errors.New("示例支付返回数据验签失败")}
	}
	if resp["code"] != "0" {
		return nil, channel.NewError(resp["code"], resp["msg"])
	}
	return resp, nil
}

func (p *Plugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req == nil || req.Channel == nil || req.Order == nil {
		return nil, errors.New("demopay: 下单请求不完整")
	}
	switch req.Method {
	case channel.MethodWeb, channel.MethodJump, "":
	default:
		return nil, channel.ErrNotSupported // 不支持的场景交给网关换通道或提示商户
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	resp, err := p.post(ctx, c, "/orders", map[string]string{
		"out_trade_no": req.Order.TradeNo,
		"amount":       strconv.FormatInt(int64(req.Order.Amount), 10), // 上游以分为单位：直接用整数，不经过浮点
		"subject":      req.Order.Name,
		"pay_type":     req.Channel.PayType,
		"notify_url":   req.NotifyURL,
		"return_url":   req.ReturnURL,
	})
	if err != nil {
		return nil, err
	}
	if u, err := url.Parse(resp["pay_url"]); err != nil || u.Scheme != "https" {
		return nil, channel.NewError("", "示例支付下单失败：未返回支付链接")
	}
	if req.Method == channel.MethodJump || req.Device == channel.DeviceMobile {
		return &channel.PayResult{Type: channel.ResultJump, URL: resp["pay_url"]}, nil
	}
	return &channel.PayResult{Type: channel.ResultQRCode, QRCode: resp["pay_url"]}, nil
}

func textAck(status int, body string) channel.Ack {
	return channel.Ack{Status: status, ContentType: "text/plain; charset=utf-8", Body: []byte(body)}
}

func (p *Plugin) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	fail := func(msg string) (*channel.NotifyResult, error) {
		return &channel.NotifyResult{Ack: textAck(http.StatusBadRequest, "fail")}, errors.New("demopay: " + msg)
	}
	if req == nil || req.Channel == nil {
		return fail("通知请求不完整")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return fail("通道配置错误")
	}
	params := chutil.Flatten(req.Form)
	if !verify(params, c.key) { // 先验签，验签通过之前不相信报文里的任何字段
		return fail("签名校验失败")
	}
	if params["mch_id"] != c.mchID || params["out_trade_no"] == "" {
		return fail("通知不属于本通道")
	}
	res := &channel.NotifyResult{TradeNo: params["out_trade_no"], Ack: textAck(http.StatusOK, "success")}
	if params["status"] != "PAID" {
		return res, nil // 验签通过但尚未支付：只应答，不产生支付结果
	}
	fen, err := strconv.ParseInt(params["amount"], 10, 64)
	if err != nil || fen <= 0 || money.Amount(fen) > money.MaxAmount {
		return fail("金额格式不正确")
	}
	res.Paid = &channel.PaidInfo{APITradeNo: params["trade_no"], Buyer: params["buyer_id"], Amount: money.Amount(fen)}
	return res, nil
}

func (p *Plugin) Refund(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	if req == nil || req.Order == nil || req.RefundNo == "" || req.Amount <= 0 {
		return nil, channel.NewError("", "退款请求不完整") // 请求未发出
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	resp, err := p.post(ctx, c, "/refunds", map[string]string{
		"out_trade_no":  req.Order.TradeNo,
		"out_refund_no": req.RefundNo, // 幂等键：同一退款单重试时必须原样带上
		"amount":        strconv.FormatInt(int64(req.Amount), 10),
	})
	var ce *channel.Error
	switch {
	case errors.As(err, &ce): // 上游明确拒绝：给出「失败」的明确结论
		return &channel.RefundResult{Status: channel.StatusFailed, Msg: ce.Error()}, nil
	case err != nil: // 超时、5xx、验签失败：结果未知，原样返回
		return nil, err
	}
	res := &channel.RefundResult{APIRefundNo: resp["refund_id"], Status: channel.StatusProcessing}
	if resp["status"] == "SUCCESS" {
		res.Status = channel.StatusSuccess
	}
	return res, nil
}
```

### plugin_test.go

```go
package demopay

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"goepay/internal/channel"
	"goepay/internal/channel/chutil"
)

const testKey = "demo-key-for-tests-only"

// fakeUpstream 是模拟的上游：独立验证请求签名，记录请求，并对应答加签。
type fakeUpstream struct {
	srv   *httptest.Server
	last  map[string]string
	reply map[string]string
	delay time.Duration
}

func newUpstream(t *testing.T) *fakeUpstream {
	f := &fakeUpstream{}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(f.delay)
		body, _ := io.ReadAll(r.Body)
		f.last = map[string]string{}
		if json.Unmarshal(body, &f.last) != nil || !verify(f.last, testKey) {
			t.Errorf("上游收到的请求签名无效")
		}
		resp := map[string]string{}
		for k, v := range f.reply {
			resp[k] = v
		}
		resp["sign"] = sign(resp, testKey)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func testChannel(apiBase string) *channel.Channel {
	return &channel.Channel{ID: 1, Plugin: "demopay", PayType: "alipay",
		Config: map[string]string{"mch_id": "M10001", "key": testKey, "api_base": apiBase}}
}

func refundReq(ch *channel.Channel) *channel.RefundRequest {
	return &channel.RefundRequest{Channel: ch, RefundNo: "R1", Amount: 500,
		Order: &channel.Order{TradeNo: "T1", Amount: 1230}}
}

func TestRefund(t *testing.T) {
	cases := []struct {
		name    string
		reply   map[string]string
		want    channel.RefundStatus
		unknown bool
	}{
		{"成功", map[string]string{"code": "0", "status": "SUCCESS", "refund_id": "U1"}, channel.StatusSuccess, false},
		{"处理中", map[string]string{"code": "0", "status": "PENDING"}, channel.StatusProcessing, false},
		{"上游拒绝", map[string]string{"code": "E1001", "msg": "余额不足"}, channel.StatusFailed, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			up := newUpstream(t)
			up.reply = tc.reply
			p := New(channel.Deps{HTTP: up.srv.Client()})
			res, err := p.Refund(context.Background(), refundReq(testChannel(up.srv.URL)))
			if err != nil || res.Status != tc.want {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			// 幂等键与金额必须如实送到上游。
			if up.last["out_refund_no"] != "R1" || up.last["amount"] != "500" {
				t.Errorf("req = %v", up.last)
			}
		})
	}
}

func TestRefundTimeoutIsUnknown(t *testing.T) {
	up := newUpstream(t)
	up.delay = 200 * time.Millisecond
	client := up.srv.Client()
	client.Timeout = 50 * time.Millisecond
	res, err := New(channel.Deps{HTTP: client}).Refund(context.Background(), refundReq(testChannel(up.srv.URL)))
	var ce *channel.Error
	if res != nil || !chutil.IsUnknownOutcome(err) || errors.As(err, &ce) {
		t.Fatalf("超时必须是结果未知: res = %+v err = %v", res, err)
	}
}

func TestNotifyRejectsTampering(t *testing.T) {
	p := New(channel.Deps{})
	ch := testChannel("https://api.example.com")
	params := map[string]string{"mch_id": "M10001", "out_trade_no": "T1", "trade_no": "U1", "amount": "1230", "status": "PAID"}
	form := url.Values{}
	for k, v := range params {
		form.Set(k, v)
	}
	form.Set("sign", sign(params, testKey))
	res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Form: form})
	if err != nil || res.Paid == nil || res.Paid.Amount != 1230 || string(res.Ack.Body) != "success" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	form.Set("amount", "1") // 篡改金额后签名不再成立
	res, err = p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Form: form})
	if err == nil || res.Paid != nil || string(res.Ack.Body) != "fail" {
		t.Fatalf("被篡改的通知必须被拒绝: res = %+v err = %v", res, err)
	}
}
```

把这两个文件放进 `internal/channel/demopay/` 就可以直接运行 `go test -race ./internal/channel/demopay/`。在它的基础上补一个 `Query`、把文件按第 2 节拆开、再注册进 `plugins.RegisterAll`，就是一个完整插件的雏形。
