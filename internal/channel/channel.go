// Package channel 定义支付通道插件的统一接口与注册表。
//
// 设计要点：
//   - 一个插件 = 一个上游（支付宝官方、微信官方、易支付上游、mock…），实现 Plugin；
//     退款、查单、关单、代付、投诉等能力通过可选接口声明，网关用类型断言探测。
//   - 插件是无状态的：通道参数经 *Channel 传入，插件内不得缓存商户密钥，不得直接访问数据库。
//   - 插件只负责「与上游通信 + 验签」，订单状态流转、记账、商户回调全部由 service 层完成。
//   - 所有出站 HTTP 必须使用 Deps.HTTP，便于统一超时、代理与测试注入。
package channel

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/money"
)

// ---------------------------------------------------------------- 元信息

// InputType 是通道参数表单项的控件类型。
type InputType string

const (
	InputText     InputType = "input"
	InputTextarea InputType = "textarea" // PEM 证书/私钥等多行内容（不做文件上传，直接粘贴内容）
	InputSelect   InputType = "select"
	InputRadio    InputType = "radio"
)

// Option 是 select/radio 的选项，或插件子产品（AppTypes）。
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Input 描述一个通道参数，后台据此动态渲染配置表单。
type Input struct {
	Key      string    `json:"key"`
	Label    string    `json:"label"`
	Type     InputType `json:"type"`
	Options  []Option  `json:"options,omitempty"`
	Required bool      `json:"required"`
	Secret   bool      `json:"secret"`            // true：后台读取时不回显原值
	Default  string    `json:"default,omitempty"` //
	Note     string    `json:"note,omitempty"`
	ShowIf   string    `json:"show_if,omitempty"` // 形如 "sign_type=1"：仅当另一字段等于某值时显示

	// Sub 可选（追加字段，默认 false）：该参数可以由「子通道」覆盖——商户挂在本通道下的自有参数
	// （自己的商户号、密钥、收款账号等）。下单时平台把子通道里非空的覆盖项叠加到通道参数上再调用插件，
	// 之后该订单的查询、退款、关单、通知验签、分账都使用同一份叠加后的参数。
	// 只应标注「换一个收款主体需要换的参数」；接口地址、网关地址等不得标注（否则商户可以借此让平台请求任意地址）。
	Sub bool `json:"sub,omitempty"`

	// SubIdent 可选（追加字段，只在 Sub 为 true 时有意义）：该可覆盖项只是「收款主体的标识」——服务商模式的子商户号、
	// 第三方应用的商户授权令牌之类。它不是凭证：换掉它，请求仍然用平台通道自己的密钥签名，上游通知仍然用平台通道
	// 自己的密钥 / 公钥验签。
	//
	// 平台代收通道（支付成功后给商户记余额）下的子通道只允许覆盖带此标记的项；商户号、API 密钥、证书、验签公钥等
	// 凭证类参数（Sub 为 true 而 SubIdent 为 false）只有商户直清通道的子通道才能覆盖。否则任何有权编辑子通道的人
	// 都可以给平台代收通道挂一个用自己密钥的子通道，再用这把密钥伪造「支付成功」通知，凭空给商户记余额。
	SubIdent bool `json:"sub_ident,omitempty"`

	// SubPayee 可选（追加字段，只在 SubIdent 为 true 时有意义）：换掉这一项会改变钱进谁的账户（子商户号、商户授权令牌、
	// 收款支付宝账号等）。平台代收通道收到的钱必须进平台账户——支付成功后要给商户记余额，如果款项同时直接进了商户
	// 自己的账户，就等于付了两遍。因此带此标记的项只有商户直清通道的子通道才能覆盖；子商户 AppID 这类不影响收款方的
	// 标识不要带此标记。
	SubPayee bool `json:"sub_payee,omitempty"`
}

// SubInputs 返回插件声明为「可由子通道覆盖」的输入项（按声明顺序）；没有时返回 nil。
func (i Info) SubInputs() []Input {
	var out []Input
	for _, in := range i.Inputs {
		if in.Sub {
			out = append(out, in)
		}
	}
	return out
}

