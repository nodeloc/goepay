package wxpay

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
)

// 服务商模式：填写了子商户号 sub_mch_id 时启用。
const (
	testSubMchID = "1900000109"
	testSubAppID = "wxsub0000000000009"
)

func spChannel(apiBase string, appTypes ...string) *channel.Channel {
	ch := testChannel(apiBase, appTypes...)
	ch.Config["sub_mch_id"] = testSubMchID
	return ch
}

func prepayOK(map[string]string) map[string]string {
	return map[string]string{"prepay_id": "wx2612111000000000prepay", "code_url": "weixin://wxpay/bizpayurl?pr=sp"}
}

func TestPartnerConfig(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]string
		want string
	}{
		{"普通模式", nil, ""},
		{"服务商模式", map[string]string{"sub_mch_id": testSubMchID, "sub_appid": testSubAppID}, ""},
		{"只有子商户AppID", map[string]string{"sub_appid": testSubAppID}, "必须填写子商户号"},
		{"子商户号不是数字", map[string]string{"sub_mch_id": "abc"}, "数字"},
		{"子商户号与服务商相同", map[string]string{"sub_mch_id": testMchID}, "不能与服务商商户号相同"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := testChannel("https://api.example.com")
			for k, v := range tc.set {
				ch.Config[k] = v
			}
			_, err := loadConfig(ch)
			var ce *channel.Error
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("err = %v", err)
			case tc.want != "" && (!errors.As(err, &ce) || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("err = %v, want 含 %q", err, tc.want)
			}
		})
	}
}

func TestPartnerUnifiedOrder(t *testing.T) {
	s := newWxServer(t)
	s.on("/pay/unifiedorder", prepayOK)
	p := newPlugin(s.srv.Client())
	ctx := context.Background()

	// Native：服务商的 appid / mch_id，另带 sub_mch_id；没有配置子商户AppID 时不带 sub_appid。
	if _, err := p.Submit(ctx, &channel.PayRequest{Channel: spChannel(s.srv.URL, "1"), Order: testOrder(),
		Method: channel.MethodWeb, Device: channel.DevicePC, NotifyURL: "https://pay.example.com/n"}); err != nil {
		t.Fatal(err)
	}
	r := s.last().Req
	if r["appid"] != testAppID || r["mch_id"] != testMchID || r["sub_mch_id"] != testSubMchID || r["trade_type"] != "NATIVE" {
		t.Errorf("req = %v", r)
	}
	if _, ok := r["sub_appid"]; ok {
		t.Errorf("不应带 sub_appid: %v", r)
	}

	cases := []struct {
		name               string
		subAppCfg, reqApp  string
		wantKey, wantAppID string
	}{
		{"服务商公众号的 openid", "", "", "openid", testAppID},
		{"商户传入子商户小程序", "", "wxmini00000000009", "sub_openid", "wxmini00000000009"},
		{"配置的子商户AppID", testSubAppID, "", "sub_openid", testSubAppID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := spChannel(s.srv.URL, "2")
			if tc.subAppCfg != "" {
				ch.Config["sub_appid"] = tc.subAppCfg
			}
			res, err := p.Submit(ctx, &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodJSAPI,
				SubOpenID: "oUser9", SubAppID: tc.reqApp, NotifyURL: "https://pay.example.com/n"})
			if err != nil {
				t.Fatal(err)
			}
			r := s.last().Req
			other := map[string]string{"openid": "sub_openid", "sub_openid": "openid"}[tc.wantKey]
			if r[tc.wantKey] != "oUser9" || r[other] != "" || r["appid"] != testAppID || r["sub_mch_id"] != testSubMchID {
				t.Errorf("req = %v", r)
			}
			if tc.wantAppID != testAppID && r["sub_appid"] != tc.wantAppID {
				t.Errorf("sub_appid = %q", r["sub_appid"])
			}
			d := res.Data.(map[string]string)
			if d["appId"] != tc.wantAppID {
				t.Errorf("appId = %s", d["appId"])
			}
			if d["paySign"] != sign(map[string]string{"appId": d["appId"], "timeStamp": d["timeStamp"], "nonceStr": d["nonceStr"],
				"package": d["package"], "signType": "MD5"}, testKey, "MD5") {
				t.Error("paySign 应使用服务商密钥")
			}
		})
	}

	// APP：partnerid 与 appid 配套。
	ch := spChannel(s.srv.URL, "5")
	ch.Config["sub_appid"] = testSubAppID
	res, err := p.Submit(ctx, &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodApp, NotifyURL: "https://pay.example.com/n"})
	if err != nil {
		t.Fatal(err)
	}
	if d := res.Data.(map[string]string); d["appid"] != testSubAppID || d["partnerid"] != testSubMchID {
		t.Errorf("APP 调起参数 = %v", d)
	}
	if r := s.last().Req; r["sub_appid"] != testSubAppID || r["trade_type"] != "APP" {
		t.Errorf("req = %v", r)
	}
}

