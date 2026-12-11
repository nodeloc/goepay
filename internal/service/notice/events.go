package notice

// 事件目录：事件种类、适用范围、模板变量、订阅参数与内置默认模板。

// 事件种类（notice_events.event、notice_subscriptions.event）。
const (
	// 商户事件
	EventOrderPaid      = "order_paid"      // 订单支付成功
	EventSettleResult   = "settle_result"   // 结算打款结果
	EventTransferResult = "transfer_result" // 代付结果
	EventRefundResult   = "refund_result"   // 退款结果
	EventComplaintNew   = "complaint_new"   // 新投诉
	EventBalanceLow     = "balance_low"     // 余额低于阈值
	EventLogin          = "login"           // 登录提醒
	EventDomainReview   = "domain_review"   // 授权域名审核结果
	EventRealnameReview = "realname_review" // 实名认证审核结果

	// 平台事件（发给管理员）
	EventAdminBigOrder    = "admin_big_order"    // 大额订单
	EventAdminChannelFail = "admin_channel_fail" // 通道连续失败
	EventAdminPending     = "admin_pending"      // 新的待审核事项
	EventAdminComplaint   = "admin_complaint"    // 新投诉（全平台）
	EventAdminLedger      = "admin_ledger"       // 账本对账发现不一致
	EventAdminSecurity    = "admin_security"     // 安全告警：设置商户公钥、开启代付、登录锁定等
)

// 事件适用范围。
const (
	ScopeMerchant = "merchant"
	ScopePlatform = "platform"
)

// 订阅参数的类型。
const (
	ParamAmount = "amount" // 元字符串，如 "100.00"
	ParamInt    = "int"
	ParamBool   = "bool" // "1" / "0"
)

// 订阅参数键。
const (
	ParamMinAmount = "min_amount" // 金额门槛（含）：order_paid / admin_big_order
	ParamThreshold = "threshold"  // 余额阈值：balance_low
	ParamNewIPOnly = "new_ip_only"
	ParamCount     = "count" // 连续未成功的订单笔数：admin_channel_fail
)

// Var 是模板变量。
type Var struct {
	Name  string `json:"name"`
	Title string `json:"title"`
}

// ParamDef 是订阅参数定义。
type ParamDef struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Type     string `json:"type"`
	Default  string `json:"default"`
	Required bool   `json:"required"`
	Note     string `json:"note,omitempty"`
}

// EventDef 描述一种事件。
type EventDef struct {
	Key            string     `json:"key"`
	Title          string     `json:"title"`
	Scope          string     `json:"scope"`
	Note           string     `json:"note,omitempty"`
	Vars           []Var      `json:"vars"`
	Params         []ParamDef `json:"params"`
	DefaultTitle   string     `json:"default_title"`
	DefaultContent string     `json:"default_content"`
}

// 所有模板都可以使用的公共变量。
var commonVars = []Var{
	{"site_name", "站点名称"}, {"event_title", "事件名称"}, {"merchant_id", "商户 ID"}, {"time", "发生时间"},
}