// SubInputsFor 返回某种通道模式下子通道可以覆盖的输入项（按声明顺序）：商户直清通道（direct 为 true）是全部可覆盖项，
// 平台代收通道只有不改变收款方的标识类参数（Input.SubIdent 且不是 Input.SubPayee）。没有时返回 nil。
func (i Info) SubInputsFor(direct bool) []Input {
	var out []Input
	for _, in := range i.Inputs {
		if in.Sub && (direct || (in.SubIdent && !in.SubPayee)) {
			out = append(out, in)
		}
	}
	return out
}

// SubCredentialKeys 返回一份子通道覆盖项里「凭证类」的键（按声明顺序）：值非空、插件声明为可覆盖、但不是标识类的。
// 平台代收通道下的子通道不允许有这样的键；返回空表示这份覆盖项可以用在平台代收通道上。
func (i Info) SubCredentialKeys(over map[string]string) []string {
	var out []string
	for _, in := range i.Inputs {
		if in.Sub && !in.SubIdent && over[in.Key] != "" {
			out = append(out, in.Key)
		}
	}
	return out
}

// SubPayeeKeys 返回一份子通道覆盖项里会改变收款方的键（按声明顺序）：值非空、带 Input.SubPayee 标记、且与平台通道
// 自身的取值不同。平台代收通道下的子通道不允许有这样的键。
func (i Info) SubPayeeKeys(base, over map[string]string) []string {
	var out []string
	for _, in := range i.Inputs {
		if v := over[in.Key]; in.Sub && in.SubPayee && v != "" && v != base[in.Key] {
			out = append(out, in.Key)
		}
	}
	return out
}

// isChoice 判断输入项是否只是从固定选项里选一个（如加签方式）：它本身不是凭证内容。
func (in Input) isChoice() bool { return in.Type == InputSelect || in.Type == InputRadio }

// shownWith 按一份参数判断输入项的显示条件（ShowIf，形如 key=a|b）是否成立；被引用的项为空时取其默认值。
func (i Info) shownWith(in Input, cfg map[string]string) bool {
	k, want, ok := strings.Cut(in.ShowIf, "=")
	if !ok {
		return true
	}
	cur := i.valueOf(strings.TrimSpace(k), cfg)
	for _, w := range strings.Split(want, "|") {
		if strings.TrimSpace(w) == cur {
			return true
		}
	}
	return false
}

func (i Info) valueOf(key string, cfg map[string]string) string {
	if v := strings.TrimSpace(cfg[key]); v != "" {
		return v
	}
	for _, in := range i.Inputs {
		if in.Key == key {
			return in.Default
		}
	}
	return ""
}

// SubOverridesCredentials 判断子通道的覆盖项是否换用了自己的收款凭证：填写了任何凭证类参数，
// 或把加签方式一类的选项改成了与平台通道不同的值。
func (i Info) SubOverridesCredentials(base, over map[string]string) bool {
	for _, in := range i.Inputs {
		if !in.Sub || in.SubIdent || over[in.Key] == "" {
			continue
		}
		if !in.isChoice() || over[in.Key] != i.valueOf(in.Key, base) {
			return true
		}
	}
	return false
}

// SubMissingCredentials 返回子通道还缺少的凭证类输入项；为空表示凭证完整，或根本没有覆盖凭证。
//
// 收款凭证必须成套覆盖：只要换了其中一项，其余必填的凭证（在生效的加签方式下）都要一起填写，不能沿用平台通道的。
// 否则商户可以只换掉验签用的公钥，自己签一份「支付成功」通知，再让平台用平台自己的私钥去退别人的交易。
func (i Info) SubMissingCredentials(base, over map[string]string) []Input {
	if !i.SubOverridesCredentials(base, over) {
		return nil
	}
	merged := i.MergeSub(base, over)
	var out []Input
	for _, in := range i.Inputs {
		if in.Sub && !in.SubIdent && in.Required && !in.isChoice() && over[in.Key] == "" && i.shownWith(in, merged) {
			out = append(out, in)
		}
	}
	return out
}

