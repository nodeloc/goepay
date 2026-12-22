package merchant

import (
	"encoding/json"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/account"
)

// 对外 DTO。字段名与数据库列名一致；这里列出的就是商户能看到的全部字段——
// password_hash、totp_secret、api_key 密文、平台利润（profit）、通道 ID / 成本等内部字段一律不出现。

func validNo(s string) bool { return account.ValidNo(s) }

// ---------------------------------------------------------------- 商户

// sessionMerchant 是 /auth/session 里的商户摘要。
type sessionMerchant struct {
	ID              int64        `json:"id"`
	Name            string       `json:"name"` // 展示名：邮箱 > 手机号 > 商户号
	Email           *string      `json:"email"`
	EmailUnverified bool         `json:"email_unverified"` // 邮箱从未验证过归属：验证前不能绑定其它登录方式 / 开启密钥登录
	Phone           *string      `json:"phone"`
	Status          int16        `json:"status"`
	Balance         money.Amount `json:"balance"`
	GroupID         int64        `json:"group_id"`
	TOTPEnabled     bool         `json:"totp_enabled"`
	HasPassword     bool         `json:"has_password"`
	KeyLogin        bool         `json:"key_login"`
	RefundEnabled   bool         `json:"refund_enabled"`
	TransferEnabled bool         `json:"transfer_enabled"`
}

func toSessionMerchant(m *model.Merchant) sessionMerchant {
	return sessionMerchant{
		ID: m.ID, Name: account.DisplayName(m), Email: m.Email, Phone: m.Phone, Status: m.Status, Balance: m.Balance,
		EmailUnverified: m.EmailUnverified && m.Email != nil && *m.Email != "",
		GroupID:         m.GroupID, TOTPEnabled: m.TOTPEnabled, HasPassword: m.PasswordHash != "", KeyLogin: m.KeyLogin,
		RefundEnabled: m.RefundEnabled, TransferEnabled: m.TransferEnabled,
	}
}

// profileDTO 是 /account/profile 的完整资料。
type profileDTO struct {
	ID              int64         `json:"id"`
	GroupID         int64         `json:"group_id"`
	GroupName       string        `json:"group_name"`
	Email           *string       `json:"email"`
	Phone           *string       `json:"phone"`
	QQ              string        `json:"qq"`
	SiteURL         string        `json:"site_url"`
	Balance         money.Amount  `json:"balance"`
	Status          int16         `json:"status"`
	PayStatus       int16         `json:"pay_status"`
	SettleStatus    int16         `json:"settle_status"`
	SettleType      int16         `json:"settle_type"`
	SettleAccount   string        `json:"settle_account"`
	SettleName      string        `json:"settle_name"`
	KeyType         int16         `json:"key_type"`
	KeyLogin        bool          `json:"key_login"`
	RefundEnabled   bool          `json:"refund_enabled"`
	TransferEnabled bool          `json:"transfer_enabled"`
	FeeMode         int16         `json:"fee_mode"`
	PayMin          *money.Amount `json:"pay_min"`
	PayMax          *money.Amount `json:"pay_max"`
	TOTPEnabled     bool          `json:"totp_enabled"`
	HasPassword     bool          `json:"has_password"`
	LastLoginAt     *time.Time    `json:"last_login_at"`
	CreatedAt       time.Time     `json:"created_at"`
}

func toProfile(m *model.Merchant, groupName string) profileDTO {
	return profileDTO{
		ID: m.ID, GroupID: m.GroupID, GroupName: groupName, Email: m.Email, Phone: m.Phone, QQ: m.QQ, SiteURL: m.SiteURL,
		Balance: m.Balance, Status: m.Status, PayStatus: m.PayStatus, SettleStatus: m.SettleStatus,
		SettleType: m.SettleType, SettleAccount: m.SettleAccount, SettleName: m.SettleName,
		KeyType: m.KeyType, KeyLogin: m.KeyLogin, RefundEnabled: m.RefundEnabled, TransferEnabled: m.TransferEnabled,
		FeeMode: m.FeeMode, PayMin: m.PayMin, PayMax: m.PayMax, TOTPEnabled: m.TOTPEnabled,
		HasPassword: m.PasswordHash != "", LastLoginAt: m.LastLoginAt, CreatedAt: m.CreatedAt,
	}
}

// ---------------------------------------------------------------- 订单 / 退款 / 回调

