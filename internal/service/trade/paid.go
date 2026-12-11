package trade

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// errAmountMismatch 让支付成功事务回滚：上游实付金额与订单应付金额不一致。
var errAmountMismatch = errors.New("trade: paid amount mismatch")

// MarkPaid 处理支付成功（上游异步通知、同步跳转、主动查单、付款码都走这里）。幂等：重复调用返回当前订单且不重复记账。
//
// 单个事务内（docs/architecture.md 4.2）：条件更新订单为已支付（幂等闸门）→ 核对上游实付金额 → 记账 → 统计 → 登记商户回调任务。
// 提交后：累加通道日计数、唤醒回调投递循环。
//
// 特殊情况：
//   - 上游提供了实付金额（Amount > 0）且与订单应付金额不一致：整个事务回滚，记风控事件，返回 422；
//     上游未提供金额（如配了汇率的境外通道）时不核对；
//   - 已关闭的订单被上游确认支付：钱已经收到，照常入账并清除关闭标记，同时记一条风控事件供人工关注；
//   - 买家在黑名单内且开启了「黑名单买家自动退款」：不登记商户回调，提交后原路全额退款。
func (s *Service) MarkPaid(ctx context.Context, tradeNo string, paid channel.PaidInfo) (*model.Order, error) {
	if tradeNo == "" {
		return nil, model.NotFound("订单不存在")
	}
	var (
		o          *model.Order
		fresh      bool // 本次调用完成了「未支付 → 已支付」的迁移
		wasClosed  bool
		autoRefund bool
		expect     money.Amount
	)
	// 同一商户的入账在进程内排队，避免大量事务同时占着连接等同一行锁（见 keylock.go）。
	// 已支付的订单（重复通知）不排队，直接走幂等路径。
	unlock := func() {}
	if cur, err := store.OrderGet(ctx, s.d.Pool, tradeNo); err == nil && cur.Status == model.OrderUnpaid {
		var lerr error
		if unlock, lerr = s.payLock.lock(ctx, cur.MerchantID); lerr != nil {
			return nil, lerr // 请求已取消或排队已满（503，上游稍后重发）
		}
	}
	paidAt := s.now()
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		row, hit, err := store.OrderMarkPaid(ctx, tx, tradeNo, paid.APITradeNo, paid.Buyer, paidAt)
		if err != nil {
			return err
		}
		if !hit {
			return nil
		}
		o, fresh = row, true
		if o.ChannelID == 0 || o.PayAmount <= 0 {
			return model.Rejected("订单尚未选择支付通道，无法入账")
		}
		if paid.Amount > 0 && paid.Amount != o.PayAmount {
			expect = o.PayAmount
			return errAmountMismatch
		}
		if o.ClosedAt != nil {
			wasClosed = true
			if _, err := store.OrderReopenClosed(ctx, tx, tradeNo); err != nil {
				return err
			}
			o.ClosedAt = nil
		}

		// 记账（分录见 docs/architecture.md 3.1）
		switch {
		case o.ChannelMode == model.ChannelModeDirect && o.BizType != model.BizRecharge:
			// 商户直清：货款已直接进商户自己的收款账户，这里只从余额扣平台服务费（允许扣成负数）。
			// 借 商户可用余额 / 贷 订单手续费收入
			_, err = s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
				MerchantID: o.MerchantID, Direction: model.DirExpense, Amount: o.PayAmount - o.MerchantAmount,
				BizType: model.BalOrderFee, TradeNo: o.TradeNo, Remark: "订单服务费", AllowNegative: true,
				Lines: []ledger.Line{ledger.Cr(model.AcctIncOrderFee, o.PayAmount-o.MerchantAmount)},
			})
		default:
			// 平台代收（含余额充值）：借 通道待清算 实付 / 贷 商户可用余额 商户应得 / 贷 订单手续费收入 差额
			biz, remark := model.BalOrderIncome, "订单收入"
			if o.BizType == model.BizRecharge {
				biz, remark = model.BalRecharge, "余额充值"
			}
			_, err = s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
				MerchantID: o.MerchantID, Direction: model.DirIncome, Amount: o.MerchantAmount,
				BizType: biz, TradeNo: o.TradeNo, Remark: remark,
				Lines: []ledger.Line{
					ledger.Dr(ledger.Clearing(o.ChannelID), o.PayAmount),
					ledger.Cr(model.AcctIncOrderFee, o.PayAmount-o.MerchantAmount),
				},
			})
		}
		if err != nil {
			return err
		}
		if err := store.StatsAddPaidOrder(ctx, tx, model.DateOf(paidAt), o); err != nil {
			return err
		}

		if o.Buyer != "" && s.d.Risk != nil && s.d.Conf != nil &&
			s.d.Conf.GetBool(ctx, sysconf.KeyBlacklistAutoRefund) &&
			s.d.Risk.IsBlacklisted(ctx, model.BlackBuyer, o.Buyer) {
			autoRefund = true
		}
		if needsCallback(o) && !autoRefund {
			if _, err := store.NotifyTaskInsert(ctx, tx, o.TradeNo, o.MerchantID, paidAt); err != nil {
				return err
			}
		}
		if autoRefund {
			// 马上要原路退回的订单不触发扩展（分账、返利等）
			return nil
		}
		return s.runPaidTx(ctx, tx, o)
	})
	unlock()
	if errors.Is(err, errAmountMismatch) {
		s.d.Logger.WarnContext(ctx, "trade: 上游实付金额与订单不一致，已拒绝入账",
			"trade_no", tradeNo, "expect", expect.String(), "got", paid.Amount.String())
		if s.d.Risk != nil && o != nil {
			s.d.Risk.Record(ctx, o.MerchantID, model.RiskAmountMismatch,
				"订单 "+tradeNo+" 应付 "+expect.String()+" 元，上游通知实付 "+paid.Amount.String()+" 元", "")
		}
		return nil, model.Rejected("支付金额与订单金额不一致")
	}
	if err != nil {
		return nil, err
	}
	if !fresh {
		// 没命中：订单不存在，或早已处理过（幂等返回当前状态）
		cur, err := store.OrderGet(ctx, s.d.Pool, tradeNo)
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("订单不存在")
		}
		return cur, err
	}

	// 以下为提交后的善后，都不影响资金正确性
	actx, cancel := detach(ctx, 30*time.Second)
	defer cancel()
	s.addDayCounters(actx, o.ChannelID, o.PayAmount, paidAt)
	s.touchChannel(actx, o.ChannelID, paidAt)
	if wasClosed {
		s.d.Logger.WarnContext(ctx, "trade: 已关闭的订单被上游确认支付，已照常入账", "trade_no", tradeNo)
		if s.d.Risk != nil {
			s.d.Risk.Record(actx, o.MerchantID, model.RiskClosedPaid, "订单 "+tradeNo+" 关闭后收到支付成功通知，已入账", "")
		}
	}
	if autoRefund {
		s.d.Risk.Record(actx, o.MerchantID, model.RiskBlacklist, "黑名单买家支付成功，订单 "+tradeNo+" 已拦截回调并发起退款", "")
		if _, err := s.Refund(actx, RefundInput{
			TradeNo: tradeNo, Source: model.RefundSourceSystem, Operator: "system", Reason: "黑名单买家自动退款",
		}); err != nil {
			s.d.Logger.ErrorContext(ctx, "trade: 黑名单买家自动退款失败，需人工处理", "trade_no", tradeNo, "err", err)
		}
		if cur, err := store.OrderGet(actx, s.d.Pool, tradeNo); err == nil {
			o = cur
		}
	} else {
		if needsCallback(o) {
			s.wakeNotify(actx, tradeNo)
		}
		s.runPaidAfter(actx, o)
	}
	return o, nil
}

