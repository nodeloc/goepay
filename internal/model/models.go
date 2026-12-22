package model

import (
	"encoding/json"
	"time"

	"github.com/nodeloc/goepay/internal/money"
)

// ---------------------------------------------------------------- 系统

// SysConfig 对应 sys_config。is_secret 为 true 时 V 是密文。
type SysConfig struct {
	K         string    `db:"k" json:"k"`
	V         string    `db:"v" json:"v"`
	IsSecret  bool      `db:"is_secret" json:"is_secret"`
	UpdatedAt time.Time `db:"updated_at" json:"updated_at"`
}

// AdminUser 对应 admin_users。
type AdminUser struct {
	ID           int64      `db:"id" json:"id"`
	Username     string     `db:"username" json:"username"`
	PasswordHash string     `db:"password_hash" json:"-"`
	TOTPSecret   *string    `db:"totp_secret" json:"-"` // 密文
	TOTPEnabled  bool       `db:"totp_enabled" json:"totp_enabled"`
	IsSuper      bool       `db:"is_super" json:"is_super"`
	Permissions  []string   `db:"permissions" json:"permissions"`
	Status       int16      `db:"status" json:"status"`
	LastLoginAt  *time.Time `db:"last_login_at" json:"last_login_at"`
	LastLoginIP  *string    `db:"last_login_ip" json:"last_login_ip"`
	CreatedAt    time.Time  `db:"created_at" json:"created_at"`
	UpdatedAt    time.Time  `db:"updated_at" json:"updated_at"`
	// SessionVersion 是会话版本号：权限 / 超管身份 / 状态变化（触发器）、改密与重置二次验证时加一，
	// 已签发的会话与之不一致即失效（见 auth.RequireAdmin）。
	SessionVersion int64 `db:"session_version" json:"session_version"`
}

// AuditLog 对应 audit_logs。
type AuditLog struct {
	ID        int64           `db:"id" json:"id"`
	ActorType int16           `db:"actor_type" json:"actor_type"`
	ActorID   int64           `db:"actor_id" json:"actor_id"`
	Action    string          `db:"action" json:"action"`
	Target    string          `db:"target" json:"target"`
	Detail    json.RawMessage `db:"detail" json:"detail"`
	IP        string          `db:"ip" json:"ip"`
	CreatedAt time.Time       `db:"created_at" json:"created_at"`
}

// Announcement 对应 announcements。
type Announcement struct {
	ID        int64     `db:"id" json:"id"`
	Content   string    `db:"content" json:"content"`
	Color     string    `db:"color" json:"color"`
	Sort      int       `db:"sort" json:"sort"`
	Status    int16     `db:"status" json:"status"`
	CreatedAt time.Time `db:"created_at" json:"created_at"`
}

// Job 对应 jobs：任务开关与最近一次运行结果。
type Job struct {
	Name            string     `db:"name" json:"name"`
	Title           string     `db:"title" json:"title"`
	Enabled         bool       `db:"enabled" json:"enabled"`
	IntervalSeconds int        `db:"interval_seconds" json:"interval_seconds"`
	LastRunAt       *time.Time `db:"last_run_at" json:"last_run_at"`
	LastDurationMs  int        `db:"last_duration_ms" json:"last_duration_ms"`
	LastStatus      int16      `db:"last_status" json:"last_status"`
	LastError       string     `db:"last_error" json:"last_error"`
	NextRunAt       *time.Time `db:"next_run_at" json:"next_run_at"`
}

// ---------------------------------------------------------------- 支付方式 / 通道

// PayType 对应 pay_types。
type PayType struct {
	ID       int    `db:"id" json:"id"`
	Name     string `db:"name" json:"name"` // 调用值：alipay / wxpay ...
	ShowName string `db:"show_name" json:"show_name"`
	Device   int16  `db:"device" json:"device"`
	Sort     int    `db:"sort" json:"sort"`
	Status   int16  `db:"status" json:"status"`
}

// WxAccount 对应 wx_accounts（公众号 / 小程序）。
type WxAccount struct {
	ID        int64     `db:"id" json:"id"`
	Kind      int16     `db:"kind" json:"kind"`
	Name      string    `db:"name" json:"name"`
	AppID     string    `db:"appid" json:"appid"`
	AppSecret string    `db:"appsecret" json:"-"` // 密文
	Status    int16     `db:"status" json:"status"`
	CreatedAt time.Time `db:"created_at" json:"created_at"`
}

