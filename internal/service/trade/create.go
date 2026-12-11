package trade

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/logctx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/risk"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

const (
	maxOutTradeNoLen = 64
	maxNameBytes     = 127
	maxURLLen        = 512
	maxParamLen      = 512

	outTradeNoConstraint = "orders_merchant_out_uq"
)

// CreateOrder 创建订单（未指定支付方式时只落库，等待收银台选择）。
// 同一商户重复提交同一 OutTradeNo：未支付且金额一致 → 返回原订单；已支付 → model.ErrOrderPaid；金额不一致 → 409。
//
// 热路径上商户、路由数据、系统配置、黑名单都来自进程内缓存，一笔新订单只有一次 PostgreSQL 往返（INSERT）。
func (s *Service) CreateOrder(ctx context.Context, in CreateOrderInput) (*model.Order, error) {
	ctx = logctx.WithMerchantID(ctx, in.MerchantID) // 本次下单的日志带上商户号
	if err := normalizeCreate(&in); err != nil {
		return nil, err
	}
	m, err := s.merchant(ctx, in.MerchantID)
	if err != nil {
		return nil, err
	}
	switch m.Status {
	case model.MerchantNormal:
	case model.MerchantPending:
		return nil, model.Rejected("商户未通过审核，无法支付！")
	default:
		return nil, model.Rejected("商户已被封禁，无法支付！")
	}
	// 测试支付的收款方是发起商户自己时与真实收款无异（见 selfTestPay），同样受收款开关与风控约束
	external := in.BizType == model.BizAPI || in.BizType == model.BizQRCode || selfTestPay(&in)
	if external && m.PayStatus != model.StatusOn {
		return nil, model.Rejected("商户未开启收款功能，无法支付！")
	}

	// 金额范围：全站 → 商户（通道的范围在选路时过滤）
	if s.d.Conf != nil {
		if min := s.d.Conf.GetAmount(ctx, sysconf.KeyPayMinAmount); min > 0 && in.Amount < min {
			return nil, model.Rejected("最小支付金额为%s元", min)
		}
		if max := s.d.Conf.GetAmount(ctx, sysconf.KeyPayMaxAmount); max > 0 && in.Amount > max {
			return nil, model.Rejected("最大支付金额为%s元", max)
		}
	}
	if m.PayMin != nil && *m.PayMin > 0 && in.Amount < *m.PayMin {
		return nil, model.Rejected("最小支付金额为%s元", *m.PayMin)
	}
	if m.PayMax != nil && *m.PayMax > 0 && in.Amount > *m.PayMax {
		return nil, model.Rejected("最大支付金额为%s元", *m.PayMax)
	}

	domain := risk.NormalizeDomain(in.Domain)
	if domain == "" {
		domain = hostOf(in.NotifyURL)
	}
	if domain == "" {
		domain = hostOf(in.ReturnURL)
	}
	if external && s.d.Risk != nil {
		if err := s.d.Risk.CheckOrder(ctx, risk.OrderCheck{
			MerchantID: in.MerchantID, Name: in.Name, ClientIP: in.ClientIP, Domain: domain, URL: in.NotifyURL,
		}); err != nil {
			return nil, err
		}
	}

	feeMode := m.FeeMode
	if in.FeeMode != nil {
		feeMode = *in.FeeMode
	}
	now := s.now()
	o := &model.Order{
		OutTradeNo:  in.OutTradeNo,
		MerchantID:  in.MerchantID,
		BizType:     in.BizType,
		Name:        in.Name,
		Amount:      in.Amount,
		Status:      model.OrderUnpaid,
		NotifyURL:   in.NotifyURL,
		ReturnURL:   in.ReturnURL,
		Param:       in.Param,
		SignVersion: in.SignVersion,
		ClientIP:    in.ClientIP,
		Province:    s.d.GeoIP.Province(in.ClientIP),
		Device:      in.Device,
		Domain:      domain,
		CreatedAt:   now,
		TradeDate:   model.DateOf(now),
	}
	ext := in.Ext
	if feeMode != m.FeeMode {
		// 收银台稍后选路时要用到下单时指定的手续费承担方
		if ext == nil {
			ext = map[string]any{}
		}
		ext[extFeeMode] = feeMode
	}
	routeNow := in.PayType != "" || in.ChannelID > 0
	if in.SubChannelID > 0 && !routeNow {
		// 收银台稍后选路时按商户指定的子通道选
		ext = cloneExt(ext)
		ext[extSubChannel] = in.SubChannelID
	}
	if len(ext) > 0 {
		raw, err := json.Marshal(ext)
		if err != nil {
			return nil, model.BadRequest("扩展信息格式不正确")
		}
		o.Ext = raw
	}
	if s.d.Conf != nil {
		if mins := s.d.Conf.GetInt(ctx, sysconf.KeyOrderExpireMinutes); mins > 0 {
			exp := now.Add(time.Duration(mins) * time.Minute)
			o.ExpireAt = &exp
		}
	}

	if routeNow {
		rt, err := s.snapshot(ctx)
		if err != nil {
			return nil, err
		}
		var res *routeResult
		if in.SubChannelID > 0 && in.ChannelID == 0 {
			res, err = s.routeToSub(ctx, rt, m, in.PayType, in.Device, in.BizType, in.Amount, in.SubChannelID)
		} else {
			res, err = s.route(ctx, rt, m, in.PayType, in.Device, in.BizType, in.Amount, in.ChannelID, false)
		}
		if err != nil {
			return nil, err
		}
		r, err := orderRoute(res, in.Amount, feeMode)
		if err != nil {
			return nil, err
		}
		if err := s.checkDirectBalance(ctx, in.MerchantID, r); err != nil {
			return nil, err
		}
		applyRoute(o, r)
		// 扩展（分账等）按选定的通道给订单追加标记
		if patch := s.runRouted(ctx, o, res.ch); len(patch) > 0 {
			raw, err := mergeExt(o.Ext, patch)
			if err != nil {
				return nil, err
			}
			o.Ext = raw
		}
	}

	// 发给上游的商户订单号在下单时就定下来（前缀 + 平台订单号），之后修改系统配置不影响这笔订单（见 upstream.go）
	prefix, err := s.upstreamPrefix(ctx)
	if err != nil {
		return nil, err
	}

	// 乐观插入：绝大多数请求是新订单；撞到 (merchant_id, out_trade_no) 唯一约束再走复用逻辑
	for attempt := 0; ; attempt++ {
		o.TradeNo = s.d.IDGen.TradeNo(ctx)
		o.UpstreamNo = ""
		if prefix != "" {
			o.UpstreamNo = prefix + o.TradeNo
		}
		if o.OutTradeNo == "" {
			o.OutTradeNo = o.TradeNo // 内部订单（充值、测试、收款码）没有商户订单号
		}
		ins := *o
		err := store.OrderInsert(ctx, s.d.Pool, &ins)
		if err == nil {
			return &ins, nil
		}
		if !db.IsUniqueViolation(err) {
			return nil, err
		}
		if db.ConstraintName(err) == outTradeNoConstraint {
			return s.reuseOrder(ctx, m, in, feeMode)
		}
		if attempt >= 2 { // 平台订单号撞号：重新取号，最多 3 次
			return nil, err
		}
		if in.OutTradeNo == "" {
			o.OutTradeNo = ""
		}
	}
}

