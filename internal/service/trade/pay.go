package trade

import (
	"context"
	"errors"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/logctx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// merchantCanPay 检查商户当前能否收款：状态必须正常；对外收款（external）还要求开启了收款功能。
// 下单（CreateOrder）与发起支付（PayOrder）用同一套规则。
func merchantCanPay(m *model.Merchant, external bool) error {
	switch m.Status {
	case model.MerchantNormal:
	case model.MerchantPending:
		return model.Rejected("商户未通过审核，无法支付！")
	default:
		return model.Rejected("商户已被封禁，无法支付！")
	}
	if external && m.PayStatus != model.StatusOn {
		return model.Rejected("商户未开启收款功能，无法支付！")
	}
	return nil
}

// externalOrder 判断已有的订单是否属于对外收款，与 CreateOrder 的判断一致（测试支付见 selfTestPay）。
func externalOrder(o *model.Order) bool {
	switch o.BizType {
	case model.BizAPI, model.BizQRCode:
		return true
	case model.BizTest:
		from, ok := extInt(o.Ext, "from_merchant")
		return ok && from == o.MerchantID
	}
	return false
}

// Pay 向上游发起支付并返回调起参数。付款码支付（ResultScan）成功时内部已完成 MarkPaid。
// 需要先获取 openid 时原样返回 channel.ErrNeedOpenID（由 paypage 完成 OAuth 后重试）。
func (s *Service) Pay(ctx context.Context, in PayInput) (*model.Order, *channel.PayResult, error) {
	o, err := store.OrderGet(ctx, s.d.Pool, in.TradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, model.NotFound("订单不存在")
		}
		return nil, nil, err
	}
	return s.PayOrder(ctx, o, in)
}

// PayOrder 与 Pay 相同，但直接使用调用方手里刚创建 / 刚读到的订单，省去一次查询（下单接口的热路径用）。
// o 必须是数据库中的最新状态；in.TradeNo 被忽略。
func (s *Service) PayOrder(ctx context.Context, o *model.Order, in PayInput) (*model.Order, *channel.PayResult, error) {
	if o == nil {
		return nil, nil, model.NotFound("订单不存在")
	}
	ctx = logctx.WithMerchantID(logctx.WithTradeNo(ctx, o.TradeNo), o.MerchantID) // 发起支付的日志带上订单号与商户号
	now := s.now()
	switch {
	case o.Status != model.OrderUnpaid:
		return o, nil, model.ErrOrderPaid
	case o.ClosedAt != nil:
		return o, nil, model.ErrOrderClosed
	case o.ExpireAt != nil && !o.ExpireAt.After(now):
		return o, nil, model.ErrOrderExpired
	}

	// 下单之后商户可能已被封禁或关闭收款：每次发起支付都重新检查，不能只在下单时把关
	m, err := s.merchant(ctx, o.MerchantID)
	if err != nil {
		return o, nil, err
	}
	if err := merchantCanPay(m, externalOrder(o)); err != nil {
		return o, nil, err
	}

	// 收银台：买家此刻才选定支付方式
	if o.PayTypeID == 0 || o.ChannelID == 0 {
		if in.PayType == "" {
			return o, nil, model.BadRequest("请选择支付方式")
		}
		rt, err := s.snapshot(ctx)
		if err != nil {
			return o, nil, err
		}
		device := string(in.Device)
		if o, err = s.assignRoute(ctx, rt, m, o, in.PayType, device, 0, nil); err != nil {
			return nil, nil, err
		}
	} else if o.ChannelMode == model.ChannelModeDirect {
		// 通道在下单时已经选定：发起支付前再看一次余额（下单之后余额可能已被别的订单的服务费扣成负数）
		err := s.checkDirectBalance(ctx, o.MerchantID, store.OrderRoute{
			ChannelID: o.ChannelID, ChannelMode: o.ChannelMode, PayAmount: o.PayAmount, MerchantAmount: o.MerchantAmount,
		})
		if err != nil {
			return o, nil, err
		}
	}

	_, plugin, ch, err := s.channelFor(ctx, o)
	if err != nil {
		return o, nil, err
	}
	if err := s.checkSubPayee(ctx, o, plugin, ch); err != nil {
		return o, nil, err
	}
	// 外币收款：先把报价存进订单再请求上游。这样不论下单成功、失败还是超时，之后到来的支付结果都有报价可核对
	if q, ok := plugin.(channel.Quoter); ok {
		fx, err := q.Quote(ch, channelOrder(o))
		if err != nil {
			return o, nil, s.upstreamError(ctx, "报价", o.TradeNo, err)
		}
		if o, err = s.saveFX(ctx, o, fx); err != nil {
			return o, nil, err
		}
	}
	method := in.Method
	if method == "" {
		method = channel.MethodWeb
	}
	device := in.Device
	if device == "" {
		device = channel.Device(o.Device)
	}
	if device == "" {
		device = channel.DevicePC
	}
	req := &channel.PayRequest{
		Channel:       ch,
		Order:         channelOrder(o),
		Method:        method,
		Device:        device,
		NotifyURL:     s.UpstreamNotifyURL(ctx, o.TradeNo),
		ReturnURL:     s.PageURL(ctx, PageReturn, o.TradeNo),
		CashierURL:    s.PageURL(ctx, PageSubmit, o.TradeNo),
		SiteURL:       s.siteURL(ctx),
		AuthCode:      in.AuthCode,
		SubOpenID:     in.SubOpenID,
		SubAppID:      in.SubAppID,
		IsApplet:      in.IsApplet,
		ProfitSharing: extBool(o.Ext, extProfitSharing),
	}
	res, err := plugin.Submit(ctx, req)
	if err != nil {
		if errors.Is(err, channel.ErrNeedOpenID) || errors.Is(err, channel.ErrNotSupported) {
			return o, nil, err
		}
		return o, nil, s.upstreamError(ctx, "下单", o.TradeNo, err)
	}
	if res == nil {
		return o, nil, s.upstreamError(ctx, "下单", o.TradeNo, errors.New("插件返回了空结果"))
	}

	// 外币收款的通道：记下本次下单的外币报价，之后的通知 / 查单 / 退款以它为准（见 fx.go）
	if res.FX != nil {
		if o, err = s.saveFX(ctx, o, res.FX); err != nil {
			return o, nil, err
		}
	}

	// 部分上游在下单时就分配了单号（之后查单 / 关单 / 退款要用），先记下来；支付成功后以通知里的为准
	if res.APITradeNo != "" && res.APITradeNo != o.APITradeNo {
		if _, err := store.OrderUpdate(ctx, s.d.Pool, o.TradeNo, store.Fields{"api_trade_no": res.APITradeNo}); err != nil {
			return o, nil, err
		}
		cp := *o
		cp.APITradeNo = res.APITradeNo
		o = &cp
	}

	if res.Type == channel.ResultScan && res.Paid != nil {
		paid, err := s.MarkPaid(ctx, o.TradeNo, *res.Paid)
		if err != nil {
			return o, nil, err
		}
		return paid, res, nil
	}
	return o, res, nil
}