// MergeSub 把子通道的覆盖项叠加到平台通道的参数上，返回新的参数表。只认声明为可覆盖（Input.Sub）的键。
//
// 子通道换用了自己的凭证时，它没有填写的凭证类参数（选填的证书、微信支付公钥等）一律清空，不沿用平台通道的：
// 两个主体的凭证混在一起，轻则调用失败，重则用一方的公钥验签、用另一方的私钥退款。
func (i Info) MergeSub(base, over map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	own := i.SubOverridesCredentials(base, over)
	for _, in := range i.Inputs {
		if !in.Sub {
			continue
		}
		switch v := over[in.Key]; {
		case v != "":
			out[in.Key] = v
		case own && !in.SubIdent && !in.isChoice():
			delete(out, in.Key)
		}
	}
	return out
}

// Info 是插件的静态描述。
type Info struct {
	Name       string   `json:"name"`        // 唯一标识，如 alipay
	Title      string   `json:"title"`       // 如 支付宝官方支付
	PayTypes   []string `json:"pay_types"`   // 支持的支付方式调用值：alipay / wxpay / qqpay / bank
	TransTypes []string `json:"trans_types"` // 支持的代付方式，可为空
	Inputs     []Input  `json:"inputs"`
	AppTypes   []Option `json:"app_types"` // 可勾选的子产品，如 1=电脑网站支付
	Note       string   `json:"note,omitempty"`
	NeedWxMP   bool     `json:"need_wx_mp"`   // 可绑定公众号（JSAPI 取 openid）
	NeedWxMini bool     `json:"need_wx_mini"` // 可绑定小程序

	// ReportsAmount 可选（追加字段）：插件保证在每个 PaidInfo 里都给出上游实付金额（Amount 或 ForeignAmount）。
	// 声明后，网关把「金额为 0」视为与订单不一致而拒绝入账，而不是跳过核对。
	ReportsAmount bool `json:"reports_amount,omitempty"`

	// WebhookByChannel 可选（追加字段）：上游只允许登记一个固定的 Webhook 地址（如 Stripe、PayPal），
	// 网关为每条通道提供 /pay/notify/ch/{channel_id} 入口，插件须能从通知报文里取出下单时的商户订单号（NotifyResult.TradeNo）。
	WebhookByChannel bool `json:"webhook_by_channel,omitempty"`

	// GlobalTradeNo 可选（追加字段）：上游单号（PaidInfo.APITradeNo）在整个上游范围内唯一（支付宝、微信、Stripe、PayPal），
	// 而不只是在一个上游账户内唯一。网关据此判断两笔订单记录的是不是同一笔上游交易：同一笔交易只能属于一笔订单，
	// 重复时拒绝原路退款。没有声明的插件只在同一条通道、或必填的非密钥参数完全相同的通道之间比较。
	GlobalTradeNo bool `json:"global_trade_no,omitempty"`
}

// Capabilities 由注册表根据插件实现的可选接口计算得出。
type Capabilities struct {
	Query     bool `json:"query"`
	Refund    bool `json:"refund"`
	Close     bool `json:"close"`
	Transfer  bool `json:"transfer"`
	Complaint bool `json:"complaint"`

	ProfitShare bool `json:"profit_share"` // 追加：实现了 ProfitSharer
}

// ---------------------------------------------------------------- 入参

// WxAccount 是通道绑定的公众号/小程序。
type WxAccount struct {
	AppID     string
	AppSecret string
}

// Channel 是一次调用所用的通道实例（已解密）。
type Channel struct {
	ID       int64
	Plugin   string
	PayType  string            // 支付方式调用值
	AppTypes []string          // 已启用的子产品 key
	Config   map[string]string // 插件参数，key 对应 Info.Inputs[].Key
	WxMP     *WxAccount
	WxMini   *WxAccount

	// SubID 可选（追加字段）：本次调用使用的子通道 ID；0 表示直接使用通道自身的参数。
	// Config 已经是叠加了子通道覆盖项之后的结果，插件通常不需要关心它，仅用于日志与排查。
	SubID int64
}

// HasAppType 判断通道是否启用了某子产品。
func (c *Channel) HasAppType(v string) bool {
	for _, a := range c.AppTypes {
		if a == v {
			return true
		}
	}
	return false
}

// Order 是插件可见的订单信息。
type Order struct {
	TradeNo    string       // 这笔订单在上游的商户订单号：平台订单号，设置了「上游订单号前缀」时为 前缀 + 平台订单号（由网关在下单时定好）
	APITradeNo string       // 上游订单号（支付后才有）
	Name       string       // 商品名
	Amount     money.Amount // 买家实付金额
	ClientIP   string
	CreatedAt  time.Time
	ExpireAt   time.Time

	// FX 可选（追加字段）：下单时插件经 PayResult.FX 报告、由网关保存的外币报价；没有时为 nil。
	// 查单、退款应以它为准，而不是按通道当前的汇率重新换算（汇率可能在下单之后被调整过）。
	FX *FX
}

