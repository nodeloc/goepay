package account

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// 归属校验：以下 XxxOf 函数按「单号 + 当前商户」取记录，记录不存在与不属于该商户返回同一个 404，
// 不向调用方泄露别的商户是否存在这张单。商户中心所有按单号 / ID 访问的接口都必须经过它们。

const (
	ActionOrderRefund   = "merchant.order.refund"
	ActionOrderRenotify = "merchant.order.renotify"
)

var (
	errOrderNotFound      = model.NotFound("订单不存在")
	errRefundNotFound     = model.NotFound("退款单不存在")
	errSettlementNotFound = model.NotFound("结算单不存在")
	errTransferNotFound   = model.NotFound("代付单不存在")
	errComplaintNotFound  = model.NotFound("投诉不存在")

	noRe = regexp.MustCompile(`^[0-9A-Za-z_\-|.:@]{1,64}$`)
)

// ValidNo 判断字符串是否像一个单号（长度与字符集）；不像的直接当作不存在，不去查库。
func ValidNo(s string) bool { return noRe.MatchString(s) }

// OrderOf 返回属于该商户的订单。
func (s *Service) OrderOf(ctx context.Context, merchantID int64, tradeNo string) (*model.Order, error) {
	if merchantID <= 0 || !ValidNo(tradeNo) {
		return nil, errOrderNotFound
	}
	o, err := store.OrderGet(ctx, s.d.Pool, tradeNo)
	if errors.Is(err, store.ErrNotFound) || (err == nil && o.MerchantID != merchantID) {
		return nil, errOrderNotFound
	}
	return o, err
}

// RefundOf 返回属于该商户的退款单。
func (s *Service) RefundOf(ctx context.Context, merchantID int64, refundNo string) (*model.Refund, error) {
	if merchantID <= 0 || !ValidNo(refundNo) {
		return nil, errRefundNotFound
	}
	rf, err := store.RefundGet(ctx, s.d.Pool, refundNo)
	if errors.Is(err, store.ErrNotFound) || (err == nil && rf.MerchantID != merchantID) {
		return nil, errRefundNotFound
	}
	return rf, err
}

// SettlementOf 返回属于该商户的结算单。
func (s *Service) SettlementOf(ctx context.Context, merchantID, id int64) (*model.Settlement, error) {
	if merchantID <= 0 || id <= 0 {
		return nil, errSettlementNotFound
	}
	st, err := store.SettlementGet(ctx, s.d.Pool, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && st.MerchantID != merchantID) {
		return nil, errSettlementNotFound
	}
	return st, err
}

// TransferOf 返回属于该商户的代付单。
func (s *Service) TransferOf(ctx context.Context, merchantID int64, bizNo string) (*model.Transfer, error) {
	if merchantID <= 0 || !ValidNo(bizNo) {
		return nil, errTransferNotFound
	}
	t, err := store.TransferGet(ctx, s.d.Pool, bizNo)
	if errors.Is(err, store.ErrNotFound) || (err == nil && t.MerchantID != merchantID) {
		return nil, errTransferNotFound
	}
	return t, err
}

// ComplaintOf 返回属于该商户的投诉。
func (s *Service) ComplaintOf(ctx context.Context, merchantID, id int64) (*model.Complaint, error) {
	if merchantID <= 0 || id <= 0 {
		return nil, errComplaintNotFound
	}
	c, err := store.ComplaintGet(ctx, s.d.Pool, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && c.MerchantID != merchantID) {
		return nil, errComplaintNotFound
	}
	return c, err
}

// ---------------------------------------------------------------- 订单操作

// RefundOpen 返回商户当前能否在商户中心发起退款（系统开关 + 商户的退款开关 + 账号状态），不能时给出原因。
func (s *Service) RefundOpen(ctx context.Context, m *model.Merchant) (bool, string) {
	switch {
	case !s.d.Conf.GetBool(ctx, sysconf.KeyMerchantRefundOpen):
		return false, "平台未开放商户自助退款"
	case m.Status != model.MerchantNormal:
		return false, "账号状态异常，不能发起退款"
	case !m.RefundEnabled:
		return false, "该商户未开通退款功能"
	}
	return true, ""
}