// Channel 对应 channels。Config 是密文 JSON（插件参数），由 service 层用 secret.Box.OpenJSON 解出。
type Channel struct {
	ID           int64         `db:"id" json:"id"`
	PayTypeID    int           `db:"pay_type_id" json:"pay_type_id"`
	Plugin       string        `db:"plugin" json:"plugin"`
	Name         string        `db:"name" json:"name"`
	Mode         int16         `db:"mode" json:"mode"`
	RateBP       money.BP      `db:"rate_bp" json:"rate_bp"`
	CostBP       money.BP      `db:"cost_bp" json:"cost_bp"`
	Status       int16         `db:"status" json:"status"`
	AppTypes     []string      `db:"app_types" json:"app_types"`
	Config       string        `db:"config" json:"-"` // 密文
	PayMin       *money.Amount `db:"pay_min" json:"pay_min"`
	PayMax       *money.Amount `db:"pay_max" json:"pay_max"`
	DayLimit     money.Amount  `db:"day_limit" json:"day_limit"`
	DayMaxOrders int           `db:"day_max_orders" json:"day_max_orders"`
	TimeStart    *int16        `db:"time_start" json:"time_start"`
	TimeStop     *int16        `db:"time_stop" json:"time_stop"`
	WxMPID       *int64        `db:"wx_mp_id" json:"wx_mp_id"`
	WxMiniID     *int64        `db:"wx_mini_id" json:"wx_mini_id"`
	LastPaidAt   *time.Time    `db:"last_paid_at" json:"last_paid_at"`
	CreatedAt    time.Time     `db:"created_at" json:"created_at"`
	UpdatedAt    time.Time     `db:"updated_at" json:"updated_at"`

	// 以下三列由 0003 迁移追加（分账与子通道）
	ProfitSharing  bool `db:"profit_sharing" json:"profit_sharing"`     // 该通道的订单参与分账
	SubRequired    bool `db:"sub_required" json:"sub_required"`         // 必须使用子通道
	SubSelfService bool `db:"sub_self_service" json:"sub_self_service"` // 允许商户自助添加子通道
}

// RollItem 是轮询组中的一项。
type RollItem struct {
	ChannelID int64 `json:"channel_id"`
	Weight    int   `json:"weight"`
}

// ChannelRoll 对应 channel_rolls。
type ChannelRoll struct {
	ID        int64      `db:"id" json:"id"`
	PayTypeID int        `db:"pay_type_id" json:"pay_type_id"`
	Name      string     `db:"name" json:"name"`
	Kind      int16      `db:"kind" json:"kind"`
	Items     []RollItem `db:"items" json:"items"`
	Status    int16      `db:"status" json:"status"`
}

// ---------------------------------------------------------------- 商户

// MerchantGroup 对应 merchant_groups。ID 0 为默认组。
type MerchantGroup struct {
	ID        int64           `db:"id" json:"id"`
	Name      string          `db:"name" json:"name"`
	Remark    string          `db:"remark" json:"remark"`
	Sort      int             `db:"sort" json:"sort"`
	Settings  json.RawMessage `db:"settings" json:"settings"`
	CreatedAt time.Time       `db:"created_at" json:"created_at"`
}

// GroupPayRule 对应 group_pay_rules：组内某支付方式的路由规则。
type GroupPayRule struct {
	GroupID   int64     `db:"group_id" json:"group_id"`
	PayTypeID int       `db:"pay_type_id" json:"pay_type_id"`
	Mode      int16     `db:"mode" json:"mode"`
	ChannelID *int64    `db:"channel_id" json:"channel_id"`
	RollID    *int64    `db:"roll_id" json:"roll_id"`
	RateBP    *money.BP `db:"rate_bp" json:"rate_bp"` // nil = 使用通道费率
}