type orderDTO struct {
	TradeNo        string       `json:"trade_no"`
	OutTradeNo     string       `json:"out_trade_no"`
	APITradeNo     string       `json:"api_trade_no"` // 上游（支付宝 / 微信）交易号
	BizType        int16        `json:"biz_type"`
	PayTypeID      int          `json:"pay_type_id"`
	PayType        string       `json:"pay_type"`      // 支付方式调用值，如 alipay；未选择时为空串
	PayTypeName    string       `json:"pay_type_name"` // 支付方式显示名
	Name           string       `json:"name"`
	Amount         money.Amount `json:"amount"`          // 订单金额
	PayAmount      money.Amount `json:"pay_amount"`      // 买家实付
	MerchantAmount money.Amount `json:"merchant_amount"` // 商户应得
	Refunded       money.Amount `json:"refunded"`        // 已退款金额
	RateBP         money.BP     `json:"rate_bp"`         // 商户分成比例（百分比字符串）
	Status         int16        `json:"status"`          // 0 未支付 1 已支付 2 已退款 3 已冻结
	Closed         bool         `json:"closed"`          // 未支付且已关闭
	NotifyURL      string       `json:"notify_url"`
	ReturnURL      string       `json:"return_url"`
	Param          string       `json:"param"`
	ClientIP       string       `json:"client_ip"`
	Device         string       `json:"device"`
	Buyer          string       `json:"buyer"`
	CreatedAt      time.Time    `json:"created_at"`
	PaidAt         *time.Time   `json:"paid_at"`
	ClosedAt       *time.Time   `json:"closed_at"`
	ExpireAt       *time.Time   `json:"expire_at"`
}

func toOrder(o *model.Order, types map[int]model.PayType) orderDTO {
	t := types[o.PayTypeID]
	return orderDTO{
		TradeNo: o.TradeNo, OutTradeNo: o.OutTradeNo, APITradeNo: o.APITradeNo, BizType: o.BizType,
		PayTypeID: o.PayTypeID, PayType: t.Name, PayTypeName: t.ShowName, Name: o.Name,
		Amount: o.Amount, PayAmount: o.PayAmount, MerchantAmount: o.MerchantAmount, Refunded: o.Refunded,
		RateBP: o.RateBP, Status: o.Status, Closed: o.IsClosed(), NotifyURL: o.NotifyURL, ReturnURL: o.ReturnURL,
		Param: o.Param, ClientIP: o.ClientIP, Device: o.Device, Buyer: o.Buyer,
		CreatedAt: o.CreatedAt, PaidAt: o.PaidAt, ClosedAt: o.ClosedAt, ExpireAt: o.ExpireAt,
	}
}

func toOrders(list []model.Order, types map[int]model.PayType) []orderDTO {
	out := make([]orderDTO, len(list))
	for i := range list {
		out[i] = toOrder(&list[i], types)
	}
	return out
}

type refundDTO struct {
	RefundNo     string       `json:"refund_no"`
	OutRefundNo  string       `json:"out_refund_no"`
	TradeNo      string       `json:"trade_no"`
	Amount       money.Amount `json:"amount"`        // 退给买家的金额
	DeductAmount money.Amount `json:"deduct_amount"` // 从商户余额扣除的金额
	Status       int16        `json:"status"`        // 0 处理中 1 成功 2 失败（平台内部的「异常待人工」按处理中展示）
	Source       int16        `json:"source"`        // 0 API 1 商户后台 2 管理后台 3 系统
	ErrMsg       string       `json:"err_msg"`
	CreatedAt    time.Time    `json:"created_at"`
	FinishedAt   *time.Time   `json:"finished_at"`
}

func toRefund(r *model.Refund) refundDTO {
	d := refundDTO{
		RefundNo: r.RefundNo, OutRefundNo: r.OutRefundNo, TradeNo: r.TradeNo, Amount: r.Amount, DeductAmount: r.DeductAmount,
		Status: model.RefundPublicStatus(r.Status), Source: r.Source, ErrMsg: r.ErrMsg, CreatedAt: r.CreatedAt, FinishedAt: r.FinishedAt,
	}
	if r.Status == model.RefundAbnormal {
		d.ErrMsg = "" // 异常待人工是平台内部的处理状态，原因只给管理员看
	}
	return d
}

func toRefunds(list []model.Refund) []refundDTO {
	out := make([]refundDTO, len(list))
	for i := range list {
		out[i] = toRefund(&list[i])
	}
	return out
}