// channelOrder 把订单转成插件可见的形状（金额为买家实付）。
//
// 插件看到的 TradeNo 是这笔订单在上游的商户订单号（model.Order.UpstreamTradeNo：设置了「上游订单号前缀」时为
// 前缀 + 平台订单号），而不是平台订单号本身。这里是交易核心把订单交给插件的唯一出口：下单、付款码、查单、关单、
// 退款与退款查询都经过它，所以插件无需关心前缀；插件带回来的商户订单号则要与同一个值比对（见 upstream.go）。
func channelOrder(o *model.Order) *channel.Order {
	co := &channel.Order{
		TradeNo:    o.UpstreamTradeNo(),
		APITradeNo: o.APITradeNo,
		Name:       o.Name,
		Amount:     o.PayAmount,
		ClientIP:   o.ClientIP,
		CreatedAt:  o.CreatedAt,
		FX:         orderFX(o.Ext),
	}
	if o.ExpireAt != nil {
		co.ExpireAt = *o.ExpireAt
	}
	return co
}

// upstreamError 把插件返回的错误转成可展示的业务错误：*channel.Error 取其文本；其它错误只写日志，对外给通用提示。
func (s *Service) upstreamError(ctx context.Context, action, no string, err error) error {
	var ce *channel.Error
	if errors.As(err, &ce) {
		msg := ce.Msg
		if msg == "" {
			msg = "支付通道返回错误"
		}
		if ce.Code != "" {
			msg = "[" + ce.Code + "]" + msg
		}
		return model.ErrUpstream.WithMsg("%s", msg)
	}
	if errors.Is(err, channel.ErrPayUnknown) {
		// 付款码支付等：请求已到上游但结果未知且没能撤销。订单保持未支付，由异步通知或定时查单确定结果
		s.d.Logger.WarnContext(ctx, "trade: 上游支付结果未知", "action", action, "no", no, "err", err)
		return model.ErrUpstream.WithMsg("支付结果未知，请稍后查询订单状态；确认之前请勿让买家重复付款")
	}
	if errors.Is(err, context.Canceled) {
		return err
	}
	s.d.Logger.ErrorContext(ctx, "trade: 上游通道请求失败", "action", action, "no", no, "err", err)
	return model.ErrUpstream.WithMsg("支付通道暂时不可用，请稍后再试")
}

// SyncUpstream 主动向上游查单，已支付则补单（内部调用 MarkPaid）。返回最新订单。
func (s *Service) SyncUpstream(ctx context.Context, tradeNo string) (*model.Order, error) {
	ctx = logctx.WithTradeNo(ctx, tradeNo)
	o, err := store.OrderGet(ctx, s.d.Pool, tradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("订单不存在")
		}
		return nil, err
	}
	if o.Status != model.OrderUnpaid {
		return o, nil
	}
	if o.ChannelID == 0 {
		return o, model.Rejected("订单尚未选择支付通道，无法查单")
	}
	_, plugin, ch, err := s.channelFor(ctx, o)
	if err != nil {
		return o, err
	}
	q, ok := plugin.(channel.Querier)
	if !ok {
		return o, model.Rejected("当前支付通道不支持查单")
	}
	paid, err := q.Query(ctx, ch, channelOrder(o))
	if err != nil {
		return o, s.upstreamError(ctx, "查单", tradeNo, err)
	}
	if paid == nil {
		return o, nil
	}
	return s.MarkPaid(ctx, tradeNo, *paid)
}