// FX 是一笔订单以外币收款时的报价：币种、外币金额（最小货币单位）与当时的汇率。
type FX struct {
	Currency string `json:"cur"`   // 小写三位货币代码，如 usd
	Minor    int64  `json:"minor"` // 外币金额，最小货币单位（美元为美分，日元为 1 日元）
	Rate     string `json:"rate"`  // 下单时的汇率原文（1 单位外币 = 多少元人民币），空表示 1:1，仅供展示与排查
}

// Method 是商户请求的接口类型。
type Method string

const (
	MethodWeb    Method = "web"    // 通用网页支付：按 Device 自动决定跳转/二维码/JSAPI
	MethodJump   Method = "jump"   // 只要跳转 URL
	MethodJSAPI  Method = "jsapi"  // 需 SubOpenID
	MethodApp    Method = "app"    //
	MethodScan   Method = "scan"   // 付款码，需 AuthCode
	MethodApplet Method = "applet" //
)

// Device 是买家的设备/浏览器环境。
type Device string

const (
	DevicePC     Device = "pc"
	DeviceMobile Device = "mobile"
	DeviceWechat Device = "wechat"
	DeviceAlipay Device = "alipay"
	DeviceQQ     Device = "qq"
)

// PayRequest 是发起支付的入参。
type PayRequest struct {
	Channel   *Channel
	Order     *Order
	Method    Method
	Device    Device
	NotifyURL string // 上游异步通知到本平台的地址（由网关生成，含 trade_no）
	ReturnURL string // 上游同步跳转回本平台的地址
	SiteURL   string // 本平台站点根地址，结尾带 /
	AuthCode  string // 付款码
	SubOpenID string // JSAPI 用户 openid
	SubAppID  string // JSAPI 所用 appid（为空则用通道绑定的公众号/小程序）
	IsApplet  bool

	// CashierURL 可选（追加字段，不影响既有调用）：平台上「重新发起本订单支付」的页面地址。
	// 当前环境无法直接拉起支付（例如微信内选了支付宝、PC 上只开通了 JSAPI/手机网站支付）时，
	// 插件会把它作为二维码内容返回；买家用目标 App 扫码打开后，网关按新的 Device 再次调用 Submit。
	// 为空表示网关不提供该页面，插件将降级或返回 ErrNotSupported。
	CashierURL string

	// ProfitSharing 可选（追加字段）：该订单支付成功后还要分账。为 true 时插件在下单参数里要求上游
	// 冻结资金（微信 profit_sharing，支付宝 extend_params.royalty_freeze），否则资金会直接结算给收款方，
	// 之后无法再分账。不支持分账的插件忽略此字段。
	ProfitSharing bool
}

// ---------------------------------------------------------------- 出参

// ResultType 与商户 V2 接口的 pay_type 一一对应。
type ResultType string

const (
	ResultJump      ResultType = "jump"      // URL：浏览器跳转
	ResultHTML      ResultType = "html"      // HTML：自动提交的表单
	ResultQRCode    ResultType = "qrcode"    // QRCode：二维码内容
	ResultURLScheme ResultType = "urlscheme" // URL：小程序 scheme
	ResultJSAPI     ResultType = "jsapi"     // Data：JSAPI 调起参数
	ResultApp       ResultType = "app"       // Data 或 URL：APP 调起参数
	ResultScan      ResultType = "scan"      // Paid：付款码已支付成功
)

// PaidInfo 是上游确认的支付结果。
type PaidInfo struct {
	APITradeNo string
	Buyer      string       // 买家标识（openid / 支付宝 uid）
	Amount     money.Amount // 上游返回的实付金额；0 表示上游未提供
	PaidAt     time.Time    // 零值表示未提供

	// Currency / ForeignAmount 可选（追加字段）：以外币收款的通道回报上游实收的币种（小写）与金额（最小货币单位）。
	// 订单记录了下单时的外币报价（Order.FX）时，网关按它严格核对；ForeignAmount 为 0 表示上游未提供。
	Currency      string
	ForeignAmount int64
}

