package trade_test

import (
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/testutil"
)

func (e *env) take(amount int64) {
	e.t.Helper()
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{
		MerchantID: e.m.ID, Direction: model.DirExpense, Amount: money.Amount(amount), BizType: model.BalAdjust,
		Remark: "测试扣款", AllowNegative: true,
	}); err != nil {
		e.t.Fatalf("take: %v", err)
	}
}

func wantDirectBalance(t *testing.T, err error) {
	t.Helper()
	be := wantBiz(t, err, model.CodeInsufficientBalance)
	if be.Msg != "当前商户余额不足，无法完成支付，请商户登录用户中心充值余额" {
		t.Fatalf("提示文案应与易支付一致，得到 %q", be.Msg)
	}
}

// 回归（安全审查 B3）：商户直清通道的服务费在支付成功时从余额扣（允许为负），修复前下单 / 选路时不看余额，
// 商户可以一直用直清通道收款而不充值，欠费没有上限。与易支付一致：服务费 > 余额时拒绝下单。
func TestDirectChannelRequiresBalanceForFee(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Mode, c.RateBP = model.ChannelModeDirect, 9900 })
	e.noRateLimit()

	// 余额 0，服务费 1.00：拒绝，且不落库
	in := e.input(10000)
	_, err := e.a.Trade.CreateOrder(e.ctx, in)
	wantDirectBalance(t, err)
	var n int
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT count(*) FROM orders WHERE merchant_id = $1`, e.m.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("被拒绝的下单不应落库：%d %v", n, err)
	}
	// 余额比服务费少一分：仍然拒绝；恰好相等：通过
	e.give(99)
	_, err = e.a.Trade.CreateOrder(e.ctx, in)
	wantDirectBalance(t, err)
	e.give(1)
	o, err := e.a.Trade.CreateOrder(e.ctx, in)
	if err != nil || o.ChannelMode != model.ChannelModeDirect || o.PayAmount-o.MerchantAmount != 100 {
		t.Fatalf("余额恰好够付服务费时应可下单：%v %+v", err, o)
	}
	// 买家承担手续费时服务费按实付 − 实收计算（100 ÷ 0.99 = 101.01，服务费 1.01 > 余额 1.00）
	buyer := int16(model.FeeModeBuyer)
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(10000, func(in *trade.CreateOrderInput) { in.FeeMode = &buyer }))
	wantDirectBalance(t, err)

	// 付款后余额归零：不再接受新的直清订单，直到充值
	if _, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, paidInfo(o.PayAmount)); err != nil {
		t.Fatal(err)
	}
	if e.balance() != 0 {
		t.Fatalf("余额应为 0：%s", e.balance())
	}
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(10000))
	wantDirectBalance(t, err)
	e.give(500)
	if _, err := e.a.Trade.CreateOrder(e.ctx, e.input(10000)); err != nil {
		t.Fatalf("充值后应可下单：%v", err)
	}
	e.verifyLedger()
}

// 收银台：下单时没有选支付方式（不选路、不检查），买家在收银台选定直清通道的支付方式时检查余额。
func TestDirectChannelBalanceCheckedAtCashier(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Mode, c.RateBP = model.ChannelModeDirect, 9900 })
	e.noRateLimit()
	o := e.order(10000, func(in *trade.CreateOrderInput) { in.PayType = "" })
	if o.ChannelID != 0 {
		t.Fatalf("收银台订单下单时不应选路：%+v", o)
	}
	_, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, PayType: "alipay", Method: channel.MethodWeb})
	wantDirectBalance(t, err)
	if cur := e.getOrder(o.TradeNo); cur.ChannelID != 0 || cur.PayTypeID != 0 {
		t.Fatalf("被拒绝的选路不应写回订单：%+v", cur)
	}
	// 商户用同一订单号、带上支付方式重新提交（reuseOrder → assignRoute）：同样检查
	again := e.input(10000, func(in *trade.CreateOrderInput) { in.OutTradeNo = o.OutTradeNo })
	_, err = e.a.Trade.CreateOrder(e.ctx, again)
	wantDirectBalance(t, err)

	e.give(100)
	cur, res, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, PayType: "alipay", Method: channel.MethodWeb})
	if err != nil || res == nil || cur.ChannelID != e.ch.ID || cur.ChannelMode != model.ChannelModeDirect {
		t.Fatalf("充值后应可在收银台选定直清通道：%v %+v", err, cur)
	}
}

// 与易支付的判断式一致（服务费 > 余额即拒绝）：余额为负时，即使这笔订单没有服务费也拒绝；
// 平台代收通道不受影响（服务费从货款里扣，不依赖余额）。
func TestDirectChannelNegativeBalanceAndPlatformChannel(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Mode = model.ChannelModeDirect }) // 费率 100%，服务费为 0
	e.noRateLimit()
	if _, err := e.a.Trade.CreateOrder(e.ctx, e.input(10000)); err != nil {
		t.Fatalf("服务费为 0、余额为 0 时应可下单：%v", err)
	}
	e.take(1)
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(10000))
	wantDirectBalance(t, err)

	// 换成平台代收通道：余额为负也可以收款
	e.exec(`UPDATE channels SET mode = $1 WHERE id = $2`, model.ChannelModePlatform, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	if o, err := e.a.Trade.CreateOrder(e.ctx, e.input(10000)); err != nil || o.ChannelMode != model.ChannelModePlatform {
		t.Fatalf("平台代收通道不应检查余额：%v", err)
	}
}

// 回归（安全审查 B6）：测试支付的收款方是发起商户自己时（商户中心发起、未配置统一的测试收款商户），
// 钱按正常费率进它自己的余额，必须与真实收款一样受收款开关与风控约束。修复前这类订单跳过了两项检查，
// 收款权限被关闭的商户仍可每笔收 100 元。后台测试通道、计入平台测试商户的测试支付不受影响。
func TestSelfTestPayRespectsPayStatusAndRisk(t *testing.T) {
	e := newEnv(t)
	e.noRateLimit()
	self := func(in *trade.CreateOrderInput) {
		in.BizType, in.OutTradeNo, in.NotifyURL, in.ReturnURL = model.BizTest, "TEST"+testutil.NewNo(), "", ""
		in.Ext = map[string]any{"from_merchant": e.m.ID, "source": "merchant_center"}
	}
	if _, err := e.a.Trade.CreateOrder(e.ctx, e.input(100, self)); err != nil {
		t.Fatalf("收款正常的商户应可给自己做测试支付：%v", err)
	}

	// 风控：买家 IP 在黑名单里
	if _, err := e.a.Risk.BlacklistAdd(e.ctx, riskInput(model.BlackIP, "203.0.113.66")); err != nil {
		t.Fatal(err)
	}
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(100, self, func(in *trade.CreateOrderInput) { in.ClientIP = "203.0.113.66" }))
	wantBiz(t, err, model.CodeRiskBlocked)

	// 收款开关关闭
	e.exec(`UPDATE merchants SET pay_status = 0 WHERE id = $1`, e.m.ID)
	e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(100, self))
	if be := wantBiz(t, err, 422); !strings.Contains(be.Msg, "未开启收款功能") {
		t.Fatalf("收款关闭的商户不能给自己做测试支付，得到 %q", be.Msg)
	}

	// 别的商户发起、计入本商户（平台配置的测试收款商户），以及后台测试通道（没有 from_merchant）：不受收款开关影响
	other := newMerchant(e)
	toPlatform := func(in *trade.CreateOrderInput) {
		self(in)
		in.Ext = map[string]any{"from_merchant": other, "source": "merchant_center"}
	}
	if _, err := e.a.Trade.CreateOrder(e.ctx, e.input(100, toPlatform)); err != nil {
		t.Fatalf("计入平台测试商户的测试支付不应受收款开关限制：%v", err)
	}
	admin := func(in *trade.CreateOrderInput) {
		self(in)
		in.Ext = nil
		in.ChannelID = e.ch.ID
	}
	if _, err := e.a.Trade.CreateOrder(e.ctx, e.input(100, admin)); err != nil {
		t.Fatalf("后台测试通道不应受收款开关限制：%v", err)
	}
}

// 通道在下单时已经选定的订单，发起支付时再查一次余额：下单之后余额被别的订单的服务费扣光，就不能再发起支付。
func TestDirectChannelBalanceRecheckedOnPay(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Mode, c.RateBP = model.ChannelModeDirect, 9900 })
	e.noRateLimit()
	e.give(100) // 恰好够一笔订单的服务费
	first := e.order(10000)
	second := e.order(10000) // 选路时余额仍是 1.00，两笔都能下单
	if _, err := e.a.Trade.MarkPaid(e.ctx, first.TradeNo, paidInfo(first.PayAmount)); err != nil {
		t.Fatal(err)
	}
	if e.balance() != 0 {
		t.Fatalf("第一笔付款后余额应为 0：%s", e.balance())
	}
	_, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: second.TradeNo, Method: channel.MethodWeb})
	wantDirectBalance(t, err)
	e.give(100)
	if _, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: second.TradeNo, Method: channel.MethodWeb}); err != nil {
		t.Fatalf("充值后应可发起支付：%v", err)
	}
	e.verifyLedger()
}