// SupportsQuery 判断订单所用的通道是否支持主动查单（order_query 任务用，走缓存）。
func (s *Service) SupportsQuery(ctx context.Context, channelID int64) bool {
	if channelID == 0 {
		return false
	}
	row, _, err := s.channelRow(ctx, channelID)
	if err != nil {
		return false
	}
	p, ok := channel.Get(row.Plugin)
	if !ok {
		return false
	}
	_, ok = p.(channel.Querier)
	return ok
}

// Close 关闭未支付订单（同时尝试关闭上游订单）。merchantID 为 0 表示不限（后台 / 定时任务）。
// 已关闭的订单再次关闭视为成功。上游关单失败时立即查单一次（见 closeUpstream），已支付则补单入账；
// 这种情况下 Close 返回「订单已支付，不能关闭」。
func (s *Service) Close(ctx context.Context, merchantID int64, tradeNo string) error {
	o, err := store.OrderGet(ctx, s.d.Pool, tradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return model.NotFound("订单不存在")
		}
		return err
	}
	if merchantID != 0 && o.MerchantID != merchantID {
		return model.NotFound("订单不存在")
	}
	if o.Status != model.OrderUnpaid {
		return model.Rejected("订单已支付，不能关闭")
	}
	if o.ClosedAt != nil {
		return nil
	}
	hit, err := store.OrderClose(ctx, s.d.Pool, tradeNo, s.now())
	if err != nil {
		return err
	}
	if !hit {
		cur, err := store.OrderGet(ctx, s.d.Pool, tradeNo)
		if err != nil {
			return err
		}
		if cur.Status != model.OrderUnpaid {
			return model.Rejected("订单已支付，不能关闭")
		}
		return nil
	}
	if s.closeUpstream(ctx, o) {
		// 关单失败后查单发现买家已经付款：订单已补单入账（关闭标记随之清除）
		return model.Rejected("订单已支付，不能关闭")
	}
	return nil
}

// closeUpstream 尽力关闭上游订单：通道插件实现了 Closer 才调用。
//
// 上游关单失败时立即向上游查单一次（SyncUpstream）：失败最常见的原因是买家恰好在关单前付了款
// （微信 ORDERPAID、支付宝 ACQ.TRADE_STATUS_ERROR、Stripe 会话已完成等），此时直接补单入账，
// 不必等异步通知或定时查单；查单也不能确认时只记日志，之后上游若仍然通知支付成功，MarkPaid 照常入账。
// 返回 true 表示查单确认已支付并已补单入账。
func (s *Service) closeUpstream(ctx context.Context, o *model.Order) (paid bool) {
	if o.ChannelID == 0 {
		return false
	}
	_, plugin, ch, err := s.channelFor(ctx, o)
	if err != nil {
		return false
	}
	c, ok := plugin.(channel.Closer)
	if !ok {
		return false
	}
	cctx, cancel := detach(ctx, 20*time.Second)
	defer cancel()
	cerr := c.Close(cctx, ch, channelOrder(o))
	if cerr == nil {
		return false
	}
	s.d.Logger.WarnContext(ctx, "trade: 关闭上游订单失败，改为向上游查单确认", "trade_no", o.TradeNo, "err", cerr)
	if _, ok := plugin.(channel.Querier); !ok {
		return false
	}
	cur, err := s.SyncUpstream(cctx, o.TradeNo)
	switch {
	case err != nil:
		s.d.Logger.WarnContext(ctx, "trade: 关单失败后查单也未成功，等待上游通知或定时查单", "trade_no", o.TradeNo, "err", err)
	case cur != nil && cur.Status != model.OrderUnpaid:
		s.d.Logger.WarnContext(ctx, "trade: 关单失败后查单确认上游已支付，已补单入账", "trade_no", o.TradeNo)
		return true
	}
	return false
}

// CloseExpired 批量关闭超时未支付的订单（order_expire 任务用），返回本次关闭的数量。
// 对已选定通道、且插件支持关单的订单尽力调用上游关单。每次最多处理 limit 条，调用方循环直到返回 0。
func (s *Service) CloseExpired(ctx context.Context, limit int) (int, error) {
	now := s.now()
	mins := int64(30)
	if s.d.Conf != nil {
		if v := s.d.Conf.GetInt(ctx, sysconf.KeyOrderExpireMinutes); v > 0 {
			mins = v
		}
	}
	nos, err := store.OrdersExpireBatch(ctx, s.d.Pool, now, now.Add(-time.Duration(mins)*time.Minute), limit)
	if err != nil {
		return 0, err
	}
	for _, no := range nos {
		if ctx.Err() != nil {
			break
		}
		o, err := store.OrderGet(ctx, s.d.Pool, no)
		if err != nil {
			continue
		}
		s.closeUpstream(ctx, o)
	}
	return len(nos), nil
}
