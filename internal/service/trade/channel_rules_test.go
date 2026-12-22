package trade_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// ---------------------------------------------------------------- 测试用插件

// credPlugin：签名用的私钥（sign_key）与验签用的密钥（secret）是两项，另有一项选填证书（client_cert），
// 与支付宝 / 微信 V3 的凭证结构相同。
type credPlugin struct{ *mock.Plugin }

func (p credPlugin) Info() channel.Info {
	i := p.Plugin.Info()
	i.Name = "mock_cred"
	i.Inputs = append(append([]channel.Input(nil), i.Inputs...),
		channel.Input{Key: "sign_key", Sub: true, Label: "商户私钥", Type: channel.InputText, Required: true, Secret: true},
		channel.Input{Key: "client_cert", Sub: true, Label: "商户证书", Type: channel.InputText, Secret: true})
	return i
}

// quotePlugin：以外币收款且能提前报价；下单时请求发出后超时。
type quotePlugin struct{ *fxPlugin }

func (p quotePlugin) Info() channel.Info {
	i := p.fxPlugin.Info()
	i.Name = "mock_quote"
	return i
}

func (p quotePlugin) Quote(_ *channel.Channel, o *channel.Order) (*channel.FX, error) {
	if o.FX != nil {
		return o.FX, nil
	}
	return &channel.FX{Currency: "usd", Minor: 171, Rate: "7.2"}, nil
}

func (p quotePlugin) Submit(_ context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req.Method == channel.MethodJSAPI {
		return nil, channel.ErrNotSupported
	}
	return nil, errors.New("上游超时")
}

// replayPlugin：记录每次退款请求（含查询重放）收到的原因。
type replayPlugin struct {
	*mock.Plugin
	mu      sync.Mutex
	reasons []string
}

func (p *replayPlugin) Info() channel.Info {
	i := p.Plugin.Info()
	i.Name = "mock_replay"
	return i
}

func (p *replayPlugin) Refund(_ context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reasons = append(p.reasons, req.Reason)
	return &channel.RefundResult{Status: channel.StatusProcessing}, nil
}

func (p *replayPlugin) RefundQuery(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	return p.Refund(ctx, req)
}

var (
	rulePluginsOnce sync.Once
	theReplay       *replayPlugin
)

func newRuleEnv(t *testing.T, plugin, extra string, opts ...func(*model.Channel)) *env {
	t.Helper()
	registerTestPlugins()
	rulePluginsOnce.Do(func() {
		base := mock.New(channel.Deps{})
		theReplay = &replayPlugin{Plugin: base}
		channel.Register(credPlugin{base})
		channel.Register(quotePlugin{&fxPlugin{Plugin: base, refunds: map[string]int64{}}})
		channel.Register(theReplay)
	})
	return newEnv(t, append([]func(*model.Channel){func(c *model.Channel) {
		c.Plugin, c.Config = plugin, `{"secret":"`+mockSecret+`"`+extra+`}`
	}}, opts...)...)
}

func (e *env) setSub(sc *model.SubChannel, cfg map[string]string) {
	e.t.Helper()
	sealed, err := e.a.Secret.SealJSON(cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := store.SubChannelUpdate(e.ctx, e.a.Pool, sc.ID, store.Fields{"config": sealed}); err != nil {
		e.t.Fatal(err)
	}
	e.a.Trade.InvalidateSubChannels(e.ctx)
}

// ---------------------------------------------------------------- 平台代收通道的子通道不能改变收款方

func TestSubChannelPayeeOverrideSkippedOnPlatformChannel(t *testing.T) {
	e := newEnv(t) // 平台代收
	bad := e.sub(e.ch.ID, e.m.ID, map[string]string{"sub_mchid": "1900000109"})
	if o := e.order(1000); o.SubChannelID != 0 {
		t.Fatalf("改变收款方的子通道不应参与选路：%d", o.SubChannelID)
	}
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(1000, func(in *trade.CreateOrderInput) { in.SubChannelID = bad.ID }))
	wantBiz(t, err, model.CodeNoChannel)

	// 商户直清通道不受影响：只填标识的服务商模式照常使用平台通道的凭证
	direct := e.channel(directMode)
	ok := e.sub(direct.ID, e.m.ID, map[string]string{"sub_mchid": "1900000109"})
	o := e.order(1000, func(in *trade.CreateOrderInput) { in.ChannelID = direct.ID })
	_, _, ch, err := e.a.Trade.ChannelForOrder(e.ctx, o)
	if err != nil || o.SubChannelID != ok.ID || ch.Config["sub_mchid"] != "1900000109" || ch.Config["secret"] != mockSecret {
		t.Fatalf("直清通道的服务商子通道应可用：%+v %v", o, err)
	}
}

