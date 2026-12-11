package wxpayn

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

// 服务商模式（sp_mode=1）的请求路径与身份字段。
const (
	testSubMchID = "1900000109"
	testSubAppID = "wxsub0000000000009"
)

// spChannel 返回服务商模式的通道（子商户键模拟由子通道覆盖后的结果）。
func spChannel(tb testing.TB, apiBase string, appTypes ...string) *channel.Channel {
	ch := pubKeyChannel(tb, apiBase, appTypes...)
	ch.Config["sp_mode"] = "1"
	ch.Config["sub_mchid"] = testSubMchID
	return ch
}

// spTransaction 返回服务商模式下支付成功的交易对象。
func spTransaction() map[string]any {
	return map[string]any{
		"sp_appid": testAppID, "sp_mchid": testMchID, "sub_appid": testSubAppID, "sub_mchid": testSubMchID,
		"out_trade_no": "2026121110000000001", "transaction_id": "4200000000202612110000000001",
		"trade_type": "NATIVE", "trade_state": "SUCCESS", "success_time": "2026-12-11T10:00:05+08:00",
		"payer":  map[string]any{"sp_openid": "oSpOpenid0001", "sub_openid": "oSubOpenid0001"},
		"amount": map[string]any{"total": 1230, "payer_total": 1230, "currency": "CNY"},
	}
}

// noKeys 断言 m 中不含任何给定的键。
func noKeys(t *testing.T, what string, m map[string]any, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := m[k]; ok {
			t.Errorf("%s 不应包含 %s: %v", what, k, m)
		}
	}
}

func TestPartnerConfig(t *testing.T) {
	testKeys(t)
	cases := []struct {
		name string
		set  map[string]string
		want string // 期望的错误文案片段；空表示成功
	}{
		{"普通模式", nil, ""},
		{"服务商模式", map[string]string{"sp_mode": "1", "sub_mchid": testSubMchID, "sub_appid": testSubAppID}, ""},
		{"未开启服务商模式却填了子商户号", map[string]string{"sub_mchid": testSubMchID}, "未开启服务商模式"},
		{"未开启服务商模式却填了子商户AppID", map[string]string{"sp_mode": "0", "sub_appid": testSubAppID}, "未开启服务商模式"},
		{"子商户号不是数字", map[string]string{"sp_mode": "1", "sub_mchid": "19000001x9"}, "数字"},
		{"子商户号与服务商相同", map[string]string{"sp_mode": "1", "sub_mchid": testMchID}, "不能与服务商商户号相同"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := pubKeyChannel(t, "https://api.example.com")
			for k, v := range tc.set {
				ch.Config[k] = v
			}
			_, err := loadTradeConfig(ch)
			var ce *channel.Error
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("err = %v", err)
			case tc.want != "" && (!errors.As(err, &ce) || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("err = %v, want 含 %q 的 *channel.Error", err, tc.want)
			}
		})
	}
}

// 服务商模式缺子商户号：支付类操作不发请求，返回可展示的业务错误；投诉、转账等通道级操作不受影响。
func TestPartnerRequiresSubMchID(t *testing.T) {
	s := newPubKeyServer(t)
	ch := spChannel(t, s.srv.URL, "1")
	delete(ch.Config, "sub_mchid")
	p := newPlugin(s.srv.Client())
	ctx := context.Background()
	var ce *channel.Error
	_, err := p.Submit(ctx, &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC, NotifyURL: testNotify})
	if !errors.As(err, &ce) || !strings.Contains(err.Error(), "子商户号不能为空") {
		t.Errorf("Submit err = %v", err)
	}
	if _, err := p.Query(ctx, ch, testOrder()); !errors.As(err, &ce) {
		t.Errorf("Query err = %v", err)
	}
	if err := p.Close(ctx, ch, testOrder()); !errors.As(err, &ce) {
		t.Errorf("Close err = %v", err)
	}
	if res, err := p.Refund(ctx, refundReq(ch)); res != nil || !errors.As(err, &ce) {
		t.Errorf("Refund res = %+v err = %v", res, err)
	}
	if res, err := p.ProfitShare(ctx, shareReq(ch)); res != nil || !errors.As(err, &ce) {
		t.Errorf("ProfitShare res = %+v err = %v", res, err)
	}
	if res, err := p.Notify(ctx, signedNotify(t, ch, spTransaction(), notifyOpt{key: pubModeKey, serial: testPubKeyID})); err == nil || res.Paid != nil {
		t.Errorf("Notify 应拒绝: res = %+v", res)
	}
	if got := s.paths(); got != "" {
		t.Errorf("不应有请求到达上游: %s", got)
	}
}

