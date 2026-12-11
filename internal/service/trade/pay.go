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

	// 收银台：买家此刻才选定支付方式
	if o.PayTypeID == 0 || o.ChannelID == 0 {
		if in.PayType == "" {
			return o, nil, model.BadRequest("请选择支付方式")
		}
		m, err := s.merchant(ctx, o.MerchantID)
		if err != nil {
			return o, nil, err
		}
		rt, err := s.snapshot(ctx)
		if err != nil {
			return o, nil, err
		}
		device := string(in.Device)
		if o, err = s.assignRoute(ctx, rt, m, o, in.PayType, device, 0, nil); err != nil {
			return nil, nil, err
		}
	}

	_, plugin, ch, err := s.channelFor(ctx, o)
	if err != nil {
		return o, nil, err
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
func channelOrder(o *model.Order) *channel.Order {
	co := &channel.Order{
		TradeNo:    o.TradeNo,
		APITradeNo: o.APITradeNo,
		Name:       o.Name,
		Amount:     o.PayAmount,
		ClientIP:   o.ClientIP,
		CreatedAt:  o.CreatedAt,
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
// 已关闭的订单再次关闭视为成功。上游关单失败只记日志：之后若上游仍然支付成功，MarkPaid 照常入账。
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
	s.closeUpstream(ctx, o)
	return nil
}

// closeUpstream 尽力关闭上游订单：通道插件实现了 Closer 才调用，失败只记日志。
func (s *Service) closeUpstream(ctx context.Context, o *model.Order) {
	if o.ChannelID == 0 {
		return
	}
	_, plugin, ch, err := s.channelFor(ctx, o)
	if err != nil {
		return
	}
	c, ok := plugin.(channel.Closer)
	if !ok {
		return
	}
	cctx, cancel := detach(ctx, 20*time.Second)
	defer cancel()
	if err := c.Close(cctx, ch, channelOrder(o)); err != nil {
		s.d.Logger.WarnContext(ctx, "trade: 关闭上游订单失败", "trade_no", o.TradeNo, "err", err)
	}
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