// PayResult 是发起支付的结果，各字段按 Type 取用。
type PayResult struct {
	Type   ResultType
	URL    string
	HTML   string
	QRCode string
	Data   any       // 可 JSON 序列化的调起参数
	Paid   *PaidInfo // 仅 ResultScan

	// APITradeNo 可选（追加字段）：上游在下单时就分配的订单号 / 会话号（如 PayPal 的 order id、
	// Stripe 的 Checkout Session id）。这类上游不能按商户订单号反查，网关应把它保存为订单的上游单号，
	// 之后经 Order.APITradeNo 传回给 Query / Close；支付成功后以 PaidInfo.APITradeNo 为准覆盖。
	// 多数上游（支付宝、微信）不需要，留空即可。
	APITradeNo string

	// FX 可选（追加字段）：以外币下单时的报价（币种、外币金额、汇率）。网关把它保存进订单，
	// 之后的通知 / 查单按该外币金额严格核对，退款按它折算外币金额（见 Order.FX、RefundRequest.ForeignAmount）。
	FX *FX
}

// ErrNeedOpenID 由 Submit 返回，表示需要先经公众号 OAuth 拿到 openid 再重新调用（网关负责完成 OAuth）。
var ErrNeedOpenID = errors.New("channel: need openid")

// ErrNotSupported 表示通道不支持该支付场景（例如未启用对应子产品）。
var ErrNotSupported = errors.New("channel: not supported")

// ErrPayUnknown 由 Submit 返回（用 errors.Is 判断，插件可以包装它附带说明）：请求已经发给上游，
// 但支付结果未知——例如付款码支付超时 / 系统错误，查单没有结论且撤销也没有成功。
// 网关保持订单未支付，等待异步通知或主动查单确定结果；不能把它当作「支付失败」让买家重新付款。
var ErrPayUnknown = errors.New("channel: pay result unknown")

// Error 是插件返回的、可以直接展示给商户/买家的业务错误。
type Error struct {
	Code string // 上游错误码，可为空
	Msg  string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return "[" + e.Code + "]" + e.Msg
	}
	return e.Msg
}

// Errorf 构造一个可展示的业务错误。
func NewError(code, msg string) *Error { return &Error{Code: code, Msg: msg} }

// ---------------------------------------------------------------- 回调

// NotifyRequest 是上游异步通知的原始请求（网关已读出 Body）。
type NotifyRequest struct {
	Channel *Channel
	Method  string
	Header  http.Header
	Query   url.Values
	Form    url.Values // application/x-www-form-urlencoded 时已解析
	Body    []byte
	TradeNo string // 回调 URL 路径所指订单在上游的商户订单号（同 Order.TradeNo），可为空（如代付回调、按通道登记的 Webhook）

	// APITradeNo 可选（追加字段）：同步跳转（Return）时，下单阶段保存下来的上游单号（PayResult.APITradeNo）；没有时为空。
	// 回跳参数里带的上游单号不可信，插件在执行扣款等动作之前应先与它比对。
	APITradeNo string
}

// Ack 是需要原样返回给上游的应答。
type Ack struct {
	Status      int
	ContentType string
	Body        []byte
}

// NotifyResult 是验签并解析后的通知内容。
//
// 约定：验签失败返回 error，且尽量同时返回带「失败应答」的 *NotifyResult（Ack 非空）；
// 验签成功但交易未成功（如等待付款）返回 Paid=nil、error=nil。
type NotifyResult struct {
	TradeNo string    // 通知报文中的商户订单号（即下单时的 Order.TradeNo）；网关据此核对 / 反查订单
	Paid    *PaidInfo // 非 nil 表示交易成功
	Ack     Ack
}

// ---------------------------------------------------------------- 插件接口

// Plugin 是所有通道必须实现的接口。
type Plugin interface {
	Info() Info
	// Submit 向上游下单。返回 ErrNeedOpenID / ErrNotSupported / *Error 或其它（视为系统错误）。
	Submit(ctx context.Context, req *PayRequest) (*PayResult, error)
	// Notify 验签并解析上游异步通知。
	Notify(ctx context.Context, req *NotifyRequest) (*NotifyResult, error)
}