// needsCallback 判断订单支付成功后是否要回调商户：充值、测试订单不回调；没有 notify_url 的不回调。
func needsCallback(o *model.Order) bool {
	if o.NotifyURL == "" {
		return false
	}
	return o.BizType != model.BizRecharge && o.BizType != model.BizTest
}

func (s *Service) wakeNotify(ctx context.Context, tradeNo string) {
	if s.d.Cache == nil {
		return
	}
	if err := s.d.Cache.Publish(ctx, cache.ChanNotifyWake, tradeNo); err != nil {
		s.d.Logger.Warn("trade: 唤醒回调投递失败（任务仍会被轮询到）", "trade_no", tradeNo, "err", err)
	}
}

// touchChannel 记录通道最近一次成功收款的时间（每条通道每分钟最多写一次）。
func (s *Service) touchChannel(ctx context.Context, channelID int64, at time.Time) {
	if v, ok := s.touchedAt.Load(channelID); ok && at.Sub(v.(time.Time)) < time.Minute && !at.Before(v.(time.Time)) {
		return
	}
	s.touchedAt.Store(channelID, at)
	if err := store.ChannelTouchPaid(ctx, s.d.Pool, channelID, at); err != nil {
		s.d.Logger.Warn("trade: 更新通道最近收款时间失败", "channel_id", channelID, "err", err)
	}
}

// ---------------------------------------------------------------- 上游异步通知

// UpstreamNotify 是上游异步通知的原始请求（由 gateway 读出）。
type UpstreamNotify struct {
	TradeNo  string // 来自回调地址路径
	Method   string
	Header   http.Header
	Query    url.Values
	Form     url.Values // 表单请求时已解析
	Body     []byte
	ClientIP string
}

var (
	ackOK       = channel.Ack{Status: http.StatusOK, ContentType: "text/plain; charset=utf-8", Body: []byte("success")}
	ackFail     = channel.Ack{Status: http.StatusOK, ContentType: "text/plain; charset=utf-8", Body: []byte("fail")}
	ackNotFound = channel.Ack{Status: http.StatusNotFound, ContentType: "text/plain; charset=utf-8", Body: []byte("fail")}
	ackRetry    = channel.Ack{Status: http.StatusInternalServerError, ContentType: "text/plain; charset=utf-8", Body: []byte("fail")}
)

