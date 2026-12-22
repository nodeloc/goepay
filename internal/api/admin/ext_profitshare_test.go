package admin_test

import (
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/profitshare"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestAdminProfitShare(t *testing.T) {
	e := setup(t)
	c, a := e.super()
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := testutil.NewChannel(t, e.a.Pool)
	e.conf(map[string]string{sysconf.KeyPSDelayMinutes: "0"})

	c.put("/channels/"+id(ch.ID)+"/features", map[string]any{"profit_sharing": true}).ok()
	chs := c.get("/profit-share/channels").ok()
	found := false
	for _, it := range chs.list("items") {
		if v := it.(map[string]any); int64(v["id"].(float64)) == ch.ID {
			found = v["profit_sharing"] == true && len(v["account_types"].([]any)) == 4
		}
	}
	if !found {
		t.Fatalf("分账通道列表不符：%s", chs.Raw)
	}
	if d := c.get("/profit-share/dict").ok(); len(d.list("ps_status")) != 6 {
		t.Fatalf("字典不符：%s", d.Raw)
	}

	// 新增：账号只输出掩码
	const acct = "2088000011112222"
	r := c.post("/profit-share/receivers", map[string]any{
		"channel_id": ch.ID, "merchant_id": m.ID, "account_type": channel.PSAlipayUserID, "account": acct,
		"name": "张三", "rate_bp": "10.00", "bearer": model.PSBearerMerchant,
	}).ok().lacks(acct, "张三")
	rid := int64(r.num("id"))
	if r.str("rate_bp") != "10.00" || r.str("name_mask") != "张*" || r.str("account_mask") == "" || r.str("merchant_name") == "" || r.str("bearer_text") == "" {
		t.Fatalf("新增结果不符：%s", r.Raw)
	}
	if logs := e.audits(a.ID, "profitshare.receiver.create"); len(logs) != 1 {
		t.Fatal("缺少审计")
	}
	c.post("/profit-share/receivers", map[string]any{
		"channel_id": ch.ID, "account_type": "bad", "account": "x", "rate_bp": "1.00",
	}).fail(http.StatusBadRequest, 0)
	if l := c.get("/profit-share/receivers?channel_id=" + id(ch.ID)).ok().lacks(acct); l.num("total") != 1 {
		t.Fatalf("列表不符：%s", l.Raw)
	}
	if v := c.post("/profit-share/receivers/"+id(rid)+"/reveal", nil).ok(); v.str("account") != acct || v.str("name") != "张三" {
		t.Fatalf("查看完整账号不符：%s", v.Raw)
	}
	if len(e.audits(a.ID, "profitshare.receiver.reveal")) != 1 {
		t.Fatal("查看完整账号应写审计")
	}
	c.put("/profit-share/receivers/"+id(rid), map[string]any{"rate_bp": "8.00", "remark": "调低"}).ok()

	// 只读权限不能改、不能看完整账号
	viewer := e.as(e.newAdmin(model.PermProfitShareView))
	viewer.get("/profit-share/receivers/" + id(rid)).ok()
	viewer.post("/profit-share/receivers/"+id(rid)+"/reveal", nil).fail(http.StatusForbidden, 0)
	viewer.put("/profit-share/receivers/"+id(rid), map[string]any{"rate_bp": "1.00"}).fail(http.StatusForbidden, 0)

	// 订单入账 → 分账单 → 后台立即发起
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
	list := c.get("/profit-share/orders?trade_no=" + o.TradeNo).ok().lacks(acct)
	if list.num("total") != 1 || list.str("items.0.share_no") != shareNo || list.str("items.0.amount") != "8.00" ||
		list.str("summary.amount") != "8.00" || list.str("items.0.items.0.account_mask") == "" {
		t.Fatalf("分账单列表不符：%s", list.Raw)
	}
	d := c.post("/profit-share/orders/"+shareNo+"/submit", nil).ok()
	if d.num("status") != model.PSSuccess || d.str("status_text") == "" || d.str("merchant_name") == "" {
		t.Fatalf("发起后应成功：%s", d.Raw)
	}
	if len(e.audits(a.ID, "profitshare.submit")) != 1 {
		t.Fatal("发起应写审计")
	}
	c.post("/profit-share/orders/"+shareNo+"/cancel", nil).fail(http.StatusUnprocessableEntity, 0)
	d = c.post("/profit-share/orders/"+shareNo+"/return", nil).ok()
	if d.num("status") != model.PSReturned || len(d.list("returns")) != 1 {
		t.Fatalf("手动回退不符：%s", d.Raw)
	}
	c.get("/profit-share/orders/PSNOTEXIST").fail(http.StatusNotFound, 0)
	e.verify(m.ID)

	// 退款失败后欠接收方的钱：详情里可见，线下补付后登记（写审计，不能重复登记）
	o2, err := e.a.Trade.CreateOrder(ctx, trade.CreateOrderInput{
		MerchantID: m.ID, BizType: model.BizAPI, PayType: "alipay", OutTradeNo: "O" + testutil.NewNo(), Name: "商品",
		Amount: 10000, NotifyURL: "https://merchant.example.com/notify", SignVersion: model.SignV1, ClientIP: "203.0.113.1", Device: "pc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.Trade.MarkPaid(ctx, o2.TradeNo, channel.PaidInfo{APITradeNo: "API" + o2.TradeNo, Amount: o2.PayAmount}); err != nil {
		t.Fatal(err)
	}
	share2 := "/profit-share/orders/" + profitshare.ShareNoOf(o2.TradeNo)
	c.post(share2+"/submit", nil).ok()
	c.post(share2+"/resolve-owed", nil).fail(http.StatusUnprocessableEntity, 0)
	if _, err := e.a.Trade.Refund(ctx, trade.RefundInput{MerchantID: m.ID, TradeNo: o2.TradeNo, OutRefundNo: "R" + testutil.NewNo(),
		Source: model.RefundSourceMerchant, Reason: "mock:fail"}); err == nil {
		t.Fatal("退款应失败")
	}
	if d := c.get(share2).ok(); d.str("items.0.owed") != "8.00" {
		t.Fatalf("应显示欠付金额：%s", d.Raw)
	}
	if d := c.post(share2+"/resolve-owed", nil).ok(); d.str("items.0.owed") != "0.00" || d.str("items.0.resettled") != "8.00" {
		t.Fatalf("登记补付：%s", d.Raw)
	}
	c.post(share2+"/resolve-owed", nil).fail(http.StatusUnprocessableEntity, 0)
	if len(e.audits(a.ID, "profitshare.resolve_owed")) != 1 {
		t.Fatal("登记补付应写审计")
	}
	e.verify(m.ID)

	c.del("/profit-share/receivers/" + id(rid)).ok()
	c.get("/profit-share/receivers/"+id(rid)).fail(http.StatusNotFound, 0)
}