var events = []EventDef{
	{
		Key: EventOrderPaid, Title: "订单支付成功", Scope: ScopeMerchant,
		Vars: []Var{{"trade_no", "平台订单号"}, {"out_trade_no", "商户订单号"}, {"name", "商品名称"},
			{"amount", "订单金额"}, {"pay_amount", "实付金额"}, {"pay_type", "支付方式"}},
		Params: []ParamDef{{Key: ParamMinAmount, Title: "金额不低于（元）", Type: ParamAmount, Default: "0",
			Note: "只通知不低于该金额的订单，0 表示全部"}},
		DefaultTitle:   "收到一笔 {amount} 元的付款",
		DefaultContent: "订单已支付成功。\n商品：{name}\n金额：{amount} 元（实付 {pay_amount} 元）\n支付方式：{pay_type}\n平台订单号：{trade_no}\n商户订单号：{out_trade_no}\n时间：{time}",
	},
	{
		Key: EventSettleResult, Title: "结算打款结果", Scope: ScopeMerchant,
		Vars: []Var{{"settle_id", "结算单 ID"}, {"amount", "结算金额"}, {"fee", "手续费"}, {"real_amount", "实际到账"},
			{"account", "收款账号（遮挡）"}, {"status", "结果"}, {"result", "说明"}},
		DefaultTitle:   "结算{status}：{real_amount} 元",
		DefaultContent: "您的结算单 #{settle_id} {status}。\n结算金额：{amount} 元，手续费 {fee} 元，实际到账 {real_amount} 元\n收款账号：{account}\n说明：{result}\n时间：{time}",
	},
	{
		Key: EventTransferResult, Title: "代付结果", Scope: ScopeMerchant,
		Vars: []Var{{"biz_no", "代付单号"}, {"out_biz_no", "商户代付单号"}, {"amount", "金额"},
			{"account", "收款账号（遮挡）"}, {"name", "收款人"}, {"status", "结果"}, {"result", "说明"}},
		DefaultTitle:   "代付{status}：{amount} 元",
		DefaultContent: "代付单 {biz_no} {status}。\n金额：{amount} 元\n收款人：{name}（{account}）\n商户单号：{out_biz_no}\n说明：{result}\n时间：{time}",
	},
	{
		Key: EventRefundResult, Title: "退款结果", Scope: ScopeMerchant,
		Vars: []Var{{"refund_no", "退款单号"}, {"trade_no", "平台订单号"}, {"out_trade_no", "商户订单号"},
			{"name", "商品名称"}, {"amount", "退款金额"}, {"status", "结果"}, {"reason", "失败原因"}},
		DefaultTitle:   "退款{status}：{amount} 元",
		DefaultContent: "订单 {trade_no}（{name}）的退款{status}。\n退款金额：{amount} 元\n退款单号：{refund_no}\n商户订单号：{out_trade_no}\n原因：{reason}\n时间：{time}",
	},
	{
		Key: EventComplaintNew, Title: "新投诉", Scope: ScopeMerchant,
		Vars: []Var{{"complaint_id", "投诉 ID"}, {"trade_no", "平台订单号"}, {"title", "投诉标题"},
			{"kind", "投诉类型"}, {"amount", "涉及金额"}},
		DefaultTitle:   "您有一条新的投诉",
		DefaultContent: "订单 {trade_no} 收到买家投诉，请尽快登录商户中心处理。\n标题：{title}\n类型：{kind}\n涉及金额：{amount} 元\n时间：{time}",
	},
	{
		Key: EventBalanceLow, Title: "余额预警", Scope: ScopeMerchant,
		Vars: []Var{{"balance", "当前余额"}, {"threshold", "预警阈值"}},
		Params: []ParamDef{{Key: ParamThreshold, Title: "余额低于（元）时提醒", Type: ParamAmount, Required: true,
			Note: "余额跌破阈值时提醒一次，回到阈值以上后重新生效"}},
		DefaultTitle:   "账户余额不足 {threshold} 元",
		DefaultContent: "您的账户余额为 {balance} 元，已低于预警阈值 {threshold} 元，请留意代付与结算等需要余额的业务。\n时间：{time}",
	},
	{
		Key: EventLogin, Title: "登录提醒", Scope: ScopeMerchant,
		Vars: []Var{{"ip", "登录 IP"}, {"method", "登录方式"}, {"account", "登录账号（遮挡）"}},
		Params: []ParamDef{{Key: ParamNewIPOnly, Title: "仅新 IP 登录时提醒", Type: ParamBool, Default: "1",
			Note: "开启后只在近 90 天内没有用过的 IP 登录时提醒"}},
		DefaultTitle:   "账号登录提醒",
		DefaultContent: "您的商户账号刚刚通过{method}登录。\nIP：{ip}\n时间：{time}\n如非本人操作，请立即修改密码并下线其它会话。",
	},
	{
		Key: EventDomainReview, Title: "授权域名审核结果", Scope: ScopeMerchant,
		Vars:           []Var{{"domain", "域名"}, {"status", "审核结果"}},
		DefaultTitle:   "域名 {domain} 审核{status}",
		DefaultContent: "您提交的授权域名 {domain} 审核{status}。\n时间：{time}",
	},
	{
		Key: EventRealnameReview, Title: "实名认证审核结果", Scope: ScopeMerchant,
		Vars:           []Var{{"status", "审核结果"}, {"reason", "驳回原因"}},
		DefaultTitle:   "实名认证审核{status}",
		DefaultContent: "您的实名认证申请审核{status}。\n说明：{reason}\n时间：{time}",
	},
	{
		Key: EventAdminBigOrder, Title: "大额订单", Scope: ScopePlatform,
		Vars: []Var{{"trade_no", "平台订单号"}, {"name", "商品名称"}, {"amount", "订单金额"}, {"pay_amount", "实付金额"},
			{"pay_type", "支付方式"}, {"channel", "通道"}},
		Params:         []ParamDef{{Key: ParamMinAmount, Title: "金额不低于（元）", Type: ParamAmount, Required: true}},
		DefaultTitle:   "大额订单：{amount} 元",
		DefaultContent: "商户 {merchant_id} 的订单 {trade_no} 已支付 {amount} 元（实付 {pay_amount} 元）。\n商品：{name}\n支付方式：{pay_type}，通道：{channel}\n时间：{time}",
	},
	{
		Key: EventAdminChannelFail, Title: "通道连续失败", Scope: ScopePlatform,
		Note: "通道最近连续 N 笔订单都没有支付成功（不含 10 分钟内的新订单）；同一通道 6 小时内只提醒一次",
		Vars: []Var{{"channel_id", "通道 ID"}, {"channel", "通道名称"}, {"count", "连续笔数"}},
		Params: []ParamDef{{Key: ParamCount, Title: "连续未成功笔数", Type: ParamInt, Default: "20",
			Note: "取值 5～500"}},
		DefaultTitle:   "通道「{channel}」可能异常",
		DefaultContent: "通道 #{channel_id}「{channel}」最近连续 {count} 笔订单都没有支付成功，请检查通道配置与上游状态。\n时间：{time}",
	},
	{
		Key: EventAdminPending, Title: "待审核事项", Scope: ScopePlatform,
		Vars: []Var{{"merchants", "待审核商户"}, {"domains", "待审核域名"}, {"settles", "结算申请"},
			{"realnames", "实名申请"}, {"total", "合计"}},
		DefaultTitle:   "新增 {total} 项待审核事项",
		DefaultContent: "新增待处理事项：商户注册 {merchants}、授权域名 {domains}、结算申请 {settles}、实名认证 {realnames}。\n请登录管理后台处理。\n时间：{time}",
	},
	{
		Key: EventAdminComplaint, Title: "新投诉（全平台）", Scope: ScopePlatform,
		Vars: []Var{{"complaint_id", "投诉 ID"}, {"trade_no", "平台订单号"}, {"title", "投诉标题"},
			{"kind", "投诉类型"}, {"amount", "涉及金额"}},
		DefaultTitle:   "新投诉：订单 {trade_no}",
		DefaultContent: "商户 {merchant_id} 的订单 {trade_no} 收到投诉。\n标题：{title}\n类型：{kind}\n涉及金额：{amount} 元\n时间：{time}",
	},
	{
		Key: EventAdminLedger, Title: "账本对账异常", Scope: ScopePlatform,
		Note:           "每日对账（或后台手动对账）发现借贷不平、商户余额与账本不一致等问题时提醒",
		Vars:           []Var{{"check_id", "对账记录 ID"}, {"count", "问题数"}, {"summary", "问题摘要"}},
		DefaultTitle:   "账本对账发现 {count} 处不一致",
		DefaultContent: "对账记录 #{check_id}：{summary}\n请登录管理后台「财务 / 总账」查看详情。\n时间：{time}",
	},
	{
		Key: EventAdminSecurity, Title: "安全告警", Scope: ScopePlatform,
		Note:           "管理员设置商户 RSA 公钥、开启商户代付，或管理员 / 商户账号因登录失败过多被锁定、动态验证码连续错误时提醒",
		Vars:           []Var{{"action", "事件"}, {"target", "对象"}, {"operator", "操作人"}, {"ip", "来源 IP"}, {"detail", "说明"}},
		DefaultTitle:   "安全告警：{action}",
		DefaultContent: "{action}\n对象：{target}\n操作人：{operator}\n来源 IP：{ip}\n说明：{detail}\n时间：{time}\n如非预期操作，请立即核查。",
	},
}

var eventByKey = func() map[string]*EventDef {
	m := make(map[string]*EventDef, len(events))
	for i := range events {
		m[events[i].Key] = &events[i]
	}
	return m
}()

// Event 返回事件定义；未知事件返回 nil。
func Event(key string) *EventDef { return eventByKey[key] }

// Events 返回某范围的事件定义（scope 为空返回全部），按目录顺序。返回值是副本，模板变量含公共变量。
func Events(scope string) []EventDef {
	out := make([]EventDef, 0, len(events))
	for _, e := range events {
		if scope != "" && e.Scope != scope {
			continue
		}
		e.Vars = append(append([]Var(nil), commonVars...), e.Vars...)
		if e.Params == nil {
			e.Params = []ParamDef{}
		}
		out = append(out, e)
	}
	return out
}

func scopeOf(merchantID int64) string {
	if merchantID == 0 {
		return ScopePlatform
	}
	return ScopeMerchant
}