type notifyDTO struct {
	ID        int64      `json:"id"`
	TradeNo   string     `json:"trade_no"`
	Status    int16      `json:"status"`   // 0 待投递 1 成功 2 已放弃
	Attempts  int        `json:"attempts"` // 已尝试次数
	NextAt    *time.Time `json:"next_at"`  // 下次投递时间（仅待投递时有值）
	LastAt    *time.Time `json:"last_at"`
	LastCode  int        `json:"last_code"`  // 最近一次的 HTTP 状态码（0 表示没有拿到响应）
	LastError string     `json:"last_error"` // 最近一次失败原因
	CreatedAt time.Time  `json:"created_at"`
}

func toNotify(n *model.NotifyTask) notifyDTO {
	d := notifyDTO{
		ID: n.ID, TradeNo: n.TradeNo, Status: n.Status, Attempts: n.Attempts,
		LastAt: n.LastAt, LastCode: n.LastCode, LastError: n.LastError, CreatedAt: n.CreatedAt,
	}
	if n.Status == model.NotifyPending {
		next := n.NextAt
		d.NextAt = &next
	}
	return d
}

// ---------------------------------------------------------------- 资金

type balanceRecordDTO struct {
	ID            int64        `json:"id"`
	Direction     int16        `json:"direction"` // 1 收入 2 支出
	Amount        money.Amount `json:"amount"`
	BalanceBefore money.Amount `json:"balance_before"`
	BalanceAfter  money.Amount `json:"balance_after"`
	BizType       string       `json:"biz_type"`
	BizTypeName   string       `json:"biz_type_name"`
	TradeNo       string       `json:"trade_no"`
	Remark        string       `json:"remark"`
	CreatedAt     time.Time    `json:"created_at"`
}

func toBalanceRecords(list []model.BalanceRecord) []balanceRecordDTO {
	out := make([]balanceRecordDTO, len(list))
	for i, b := range list {
		out[i] = balanceRecordDTO{
			ID: b.ID, Direction: b.Direction, Amount: b.Amount, BalanceBefore: b.BalanceBefore, BalanceAfter: b.BalanceAfter,
			BizType: b.BizType, BizTypeName: model.BalanceBizName(b.BizType), TradeNo: b.TradeNo, Remark: b.Remark, CreatedAt: b.CreatedAt,
		}
	}
	return out
}

type settlementDTO struct {
	ID         int64        `json:"id"`
	Auto       bool         `json:"auto"` // true 系统自动生成；false 商户手动申请
	SettleType int16        `json:"settle_type"`
	Account    string       `json:"account"`
	Name       string       `json:"name"`
	Amount     money.Amount `json:"amount"`      // 结算金额（从余额扣除）
	Fee        money.Amount `json:"fee"`         // 手续费
	RealAmount money.Amount `json:"real_amount"` // 实际到账
	Status     int16        `json:"status"`      // 0 待结算 1 已完成 2 处理中 3 已驳回
	Result     string       `json:"result"`      // 处理结果 / 驳回原因
	CreatedAt  time.Time    `json:"created_at"`
	FinishedAt *time.Time   `json:"finished_at"`
}

func toSettlement(s *model.Settlement) settlementDTO {
	return settlementDTO{
		ID: s.ID, Auto: s.Auto, SettleType: s.SettleType, Account: s.Account, Name: s.Name, Amount: s.Amount, Fee: s.Fee,
		RealAmount: s.RealAmount, Status: s.Status, Result: s.Result, CreatedAt: s.CreatedAt, FinishedAt: s.FinishedAt,
	}
}

func toSettlements(list []model.Settlement) []settlementDTO {
	out := make([]settlementDTO, len(list))
	for i := range list {
		out[i] = toSettlement(&list[i])
	}
	return out
}

type transferDTO struct {
	BizNo      string       `json:"biz_no"`
	OutBizNo   string       `json:"out_biz_no"`
	PayType    string       `json:"pay_type"` // alipay / wxpay / qqpay / bank
	Account    string       `json:"account"`
	Name       string       `json:"name"`
	Amount     money.Amount `json:"amount"`      // 转账金额
	CostAmount money.Amount `json:"cost_amount"` // 从余额扣除的金额（转账金额 + 手续费）
	Status     int16        `json:"status"`      // 0 处理中 1 成功 2 失败
	Source     int16        `json:"source"`      // 0 API 1 商户后台 2 管理后台 3 结算打款
	Remark     string       `json:"remark"`
	Result     string       `json:"result"` // 上游返回的结果 / 失败原因
	CreatedAt  time.Time    `json:"created_at"`
	PaidAt     *time.Time   `json:"paid_at"`
	// 需要收款人确认才能到账的转账（微信商家转账）的确认凭据（微信为 package_info），只在处理中时有值
	ConfirmPackage string `json:"confirm_package"`
}