// Returner 可选：验签并解析同步跳转（return_url）参数；未实现时网关以查库结果为准。
type Returner interface {
	Return(ctx context.Context, req *NotifyRequest) (*NotifyResult, error)
}

// Querier 可选：主动向上游查单（补单）。
type Querier interface {
	Query(ctx context.Context, ch *Channel, o *Order) (*PaidInfo, error) // 未支付返回 (nil, nil)
}

// Quoter 可选：以外币收款的插件在下单之前给出报价。
//
// 网关在调用 Submit 之前取得报价并保存进订单（之后经 Order.FX 传回），这样无论 Submit 成功、失败还是超时，
// 随后到来的支付结果都有报价可以核对；没有报价的外币实收不会入账。
// o.FX 非空时必须原样沿用它，不能按当前汇率重算；Submit 使用的金额必须与这里给出的一致。
type Quoter interface {
	Quote(ch *Channel, o *Order) (*FX, error)
}

// Closer 可选：关闭上游未支付订单。
type Closer interface {
	Close(ctx context.Context, ch *Channel, o *Order) error
}

// RefundStatus 是退款/代付的上游处理状态。
type RefundStatus int

const (
	StatusProcessing RefundStatus = 0
	StatusSuccess    RefundStatus = 1
	StatusFailed     RefundStatus = 2
	// StatusAbnormal 仅用于退款：上游已从商户号扣款，但没有退到买家（如微信 V3 ABNORMAL、V2 CHANGE，
	// 通常是买家账户 / 银行卡异常），需要在上游商户平台人工处理。平台不补偿、保留扣款，转人工确认。
	StatusAbnormal RefundStatus = 3
)

type RefundRequest struct {
	Channel  *Channel
	Order    *Order
	RefundNo string       // 平台退款单号（作为上游的商户退款单号，幂等键）
	Amount   money.Amount // 本次退款金额
	Reason   string

	// ForeignAmount 可选（追加字段）：订单以外币收款（Order.FX 非空）时本次退款对应的外币金额（最小货币单位），
	// 由网关按下单时的报价折算并保存（同一退款单号重试时不变），各笔累计不超过 Order.FX.Minor。
	// 为 0 时插件自行换算（兼容旧订单）。
	ForeignAmount int64
}

type RefundResult struct {
	Status      RefundStatus
	APIRefundNo string
	Msg         string
	// NotFound 仅用于 RefundQuery：上游查不到这笔退款（Status 同时为 StatusFailed）。
	// 「查不到」可能是请求根本没到上游，也可能是上游还没落库（刚发起的退款常见），与上游明确返回的
	// 「退款失败 / 已关闭」不同：交易核心对创建不久的退款把它当作处理中，过了保护期才按失败补偿。
	NotFound bool
}

// Refunder 可选：原路退款。实现应以 RefundNo 幂等；做不到时（上游协议没有退款单号）不要实现
// RefundIdempotent，交易核心就不会自动重发。
type Refunder interface {
	Refund(ctx context.Context, req *RefundRequest) (*RefundResult, error)
}

// RefundQuerier 可选：查询处理中的退款。
type RefundQuerier interface {
	RefundQuery(ctx context.Context, req *RefundRequest) (*RefundResult, error)
}

// RefundIdempotent 可选：插件没有 RefundQuerier 时，声明「用同一 RefundNo 重发 Refund 不会重复退款」。
// 只有返回 true 的插件，处理中的退款才会被自动用原单号重发以取得结果；否则结果未知的退款转为
// 「异常待人工」，由管理员到上游核实。重发得到的「失败」也不作为终态（可能是首次请求已经退过），同样转人工。
type RefundIdempotent interface {
	RefundIdempotent() bool
}

type TransferRequest struct {
	Channel *Channel
	BizNo   string       // 平台转账单号（幂等键）
	Type    string       // alipay / wxpay / bank
	Account string       // 收款账号（支付宝账号 / openid / 银行卡号）
	Name    string       // 收款人姓名，可为空
	Amount  money.Amount //
	Remark  string
}