// extFeeMode 是 orders.ext 里记录「下单时指定的手续费承担方」的键。
const extFeeMode = "fee_mode"

// extProfitSharing 是 orders.ext 里标记「该订单支付后需要分账」的键（由分账功能写入）。
const extProfitSharing = "profit_sharing"

func applyRoute(o *model.Order, r store.OrderRoute) {
	o.PayTypeID = r.PayTypeID
	o.ChannelID = r.ChannelID
	o.PayAmount = r.PayAmount
	o.MerchantAmount = r.MerchantAmount
	o.Profit = r.Profit
	o.RateBP = r.RateBP
	o.ChannelMode = r.ChannelMode
	o.SubChannelID = r.SubChannelID
}

func cloneExt(ext map[string]any) map[string]any {
	out := make(map[string]any, len(ext)+1)
	for k, v := range ext {
		out[k] = v
	}
	return out
}

// mergeExt 把 patch 并入订单已有的扩展信息（同名键覆盖），返回新的 JSON。
func mergeExt(raw json.RawMessage, patch map[string]any) (json.RawMessage, error) {
	cur := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &cur); err != nil {
			return nil, model.BadRequest("扩展信息格式不正确")
		}
	}
	for k, v := range patch {
		cur[k] = v
	}
	out, err := json.Marshal(cur)
	if err != nil {
		return nil, model.BadRequest("扩展信息格式不正确")
	}
	return out, nil
}