func toTransfer(t *model.Transfer) transferDTO {
	return transferDTO{
		BizNo: t.BizNo, OutBizNo: t.OutBizNo, PayType: t.PayType, Account: t.Account, Name: t.Name, Amount: t.Amount,
		CostAmount: t.CostAmount, Status: t.Status, Source: t.Source, Remark: t.Remark, Result: t.Result,
		CreatedAt: t.CreatedAt, PaidAt: t.PaidAt, ConfirmPackage: t.ConfirmPackage,
	}
}

func toTransfers(list []model.Transfer) []transferDTO {
	out := make([]transferDTO, len(list))
	for i := range list {
		out[i] = toTransfer(&list[i])
	}
	return out
}

// ---------------------------------------------------------------- 投诉 / 域名 / 公告

type complaintDTO struct {
	ID        int64        `json:"id"`
	TradeNo   string       `json:"trade_no"`
	ThirdID   string       `json:"third_id"` // 上游投诉单号
	Kind      string       `json:"kind"`
	Title     string       `json:"title"`
	Content   string       `json:"content"`
	Phone     string       `json:"phone"` // 投诉人联系方式（上游提供时）
	Amount    money.Amount `json:"amount"`
	Status    int16        `json:"status"` // 0 待处理 1 处理中 2 已完成
	CreatedAt time.Time    `json:"created_at"`
	UpdatedAt time.Time    `json:"updated_at"`
}

func toComplaint(c *model.Complaint) complaintDTO {
	return complaintDTO{
		ID: c.ID, TradeNo: c.TradeNo, ThirdID: c.ThirdID, Kind: c.Kind, Title: c.Title, Content: c.Content, Phone: c.Phone,
		Amount: c.Amount, Status: c.Status, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
}

func toComplaints(list []model.Complaint) []complaintDTO {
	out := make([]complaintDTO, len(list))
	for i := range list {
		out[i] = toComplaint(&list[i])
	}
	return out
}

type complaintReplyDTO struct {
	ID         int64           `json:"id"`
	AuthorType int16           `json:"author_type"` // 0 系统 1 平台 2 商户 3 投诉人
	Author     string          `json:"author"`
	Content    string          `json:"content"`
	Images     json.RawMessage `json:"images"`
	CreatedAt  time.Time       `json:"created_at"`
}

func toComplaintReplies(list []model.ComplaintReply) []complaintReplyDTO {
	out := make([]complaintReplyDTO, len(list))
	for i, r := range list {
		author := r.Author
		if r.AuthorType == model.AuthorAdmin {
			author = "平台客服" // 不向商户暴露管理员用户名
		}
		images := r.Images
		if len(images) == 0 {
			images = json.RawMessage("[]")
		}
		out[i] = complaintReplyDTO{ID: r.ID, AuthorType: r.AuthorType, Author: author, Content: r.Content, Images: images, CreatedAt: r.CreatedAt}
	}
	return out
}

type domainDTO struct {
	ID        int64     `json:"id"`
	Domain    string    `json:"domain"`
	Status    int16     `json:"status"` // 0 待审核 1 已通过 2 已拒绝
	CreatedAt time.Time `json:"created_at"`
}

func toDomains(list []model.MerchantDomain) []domainDTO {
	out := make([]domainDTO, len(list))
	for i, d := range list {
		out[i] = domainDTO{ID: d.ID, Domain: d.Domain, Status: d.Status, CreatedAt: d.CreatedAt}
	}
	return out
}

type announcementDTO struct {
	ID        int64     `json:"id"`
	Content   string    `json:"content"`
	Color     string    `json:"color"`
	CreatedAt time.Time `json:"created_at"`
}

func toAnnouncements(list []model.Announcement) []announcementDTO {
	out := make([]announcementDTO, len(list))
	for i, a := range list {
		out[i] = announcementDTO{ID: a.ID, Content: a.Content, Color: a.Color, CreatedAt: a.CreatedAt}
	}
	return out
}
