package trade

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// 外币收款（Stripe、PayPal 等配置了结算货币 / 汇率的通道）：
//
//   - 下单：请求上游之前向插件取得报价（channel.Quoter）——币种、外币金额（最小货币单位）与汇率，存进订单 ext.fx；
//     没有实现 Quoter 的插件在下单成功后经 PayResult.FX 报告；
//   - 入账：通知 / 查单回报的外币金额（PaidInfo.ForeignAmount）必须与 ext.fx 完全一致，币种也必须一致；
//     没有报价、又没有可核对的人民币金额时一律不入账，由管理员核实后经 SettleForeign 处理；
//   - 退款：按 ext.fx 的「外币金额 / 人民币实付」比例折算，每笔退款折算出的外币金额记在 ext.fx_refunds[退款单号]，
//     同一退款单号重试时不变；累计退款等于实付时最后一笔取剩余的全部外币，保证各笔之和不超过、也不少于实收。
//
// 这样后台在下单之后调整汇率，既不会让已付款的订单对不上账，也不会让退款按新汇率多退或少退。
const (
	extFX        = "fx"
	extFXRefunds = "fx_refunds"
)

// orderFX 读取订单 ext.fx；没有或格式不对时返回 nil。
func orderFX(raw json.RawMessage) *channel.FX {
	if len(raw) == 0 {
		return nil
	}
	var m struct {
		FX *channel.FX `json:"fx"`
	}
	if json.Unmarshal(raw, &m) != nil || m.FX == nil || m.FX.Currency == "" || m.FX.Minor <= 0 {
		return nil
	}
	return m.FX
}

// saveFX 把插件报告的外币报价存进订单（下单后、把调起参数交给买家之前）。返回带上报价的订单副本。
func (s *Service) saveFX(ctx context.Context, o *model.Order, fx *channel.FX) (*model.Order, error) {
	if fx == nil {
		return o, nil
	}
	if fx.Currency == "" || fx.Minor <= 0 {
		return o, errors.New("trade: 插件报告的外币报价不完整")
	}
	norm := *fx
	norm.Currency = strings.ToLower(norm.Currency)
	if cur := orderFX(o.Ext); cur != nil && *cur == norm {
		return o, nil
	}
	patch, err := json.Marshal(map[string]any{extFX: norm})
	if err != nil {
		return o, err
	}
	hit, err := store.OrderMergeExt(ctx, s.d.Pool, o.TradeNo, patch)
	if err != nil {
		return o, err
	}
	if !hit {
		return o, model.ErrOrderPaid
	}
	cp := *o
	if cp.Ext, err = mergeExt(o.Ext, map[string]any{extFX: norm}); err != nil {
		return o, err
	}
	return &cp, nil
}

// checkPaidAmount 核对上游回报的实付金额（MarkPaid 事务内调用）。返回非空字符串表示不一致，内容用于风控记录。
//
//   - 上游给出了人民币金额（Amount > 0）：必须等于订单实付；
//   - 上游给出了外币金额：订单记录了外币报价时币种与金额都必须一致；没有报价、
//     也没有核对过人民币金额的，视为不一致——外币金额本身证明不了买家付够了钱（旧订单见 SettleForeign）；
//   - 插件声明了 Info.ReportsAmount（总能给出金额）却两者都没有可核对的：视为不一致；
//   - 其它（插件不保证提供金额、且没有回报）：不核对，保持原有行为。
func (s *Service) checkPaidAmount(ctx context.Context, o *model.Order, paid channel.PaidInfo) string {
	verified := false
	if paid.Amount > 0 {
		if paid.Amount != o.PayAmount {
			return "订单 " + o.TradeNo + " 应付 " + o.PayAmount.String() + " 元，上游通知实付 " + paid.Amount.String() + " 元"
		}
		verified = true
	}
	if paid.ForeignAmount > 0 {
		fx := orderFX(o.Ext)
		switch {
		case fx == nil:
			if !verified {
				return fmt.Sprintf("订单 %s 没有下单时的外币报价，无法核对上游通知的实收 %d %s，请人工核实后处理",
					o.TradeNo, paid.ForeignAmount, strings.ToUpper(paid.Currency))
			}
		case !strings.EqualFold(paid.Currency, fx.Currency) || paid.ForeignAmount != fx.Minor:
			return fmt.Sprintf("订单 %s 下单时外币金额 %d %s，上游通知实收 %d %s",
				o.TradeNo, fx.Minor, strings.ToUpper(fx.Currency), paid.ForeignAmount, strings.ToUpper(paid.Currency))
		default:
			verified = true
		}
	}
	if !verified && s.reportsAmount(ctx, o.ChannelID) {
		return "订单 " + o.TradeNo + " 的上游支付结果没有可核对的实付金额（通道应当提供金额）"
	}
	return ""
}