// Merchant 对应 merchants。ID 即对外的 pid。
type Merchant struct {
	ID              int64           `db:"id" json:"id"`
	GroupID         int64           `db:"group_id" json:"group_id"`
	ParentID        int64           `db:"parent_id" json:"parent_id"`
	APIKey          string          `db:"api_key" json:"-"` // 密文
	KeyType         int16           `db:"key_type" json:"key_type"`
	PublicKey       string          `db:"public_key" json:"public_key"`
	PasswordHash    string          `db:"password_hash" json:"-"`
	Email           *string         `db:"email" json:"email"`
	EmailUnverified bool            `db:"email_unverified" json:"email_unverified"` // 邮箱从未验证过归属（注册时未要求邮箱验证码）
	Phone           *string         `db:"phone" json:"phone"`
	QQ              string          `db:"qq" json:"qq"`
	SiteURL         string          `db:"site_url" json:"site_url"`
	Balance         money.Amount    `db:"balance" json:"balance"`
	SettleType      int16           `db:"settle_type" json:"settle_type"`
	SettleAccount   string          `db:"settle_account" json:"settle_account"`
	SettleName      string          `db:"settle_name" json:"settle_name"`
	Status          int16           `db:"status" json:"status"`
	PayStatus       int16           `db:"pay_status" json:"pay_status"`
	SettleStatus    int16           `db:"settle_status" json:"settle_status"`
	RefundEnabled   bool            `db:"refund_enabled" json:"refund_enabled"`
	TransferEnabled bool            `db:"transfer_enabled" json:"transfer_enabled"`
	KeyLogin        bool            `db:"key_login" json:"key_login"`
	FeeMode         int16           `db:"fee_mode" json:"fee_mode"`
	PayMin          *money.Amount   `db:"pay_min" json:"pay_min"`
	PayMax          *money.Amount   `db:"pay_max" json:"pay_max"`
	TOTPSecret      *string         `db:"totp_secret" json:"-"` // 密文
	TOTPEnabled     bool            `db:"totp_enabled" json:"totp_enabled"`
	Settings        json.RawMessage `db:"settings" json:"settings"`
	Remark          string          `db:"remark" json:"remark"`
	LastLoginAt     *time.Time      `db:"last_login_at" json:"last_login_at"`
	CreatedAt       time.Time       `db:"created_at" json:"created_at"`
	UpdatedAt       time.Time       `db:"updated_at" json:"updated_at"`
}

// MerchantDomain 对应 merchant_domains。
type MerchantDomain struct {
	ID         int64     `db:"id" json:"id"`
	MerchantID int64     `db:"merchant_id" json:"merchant_id"`
	Domain     string    `db:"domain" json:"domain"`
	Status     int16     `db:"status" json:"status"`
	CreatedAt  time.Time `db:"created_at" json:"created_at"`
}

// InviteCode 对应 invite_codes。
type InviteCode struct {
	ID        int64      `db:"id" json:"id"`
	Code      string     `db:"code" json:"code"`
	Status    int16      `db:"status" json:"status"`
	UsedBy    *int64     `db:"used_by" json:"used_by"`
	CreatedAt time.Time  `db:"created_at" json:"created_at"`
	UsedAt    *time.Time `db:"used_at" json:"used_at"`
	OwnerID   int64      `db:"owner_id" json:"owner_id"` // 归属商户（0 = 平台发放）；迁移 0004 追加
}

// ---------------------------------------------------------------- 订单