func TestPartnerNativeAndH5(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/pay/partner/transactions/native", func(c wxCall) (int, any) {
		return 200, map[string]string{"code_url": "weixin://wxpay/bizpayurl?pr=sp"}
	})
	s.on("POST /v3/pay/partner/transactions/h5", func(c wxCall) (int, any) {
		return 200, map[string]string{"h5_url": "https://wx.tenpay.example.com/h5?prepay_id=x"}
	})
	p := newPlugin(s.srv.Client())

	ch := spChannel(t, s.srv.URL, "1", "3")
	res, err := p.Submit(context.Background(), &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodWeb,
		Device: channel.DevicePC, NotifyURL: testNotify, ProfitSharing: true})
	if err != nil || res.Type != channel.ResultQRCode || res.QRCode != "weixin://wxpay/bizpayurl?pr=sp" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	b := s.last().Body
	for k, v := range map[string]any{"sp_appid": testAppID, "sp_mchid": testMchID, "sub_mchid": testSubMchID,
		"out_trade_no": "2026121110000000001", "notify_url": testNotify} {
		if b[k] != v {
			t.Errorf("%s = %v, want %v", k, b[k], v)
		}
	}
	noKeys(t, "服务商下单请求体", b, "appid", "mchid", "sub_appid")
	if si, _ := b["settle_info"].(map[string]any); si["profit_sharing"] != true {
		t.Errorf("settle_info = %v", b["settle_info"])
	}

	// 配置了子商户AppID：H5 下单带 sub_appid。
	ch.Config["sub_appid"] = testSubAppID
	res, err = p.Submit(context.Background(), &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodJump,
		Device: channel.DeviceMobile, NotifyURL: testNotify, SiteURL: "https://pay.example.com/"})
	if err != nil || res.Type != channel.ResultJump {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	c := s.last()
	if c.Path != "/v3/pay/partner/transactions/h5" || c.Body["sub_appid"] != testSubAppID || c.Body["sp_appid"] != testAppID {
		t.Errorf("H5 请求 = %s %v", c.Path, c.Body)
	}
	scene, _ := c.Body["scene_info"].(map[string]any)
	if _, ok := scene["h5_info"]; !ok {
		t.Errorf("scene_info = %v", scene)
	}
}

