// Package growth 实现商户增值功能：站内转账、用户组购买与到期、保证金、邀请返利、实名认证（人工审核）。
//
// 资金规则（所有余额变动都经 ledger.Change，且与业务写入处于同一事务）：
//   - 站内转账：同一事务内先按商户 ID 升序锁定双方商户行，再记「转出」「手续费」「转入」三条流水；
//     以 (付款商户, request_id) 幂等；
//   - 用户组购买：事务内锁商户行 → 写购买记录 → 扣余额 → 改组 → 写到期时间；以 (商户, request_id) 幂等；
//   - 保证金：独立科目 merchant_deposits.balance + deposit_records（自带前后余额，可用 VerifyDeposit 对账）；
//     余额 ↔ 保证金的划转在同一事务内两边各记一笔，加锁顺序固定为「商户行 → 保证金账户」；
//   - 邀请返利：被邀请商户的订单入账事务内只写一条「待入账」返利（outbox，订单号唯一），不碰邀请人的余额；
//     给邀请人记账由后台任务完成（加锁顺序「邀请人商户行 → 返利行」），因此入账事务里不会跨商户加锁。
//
// 接入点：支付 / 退款流程只通过 trade 的钩子接入（见 Hooks），不改交易主流程；
// 「未实名 / 保证金未缴足」的限制通过维护商户已有的收款、结算、代付开关实现（见 gate.go）。
//
// 文件组织：transfer.go 站内转账；group.go 用户组购买与到期；deposit.go 保证金；invite.go 邀请返利；
// realname.go 实名认证；gate.go 功能门禁。
package growth

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/idgen"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// MerchantInvalidator 通知交易核心丢弃某个商户的进程内缓存（用户组、收款开关变化后调用）。
// 由 trade.Service 实现；用接口是为了让本包不依赖交易核心。
type MerchantInvalidator interface {
	InvalidateMerchant(ctx context.Context, merchantID int64)
}

// Deps 是服务依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time

	Cfg         *config.Config
	IDGen       *idgen.Generator
	Ledger      *ledger.Service
	Auth        *auth.Service       // 写审计日志；可为 nil
	Invalidator MerchantInvalidator // 可为 nil（测试）
	Risk        RiskRecorder        // 记风控事件（返利冲回欠款）；可为 nil，此时只写日志
}

// RiskRecorder 写入一条风控事件，由 risk.Service 实现；用接口是为了让本包不依赖风控服务。
type RiskRecorder interface {
	Record(ctx context.Context, merchantID int64, kind, content, url string)
}

// Service 是商户增值服务，可并发使用。
type Service struct {
	d Deps
}

// New 创建商户增值服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

// 审计动作名（audit_logs.action）。
const (
	ActionInnerTransfer  = "merchant.inner_transfer"
	ActionGroupBuy       = "merchant.group.buy"
	ActionDepositPay     = "merchant.deposit.pay"
	ActionRealnameSubmit = "merchant.realname.submit"
	ActionRealnameCancel = "merchant.realname.withdraw"
	ActionInviteBind     = "merchant.invite.bind"
	ActionInviteCodeNew  = "merchant.invite_code.create"
	ActionInviteCodeDrop = "merchant.invite_code.delete"
	ActionGroupExpire    = "group.expire"
	ActionGateChange     = "merchant.gate.change"
)

const (
	maxRemarkLen = 100
	maxReasonLen = 200
	requestIDMin = 8
	reqIDMx      = 64
)

// ---------------------------------------------------------------- 钩子

// PaidTx 是挂到 trade.OnPaidTx 的入账事务内钩子：保证金划转 + 登记邀请返利。
// 两者都只写被支付订单所属商户自己的数据（不锁其它商户），返回的错误只可能是数据库错误。
func (s *Service) PaidTx(ctx context.Context, tx pgx.Tx, o *model.Order) error {
	if err := s.depositHold(ctx, tx, o); err != nil {
		return err
	}
	return s.inviteOrderPaid(ctx, tx, o)
}

// PaidAfter 是挂到 trade.OnPaidAfter 的提交后钩子：返利即时入账时立刻尝试记账（失败由后台任务兜底）。
func (s *Service) PaidAfter(ctx context.Context, o *model.Order) {
	s.settleRebateOfTrade(ctx, model.RebateOrder, o.TradeNo)
}

// RefundTx 是挂到 trade.OnRefundTx 的退款成功事务内钩子：按退款比例冲回邀请返利。
func (s *Service) RefundTx(ctx context.Context, tx pgx.Tx, o *model.Order, rf *model.Refund) error {
	return s.inviteOrderRefund(ctx, tx, o, rf)
}