// Order 对应 orders。
type Order struct {
	TradeNo        string          `db:"trade_no" json:"trade_no"`
	OutTradeNo     string          `db:"out_trade_no" json:"out_trade_no"`
	APITradeNo     string          `db:"api_trade_no" json:"api_trade_no"`
	MerchantID     int64           `db:"merchant_id" json:"merchant_id"`
	BizType        int16           `db:"biz_type" json:"biz_type"`
	PayTypeID      int             `db:"pay_type_id" json:"pay_type_id"`
	ChannelID      int64           `db:"channel_id" json:"channel_id"`
	Name           string          `db:"name" json:"name"`
	Amount         money.Amount    `db:"amount" json:"amount"`                   // 订单金额
	PayAmount      money.Amount    `db:"pay_amount" json:"pay_amount"`           // 买家实付
	MerchantAmount money.Amount    `db:"merchant_amount" json:"merchant_amount"` // 商户应得
	Profit         money.Amount    `db:"profit" json:"profit"`
	Refunded       money.Amount    `db:"refunded" json:"refunded"`
	RateBP         money.BP        `db:"rate_bp" json:"rate_bp"`
	ChannelMode    int16           `db:"channel_mode" json:"channel_mode"`
	Status         int16           `db:"status" json:"status"`
	NotifyURL      string          `db:"notify_url" json:"notify_url"`
	ReturnURL      string          `db:"return_url" json:"return_url"`
	Param          string          `db:"param" json:"param"`
	SignVersion    int16           `db:"sign_version" json:"sign_version"`
	ClientIP       string          `db:"client_ip" json:"client_ip"`
	Device         string          `db:"device" json:"device"`
	Domain         string          `db:"domain" json:"domain"`
	Buyer          string          `db:"buyer" json:"buyer"`
	Ext            json.RawMessage `db:"ext" json:"ext"`
	CreatedAt      time.Time       `db:"created_at" json:"created_at"`
	ExpireAt       *time.Time      `db:"expire_at" json:"expire_at"`
	PaidAt         *time.Time      `db:"paid_at" json:"paid_at"`
	ClosedAt       *time.Time      `db:"closed_at" json:"closed_at"`
	TradeDate      Date            `db:"trade_date" json:"trade_date"`

	SubChannelID int64 `db:"sub_channel_id" json:"sub_channel_id"` // 下单时选中的子通道，0 = 未使用（0003 迁移追加）
	Province     int16 `db:"province" json:"province"`             // 买家 IP 所在省份（GB/T 2260 两位代码，0 = 未知；0009 迁移追加）

	// UpstreamNo 是发给上游通道的商户订单号（0014 迁移追加）：下单时按系统配置「上游订单号前缀」定为 前缀 + TradeNo，
	// 之后不再变化；空串表示沿用 TradeNo（升级前的订单、未设置前缀时下的订单）。读取一律经 UpstreamTradeNo。
	UpstreamNo string `db:"upstream_no" json:"upstream_no"`
}

// Intercepted 表示这笔订单支付成功后被风控拦截（黑名单买家自动退款）：不通知商户，也不给出签名的支付成功参数。
func (o *Order) Intercepted() bool {
	if len(o.Ext) == 0 {
		return false
	}
	var m struct {
		Intercepted bool `json:"intercepted"`
	}
	return json.Unmarshal(o.Ext, &m) == nil && m.Intercepted
}

// UpstreamTradeNo 返回这笔订单在上游通道那边的商户订单号（out_trade_no）：下单、查单、关单、退款、分账都用它，
// 上游通知 / 查单结果里的商户订单号也必须与它一致。商户接口、商户回调与买家页面仍然只使用 TradeNo。
func (o *Order) UpstreamTradeNo() string {
	if o.UpstreamNo != "" {
		return o.UpstreamNo
	}
	return o.TradeNo
}

// MaxUpstreamPrefixLen 是「上游订单号前缀」的最大长度：前缀 + 19 位平台订单号不超过 27 位，
// 低于各上游对商户订单号的长度限制（微信 32、支付宝 64）。
const MaxUpstreamPrefixLen = 8