func TestPartnerJSAPI(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/pay/partner/transactions/jsapi", func(c wxCall) (int, any) {
		return 200, map[string]string{"prepay_id": "wx2612111000000000prepay"}
	})
	p := newPlugin(s.srv.Client())
	cases := []struct {
		name      string
		mutate    func(r *channel.PayRequest)
		wantAppID string // 调起参数的 appId
		wantSub   string // 请求体的 sub_appid（空表示不带）
		payerKey  string
	}{
		{"服务商公众号的 openid", func(r *channel.PayRequest) {}, testAppID, "", "sp_openid"},
		{"绑定的公众号即服务商 AppID", func(r *channel.PayRequest) { r.Channel.WxMP = &channel.WxAccount{AppID: testAppID} }, testAppID, "", "sp_openid"},
		{"子商户小程序", func(r *channel.PayRequest) { r.SubAppID = "wxmini00000000009" }, "wxmini00000000009", "wxmini00000000009", "sub_openid"},
		{"配置的子商户AppID", func(r *channel.PayRequest) { r.Channel.Config["sub_appid"] = testSubAppID }, testSubAppID, testSubAppID, "sub_openid"},
		{"绑定的服务商公众号优先于子商户AppID", func(r *channel.PayRequest) {
			r.Channel.Config["sub_appid"] = testSubAppID
			r.Channel.WxMP = &channel.WxAccount{AppID: testAppID}
		}, testAppID, testSubAppID, "sp_openid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &channel.PayRequest{Channel: spChannel(t, s.srv.URL, "2"), Order: testOrder(), Method: channel.MethodJSAPI,
				SubOpenID: "oUser9", NotifyURL: testNotify}
			tc.mutate(req)
			res, err := p.Submit(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			b := s.last().Body
			payer, _ := b["payer"].(map[string]any)
			if len(payer) != 1 || payer[tc.payerKey] != "oUser9" {
				t.Errorf("payer = %v, want %s", payer, tc.payerKey)
			}
			if got, _ := b["sub_appid"].(string); got != tc.wantSub || b["sp_appid"] != testAppID || b["sub_mchid"] != testSubMchID {
				t.Errorf("body = %v", b)
			}
			d := res.Data.(map[string]string)
			if d["appId"] != tc.wantAppID {
				t.Errorf("appId = %s, want %s", d["appId"], tc.wantAppID)
			}
			if !rawVerify(&mchKey.PublicKey, d["paySign"], d["appId"], d["timeStamp"], d["nonceStr"], d["package"]) {
				t.Error("paySign 应使用服务商私钥签名")
			}
		})
	}
}

func TestPartnerApp(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/pay/partner/transactions/app", func(c wxCall) (int, any) {
		return 200, map[string]string{"prepay_id": "wx2612111000000000prepay"}
	})
	p := newPlugin(s.srv.Client())
	cases := []struct {
		name                 string
		subAppID             string
		wantAppID, wantMchID string
	}{
		{"服务商应用", "", testAppID, testMchID},
		{"子商户应用", testSubAppID, testSubAppID, testSubMchID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := spChannel(t, s.srv.URL, "5")
			if tc.subAppID != "" {
				ch.Config["sub_appid"] = tc.subAppID
			}
			res, err := p.Submit(context.Background(), &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodApp, NotifyURL: testNotify})
			if err != nil {
				t.Fatal(err)
			}
			d := res.Data.(map[string]string)
			// partnerid 与 appid 配套：服务商 AppID 配服务商商户号，子商户 AppID 配子商户号。
			if d["appid"] != tc.wantAppID || d["partnerid"] != tc.wantMchID {
				t.Errorf("调起参数 = %v", d)
			}
			if !rawVerify(&mchKey.PublicKey, d["sign"], d["appid"], d["timestamp"], d["noncestr"], d["prepayid"]) {
				t.Error("sign 验证失败")
			}
			if b := s.last().Body; b["sub_mchid"] != testSubMchID {
				t.Errorf("body = %v", b)
			}
		})
	}
}

func TestPartnerQueryAndClose(t *testing.T) {
	s := newPubKeyServer(t)
	var reply map[string]any
	s.on("GET /v3/pay/partner/transactions/out-trade-no/2026121110000000001", func(c wxCall) (int, any) { return 200, reply })
	s.on("POST /v3/pay/partner/transactions/out-trade-no/2026121110000000001/close", func(c wxCall) (int, any) { return 204, nil })
	p := newPlugin(s.srv.Client())
	ctx := context.Background()
	ch := spChannel(t, s.srv.URL)

	reply = spTransaction()
	paid, err := p.Query(ctx, ch, testOrder())
	if err != nil || paid == nil || paid.Amount != 1230 || paid.APITradeNo != "4200000000202612110000000001" || paid.Buyer != "oSpOpenid0001" {
		t.Fatalf("paid = %+v err = %v", paid, err)
	}
	q := s.last().Query
	if q.Get("sp_mchid") != testMchID || q.Get("sub_mchid") != testSubMchID || q.Has("mchid") {
		t.Errorf("查询串 = %v", q)
	}

	// 应答里的子商户号与通道不符（例如被串单）：不能当作已支付。
	reply = spTransaction()
	reply["sub_mchid"] = "1900000999"
	if paid, err := p.Query(ctx, ch, testOrder()); err == nil || paid != nil {
		t.Errorf("子商户号不符应报错: paid = %+v err = %v", paid, err)
	}

	if err := p.Close(ctx, ch, testOrder()); err != nil {
		t.Fatal(err)
	}
	b := s.last().Body
	if len(b) != 2 || b["sp_mchid"] != testMchID || b["sub_mchid"] != testSubMchID {
		t.Errorf("关单请求体 = %v", b)
	}
}