// SettleForeign 由管理员确认一笔没有外币报价的旧订单：currency / minor 是管理员在上游后台核对过的实收币种与金额
// （最小货币单位）。
//
// 它不凭管理员的输入直接入账：先向上游查单，只有上游确认已支付、且币种与金额和管理员填写的完全一致，
// 才把它记为订单的报价并走正常的入账流程。已有报价的订单不能用它绕过核对。
func (s *Service) SettleForeign(ctx context.Context, tradeNo, currency string, minor int64) (*model.Order, error) {
	currency = strings.ToLower(strings.TrimSpace(currency))
	if len(currency) != 3 || minor <= 0 {
		return nil, model.BadRequest("请填写上游实收的币种（三位字母）与金额（最小货币单位）")
	}
	o, err := store.OrderGet(ctx, s.d.Pool, tradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("订单不存在")
		}
		return nil, err
	}
	switch {
	case o.Status != model.OrderUnpaid:
		return o, model.ErrOrderPaid
	case o.ChannelID == 0:
		return o, model.Rejected("订单尚未选择支付通道，无法查单")
	case orderFX(o.Ext) != nil:
		return o, model.Rejected("订单已有下单时的外币报价，请使用补单")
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
		return o, model.Rejected("上游没有查到这笔订单的支付记录")
	}
	if paid.ForeignAmount != minor || !strings.EqualFold(paid.Currency, currency) {
		return o, model.Rejected("上游实收为 %d %s，与填写的不一致", paid.ForeignAmount, strings.ToUpper(paid.Currency))
	}
	if _, err := s.saveFX(ctx, o, &channel.FX{Currency: currency, Minor: minor}); err != nil {
		return o, err
	}
	return s.MarkPaid(ctx, tradeNo, *paid)
}

// reportsAmount 判断通道插件是否声明了「总能给出实付金额」。
func (s *Service) reportsAmount(ctx context.Context, channelID int64) bool {
	row, _, err := s.channelRow(ctx, channelID)
	if err != nil {
		return false
	}
	p, ok := channel.Get(row.Plugin)
	return ok && p.Info().ReportsAmount
}

// refundForeign 返回一笔退款应退的外币金额（最小货币单位）；订单不是外币收款时返回 0（插件自行换算）。
//
// 结果在第一次计算时写进订单 ext.fx_refunds，之后（重试、查询）直接沿用，保证同一退款单号的请求参数不变。
// 计算在订单行锁内进行，与并发的其它退款串行。出错时记日志并返回 0。
func (s *Service) refundForeign(ctx context.Context, order *model.Order, refundNo string, amount money.Amount) int64 {
	if orderFX(order.Ext) == nil {
		return 0
	}
	tradeNo := order.TradeNo
	var minor int64
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		o, err := store.OrderGetForUpdate(ctx, tx, tradeNo)
		if err != nil {
			return err
		}
		fx := orderFX(o.Ext)
		if fx == nil || o.PayAmount <= 0 {
			return nil
		}
		allocated := fxRefunds(o.Ext)
		if v, ok := allocated[refundNo]; ok && v > 0 {
			minor = v
			return nil
		}
		refunds, err := store.RefundsByTradeNo(ctx, tx, tradeNo)
		if err != nil {
			return err
		}
		var prevCNY money.Amount
		var prevMinor int64
		for _, r := range refunds {
			if r.RefundNo == refundNo || r.Status == model.RefundFailed {
				continue
			}
			prevCNY += r.Amount
			if v, ok := allocated[r.RefundNo]; ok && v > 0 {
				prevMinor += v
			} else {
				prevMinor += scaleMinor(r.Amount, fx.Minor, o.PayAmount)
			}
		}
		minor = allocForeign(prevCNY, prevMinor, amount, fx.Minor, o.PayAmount)
		if minor <= 0 {
			return nil
		}
		return store.OrderSetFXRefund(ctx, tx, tradeNo, refundNo, minor)
	})
	if err != nil {
		s.d.Logger.ErrorContext(ctx, "trade: 折算退款外币金额失败，交由通道按当前汇率换算", "trade_no", tradeNo, "refund_no", refundNo, "err", err)
		return 0
	}
	return minor
}

// allocForeign 按累计比例折算本笔退款的外币金额：外币(累计含本笔) − 已分配外币；
// 累计达到实付时取剩余的全部外币。结果不超过剩余外币，剩余不为 0 时至少为 1 个最小单位。
func allocForeign(prevCNY money.Amount, prevMinor int64, amount money.Amount, totalMinor int64, payAmount money.Amount) int64 {
	remain := totalMinor - prevMinor
	if remain <= 0 {
		return 0
	}
	var n int64
	if prevCNY+amount >= payAmount {
		n = remain
	} else {
		n = scaleMinor(prevCNY+amount, totalMinor, payAmount) - prevMinor
	}
	if n > remain {
		n = remain
	}
	if n < 1 {
		n = 1
	}
	return n
}

// scaleMinor 计算 round(cny × totalMinor ÷ payAmount)（四舍五入，恰好一半时进位），全程整数运算。
func scaleMinor(cny money.Amount, totalMinor int64, payAmount money.Amount) int64 {
	if payAmount <= 0 || cny <= 0 {
		return 0
	}
	num := new(big.Int).Mul(big.NewInt(int64(cny)), big.NewInt(totalMinor))
	den := big.NewInt(int64(payAmount))
	num.Add(num, new(big.Int).Rsh(den, 1))
	return num.Div(num, den).Int64()
}

// fxRefunds 读取订单 ext.fx_refunds。
func fxRefunds(raw json.RawMessage) map[string]int64 {
	var m struct {
		R map[string]int64 `json:"fx_refunds"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return map[string]int64{}
	}
	if m.R == nil {
		return map[string]int64{}
	}
	return m.R
}