// reuseOrder 处理重复提交的商户订单号。
func (s *Service) reuseOrder(ctx context.Context, m *model.Merchant, in CreateOrderInput, feeMode int16) (*model.Order, error) {
	e, err := store.OrderGetByOutTradeNo(ctx, s.d.Pool, in.MerchantID, in.OutTradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.Conflict("订单正在创建中，请稍后重试")
		}
		return nil, err
	}
	if e.Status != model.OrderUnpaid {
		return nil, model.ErrOrderPaid.WithMsg("该订单已支付，请勿重复提交")
	}
	if e.Amount != in.Amount {
		return nil, model.Conflict("商户订单号已存在且金额不一致，请更换商户订单号")
	}
	if e.Name != in.Name || e.NotifyURL != in.NotifyURL || e.ReturnURL != in.ReturnURL || e.Param != in.Param {
		return nil, model.Conflict("商户订单号已存在且订单参数有变化，请更换商户订单号")
	}
	if e.ClosedAt != nil {
		return nil, model.ErrOrderClosed.WithMsg("该订单已关闭，请更换商户订单号重新发起")
	}
	if e.ExpireAt != nil && !e.ExpireAt.After(s.now()) {
		return nil, model.ErrOrderExpired.WithMsg("该订单已超时，请更换商户订单号重新发起")
	}
	if in.PayType == "" && in.ChannelID == 0 {
		return e, nil
	}
	rt, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if e.PayTypeID != 0 {
		// 已选定通道的订单可能已经提交给上游：换通道会让上游的支付通知无法验签，因此不允许改支付方式
		if in.PayType != "" && rt.payTypeName(e.PayTypeID) != in.PayType {
			return nil, model.Conflict("该订单已选择其它支付方式，请更换商户订单号")
		}
		return e, nil
	}
	return s.assignRoute(ctx, rt, m, e, in.PayType, in.Device, in.ChannelID, &feeMode)
}

// assignRoute 为尚未选定支付方式的订单选路、计费并写回。feeMode 为 nil 时取下单时记录的值，再退回商户配置。
func (s *Service) assignRoute(ctx context.Context, rt *routing, m *model.Merchant, o *model.Order,
	payType, device string, channelID int64, feeMode *int16) (*model.Order, error) {
	if device == "" {
		device = o.Device
	}
	var (
		res *routeResult
		err error
	)
	if subID, ok := extInt(o.Ext, extSubChannel); ok && subID > 0 && channelID == 0 {
		res, err = s.routeToSub(ctx, rt, m, payType, device, o.BizType, o.Amount, subID)
	} else {
		res, err = s.route(ctx, rt, m, payType, device, o.BizType, o.Amount, channelID, false)
	}
	if err != nil {
		return nil, err
	}
	fm := m.FeeMode
	if feeMode != nil {
		fm = *feeMode
	} else if v, ok := extInt(o.Ext, extFeeMode); ok {
		fm = int16(v)
	}
	r, err := orderRoute(res, o.Amount, fm)
	if err != nil {
		return nil, err
	}
	if err := s.checkDirectBalance(ctx, o.MerchantID, r); err != nil {
		return nil, err
	}
	cp := *o
	applyRoute(&cp, r)
	if patch := s.runRouted(ctx, &cp, res.ch); len(patch) > 0 {
		if r.ExtPatch, err = json.Marshal(patch); err != nil {
			return nil, model.BadRequest("扩展信息格式不正确")
		}
		if cp.Ext, err = mergeExt(o.Ext, patch); err != nil {
			return nil, err
		}
	}
	hit, err := store.OrderSetChannel(ctx, s.d.Pool, o.TradeNo, store.RouteExpect{PayTypeID: o.PayTypeID, ChannelID: o.ChannelID}, r)
	if err != nil {
		return nil, err
	}
	if !hit {
		return s.routeTaken(ctx, rt, o.TradeNo, payType)
	}
	return &cp, nil
}