func TestPartnerQueryClose(t *testing.T) {
	s := newWxServer(t)
	subInResp := testSubMchID
	s.on("/pay/orderquery", func(map[string]string) map[string]string {
		return map[string]string{"trade_state": "SUCCESS", "sub_mch_id": subInResp, "out_trade_no": "2026121110000000001",
			"transaction_id": "4200000000202612110000000001", "total_fee": "1230", "sub_openid": "oSub1", "time_end": "20261211100005"}
	})
	s.on("/pay/closeorder", func(map[string]string) map[string]string { return map[string]string{} })
	p := newPlugin(s.srv.Client())
	ctx := context.Background()
	ch := spChannel(s.srv.URL)

	paid, err := p.Query(ctx, ch, testOrder())
	if err != nil || paid == nil || paid.Amount != 1230 || paid.Buyer != "oSub1" {
		t.Fatalf("paid = %+v err = %v", paid, err)
	}
	if r := s.last().Req; r["sub_mch_id"] != testSubMchID || r["mch_id"] != testMchID {
		t.Errorf("req = %v", r)
	}
	subInResp = "1900000999"
	if paid, err := p.Query(ctx, ch, testOrder()); err == nil || paid != nil {
		t.Errorf("子商户不符应报错: %+v %v", paid, err)
	}
	if err := p.Close(ctx, ch, testOrder()); err != nil {
		t.Fatal(err)
	}
	if r := s.last().Req; r["sub_mch_id"] != testSubMchID {
		t.Errorf("关单 req = %v", r)
	}
}