// 规则收紧之前已经用了这种子通道的订单：不能再发起支付，但已经付了款的照常验签入账、退款。
func TestSubChannelPayeeOverrideKeepsExistingOrders(t *testing.T) {
	e := newEnv(t)
	sc := e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"})
	o := e.order(1000)
	if o.SubChannelID != sc.ID {
		t.Fatal("应选中子通道")
	}
	e.setSub(sc, map[string]string{"sub_mchid": "1900000109"})

	_, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Device: channel.DevicePC})
	wantBiz(t, err, model.CodeNoChannel)

	form := mock.SignNotify(mockSecret, o.TradeNo, o.PayAmount, "API"+o.TradeNo, "buyer@example.com")
	if ack := e.a.Trade.HandleUpstreamNotify(e.ctx, trade.UpstreamNotify{TradeNo: o.TradeNo, Method: "POST", Form: form}); string(ack.Body) != "success" {
		t.Fatalf("已下订单的通知应照常处理：%s", ack.Body)
	}
	rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: o.TradeNo, Source: model.RefundSourceAdmin, Operator: "t"})
	if err != nil || rf.Status != model.RefundSuccess {
		t.Fatalf("已下订单应能退款：%+v %v", rf, err)
	}
	e.verifyLedger()
}

// ---------------------------------------------------------------- 凭证必须成套

// 攻击场景：直清子通道只换验签密钥、沿用平台的签名私钥，伪造带着别人上游单号的通知，再让平台去退别人的交易。
func TestSubChannelPartialCredentialsUnusable(t *testing.T) {
	e := newRuleEnv(t, "mock_cred", `,"sign_key":"platform-key","client_cert":"platform-cert"`, directMode)
	sc := e.sub(e.ch.ID, e.m.ID, map[string]string{"secret": subSecret, "sign_key": "own-key"})
	o := e.order(1000)
	_, _, ch, err := e.a.Trade.ChannelForOrder(e.ctx, o)
	if err != nil || o.SubChannelID != sc.ID || ch.Config["sign_key"] != "own-key" {
		t.Fatalf("凭证成套的子通道应可用：%v", err)
	}
	if v, ok := ch.Config["client_cert"]; ok {
		t.Fatalf("没有填写的选填凭证不能沿用平台通道的：%q", v)
	}

	e.setSub(sc, map[string]string{"secret": subSecret})
	if n := e.order(1000); n.SubChannelID != 0 {
		t.Fatal("凭证不成套的子通道不应参与选路")
	}
	form := mock.SignNotify(subSecret, o.TradeNo, o.PayAmount, "VICTIM", "x")
	if ack := e.a.Trade.HandleUpstreamNotify(e.ctx, trade.UpstreamNotify{TradeNo: o.TradeNo, Method: "POST", Form: form}); string(ack.Body) == "success" {
		t.Fatal("凭证不成套时不能入账")
	}
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("订单不应入账")
	}
	// 已支付的订单也不能再用这份混合的凭证退款
	e.exec(`UPDATE orders SET status = 1, api_trade_no = 'VICTIM', paid_at = now() WHERE trade_no = $1`, o.TradeNo)
	_, err = e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: o.TradeNo, Source: model.RefundSourceAdmin, Operator: "t"})
	wantBiz(t, err, model.CodeNoChannel)

	e.setSub(sc, map[string]string{"secret": subSecret, "sign_key": "own-key"})
	if _, _, _, err := e.a.Trade.ChannelForOrder(e.ctx, o); err != nil {
		t.Fatalf("补齐后应恢复：%v", err)
	}
}