// routeTaken 处理选路写入未命中：订单已支付 / 关闭，或者并发的另一个请求（买家在收银台连点、
// 两个设备同时打开）已经先选定了通道。后者不能覆盖——先发出的上游下单可能已经被买家付款，
// 换掉通道会让它的通知无法验签。同一支付方式时沿用已选定的通道（上游以平台订单号幂等，
// 再次下单拿回同一笔交易或其调起参数）；不同支付方式时明确报错，让收银台刷新。
func (s *Service) routeTaken(ctx context.Context, rt *routing, tradeNo, payType string) (*model.Order, error) {
	cur, err := store.OrderGet(ctx, s.d.Pool, tradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("订单不存在")
		}
		return nil, err
	}
	switch {
	case cur.Status != model.OrderUnpaid:
		return nil, model.ErrOrderPaid
	case cur.ClosedAt != nil:
		return nil, model.ErrOrderClosed
	case cur.PayTypeID == 0 || cur.ChannelID == 0:
		// 不应出现（选定后不会再清空）：保守地让调用方重试
		return nil, model.Conflict("订单状态已变化，请刷新页面后重试")
	case payType != "" && rt.payTypeName(cur.PayTypeID) != payType:
		return nil, model.Conflict("该订单已选择其它支付方式，请刷新页面")
	}
	return cur, nil
}

func extInt(raw json.RawMessage, key string) (int64, bool) {
	if len(raw) == 0 {
		return 0, false
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return 0, false
	}
	switch v := m[key].(type) {
	case float64:
		return int64(v), true
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func extBool(raw json.RawMessage, key string) bool {
	v, ok := extInt(raw, key)
	return ok && v != 0
}

func normalizeCreate(in *CreateOrderInput) error {
	in.OutTradeNo = strings.TrimSpace(in.OutTradeNo)
	in.Name = strings.TrimSpace(in.Name)
	in.PayType = strings.TrimSpace(in.PayType)
	in.NotifyURL = strings.TrimSpace(in.NotifyURL)
	in.ReturnURL = strings.TrimSpace(in.ReturnURL)
	in.ClientIP = strings.TrimSpace(in.ClientIP)

	switch in.BizType {
	case model.BizAPI, model.BizRecharge, model.BizQRCode, model.BizTest:
	default:
		return model.BadRequest("订单类型不正确")
	}
	if in.SignVersion != model.SignV1 && in.SignVersion != model.SignV2 {
		return model.BadRequest("签名版本不正确")
	}
	if in.FeeMode != nil && *in.FeeMode != model.FeeModeMerchant && *in.FeeMode != model.FeeModeBuyer {
		return model.BadRequest("手续费承担方(fee_mode)取值不正确")
	}
	if in.BizType == model.BizAPI && in.OutTradeNo == "" {
		return model.BadRequest("订单号(out_trade_no)不能为空")
	}
	if len(in.OutTradeNo) > maxOutTradeNoLen {
		return model.BadRequest("订单号(out_trade_no)过长")
	}
	if in.Name == "" {
		return model.BadRequest("商品名称(name)不能为空")
	}
	if !utf8.ValidString(in.Name) || !utf8.ValidString(in.Param) {
		return model.BadRequest("参数编码不正确，请使用 UTF-8")
	}
	in.Name = truncateBytes(in.Name, maxNameBytes)
	if in.Amount <= 0 {
		return model.BadRequest("金额不合法")
	}
	if in.BizType == model.BizAPI && in.NotifyURL == "" {
		return model.BadRequest("通知地址(notify_url)不能为空")
	}
	if in.NotifyURL != "" && !isHTTPURL(in.NotifyURL) {
		return model.BadRequest("通知地址(notify_url)格式不正确")
	}
	if in.ReturnURL != "" && !isHTTPURL(in.ReturnURL) {
		return model.BadRequest("回调地址(return_url)格式不正确")
	}
	if len(in.NotifyURL) > maxURLLen || len(in.ReturnURL) > maxURLLen {
		return model.BadRequest("通知地址或回调地址过长")
	}
	if len(in.Param) > maxParamLen {
		return model.BadRequest("业务扩展参数(param)过长")
	}
	if len(in.ClientIP) > 64 || len(in.Device) > 16 {
		return model.BadRequest("参数不合法")
	}
	return nil
}

// truncateBytes 把字符串截到不超过 n 字节，且不截断 UTF-8 字符。
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func isHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.Hostname() != ""
}

func hostOf(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