// ---------------------------------------------------------------- 小工具

func (s *Service) now() time.Time { return s.d.Now() }

func idStr(id int64) string { return strconv.FormatInt(id, 10) }

// audit 以商户身份写审计日志。detail 中不得出现口令、证件号等敏感内容。
func (s *Service) audit(ctx context.Context, merchantID int64, ip, action, target string, detail any) {
	if s.d.Auth == nil {
		return
	}
	s.d.Auth.AuditAs(ctx, model.ActorMerchant, merchantID, ip, action, target, detail)
}

// auditSystem 以系统身份写审计日志（后台任务触发的变更）。
func (s *Service) auditSystem(ctx context.Context, action, target string, detail any) {
	if s.d.Auth == nil {
		return
	}
	s.d.Auth.AuditAs(ctx, model.ActorSystem, 0, "", action, target, detail)
}

func (s *Service) invalidate(ctx context.Context, merchantID int64) {
	if s.d.Invalidator != nil {
		s.d.Invalidator.InvalidateMerchant(ctx, merchantID)
	}
}

// siteURL 返回对外站点根地址（以 / 结尾）。
func (s *Service) siteURL(ctx context.Context) string {
	v := s.d.Conf.GetString(ctx, sysconf.KeySiteURL)
	if v == "" && s.d.Cfg != nil {
		v = s.d.Cfg.SiteURL
	}
	if v != "" && !strings.HasSuffix(v, "/") {
		v += "/"
	}
	return v
}

func notFound(err error, msg string) error {
	if errors.Is(err, store.ErrNotFound) {
		return model.NotFound("%s", msg)
	}
	return err
}

// validRequestID 校验幂等键：8~64 位字母、数字、下划线或连字符。
func validRequestID(s string) bool {
	if len(s) < requestIDMin || len(s) > reqIDMx {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func checkRequestID(s string) error {
	if !validRequestID(s) {
		return model.BadRequest("请求编号(request_id)应为 8~64 位字母、数字、下划线或连字符")
	}
	return nil
}

// cleanText 去掉首尾空白并限制长度（按字符数）；含控制字符时报错。
func cleanText(field, v string, max int) (string, error) {
	v = strings.TrimSpace(v)
	if utf8.RuneCountInString(v) > max {
		return "", model.BadRequest("%s长度不能超过 %d 个字符", field, max)
	}
	for _, c := range v {
		if c < 0x20 || c == 0x7f {
			return "", model.BadRequest("%s不能包含控制字符", field)
		}
	}
	return v, nil
}

// cleanMultiline 与 cleanText 相同，但允许换行（多行说明文字）。
func cleanMultiline(field, v string, max int) (string, error) {
	v = strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
	if utf8.RuneCountInString(v) > max {
		return "", model.BadRequest("%s长度不能超过 %d 个字符", field, max)
	}
	for _, c := range v {
		if (c < 0x20 && c != '\n' && c != '\t') || c == 0x7f {
			return "", model.BadRequest("%s不能包含控制字符", field)
		}
	}
	return v, nil
}

// MaskName 遮挡姓名 / 名称：2~4 个字的只保留最后一个字（「*三」），更长的保留首尾各两个字。
func MaskName(name string) string {
	r := []rune(strings.TrimSpace(name))
	switch n := len(r); {
	case n == 0:
		return ""
	case n == 1:
		return "*"
	case n <= 4:
		return strings.Repeat("*", n-1) + string(r[n-1:])
	default:
		return string(r[:2]) + strings.Repeat("*", min(n-4, 6)) + string(r[n-2:])
	}
}

// MaskEmail 遮挡邮箱：保留用户名首字符与域名。
func MaskEmail(email string) string {
	at := strings.LastIndexByte(email, '@')
	if at <= 0 {
		return secret.Mask(email, 1)
	}
	local := []rune(email[:at])
	return string(local[:1]) + "***" + email[at:]
}

// MaskPhone 遮挡手机号：保留前三位与后四位。
func MaskPhone(phone string) string {
	if len(phone) < 8 {
		return secret.Mask(phone, 1)
	}
	return phone[:3] + "****" + phone[len(phone)-4:]
}

// MaskAccount 返回商户登录账号的遮挡值（邮箱优先，其次手机号）。
func MaskAccount(email, phone *string) string {
	if email != nil && *email != "" {
		return MaskEmail(*email)
	}
	if phone != nil && *phone != "" {
		return MaskPhone(*phone)
	}
	return ""
}