func TestRefundRejectsDuplicateUpstreamTradeNo(t *testing.T) {
	e := newEnv(t)
	victim, thief := e.paid(1000), e.paid(1000)
	e.exec(`UPDATE orders SET api_trade_no = $1 WHERE trade_no = $2`, victim.APITradeNo, thief.TradeNo)
	for _, no := range []string{thief.TradeNo, victim.TradeNo} {
		rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: no, Source: model.RefundSourceAdmin, Operator: "t"})
		if be := wantBiz(t, err, 0); rf != nil || !strings.Contains(be.Msg, "上游单号") {
			t.Fatalf("上游单号重复时不应退款：%+v %v", rf, err)
		}
	}
	if e.getOrder(thief.TradeNo).Refunded != 0 {
		t.Fatal("不应累计退款")
	}
	// 另一笔从未支付：不算重复
	e.exec(`UPDATE orders SET status = 0 WHERE trade_no = $1`, thief.TradeNo)
	if rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: victim.TradeNo, Source: model.RefundSourceAdmin, Operator: "t"}); err != nil || rf.Status != model.RefundSuccess {
		t.Fatalf("没有重复时应能退款：%+v %v", rf, err)
	}
}

// ---------------------------------------------------------------- 外币报价

func hasFX(t *testing.T, o *model.Order) bool {
	t.Helper()
	var ext struct {
		FX *channel.FX `json:"fx"`
	}
	if err := json.Unmarshal(o.Ext, &ext); err != nil {
		t.Fatal(err)
	}
	return ext.FX != nil && ext.FX.Minor == 171
}

func TestFXWithoutQuoteNotCredited(t *testing.T) {
	e := newRuleEnv(t, "mock_fx", `,"query_minor":"171"`)
	o := e.order(1230) // 没有发起过支付：没有报价
	_, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "X1", Currency: "usd", ForeignAmount: 1})
	wantBiz(t, err, http.StatusUnprocessableEntity)
	if _, err := e.a.Trade.SyncUpstream(e.ctx, o.TradeNo); err == nil {
		t.Fatal("补单也不能绕过")
	}
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid || e.balance() != 0 {
		t.Fatal("没有报价的外币金额不应入账")
	}
	if e.riskEvents(model.RiskAmountMismatch) == 0 {
		t.Fatal("应记录风控事件供人工处理")
	}

	// 人工处理：填写的与上游查到的不一致时拒绝，且不留下报价
	for _, c := range []struct {
		cur   string
		minor int64
	}{{"usd", 1}, {"eur", 171}, {"", 171}, {"usd", 0}} {
		if _, err := e.a.Trade.SettleForeign(e.ctx, o.TradeNo, c.cur, c.minor); err == nil {
			t.Fatalf("%+v 不应通过", c)
		}
	}
	if hasFX(t, e.getOrder(o.TradeNo)) {
		t.Fatal("核对不通过时不应写入报价")
	}
	got, err := e.a.Trade.SettleForeign(e.ctx, o.TradeNo, "USD", 171)
	if err != nil || got.Status != model.OrderPaid || e.balance() == 0 {
		t.Fatalf("核对一致应入账：%+v %v", got, err)
	}
	e.verifyLedger()
}

// 人民币金额已经核对一致时，没有报价也可以入账。
func TestFXWithoutQuoteButCNYVerified(t *testing.T) {
	e := newRuleEnv(t, "mock_fx", "")
	o := e.order(1230)
	got, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "X1", Amount: o.PayAmount, Currency: "usd", ForeignAmount: 1230})
	if err != nil || got.Status != model.OrderPaid {
		t.Fatalf("%+v %v", got, err)
	}
}