func TestPartnerNotify(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	ctx := context.Background()
	ch := spChannel(t, "https://api.example.com")
	opt := notifyOpt{key: pubModeKey, serial: testPubKeyID}

	res, err := p.Notify(ctx, signedNotify(t, ch, spTransaction(), opt))
	if err != nil || res.Paid == nil || res.TradeNo != "2026121110000000001" || res.Paid.Amount != 1230 || res.Paid.Buyer != "oSpOpenid0001" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if res.Ack.Status != http.StatusOK {
		t.Errorf("ack = %+v", res.Ack)
	}

	onlySub := spTransaction()
	onlySub["payer"] = map[string]any{"sub_openid": "oSubOpenid0001"}
	if res, err := p.Notify(ctx, signedNotify(t, ch, onlySub, opt)); err != nil || res.Paid.Buyer != "oSubOpenid0001" {
		t.Errorf("只有 sub_openid 时: res = %+v err = %v", res, err)
	}

	bad := map[string]func(m map[string]any){
		"别的子商户":   func(m map[string]any) { m["sub_mchid"] = "1900000999" },
		"别的服务商":   func(m map[string]any) { m["sp_mchid"] = "1900000888" },
		"普通模式的报文": func(m map[string]any) { delete(m, "sp_mchid"); delete(m, "sub_mchid"); m["mchid"] = testMchID },
	}
	for name, mutate := range bad {
		tr := spTransaction()
		mutate(tr)
		if res, err := p.Notify(ctx, signedNotify(t, ch, tr, opt)); err == nil || res.Paid != nil || res.Ack.Status == http.StatusOK {
			t.Errorf("%s: 应拒绝, res = %+v", name, res)
		}
	}

	// 普通模式的通道不接受服务商报文。
	if res, err := p.Notify(ctx, signedNotify(t, pubKeyChannel(t, "https://api.example.com"), spTransaction(), opt)); err == nil || res.Paid != nil {
		t.Errorf("普通模式通道收到服务商报文应拒绝: res = %+v", res)
	}
}

