package trade

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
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
//   - 上游实付金额与订单不一致（见 checkPaidAmount：人民币金额、下单时记录的外币金额，以及声明了
//     Info.ReportsAmount 的插件没有给出金额）：整个事务回滚，记风控事件，返回 422；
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
		mismatch   string // 实付金额核对不通过时的说明
	)
	// 同一商户的入账在进程内排队，避免大量事务同时占着连接等同一行锁（见 keylock.go）。
	// 已支付的订单（重复通知）不排队，直接走幂等路径。
	unlock := func() {}
	if cur, err := store.OrderGet(ctx, s.d.Pool, tradeNo); err == nil && cur.Status == model.OrderUnpaid {
		var lerr error
		if unlock, lerr = s.payLock.lock(ctx, cur.MerchantID); lerr != nil {
			return nil, lerr // 请求已取消或排队已满（503，上游稍后重发）
		}
		// 正常路径在事务结束后立即释放（见下，提交后的工作不占着锁）；事务里 panic 时由 defer 兜底，
		// 否则这个商户在本进程里再也无法入账
		unlock = sync.OnceFunc(unlock)
		defer unlock()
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
		if mismatch = s.checkPaidAmount(ctx, o, paid); mismatch != "" {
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
			// 与入账同一事务落库：同步跳转、手动重发都据此不再给出签名的支付成功参数
			if err := store.OrderSetIntercepted(ctx, tx, o.TradeNo, true); err != nil {
				return err
			}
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
		s.d.Logger.WarnContext(ctx, "trade: 上游实付金额与订单不一致，已拒绝入账", "trade_no", tradeNo, "detail", mismatch)
		if s.d.Risk != nil && o != nil {
			s.d.Risk.Record(ctx, o.MerchantID, model.RiskAmountMismatch, mismatch, "")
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
//   - 通知里的商户订单号不是这笔订单的上游订单号（model.Order.UpstreamTradeNo，见 upstream.go）：拒绝。
//     这既挡住「把别的订单的通知发到这个地址」，也挡住共用上游账户的其它系统里同号订单的通知；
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
	upNo := o.UpstreamTradeNo()
	res, err := plugin.Notify(ctx, &channel.NotifyRequest{
		Channel: ch, Method: in.Method, Header: in.Header, Query: in.Query, Form: in.Form, Body: in.Body, TradeNo: upNo,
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
	// 报文里的商户订单号必须是这笔订单的上游订单号；支付成功的通知不允许不带订单号
	if res.TradeNo != upNo && (res.TradeNo != "" || res.Paid != nil) {
		s.d.Logger.WarnContext(ctx, "trade: 上游通知的订单号与回调地址不一致", "path_trade_no", in.TradeNo,
			"upstream_no", upNo, "notify_no", truncateLog(res.TradeNo), "ip", in.ClientIP)
		if s.d.Risk != nil {
			s.d.Risk.Record(ctx, o.MerchantID, model.RiskNotifyFail,
				"订单 "+in.TradeNo+" 的回调地址收到了其它订单的通知，来源 IP "+in.ClientIP, "")
		}
		return ackFail
	}
	// 验签通过：告知入口限流这不是伪造请求（只对验签失败的请求按来源计数，见 channel.MarkVerified）
	channel.MarkVerified(ctx)
	return s.applyNotify(ctx, in.TradeNo, res)
}

// applyNotify 处理验签通过的通知结果：交易未成功只应答；成功则 MarkPaid。
func (s *Service) applyNotify(ctx context.Context, tradeNo string, res *channel.NotifyResult) channel.Ack {
	if res.Paid == nil {
		// 验签通过但交易尚未成功（如等待付款）：按插件的应答确认收到
		return pickAck(res, ackOK)
	}
	if _, err := s.MarkPaid(ctx, tradeNo, *res.Paid); err != nil {
		if _, ok := model.AsBizError(err); ok {
			return ackFail
		}
		s.d.Logger.ErrorContext(ctx, "trade: 上游通知入账失败", "trade_no", tradeNo, "err", err)
		return ackRetry
	}
	return pickAck(res, ackOK)
}

// HandleChannelNotify 处理按通道登记的上游 Webhook（ANY /pay/notify/ch/{channel_id}）。
//
// Stripe、PayPal 等上游只允许为一个账户登记固定的 Webhook 地址，无法使用带订单号的 /pay/notify/{trade_no}。
// 流程：按通道配置验签 → 从通知报文取下单时写入的商户订单号（Stripe 为 metadata.trade_no，PayPal 为 custom_id；
// 即订单的上游订单号，设置了前缀时带前缀）→ 按它反查订单（OrderByUpstreamNo）→ 确认订单确实属于该通道 → 入账。
// 只对声明了 Info.WebhookByChannel 的插件开放。
//
//   - 通道不存在 / 插件不支持：404；验签失败：插件给出的失败应答（记日志，不写风控事件——还不知道属于哪个商户）；
//   - 验签通过但不是本平台关心的事件（没有订单号）、订单不存在、或订单属于其它通道（同一上游账户登记了多个端点）：
//     应答 2xx，避免上游无意义地重试；
//   - 订单使用了子通道时，再按订单实际生效的参数（叠加子通道后）走一遍 HandleUpstreamNotify 的校验。
func (s *Service) HandleChannelNotify(ctx context.Context, channelID int64, in UpstreamNotify) channel.Ack {
	if channelID <= 0 {
		return ackNotFound
	}
	_, plugin, ch, err := s.channelWithSub(ctx, channelID, 0, nil)
	if err != nil {
		if _, ok := model.AsBizError(err); ok {
			s.notifyNotFound.Add(1)
			return ackNotFound
		}
		s.d.Logger.ErrorContext(ctx, "trade: 处理通道 Webhook 时载入通道失败", "channel_id", channelID, "err", err)
		return ackRetry
	}
	if !plugin.Info().WebhookByChannel {
		s.notifyNotFound.Add(1)
		return ackNotFound
	}
	res, err := plugin.Notify(ctx, &channel.NotifyRequest{
		Channel: ch, Method: in.Method, Header: in.Header, Query: in.Query, Form: in.Form, Body: in.Body,
	})
	if err != nil {
		s.d.Logger.WarnContext(ctx, "trade: 通道 Webhook 验签失败", "channel_id", channelID, "ip", in.ClientIP, "err", err)
		return pickAck(res, ackFail)
	}
	if res == nil {
		return ackFail
	}
	// 验签通过：告知入口限流这不是伪造请求（与旧入口一致，见 channel.MarkVerified）
	channel.MarkVerified(ctx)
	if res.TradeNo == "" {
		return pickAck(res, ackOK) // 与订单无关的事件：确认收到即可
	}
	o, err := s.OrderByUpstreamNo(ctx, res.TradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.d.Logger.InfoContext(ctx, "trade: 通道 Webhook 的订单不存在，已忽略", "channel_id", channelID, "upstream_no", truncateLog(res.TradeNo))
			return pickAck(&channel.NotifyResult{Ack: res.Ack}, ackOK)
		}
		s.d.Logger.ErrorContext(ctx, "trade: 处理通道 Webhook 时读取订单失败", "upstream_no", truncateLog(res.TradeNo), "err", err)
		return ackRetry
	}
	if o.ChannelID != channelID {
		// 同一上游账户下的多个通道各自登记了端点时，每个端点都会收到全部事件：只处理属于本通道的订单
		s.d.Logger.InfoContext(ctx, "trade: 通道 Webhook 的订单不属于该通道，已忽略",
			"channel_id", channelID, "order_channel_id", o.ChannelID, "trade_no", o.TradeNo)
		return pickAck(&channel.NotifyResult{Ack: res.Ack}, ackOK)
	}
	if o.SubChannelID != 0 {
		in.TradeNo = o.TradeNo
		return s.HandleUpstreamNotify(ctx, in)
	}
	return s.applyNotify(ctx, o.TradeNo, res)
}

// ChannelNotifyURL 是按通道登记给上游的 Webhook 地址（Info.WebhookByChannel 的插件使用）。
func (s *Service) ChannelNotifyURL(ctx context.Context, channelID int64) string {
	return s.siteURL(ctx) + "pay/notify/ch/" + strconv.FormatInt(channelID, 10)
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