// RefundOrderInput 是商户中心发起退款的入参。
type RefundOrderInput struct {
	TradeNo     string
	Amount      money.Amount // 0 = 剩余可退金额全额
	Reason      string
	OutRefundNo string // 可选的幂等键；空则由平台生成
	Password    string // 登录密码（二次验证）
	IP          string
}

// RefundOrder 商户在商户中心对自己的订单发起退款。
//
// 依次校验：系统开关 merchant_refund_open、商户退款开关与状态、订单归属（非本人订单一律 404）、可退金额、
// 二次验证登录密码；同一订单的并发退款请求用短锁串行化。实际的扣款、调上游与幂等由 trade.Refund 完成。
func (s *Service) RefundOrder(ctx context.Context, merchantID int64, in RefundOrderInput) (*model.Refund, error) {
	m, err := s.getMerchant(ctx, merchantID)
	if err != nil {
		return nil, err
	}
	if ok, why := s.RefundOpen(ctx, m); !ok {
		return nil, model.Rejected(why)
	}
	o, err := s.OrderOf(ctx, merchantID, in.TradeNo)
	if err != nil {
		return nil, err
	}
	if o.Status != model.OrderPaid && o.Status != model.OrderRefunded {
		return nil, model.Rejected("订单当前状态不能退款")
	}
	if in.Amount < 0 {
		return nil, model.BadRequest("退款金额不正确")
	}
	if left := o.Refundable(); left <= 0 {
		return nil, model.Rejected("订单已全额退款")
	} else if in.Amount > left {
		return nil, model.Rejected("退款金额超过可退金额 %s 元", left)
	}
	reason := strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(reason) > 200 || !printable(reason) {
		return nil, model.BadRequest("退款原因不能超过 200 个字符")
	}
	outNo := strings.TrimSpace(in.OutRefundNo)
	if outNo != "" && !ValidNo(outNo) {
		return nil, model.BadRequest("退款单号格式不正确")
	}
	if _, err := s.reauth(ctx, merchantID, in.Password, in.IP); err != nil {
		return nil, err
	}

	lock, err := s.d.Cache.TryLock(ctx, "mrefund:"+o.TradeNo, 30*time.Second)
	if errors.Is(err, cache.ErrLockNotAcquired) {
		return nil, model.Conflict("该订单有退款正在处理，请勿重复提交")
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Unlock(context.WithoutCancel(ctx)) }()

	rf, err := s.d.Trade.Refund(ctx, trade.RefundInput{
		MerchantID:  merchantID,
		TradeNo:     o.TradeNo,
		OutRefundNo: outNo,
		Amount:      in.Amount,
		Source:      model.RefundSourceMerchant,
		Operator:    "merchant:" + midStr(merchantID),
		Reason:      reason,
	})
	if err != nil {
		return nil, err
	}
	if rf.MerchantID != merchantID { // 防御：交易核心必须按 MerchantID 限定
		return nil, errOrderNotFound
	}
	s.audit(ctx, merchantID, in.IP, ActionOrderRefund, o.TradeNo,
		map[string]any{"refund_no": rf.RefundNo, "amount": rf.Amount.String(), "status": rf.Status})
	return rf, nil
}

// RenotifyOrder 重新向商户的 notify_url 投递某订单的支付结果通知。订单必须属于该商户、已支付且带有通知地址。
func (s *Service) RenotifyOrder(ctx context.Context, merchantID int64, tradeNo, ip string) error {
	o, err := s.OrderOf(ctx, merchantID, tradeNo)
	if err != nil {
		return err
	}
	if o.PaidAt == nil || o.Status == model.OrderUnpaid {
		return model.Rejected("订单尚未支付，没有可重发的通知")
	}
	if o.NotifyURL == "" {
		return model.Rejected("该订单没有异步通知地址")
	}
	if err := s.d.Trade.Renotify(ctx, o.TradeNo); err != nil {
		return err
	}
	s.audit(ctx, merchantID, ip, ActionOrderRenotify, o.TradeNo, nil)
	return nil
}