func TestPartnerRefund(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/refund/domestic/refunds", func(c wxCall) (int, any) {
		return 200, map[string]any{"refund_id": "50000000002026121100000001", "out_refund_no": "R2026121110000000001", "status": "PROCESSING"}
	})
	s.on("GET /v3/refund/domestic/refunds/R2026121110000000001", func(c wxCall) (int, any) {
		return 200, map[string]any{"refund_id": "50000000002026121100000001", "out_refund_no": "R2026121110000000001", "status": "SUCCESS"}
	})
	p := newPlugin(s.srv.Client())
	ctx := context.Background()
	ch := spChannel(t, s.srv.URL)

	res, err := p.Refund(ctx, refundReq(ch))
	if err != nil || res.Status != channel.StatusProcessing {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	b := s.last().Body
	if b["sub_mchid"] != testSubMchID || b["out_refund_no"] != "R2026121110000000001" {
		t.Errorf("退款请求体 = %v", b)
	}
	res, err = p.RefundQuery(ctx, refundReq(ch))
	if err != nil || res.Status != channel.StatusSuccess {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if q := s.last().Query; q.Get("sub_mchid") != testSubMchID {
		t.Errorf("退款查询串 = %v", q)
	}

	// 普通模式：退款请求不带 sub_mchid，查询不带查询串。
	plain := pubKeyChannel(t, s.srv.URL)
	if _, err := p.Refund(ctx, refundReq(plain)); err != nil {
		t.Fatal(err)
	}
	noKeys(t, "普通模式退款请求体", s.last().Body, "sub_mchid")
	if _, err := p.RefundQuery(ctx, refundReq(plain)); err != nil {
		t.Fatal(err)
	}
	if q := s.last().Query; len(q) != 0 {
		t.Errorf("普通模式退款查询串 = %v", q)
	}
}

func TestPartnerProfitSharing(t *testing.T) {
	s := newPubKeyServer(t)
	shareReply := func() map[string]any {
		r := shareBody("FINISHED", "SUCCESS", "SUCCESS")
		// 服务商模式下解冻给分账方自己的那一行是子商户号。
		r["receivers"] = append(r["receivers"].([]map[string]any)[:2],
			map[string]any{"type": "MERCHANT_ID", "account": testSubMchID, "amount": 830, "result": "SUCCESS"})
		return r
	}
	s.on("POST /v3/profitsharing/orders", func(c wxCall) (int, any) { return 200, shareReply() })
	s.on("GET /v3/profitsharing/orders/P2026121110000000001", func(c wxCall) (int, any) { return 200, shareReply() })
	s.on("POST /v3/profitsharing/orders/unfreeze", func(c wxCall) (int, any) { return 200, map[string]any{"state": "PROCESSING"} })
	s.on("POST /v3/profitsharing/return-orders", func(c wxCall) (int, any) {
		return 200, map[string]any{"return_id": "R1", "result": "SUCCESS"}
	})
	s.on("POST /v3/profitsharing/receivers/add", func(c wxCall) (int, any) { return 200, map[string]any{} })
	s.on("POST /v3/profitsharing/receivers/delete", func(c wxCall) (int, any) { return 200, map[string]any{} })
	p := newPlugin(s.srv.Client())
	ctx := context.Background()
	ch := spChannel(t, s.srv.URL)

	res, err := p.ProfitShare(ctx, shareReq(ch))
	if err != nil || res.Status != channel.StatusSuccess || len(res.Receivers) != 2 {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if b := s.last().Body; b["sub_mchid"] != testSubMchID || b["appid"] != testAppID {
		t.Errorf("分账请求体 = %v", b)
	}
	if res, err = p.ProfitShareQuery(ctx, shareReq(ch)); err != nil || len(res.Receivers) != 2 {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if q := s.last().Query; q.Get("sub_mchid") != testSubMchID || q.Get("transaction_id") != "4200000000202612110000000001" {
		t.Errorf("分账查询串 = %v", q)
	}
	if err := p.ProfitShareFinish(ctx, ch, shareReq(ch).Order, "F2026121110000000001"); err != nil {
		t.Fatal(err)
	}
	if b := s.last().Body; b["sub_mchid"] != testSubMchID {
		t.Errorf("解冻请求体 = %v", b)
	}
	if _, err := p.ProfitShareReturn(ctx, returnReq(ch)); err != nil {
		t.Fatal(err)
	}
	if b := s.last().Body; b["sub_mchid"] != testSubMchID {
		t.Errorf("回退请求体 = %v", b)
	}
	recv := channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000002", Name: "示例商户全称"}
	if err := p.AddReceiver(ctx, ch, recv); err != nil {
		t.Fatal(err)
	}
	if b := s.last().Body; b["sub_mchid"] != testSubMchID || b["appid"] != testAppID {
		t.Errorf("添加接收方请求体 = %v", b)
	}
	if err := p.DeleteReceiver(ctx, ch, recv); err != nil {
		t.Fatal(err)
	}
	if b := s.last().Body; b["sub_mchid"] != testSubMchID {
		t.Errorf("删除接收方请求体 = %v", b)
	}
}

func TestPartnerComplaints(t *testing.T) {
	s := newPubKeyServer(t)
	const id = "200201820200101080076610000"
	s.on("GET /v3/merchant-service/complaints-v2", func(c wxCall) (int, any) {
		item := complaintJSON(id, "PENDING", "2026-12-10T10:00:00+08:00")
		item["complainted_mchid"] = testSubMchID
		return 200, map[string]any{"data": []any{item}, "total_count": 1}
	})
	s.on("GET /v3/merchant-service/complaints-v2/"+id, func(c wxCall) (int, any) {
		return 200, map[string]any{"complaint_id": id, "complainted_mchid": testSubMchID}
	})
	s.on("POST /v3/merchant-service/complaints-v2/"+id+"/response", func(c wxCall) (int, any) { return 204, nil })
	s.on("POST /v3/merchant-service/complaints-v2/"+id+"/complete", func(c wxCall) (int, any) { return 204, nil })
	p := newPlugin(s.srv.Client())
	ctx := context.Background()

	// 投诉按通道同步，服务商通道本身不带子商户号：不限定被诉商户，取全部子商户的投诉。
	ch := spChannel(t, s.srv.URL)
	delete(ch.Config, "sub_mchid")
	items, err := p.ListComplaints(ctx, ch, fixedNow.Add(-48*time.Hour), fixedNow)
	if err != nil || len(items) != 1 || items[0].Detail["complainted_mchid"] != testSubMchID {
		t.Fatalf("items = %+v err = %v", items, err)
	}
	if q := s.last().Query; q.Has("complainted_mchid") {
		t.Errorf("服务商通道拉取投诉不应限定被诉商户: %v", q)
	}

	// 回复 / 完结：先查详情取得被诉的子商户号。
	if err := p.ReplyComplaint(ctx, ch, id, "已为您办理退款", nil); err != nil {
		t.Fatal(err)
	}
	if got := s.paths(); !strings.HasSuffix(got, "GET /v3/merchant-service/complaints-v2/"+id+",POST /v3/merchant-service/complaints-v2/"+id+"/response") {
		t.Errorf("请求顺序 = %s", got)
	}
	if b := s.last().Body; b["complainted_mchid"] != testSubMchID {
		t.Errorf("回复请求体 = %v", b)
	}
	if err := p.CompleteComplaint(ctx, ch, id); err != nil {
		t.Fatal(err)
	}
	if b := s.last().Body; b["complainted_mchid"] != testSubMchID {
		t.Errorf("完结请求体 = %v", b)
	}

	// 通道带子商户号时直接使用，不查详情，列表也限定为该子商户。
	before := s.count("GET /v3/merchant-service/complaints-v2/" + id)
	sub := spChannel(t, s.srv.URL)
	if err := p.CompleteComplaint(ctx, sub, id); err != nil {
		t.Fatal(err)
	}
	if s.count("GET /v3/merchant-service/complaints-v2/"+id) != before || s.last().Body["complainted_mchid"] != testSubMchID {
		t.Errorf("不应查询详情: %s", s.paths())
	}
	if _, err := p.ListComplaints(ctx, sub, fixedNow.Add(-48*time.Hour), fixedNow); err != nil {
		t.Fatal(err)
	}
	if q := s.last().Query; q.Get("complainted_mchid") != testSubMchID {
		t.Errorf("查询串 = %v", q)
	}
}

func TestPartnerInputs(t *testing.T) {
	info := New(channel.Deps{}).Info()
	keys := map[string]channel.Input{}
	for _, in := range info.Inputs {
		keys[in.Key] = in
	}
	if in := keys["sp_mode"]; in.Sub || in.Default != "0" {
		t.Errorf("sp_mode = %+v（不能由子通道覆盖，默认关闭）", in)
	}
	for _, k := range []string{"sub_mchid", "sub_appid"} {
		if in := keys[k]; !in.Sub || in.ShowIf != "sp_mode=1" || in.Secret {
			t.Errorf("%s = %+v", k, in)
		}
	}
}