// HandleUpstreamNotify 处理上游的支付异步通知：按订单找到通道 → 插件验签并解析 → 支付成功则 MarkPaid。
// 返回值是需要原样写回上游的应答；任何情况下都不会把内部错误细节放进应答。
//
//   - 验签失败：返回插件给出的失败应答（没有则为 "fail"），并记一条风控事件；
//   - 通知里的订单号与回调地址里的不一致：拒绝；
//   - 入账时发生内部错误：返回 500，让上游稍后重试。
func (s *Service) HandleUpstreamNotify(ctx context.Context, in UpstreamNotify) channel.Ack {
	o, err := store.OrderGet(ctx, s.d.Pool, in.TradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			// 订单不存在：只记日志与计数，不写风控事件（风控事件属于具体商户，这里没有可归属的商户，
			// 且伪造请求可以无限制造这类记录）
			s.notifyNotFound.Add(1)
			s.d.Logger.InfoContext(ctx, "trade: 上游通知的订单不存在", "trade_no", truncateLog(in.TradeNo), "ip", in.ClientIP)
			return ackNotFound
		}
		s.d.Logger.ErrorContext(ctx, "trade: 处理上游通知时读取订单失败", "trade_no", in.TradeNo, "err", err)
		return ackRetry
	}
	_, plugin, ch, err := s.channelFor(ctx, o)
	if err != nil {
		if _, ok := model.AsBizError(err); ok {
			return ackNotFound
		}
		s.d.Logger.ErrorContext(ctx, "trade: 处理上游通知时载入通道失败", "trade_no", in.TradeNo, "err", err)
		return ackRetry
	}
	res, err := plugin.Notify(ctx, &channel.NotifyRequest{
		Channel: ch, Method: in.Method, Header: in.Header, Query: in.Query, Form: in.Form, Body: in.Body, TradeNo: in.TradeNo,
	})
	if err != nil {
		// 不记录通知原文：里面可能有签名与敏感字段
		s.d.Logger.WarnContext(ctx, "trade: 上游通知验签失败", "trade_no", in.TradeNo, "channel_id", o.ChannelID, "ip", in.ClientIP, "err", err)
		if s.d.Risk != nil && s.firstNotifyFail(ctx, in.TradeNo) {
			s.d.Risk.Record(ctx, o.MerchantID, model.RiskNotifyFail,
				"订单 "+in.TradeNo+" 的上游通知验签失败，来源 IP "+in.ClientIP, "")
		}
		return pickAck(res, ackFail)
	}
	if res == nil {
		return ackFail
	}
	if res.TradeNo != "" && res.TradeNo != in.TradeNo {
		s.d.Logger.WarnContext(ctx, "trade: 上游通知的订单号与回调地址不一致", "path_trade_no", in.TradeNo, "ip", in.ClientIP)
		if s.d.Risk != nil {
			s.d.Risk.Record(ctx, o.MerchantID, model.RiskNotifyFail,
				"订单 "+in.TradeNo+" 的回调地址收到了其它订单的通知，来源 IP "+in.ClientIP, "")
		}
		return ackFail
	}
	// 验签通过：告知入口限流这不是伪造请求（只对验签失败的请求按来源计数，见 channel.MarkVerified）
	channel.MarkVerified(ctx)
	if res.Paid == nil {
		// 验签通过但交易尚未成功（如等待付款）：按插件的应答确认收到
		return pickAck(res, ackOK)
	}
	if _, err := s.MarkPaid(ctx, in.TradeNo, *res.Paid); err != nil {
		if _, ok := model.AsBizError(err); ok {
			return ackFail
		}
		s.d.Logger.ErrorContext(ctx, "trade: 上游通知入账失败", "trade_no", in.TradeNo, "err", err)
		return ackRetry
	}
	return pickAck(res, ackOK)
}

// NotifyNotFoundCount 返回本进程启动以来收到的「订单不存在」的上游通知数（排查伪造请求用）。
func (s *Service) NotifyNotFoundCount() int64 { return s.notifyNotFound.Load() }

// firstNotifyFail 同一订单的验签失败在 10 分钟内只记一条风控事件，避免伪造请求刷出大量记录。
// Redis 不可用时照常记录。
func (s *Service) firstNotifyFail(ctx context.Context, tradeNo string) bool {
	if s.d.Cache == nil {
		return true
	}
	ok, err := s.d.Cache.SetNX(ctx, "trade:notify_fail:"+tradeNo, "1", 10*time.Minute)
	return err != nil || ok
}

// truncateLog 截断写进日志的外部输入。
func truncateLog(v string) string {
	if len(v) > 64 {
		return v[:64]
	}
	return v
}

func pickAck(res *channel.NotifyResult, def channel.Ack) channel.Ack {
	if res == nil || (res.Ack.Status == 0 && len(res.Ack.Body) == 0) {
		return def
	}
	a := res.Ack
	if a.Status == 0 {
		a.Status = http.StatusOK
	}
	return a
}
