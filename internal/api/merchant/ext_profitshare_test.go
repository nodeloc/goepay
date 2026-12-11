package merchant_test

import (
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/profitshare"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestMerchantProfitShare(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.as(m)
	ctx := testutil.Ctx(t)
	ch := testutil.NewChannel(t, e.a.Pool)
	yes := true
	if _, err := store.ChannelSetFeatures(ctx, e.a.Pool, ch.ID, &yes, nil, nil); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateChannels(ctx)
	e.conf(map[string]string{sysconf.KeyPSDelayMinutes: "0"})

	// 未开放：不能新增
	if cfg := c.get("/profit-share/config").ok(); cfg.boolean("receiver_open") || len(cfg.list("channels")) != 0 {
		t.Fatalf("未开放时：%s", cfg.Raw)
	}
	body := map[string]any{"channel_id": ch.ID, "account_type": channel.PSAlipayUserID, "account": "2088000033334444",
		"rate": "5.00", "password": testPassword}
	c.post("/profit-share/receivers", body).fail(http.StatusUnprocessableEntity, 0)

	e.conf(map[string]string{sysconf.KeyPSMerchantReceiver: "1"})
	cfg := c.get("/profit-share/config").ok()
	if !cfg.boolean("receiver_open") || len(cfg.list("channels")) != 1 || cfg.str("channels.0.max_rate") == "" {
		t.Fatalf("开放后：%s", cfg.Raw)
	}
	// 需要登录密码
	noPwd := map[string]any{"channel_id": ch.ID, "account_type": channel.PSAlipayUserID, "account": "2088000033334444", "rate": "5.00"}
	c.post("/profit-share/receivers", noPwd).fail(http.StatusBadRequest, 0)
	r := c.post("/profit-share/receivers", body).ok().noSecrets("2088000033334444")
	rid := int64(r.num("id"))
	if r.str("rate") != "5.00" || r.str("channel_name") == "" {
		t.Fatalf("新增结果不符：%s", r.Raw)
	}
	if _, ok := r.obj()["merchant_id"]; ok {
		t.Fatal("DTO 不应带 merchant_id")
	}
	if e.audits(m.ID, "merchant.profitshare.receiver.create") != 1 {
		t.Fatal("缺少审计")
	}
	if l := c.get("/profit-share/receivers").ok(); len(l.list("items")) != 1 {
		t.Fatalf("列表不符：%s", l.Raw)
	}
	c.put("/profit-share/receivers/"+sid(float64(rid)), map[string]any{"rate": "6.00", "password": testPassword}).ok()

	// 别的商户看不到
	other := e.as(e.newMerchant())
	other.get("/profit-share/receivers/"+sid(float64(rid))).fail(http.StatusNotFound, 0)
	other.del("/profit-share/receivers/"+sid(float64(rid))).fail(http.StatusNotFound, 0)

	// 分账记录
	o, err := e.a.Trade.CreateOrder(ctx, trade.CreateOrderInput{
		MerchantID: m.ID, BizType: model.BizAPI, PayType: "alipay", OutTradeNo: "O" + testutil.NewNo(), Name: "商品",
		Amount: 10000, NotifyURL: "https://merchant.example.com/notify", SignVersion: model.SignV1, ClientIP: "203.0.113.1", Device: "pc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.Trade.MarkPaid(ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "API" + o.TradeNo, Amount: o.PayAmount}); err != nil {
		t.Fatal(err)
	}
	shareNo := profitshare.ShareNoOf(o.TradeNo)
	list := c.get("/profit-share/orders").ok().noSecrets("2088000033334444")
	if list.num("total") != 1 || list.str("items.0.share_no") != shareNo || list.str("items.0.amount") != "6.00" ||
		list.str("items.0.reserved") != "6.00" || list.str("summary.amount") != "6.00" {
		t.Fatalf("分账记录不符：%s", list.Raw)
	}
	if _, ok := list.obj()["items"].([]any)[0].(map[string]any)["api_share_no"]; ok {
		t.Fatal("DTO 不应带上游单号")
	}
	if d := c.get("/profit-share/orders/" + shareNo).ok(); d.str("items.0.owner_text") == "" {
		t.Fatalf("详情不符：%s", d.Raw)
	}
	other.get("/profit-share/orders/"+shareNo).fail(http.StatusNotFound, 0)

	c.del("/profit-share/receivers/" + sid(float64(rid))).ok()
	if l := c.get("/profit-share/receivers").ok(); len(l.list("items")) != 0 {
		t.Fatalf("删除后列表不符：%s", l.Raw)
	}
}