// ValidUpstreamPrefix 判断上游订单号前缀是否合法：字母开头，只含字母与数字，1 到 MaxUpstreamPrefixLen 位。
// 字母开头保证带前缀的单号不会与纯数字的平台订单号（以及其它易支付系统的订单号）相同。
func ValidUpstreamPrefix(p string) bool {
	if len(p) == 0 || len(p) > MaxUpstreamPrefixLen {
		return false
	}
	for i := 0; i < len(p); i++ {
		c := p[i]
		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !letter && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// IsClosed 订单是否已关闭（未支付且 closed_at 非空）。
func (o *Order) IsClosed() bool { return o.Status == OrderUnpaid && o.ClosedAt != nil }

// Refundable 返回剩余可退金额。
func (o *Order) Refundable() money.Amount { return o.PayAmount - o.Refunded }

// Refund 对应 refunds。
type Refund struct {
	RefundNo     string       `db:"refund_no" json:"refund_no"`
	OutRefundNo  string       `db:"out_refund_no" json:"out_refund_no"`
	TradeNo      string       `db:"trade_no" json:"trade_no"`
	MerchantID   int64        `db:"merchant_id" json:"merchant_id"`
	Amount       money.Amount `db:"amount" json:"amount"`
	DeductAmount money.Amount `db:"deduct_amount" json:"deduct_amount"`
	Status       int16        `db:"status" json:"status"`
	APIRefundNo  string       `db:"api_refund_no" json:"api_refund_no"`
	Source       int16        `db:"source" json:"source"`
	Operator     string       `db:"operator" json:"operator"`
	ErrMsg       string       `db:"err_msg" json:"err_msg"`
	Reason       string       `db:"reason" json:"reason"` // 发给上游的退款原因；重发时必须与首次一致
	CreatedAt    time.Time    `db:"created_at" json:"created_at"`
	FinishedAt   *time.Time   `db:"finished_at" json:"finished_at"`
	CheckedAt    *time.Time   `db:"checked_at" json:"checked_at"` // 任务最近一次向上游查询的时间（轮转用）
}

// NotifyTask 对应 notify_tasks（商户回调 outbox）。
type NotifyTask struct {
	ID         int64      `db:"id" json:"id"`
	TradeNo    string     `db:"trade_no" json:"trade_no"`
	MerchantID int64      `db:"merchant_id" json:"merchant_id"`
	Status     int16      `db:"status" json:"status"`
	Attempts   int        `db:"attempts" json:"attempts"`
	NextAt     time.Time  `db:"next_at" json:"next_at"`
	LastAt     *time.Time `db:"last_at" json:"last_at"`
	LastCode   int        `db:"last_code" json:"last_code"`
	LastError  string     `db:"last_error" json:"last_error"`
	CreatedAt  time.Time  `db:"created_at" json:"created_at"`
}

// ---------------------------------------------------------------- 资金

// BalanceRecord 对应 balance_records（余额流水）。
type BalanceRecord struct {
	ID            int64        `db:"id" json:"id"`
	MerchantID    int64        `db:"merchant_id" json:"merchant_id"`
	Direction     int16        `db:"direction" json:"direction"`
	Amount        money.Amount `db:"amount" json:"amount"`
	BalanceBefore money.Amount `db:"balance_before" json:"balance_before"`
	BalanceAfter  money.Amount `db:"balance_after" json:"balance_after"`
	BizType       string       `db:"biz_type" json:"biz_type"`
	TradeNo       string       `db:"trade_no" json:"trade_no"`
	Remark        string       `db:"remark" json:"remark"`
	CreatedAt     time.Time    `db:"created_at" json:"created_at"`
	EntryID       *int64       `db:"entry_id" json:"entry_id"` // 关联的记账凭证（0007 之前的历史流水为空）
}

// SettleBatch 对应 settle_batches。
type SettleBatch struct {
	BatchNo     string       `db:"batch_no" json:"batch_no"`
	TotalAmount money.Amount `db:"total_amount" json:"total_amount"`
	Count       int          `db:"count" json:"count"`
	Status      int16        `db:"status" json:"status"`
	CreatedAt   time.Time    `db:"created_at" json:"created_at"`
}

// Settlement 对应 settlements。
type Settlement struct {
	ID         int64        `db:"id" json:"id"`
	MerchantID int64        `db:"merchant_id" json:"merchant_id"`
	BatchNo    string       `db:"batch_no" json:"batch_no"`
	Auto       bool         `db:"auto" json:"auto"`
	SettleType int16        `db:"settle_type" json:"settle_type"`
	Account    string       `db:"account" json:"account"`
	Name       string       `db:"name" json:"name"`
	Amount     money.Amount `db:"amount" json:"amount"`
	Fee        money.Amount `db:"fee" json:"fee"`
	RealAmount money.Amount `db:"real_amount" json:"real_amount"`
	Status     int16        `db:"status" json:"status"`
	TransferNo string       `db:"transfer_no" json:"transfer_no"`
	Result     string       `db:"result" json:"result"`
	CreatedAt  time.Time    `db:"created_at" json:"created_at"`
	FinishedAt *time.Time   `db:"finished_at" json:"finished_at"`
}

// Transfer 对应 transfers（代付 / 转账）。
type Transfer struct {
	BizNo      string       `db:"biz_no" json:"biz_no"`
	OutBizNo   string       `db:"out_biz_no" json:"out_biz_no"`
	MerchantID int64        `db:"merchant_id" json:"merchant_id"`
	PayType    string       `db:"pay_type" json:"pay_type"`
	ChannelID  int64        `db:"channel_id" json:"channel_id"`
	Account    string       `db:"account" json:"account"`
	Name       string       `db:"name" json:"name"`
	Amount     money.Amount `db:"amount" json:"amount"`
	CostAmount money.Amount `db:"cost_amount" json:"cost_amount"`
	Status     int16        `db:"status" json:"status"`
	APIOrderNo string       `db:"api_order_no" json:"api_order_no"`
	Source     int16        `db:"source" json:"source"`
	Remark     string       `db:"remark" json:"remark"`
	Result     string       `db:"result" json:"result"`
	CreatedAt  time.Time    `db:"created_at" json:"created_at"`
	PaidAt     *time.Time   `db:"paid_at" json:"paid_at"`
	CheckedAt  *time.Time   `db:"checked_at" json:"checked_at"` // 任务最近一次向上游查询的时间（轮转用）
	// ConfirmPackage 是需要收款人确认才能到账的转账（微信商家转账）上游返回的确认凭据，只在处理中时有值。
	ConfirmPackage string `db:"confirm_package" json:"confirm_package"`
}

// ---------------------------------------------------------------- 风控 / 投诉

// Blacklist 对应 blacklist。
type Blacklist struct {
	ID        int64      `db:"id" json:"id"`
	Kind      int16      `db:"kind" json:"kind"`
	Content   string     `db:"content" json:"content"`
	Remark    string     `db:"remark" json:"remark"`
	ExpireAt  *time.Time `db:"expire_at" json:"expire_at"`
	CreatedAt time.Time  `db:"created_at" json:"created_at"`
}

// RiskEvent 对应 risk_events。
type RiskEvent struct {
	ID         int64     `db:"id" json:"id"`
	MerchantID int64     `db:"merchant_id" json:"merchant_id"`
	Kind       string    `db:"kind" json:"kind"`
	Content    string    `db:"content" json:"content"`
	URL        string    `db:"url" json:"url"`
	CreatedAt  time.Time `db:"created_at" json:"created_at"`
}

// Complaint 对应 complaints。
type Complaint struct {
	ID         int64           `db:"id" json:"id"`
	ChannelID  int64           `db:"channel_id" json:"channel_id"`
	MerchantID int64           `db:"merchant_id" json:"merchant_id"`
	TradeNo    string          `db:"trade_no" json:"trade_no"`
	ThirdID    string          `db:"third_id" json:"third_id"`
	Kind       string          `db:"kind" json:"kind"`
	Title      string          `db:"title" json:"title"`
	Content    string          `db:"content" json:"content"`
	Phone      string          `db:"phone" json:"phone"`
	Amount     money.Amount    `db:"amount" json:"amount"`
	Status     int16           `db:"status" json:"status"`
	Detail     json.RawMessage `db:"detail" json:"detail"`
	CreatedAt  time.Time       `db:"created_at" json:"created_at"`
	UpdatedAt  time.Time       `db:"updated_at" json:"updated_at"`
}

// ComplaintReply 对应 complaint_replies。
type ComplaintReply struct {
	ID          int64           `db:"id" json:"id"`
	ComplaintID int64           `db:"complaint_id" json:"complaint_id"`
	AuthorType  int16           `db:"author_type" json:"author_type"`
	Author      string          `db:"author" json:"author"`
	Content     string          `db:"content" json:"content"`
	Images      json.RawMessage `db:"images" json:"images"`
	CreatedAt   time.Time       `db:"created_at" json:"created_at"`
}

// ---------------------------------------------------------------- 统计

// StatsDaily 对应 stats_daily（按日 × 商户 × 通道 × 支付方式聚合）。
type StatsDaily struct {
	Day            Date         `db:"day" json:"day"`
	MerchantID     int64        `db:"merchant_id" json:"merchant_id"`
	ChannelID      int64        `db:"channel_id" json:"channel_id"`
	PayTypeID      int          `db:"pay_type_id" json:"pay_type_id"`
	OrderCount     int          `db:"order_count" json:"order_count"`
	PaidCount      int          `db:"paid_count" json:"paid_count"`
	PaidAmount     money.Amount `db:"paid_amount" json:"paid_amount"`
	MerchantAmount money.Amount `db:"merchant_amount" json:"merchant_amount"`
	Profit         money.Amount `db:"profit" json:"profit"`
	RefundCount    int          `db:"refund_count" json:"refund_count"`
	RefundAmount   money.Amount `db:"refund_amount" json:"refund_amount"`
}
