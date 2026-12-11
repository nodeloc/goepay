package model

import (
	"encoding/json"
	"time"
)

// 账户与触达（短信、消息通知、快捷登录）的结构体、枚举与权限点。追加式：不改动既有定义。

// ---------------------------------------------------------------- 短信

// 短信发送结果（sms_logs.status）。
const (
	SMSSent   = 1
	SMSFailed = 2
)

// SMSLog 对应 sms_logs。手机号只有遮挡值与散列。
type SMSLog struct {
	ID         int64     `db:"id" json:"id"`
	Provider   string    `db:"provider" json:"provider"`
	Scene      string    `db:"scene" json:"scene"`
	PhoneMask  string    `db:"phone_mask" json:"phone_mask"`
	PhoneHash  string    `db:"phone_hash" json:"-"`
	TemplateID string    `db:"template_id" json:"template_id"`
	MerchantID int64     `db:"merchant_id" json:"merchant_id"`
	Status     int16     `db:"status" json:"status"`
	Error      string    `db:"error" json:"error"`
	RequestID  string    `db:"request_id" json:"request_id"`
	IP         string    `db:"ip" json:"ip"`
	CreatedAt  time.Time `db:"created_at" json:"created_at"`
}

// ---------------------------------------------------------------- 已验证的身份

// 身份提供方（merchant_identities.provider）。
const (
	IdentityWechat = "wechat"
	IdentityAlipay = "alipay"
	IdentityPhone  = "phone" // 已通过短信验证的手机号
)

// MerchantIdentity 对应 merchant_identities。
type MerchantIdentity struct {
	ID         int64     `db:"id" json:"id"`
	MerchantID int64     `db:"merchant_id" json:"merchant_id"`
	Provider   string    `db:"provider" json:"provider"`
	AppID      string    `db:"app_id" json:"app_id"`
	OpenID     string    `db:"open_id" json:"-"`
	Nickname   string    `db:"nickname" json:"nickname"`
	CreatedAt  time.Time `db:"created_at" json:"created_at"`
}

// ---------------------------------------------------------------- 消息通知

// 通知渠道（notice_receivers.kind）。
const (
	NoticeEmail    = "email"
	NoticeWecom    = "wecom"
	NoticeDingtalk = "dingtalk"
	NoticeTelegram = "telegram"
	NoticeWebhook  = "webhook"
)

// 事件状态（notice_events.status）。
const (
	NoticeEventPending    = 0
	NoticeEventDispatched = 1
)

// 投递状态（notice_deliveries.status）。
const (
	NoticePending   = 0
	NoticeDelivered = 1
	NoticeAbandoned = 2
)

// NoticeReceiver 对应 notice_receivers。Config 为密文。
type NoticeReceiver struct {
	ID         int64      `db:"id" json:"id"`
	MerchantID int64      `db:"merchant_id" json:"merchant_id"`
	Kind       string     `db:"kind" json:"kind"`
	Name       string     `db:"name" json:"name"`
	Config     string     `db:"config" json:"-"` // 密文
	Hint       string     `db:"hint" json:"hint"`
	Status     int16      `db:"status" json:"status"`
	LastAt     *time.Time `db:"last_at" json:"last_at"`
	LastError  string     `db:"last_error" json:"last_error"`
	CreatedAt  time.Time  `db:"created_at" json:"created_at"`
	UpdatedAt  time.Time  `db:"updated_at" json:"updated_at"`
}

// NoticeSubscription 对应 notice_subscriptions。
type NoticeSubscription struct {
	MerchantID  int64           `db:"merchant_id" json:"merchant_id"`
	Event       string          `db:"event" json:"event"`
	ReceiverIDs []int64         `db:"receiver_ids" json:"receiver_ids"`
	Params      json.RawMessage `db:"params" json:"params"`
	Enabled     bool            `db:"enabled" json:"enabled"`
	UpdatedAt   time.Time       `db:"updated_at" json:"updated_at"`
}

// NoticeTemplate 对应 notice_templates。
type NoticeTemplate struct {
	Event     string    `db:"event" json:"event"`
	Title     string    `db:"title" json:"title"`
	Content   string    `db:"content" json:"content"`
	UpdatedAt time.Time `db:"updated_at" json:"updated_at"`
}

// NoticeEvent 对应 notice_events（事件 outbox）。
type NoticeEvent struct {
	ID           int64           `db:"id" json:"id"`
	Event        string          `db:"event" json:"event"`
	MerchantID   int64           `db:"merchant_id" json:"merchant_id"`
	DedupeKey    string          `db:"dedupe_key" json:"dedupe_key"`
	Payload      json.RawMessage `db:"payload" json:"payload"`
	Status       int16           `db:"status" json:"status"`
	CreatedAt    time.Time       `db:"created_at" json:"created_at"`
	DispatchedAt *time.Time      `db:"dispatched_at" json:"dispatched_at"`
}

// NoticeDelivery 对应 notice_deliveries。
type NoticeDelivery struct {
	ID         int64           `db:"id" json:"id"`
	EventID    int64           `db:"event_id" json:"event_id"`
	Event      string          `db:"event" json:"event"`
	MerchantID int64           `db:"merchant_id" json:"merchant_id"`
	ReceiverID int64           `db:"receiver_id" json:"receiver_id"`
	Kind       string          `db:"kind" json:"kind"`
	Title      string          `db:"title" json:"title"`
	Content    string          `db:"content" json:"content"`
	Payload    json.RawMessage `db:"payload" json:"payload"`
	Status     int16           `db:"status" json:"status"`
	Attempts   int             `db:"attempts" json:"attempts"`
	NextAt     time.Time       `db:"next_at" json:"next_at"`
	LastAt     *time.Time      `db:"last_at" json:"last_at"`
	LastError  string          `db:"last_error" json:"last_error"`
	CreatedAt  time.Time       `db:"created_at" json:"created_at"`
}

// NoticeState 对应 notice_state。
type NoticeState struct {
	K         string    `db:"k" json:"k"`
	V         string    `db:"v" json:"v"`
	UpdatedAt time.Time `db:"updated_at" json:"updated_at"`
}

// ---------------------------------------------------------------- 权限点

// 账户与触达模块的管理员权限点。
const (
	PermMessagingView = "messaging.view" // 查看短信发送记录、通知接收地址与投递记录
	PermMessagingEdit = "messaging.edit" // 短信测试发送、管理平台通知接收地址与订阅、编辑消息模板、重发通知
)

func init() {
	RegisterPerms(
		PermDef{PermMessagingView, "消息", "查看短信记录、通知接收地址与投递记录"},
		PermDef{PermMessagingEdit, "消息", "短信测试发送、管理平台通知与消息模板、重发通知"},
	)
}