type TransferResult struct {
	Status     RefundStatus
	APIOrderNo string
	Msg        string
	PaidAt     time.Time

	// Package 可选（追加字段）：需要收款人确认才能到账的转账（如微信「商家转账」的 WAIT_USER_CONFIRM），
	// 上游返回的确认凭据（微信为 package_info）。调用方需把它交给前端拉起收款确认页；
	// 在收款人确认之前 Status 一直是处理中，超期未确认上游会关单（查询得到失败）。
	Package string

	// NotFound 可选（追加字段）：TransferQuery 时上游明确答复查不到这个单号（Status 仍为处理中：可能是请求没有到达，
	// 也可能是上游还没落库或已超过可查期限）。与「上游确认仍在处理」区分开，供人工作废代付单时判断。
	NotFound bool
}

// Transferer 可选：代付到支付宝/微信/银行卡。实现必须以 BizNo 幂等。
type Transferer interface {
	Transfer(ctx context.Context, req *TransferRequest) (*TransferResult, error)
	TransferQuery(ctx context.Context, req *TransferRequest) (*TransferResult, error)
	// Balance 查询通道账户可用余额；不支持时返回 ErrNotSupported。
	Balance(ctx context.Context, ch *Channel) (money.Amount, error)
}

// Complaint 是上游的一条交易投诉。
type Complaint struct {
	ThirdID   string
	TradeNo   string // 上游记录的商户订单号（能取到时）；由调用方反查平台订单
	Kind      string
	Title     string
	Content   string
	Phone     string
	Amount    money.Amount
	Status    int // 0 待处理 1 处理中 2 已完成
	CreatedAt time.Time
	Detail    map[string]any
}

// Complainer 可选：交易投诉同步与处理。
type Complainer interface {
	ListComplaints(ctx context.Context, ch *Channel, since, until time.Time) ([]Complaint, error)
	ReplyComplaint(ctx context.Context, ch *Channel, thirdID, content string, images []string) error
	CompleteComplaint(ctx context.Context, ch *Channel, thirdID string) error
}

// ---------------------------------------------------------------- 分账

// 分账接收方类型（PSReceiver.Type）。
const (
	PSMerchant        = "merchant"         // 微信商户号
	PSPersonalOpenID  = "personal_openid"  // 微信个人 openid（相对通道 appid）
	PSAlipayUserID    = "alipay_userid"    // 支付宝用户号（2088 开头）
	PSAlipayLoginName = "alipay_loginname" // 支付宝登录号（邮箱 / 手机号）
)

// PSReceiver 是一个分账接收方。
type PSReceiver struct {
	Type     string // merchant | personal_openid | alipay_userid | alipay_loginname
	Account  string // 商户号 / openid / 支付宝用户号 / 支付宝登录号
	Name     string // 接收方名称：微信商户全称或个人姓名、支付宝账户实名；上游要求校验时必填
	Relation string // 与分账方的关系（上游枚举值，如微信的 PARTNER、SUPPLIER），为空由插件取默认值
}

// PSShare 是一笔分账明细：分给谁、分多少。
type PSShare struct {
	Receiver PSReceiver
	Amount   money.Amount
	Desc     string // 分账描述，为空由插件取默认文案
}

// ProfitShareRequest 是请求分账 / 查询分账的入参。
type ProfitShareRequest struct {
	Channel    *Channel
	Order      *Order    // 必须带 APITradeNo（上游按其定位已支付的交易）
	ShareNo    string    // 平台分账单号（作为上游的商户分账单号，幂等键）
	Receivers  []PSShare // 查询时可为空
	Finish     bool      // 分完后解冻剩余资金（之后该订单不能再分账）
	APIShareNo string    // 上游分账单号：ProfitShare 返回后由调用方保存，查询时回填，可为空
}

// PSShareResult 是单个接收方的分账结果。
type PSShareResult struct {
	Account string
	Amount  money.Amount // 上游未返回时为 0
	Status  RefundStatus
	Msg     string // 失败原因
}

// ProfitShareResult 是分账 / 回退的结果。
//
// Status 是整单结论：仍有接收方未出结果为处理中；全部失败为失败；其余为成功。
// 多个接收方可能部分成功，调用方应以 Receivers 逐个记账（上游未返回明细时为空）。
type ProfitShareResult struct {
	Status     RefundStatus
	APIShareNo string // 上游分账单号 / 回退单号
	Msg        string
	Receivers  []PSShareResult
}