// 报价在请求上游之前就已保存：下单超时、或该场景不支持，之后到来的支付结果仍按报价核对。
func TestFXQuoteSavedBeforeSubmit(t *testing.T) {
	for _, m := range []channel.Method{channel.MethodWeb, channel.MethodJSAPI} {
		e := newRuleEnv(t, "mock_quote", "")
		o := e.order(1230)
		if _, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Method: m, Device: channel.DevicePC}); err == nil {
			t.Fatal("测试插件的下单应失败")
		}
		if !hasFX(t, e.getOrder(o.TradeNo)) {
			t.Fatalf("%s：下单失败也应已保存报价", m)
		}
		_, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "X1", Currency: "usd", ForeignAmount: 1})
		wantBiz(t, err, http.StatusUnprocessableEntity)
		if got, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "X1", Currency: "usd", ForeignAmount: 171}); err != nil || got.Status != model.OrderPaid {
			t.Fatalf("%+v %v", got, err)
		}
	}
}

// ---------------------------------------------------------------- 退款重放

func TestRefundReplaySendsSameReason(t *testing.T) {
	e := newRuleEnv(t, "mock_replay", "")
	o := e.paid(1000)
	rf, err := e.refund(o.TradeNo, 400, "RP-1", func(in *trade.RefundInput) { in.Reason = " 商品缺货\x00 " })
	if err != nil || rf.Status != model.RefundProcessing {
		t.Fatalf("%+v %v", rf, err)
	}
	if _, err := e.a.Trade.RefundSync(e.ctx, rf.RefundNo); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(theReplay.reasons, "|"); got != "商品缺货|商品缺货" {
		t.Fatalf("重放的退款原因应与首次一致：%q", got)
	}
}

// ---------------------------------------------------------------- 发起支付时重新检查商户

func TestPayOrderRechecksMerchant(t *testing.T) {
	e := newEnv(t)
	e.noRateLimit()
	set := func(col string, v int) {
		e.exec(`UPDATE merchants SET `+col+` = $1 WHERE id = $2`, v, e.m.ID)
		e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
	}
	pay := func(o *model.Order) error {
		_, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, PayType: "alipay", Device: channel.DevicePC})
		return err
	}
	test := func(from int64) func(*trade.CreateOrderInput) {
		return func(in *trade.CreateOrderInput) {
			in.BizType, in.NotifyURL = model.BizTest, ""
			if from != 0 {
				in.Ext = map[string]any{"from_merchant": from}
			}
		}
	}
	api := e.order(1000)
	cashier := e.order(1000, func(in *trade.CreateOrderInput) { in.PayType = "" })
	self, admin := e.order(1000, test(e.m.ID)), e.order(1000, test(0))
	recharge := e.order(1000, func(in *trade.CreateOrderInput) {
		in.BizType, in.OutTradeNo, in.NotifyURL = model.BizRecharge, "", ""
	})

	set("pay_status", 0)
	for name, o := range map[string]*model.Order{"接口订单": api, "收银台订单": cashier, "给自己的测试支付": self} {
		if be := wantBiz(t, pay(o), 422); !strings.Contains(be.Msg, "未开启收款功能") {
			t.Fatalf("%s：%q", name, be.Msg)
		}
	}
	for name, o := range map[string]*model.Order{"后台测试": admin, "余额充值": recharge} {
		if err := pay(o); err != nil {
			t.Fatalf("%s 不受收款开关影响：%v", name, err)
		}
	}
	set("pay_status", 1)
	if err := pay(api); err != nil {
		t.Fatalf("恢复后应可支付：%v", err)
	}
	set("status", int(model.MerchantBanned))
	for _, o := range []*model.Order{api, recharge} {
		if be := wantBiz(t, pay(o), 422); !strings.Contains(be.Msg, "已被封禁") {
			t.Fatalf("封禁：%q", be.Msg)
		}
	}
}