func TestPartnerRefund(t *testing.T) {
	s := newWxTLSServer(t)
	s.on("/secapi/pay/refund", func(map[string]string) map[string]string { return map[string]string{"refund_id": "5000001"} })
	p := newPlugin(s.srv.Client())
	ch := certChannel(t, s.srv.URL)
	ch.Config["sub_mch_id"] = testSubMchID
	ch.Config["sub_appid"] = testSubAppID
	if _, err := p.Refund(context.Background(), refundReq(ch)); err != nil {
		t.Fatal(err)
	}
	r := s.last().Req
	if r["sub_mch_id"] != testSubMchID || r["sub_appid"] != testSubAppID || r["mch_id"] != testMchID || !s.last().PeerCert {
		t.Errorf("退款 req = %v", r)
	}

	q := newWxServer(t)
	q.on("/pay/refundquery", func(map[string]string) map[string]string {
		return map[string]string{"refund_count": "1", "out_refund_no_0": "R2026121110000000001", "refund_id_0": "5000001", "refund_status_0": "SUCCESS"}
	})
	ch.Config["api_base"] = q.srv.URL
	if res, err := newPlugin(q.srv.Client()).RefundQuery(context.Background(), refundReq(ch)); err != nil || res.Status != channel.StatusSuccess {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if r := q.last().Req; r["sub_mch_id"] != testSubMchID {
		t.Errorf("退款查询 req = %v", r)
	}
}

func TestPartnerProfitSharing(t *testing.T) {
	s := newWxTLSServer(t)
	s.on("/secapi/pay/profitsharing", func(map[string]string) map[string]string { return map[string]string{"order_id": "3000001"} })
	p := newPlugin(s.srv.Client())
	ch := certChannel(t, s.srv.URL)
	ch.Config["sub_mch_id"] = testSubMchID
	if _, err := p.ProfitShare(context.Background(), shareReq(ch)); err != nil {
		t.Fatal(err)
	}
	if r := s.last().Req; r["sub_mch_id"] != testSubMchID || r["sign_type"] != "HMAC-SHA256" {
		t.Errorf("分账 req = %v", r)
	}

	q := newWxServer(t)
	q.on("/pay/profitsharingquery", func(map[string]string) map[string]string {
		return map[string]string{"order_id": "3000001", "status": "FINISHED",
			"receivers": `[{"type":"MERCHANT_ID","account":"1900000002","amount":300,"result":"SUCCESS"},` +
				`{"type":"PERSONAL_OPENID","account":"oUser1","amount":100,"result":"SUCCESS"},` +
				`{"type":"MERCHANT_ID","account":"` + testSubMchID + `","amount":830,"result":"SUCCESS"}]`}
	})
	ch.Config["api_base"] = q.srv.URL
	res, err := newPlugin(q.srv.Client()).ProfitShareQuery(context.Background(), shareReq(ch))
	if err != nil || res.Status != channel.StatusSuccess || len(res.Receivers) != 2 {
		t.Fatalf("解冻给子商户自己的一行不应计入: res = %+v err = %v", res, err)
	}
	if r := q.last().Req; r["sub_mch_id"] != testSubMchID {
		t.Errorf("分账查询 req = %v", r)
	}
}

func TestPartnerNotify(t *testing.T) {
	p := newPlugin(nil)
	ctx := context.Background()
	ch := spChannel("https://api.example.com")
	fields := func() map[string]string {
		f := notifyFields()
		f["sub_mch_id"], f["sub_appid"], f["sub_openid"] = testSubMchID, testSubAppID, "oSub1"
		delete(f, "openid")
		return f
	}
	res, err := p.Notify(ctx, &channel.NotifyRequest{Channel: ch, Body: signedNotify(fields(), "")})
	if err != nil || res.Paid == nil || res.Paid.Buyer != "oSub1" || res.Paid.Amount != 1230 {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	for name, mutate := range map[string]func(map[string]string){
		"别的子商户": func(f map[string]string) { f["sub_mch_id"] = "1900000999" },
		"不带子商户": func(f map[string]string) { delete(f, "sub_mch_id") },
		"别的服务商": func(f map[string]string) { f["mch_id"] = "1900000888" },
	} {
		f := fields()
		mutate(f)
		if res, err := p.Notify(ctx, &channel.NotifyRequest{Channel: ch, Body: signedNotify(f, "")}); err == nil || res.Paid != nil {
			t.Errorf("%s: 应拒绝, res = %+v", name, res)
		}
	}
}

// 普通模式的请求里不出现任何子商户字段；企业付款查询即使在服务商模式下也不带子商户。
func TestPartnerKeysAbsentWithoutSubMchID(t *testing.T) {
	s := newWxServer(t)
	s.on("/pay/unifiedorder", prepayOK)
	s.on("/pay/orderquery", func(map[string]string) map[string]string { return map[string]string{"trade_state": "NOTPAY"} })
	p := newPlugin(s.srv.Client())
	ctx := context.Background()
	ch := testChannel(s.srv.URL, "1", "2")
	if _, err := p.Submit(ctx, &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodJSAPI, SubOpenID: "oUser1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Query(ctx, ch, testOrder()); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		for _, k := range []string{"sub_mch_id", "sub_appid", "sub_openid"} {
			if _, ok := c.Req[k]; ok {
				t.Errorf("%s 不应带 %s", c.Path, k)
			}
		}
	}
}

func TestPartnerInputs(t *testing.T) {
	for _, in := range New(channel.Deps{}).Info().Inputs {
		if (in.Key == "sub_mch_id" || in.Key == "sub_appid") && (!in.Sub || in.Secret || in.Required) {
			t.Errorf("%s = %+v", in.Key, in)
		}
	}
}