// ProfitShareReturnRequest 是分账回退的入参：把已分给某接收方的资金退回分账方（通常在退款前执行）。
type ProfitShareReturnRequest struct {
	Channel    *Channel
	Order      *Order
	ReturnNo   string       // 平台回退单号（幂等键）
	ShareNo    string       // 原平台分账单号
	APIShareNo string       // 原上游分账单号，可为空
	Receiver   PSReceiver   // 从哪个接收方退回
	Amount     money.Amount // 回退金额
	Desc       string
}

// ProfitSharer 可选：订单分账。下单时须设置 PayRequest.ProfitSharing 让上游冻结资金。
//
// 返回约定与退款 / 代付一致（见各插件包注释）：
//   - (Result, nil)：上游给出了明确结论（成功 / 处理中 / 失败）；
//   - (nil, *Error)：请求未发出（参数或配置问题），可按失败处理；
//   - (nil, 其它 error)：超时、5xx、验签失败等，结果未知，须保持处理中并用原单号查询或重试。
//
// ProfitShare 必须以 ShareNo 幂等，ProfitShareReturn 必须以 ReturnNo 幂等；
// 回退处于处理中时，用相同参数再次调用 ProfitShareReturn 即可取得最新状态。
type ProfitSharer interface {
	// AddReceiver 向上游登记分账接收方（重复登记视为成功）。
	AddReceiver(ctx context.Context, ch *Channel, r PSReceiver) error
	// DeleteReceiver 解除分账接收方。
	DeleteReceiver(ctx context.Context, ch *Channel, r PSReceiver) error
	// ProfitShare 请求分账。
	ProfitShare(ctx context.Context, req *ProfitShareRequest) (*ProfitShareResult, error)
	// ProfitShareQuery 查询分账结果。
	ProfitShareQuery(ctx context.Context, req *ProfitShareRequest) (*ProfitShareResult, error)
	// ProfitShareReturn 分账回退。
	ProfitShareReturn(ctx context.Context, req *ProfitShareReturnRequest) (*ProfitShareResult, error)
	// ProfitShareFinish 完结分账：不再分账，解冻订单的剩余资金。shareNo 是本次完结操作的平台单号（幂等键）。
	ProfitShareFinish(ctx context.Context, ch *Channel, o *Order, shareNo string) error
}

// ---------------------------------------------------------------- 依赖与注册表

// Deps 是注入给插件的外部依赖。
type Deps struct {
	HTTP   *http.Client
	Logger *slog.Logger
	Now    func() time.Time

	// AllowInsecureHTTP（追加字段）允许要求 https 的插件使用 http:// 上游地址。
	// 仅用于开发测试：装配时取「非生产环境」（GOEPAY_ENV != prod），与 GOEPAY_SITE_URL 的规则一致。
	AllowInsecureHTTP bool
}

// WithDefaults 填充未设置的依赖。
func (d Deps) WithDefaults() Deps {
	if d.HTTP == nil {
		d.HTTP = &http.Client{Timeout: 15 * time.Second}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return d
}

var (
	mu       sync.RWMutex
	registry = map[string]Plugin{}
)

// Register 注册插件；重名会 panic（属于编程错误）。
func Register(p Plugin) {
	name := p.Info().Name
	mu.Lock()
	defer mu.Unlock()
	if _, dup := registry[name]; dup {
		panic("channel: duplicate plugin " + name)
	}
	registry[name] = p
}

// Get 按名称取插件。
func Get(name string) (Plugin, bool) {
	mu.RLock()
	defer mu.RUnlock()
	p, ok := registry[name]
	return p, ok
}

// All 返回全部已注册插件的描述，按名称排序。
func All() []Info {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Info, 0, len(registry))
	for _, p := range registry {
		out = append(out, p.Info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// CapsOf 计算插件实现了哪些可选能力。
func CapsOf(p Plugin) Capabilities {
	var c Capabilities
	_, c.Query = p.(Querier)
	_, c.Refund = p.(Refunder)
	_, c.Close = p.(Closer)
	_, c.Transfer = p.(Transferer)
	_, c.Complaint = p.(Complainer)
	_, c.ProfitShare = p.(ProfitSharer)
	return c
}

// Reset 清空注册表，仅供测试使用。
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	registry = map[string]Plugin{}
}
