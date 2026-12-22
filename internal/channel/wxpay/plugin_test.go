package wxpay

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// ---------------------------------------------------------------- 签名

func TestSignVectors(t *testing.T) {
	// 期望值由独立脚本按「排序拼接 + &key=密钥」规则计算得出。
	params := map[string]string{
		"appid": testAppID, "mch_id": testMchID, "device_info": "1000", "body": "test",
		"nonce_str": "ibuaiVcKdpRxkhJA", "empty": "", "sign": "ignored",
	}
	if got, want := signString(params, testKey), "appid=wx0000000000000001&body=test&device_info=1000&mch_id=1900000001&nonce_str=ibuaiVcKdpRxkhJA&key="+testKey; got != want {
		t.Fatalf("签名串 = %q", got)
	}
	if got := sign(params, testKey, "MD5"); got != "C3E8A086180F17AFBD9D7CC1C457CEF9" {
		t.Errorf("MD5 签名 = %s", got)
	}
	if got := sign(params, testKey, ""); got != "C3E8A086180F17AFBD9D7CC1C457CEF9" {
		t.Errorf("缺省签名类型应为 MD5, got %s", got)
	}
	if got := sign(params, testKey, "HMAC-SHA256"); got != "7536B42513E0C3EF5E393D34C75675A37403AF027B97305DABCDFA59A59AF5FE" {
		t.Errorf("HMAC-SHA256 签名 = %s", got)
	}
}

func TestVerifySign(t *testing.T) {
	m := map[string]string{"a": "1", "b": "2"}
	m["sign"] = sign(m, testKey, "MD5")
	if !verifySign(m, testKey) {
		t.Fatal("合法签名应通过")
	}
	lower := map[string]string{"a": "1", "b": "2", "sign": strings.ToLower(m["sign"])}
	if !verifySign(lower, testKey) {
		t.Error("签名大小写不应影响校验")
	}
	if verifySign(m, "another-key") {
		t.Error("密钥不同必须失败")
	}
	m["b"] = "3"
	if verifySign(m, testKey) {
		t.Error("内容被篡改必须失败")
	}
	if verifySign(map[string]string{"a": "1"}, testKey) {
		t.Error("缺少签名必须失败")
	}
	h := map[string]string{"a": "1", "sign_type": "HMAC-SHA256"}
	h["sign"] = sign(h, testKey, "HMAC-SHA256")
	if !verifySign(h, testKey) {
		t.Error("HMAC-SHA256 签名应通过")
	}
	// 声明 HMAC 却给出 MD5 签名：必须失败。
	h["sign"] = sign(h, testKey, "MD5")
	if verifySign(h, testKey) {
		t.Error("签名算法与声明不符必须失败")
	}
}

func TestFenConversion(t *testing.T) {
	if fen(1230) != "1230" || fen(1) != "1" {
		t.Error("金额应输出为分的整数字符串")
	}
	for _, bad := range []string{"", "12.30", "-1", "1e3", "abc", "99999999999999999999"} {
		if _, err := parseFen(bad); err == nil {
			t.Errorf("parseFen(%q) 应失败", bad)
		}
	}
	if a, err := parseFen("1230"); err != nil || a != 1230 {
		t.Errorf("parseFen = %d, %v", a, err)
	}
}

// ---------------------------------------------------------------- 下单

func TestSubmitMatrix(t *testing.T) {
	mp := &channel.WxAccount{AppID: "wxmp000000000001", AppSecret: "s"}
	cases := []struct {
		name      string
		method    channel.Method
		device    channel.Device
		apps      []string
		mp        *channel.WxAccount
		openid    string
		cashier   string
		wantType  channel.ResultType
		wantErr   error
		wantTrade string // 期望的 trade_type，空表示不请求上游
	}{
		{name: "PC Native", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"1", "2"}, wantType: channel.ResultQRCode, wantTrade: "NATIVE"},
		{name: "PC 仅JSAPI+公众号→收银台二维码", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"2"}, mp: mp, cashier: "https://pay.example.com/pay/submit/1", wantType: channel.ResultQRCode},
		{name: "PC 仅JSAPI 无收银台地址", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"2"}, mp: mp, wantErr: channel.ErrNotSupported},
		{name: "PC 仅JSAPI 未绑定公众号", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"2"}, cashier: "https://pay.example.com/pay/submit/1", wantErr: channel.ErrNotSupported},
		{name: "PC 仅H5", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"3"}, wantErr: channel.ErrNotSupported},
		{name: "手机 H5", method: channel.MethodWeb, device: channel.DeviceMobile, apps: []string{"1", "3"}, wantType: channel.ResultJump, wantTrade: "MWEB"},
		{name: "手机 无H5→Native", method: channel.MethodWeb, device: channel.DeviceMobile, apps: []string{"1", "2"}, wantType: channel.ResultQRCode, wantTrade: "NATIVE"},
		{name: "支付宝内选微信→Native", method: channel.MethodWeb, device: channel.DeviceAlipay, apps: []string{"1"}, wantType: channel.ResultQRCode, wantTrade: "NATIVE"},
		{name: "微信内 JSAPI 无 openid", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"1", "2"}, mp: mp, wantErr: channel.ErrNeedOpenID},
		{name: "微信内 JSAPI 有 openid", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"1", "2"}, mp: mp, openid: "oUser1", wantType: channel.ResultJSAPI, wantTrade: "JSAPI"},
		{name: "微信内 线上配置(2,1 未绑公众号)→Native", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"2", "1"}, wantType: channel.ResultQRCode, wantTrade: "NATIVE"},
		{name: "微信内 仅JSAPI 未绑公众号", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"2"}, wantErr: channel.ErrNeedOpenID},
		{name: "微信内 仅Native", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"1"}, wantType: channel.ResultQRCode, wantTrade: "NATIVE"},
		{name: "微信内 仅H5", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"3"}, wantErr: channel.ErrNotSupported},
		{name: "未指定方法按 web", method: "", device: "", apps: []string{"1"}, wantType: channel.ResultQRCode, wantTrade: "NATIVE"},
		{name: "jump H5", method: channel.MethodJump, device: channel.DeviceMobile, apps: []string{"3"}, wantType: channel.ResultJump, wantTrade: "MWEB"},
		{name: "jump 无H5", method: channel.MethodJump, device: channel.DeviceMobile, apps: []string{"1", "2"}, wantErr: channel.ErrNotSupported},
		{name: "jump 微信内", method: channel.MethodJump, device: channel.DeviceWechat, apps: []string{"3"}, wantErr: channel.ErrNotSupported},
		{name: "jsapi", method: channel.MethodJSAPI, device: channel.DeviceWechat, apps: []string{"2"}, openid: "oUser1", wantType: channel.ResultJSAPI, wantTrade: "JSAPI"},
		{name: "jsapi 无 openid", method: channel.MethodJSAPI, device: channel.DeviceWechat, apps: []string{"2"}, wantErr: channel.ErrNeedOpenID},
		{name: "jsapi 未启用", method: channel.MethodJSAPI, device: channel.DeviceWechat, apps: []string{"1"}, openid: "oUser1", wantErr: channel.ErrNotSupported},
		{name: "app", method: channel.MethodApp, device: channel.DeviceMobile, apps: []string{"5"}, wantType: channel.ResultApp, wantTrade: "APP"},
		{name: "app 未启用", method: channel.MethodApp, device: channel.DeviceMobile, apps: []string{"1"}, wantErr: channel.ErrNotSupported},
		{name: "applet 不支持", method: channel.MethodApplet, device: channel.DeviceWechat, apps: []string{"1", "2", "3", "5"}, wantErr: channel.ErrNotSupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxServer(t)
			s.on("/pay/unifiedorder", func(req map[string]string) map[string]string {
				resp := map[string]string{"appid": req["appid"], "mch_id": req["mch_id"], "trade_type": req["trade_type"], "prepay_id": "wx201410272009395522657a690389285100"}
				switch req["trade_type"] {
				case "NATIVE":
					resp["code_url"] = "weixin://wxpay/bizpayurl?pr=TestCode"
				case "MWEB":
					resp["mweb_url"] = "https://wx.example.com/cgi-bin/mmpayweb-bin/checkmweb?prepay_id=wx1&package=2"
				}
				return resp
			})
			p := newPlugin(s.srv.Client())
			ch := testChannel(s.srv.URL, tc.apps...)
			ch.WxMP = tc.mp
			res, err := p.Submit(context.Background(), &channel.PayRequest{
				Channel: ch, Order: testOrder(), Method: tc.method, Device: tc.device,
				NotifyURL: "https://pay.example.com/pay/notify/2026121110000000001",
				ReturnURL: "https://pay.example.com/pay/return/2026121110000000001",
				SiteURL:   "https://pay.example.com/", SubOpenID: tc.openid, CashierURL: tc.cashier,
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if s.paths() != "" {
					t.Errorf("不应请求上游, got %s", s.paths())
				}
				return
			}
			if err != nil {
				t.Fatalf("Submit: %v", err)
			}
			if res.Type != tc.wantType {
				t.Fatalf("type = %s, want %s", res.Type, tc.wantType)
			}
			if tc.wantTrade == "" {
				if s.paths() != "" || res.QRCode != tc.cashier {
					t.Fatalf("应直接返回收银台地址, got %q paths=%s", res.QRCode, s.paths())
				}
				return
			}
			if got := s.last().Req["trade_type"]; got != tc.wantTrade {
				t.Errorf("trade_type = %s, want %s", got, tc.wantTrade)
			}
			switch res.Type {
			case channel.ResultQRCode:
				if res.QRCode != "weixin://wxpay/bizpayurl?pr=TestCode" {
					t.Errorf("二维码 = %q", res.QRCode)
				}
			case channel.ResultJump:
				want := "https://wx.example.com/cgi-bin/mmpayweb-bin/checkmweb?prepay_id=wx1&package=2&redirect_url=" +
					url.QueryEscape("https://pay.example.com/pay/return/2026121110000000001")
				if res.URL != want {
					t.Errorf("跳转地址 = %q", res.URL)
				}
			}
		})
	}
}

func TestUnifiedOrderFields(t *testing.T) {
	s := newWxServer(t)
	s.on("/pay/unifiedorder", func(req map[string]string) map[string]string {
		return map[string]string{"code_url": "weixin://wxpay/bizpayurl?pr=x"}
	})
	p := newPlugin(s.srv.Client())
	o := testOrder()
	o.Name = strings.Repeat("会员", 40) // 240 字节，超出 127 字节限制
	_, err := p.Submit(context.Background(), &channel.PayRequest{
		Channel: testChannel(s.srv.URL, "1"), Order: o, Method: channel.MethodWeb, Device: channel.DevicePC,
		NotifyURL: "https://pay.example.com/pay/notify/1",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := s.last().Req
	want := map[string]string{
		"appid": testAppID, "mch_id": testMchID, "out_trade_no": "2026121110000000001",
		"total_fee":        "1230", // 分，整数字符串
		"spbill_create_ip": "203.0.113.9", "time_expire": "20261211103000",
		"notify_url": "https://pay.example.com/pay/notify/1", "trade_type": "NATIVE", "product_id": "01001",
		"sign_type": "MD5", "nonce_str": strings.Repeat("0", 32),
	}
	for k, v := range want {
		if req[k] != v {
			t.Errorf("%s = %q, want %q", k, req[k], v)
		}
	}
	if b := req["body"]; len(b) > 127 || len(b) < 120 || !strings.HasPrefix(o.Name, b) {
		t.Errorf("body 应按 UTF-8 边界截断到 127 字节以内, got %d 字节", len(b))
	}
}

func TestExpireFloor(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	o := testOrder()
	o.ExpireAt = fixedNow.Add(time.Minute)
	if got := p.expireAt(o); got != "20261211100500" {
		t.Errorf("过期时间至少留 5 分钟, got %s", got)
	}
	o.ExpireAt = time.Time{}
	if got := p.expireAt(o); got != "20261211120000" {
		t.Errorf("未设置时默认 2 小时, got %s", got)
	}
}

func TestJSAPIParams(t *testing.T) {
	cases := []struct {
		name      string
		subAppID  string
		isApplet  bool
		mp, mini  *channel.WxAccount
		wantAppID string
	}{
		{name: "商户自带 appid 优先", subAppID: "wxsub00000000001", mp: &channel.WxAccount{AppID: "wxmp000000000001"}, wantAppID: "wxsub00000000001"},
		{name: "绑定的公众号", mp: &channel.WxAccount{AppID: "wxmp000000000001"}, mini: &channel.WxAccount{AppID: "wxmini0000000001"}, wantAppID: "wxmp000000000001"},
		{name: "小程序场景用绑定的小程序", isApplet: true, mp: &channel.WxAccount{AppID: "wxmp000000000001"}, mini: &channel.WxAccount{AppID: "wxmini0000000001"}, wantAppID: "wxmini0000000001"},
		{name: "都未绑定用通道 appid", wantAppID: testAppID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxServer(t)
			s.on("/pay/unifiedorder", func(req map[string]string) map[string]string {
				return map[string]string{"prepay_id": "wx2014102720093955"}
			})
			p := newPlugin(s.srv.Client())
			ch := testChannel(s.srv.URL, "2")
			ch.WxMP, ch.WxMini = tc.mp, tc.mini
			res, err := p.Submit(context.Background(), &channel.PayRequest{
				Channel: ch, Order: testOrder(), Method: channel.MethodJSAPI, Device: channel.DeviceWechat,
				SubOpenID: "oUser1", SubAppID: tc.subAppID, IsApplet: tc.isApplet,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := s.last().Req
			if req["appid"] != tc.wantAppID || req["openid"] != "oUser1" {
				t.Errorf("下单 appid = %s openid = %s", req["appid"], req["openid"])
			}
			data, ok := res.Data.(map[string]string)
			if !ok {
				t.Fatalf("Data 类型 = %T", res.Data)
			}
			want := map[string]string{
				"appId": tc.wantAppID, "timeStamp": "1796954400", "nonceStr": strings.Repeat("0", 32),
				"package": "prepay_id=wx2014102720093955", "signType": "MD5",
			}
			for k, v := range want {
				if data[k] != v {
					t.Errorf("%s = %q, want %q", k, data[k], v)
				}
			}
			// paySign 是对其余五个字段的签名。
			paySign := data["paySign"]
			delete(data, "paySign")
			if paySign == "" || paySign != sign(data, testKey, "MD5") {
				t.Errorf("paySign 不正确: %s", paySign)
			}
		})
	}
}

func TestAppParams(t *testing.T) {
	s := newWxServer(t)
	s.on("/pay/unifiedorder", func(req map[string]string) map[string]string {
		return map[string]string{"prepay_id": "wx2014102720093955"}
	})
	p := newPlugin(s.srv.Client())
	res, err := p.Submit(context.Background(), &channel.PayRequest{Channel: testChannel(s.srv.URL, "5"), Order: testOrder(), Method: channel.MethodApp})
	if err != nil {
		t.Fatal(err)
	}
	data := res.Data.(map[string]string)
	if data["appid"] != testAppID || data["partnerid"] != testMchID || data["prepayid"] != "wx2014102720093955" ||
		data["package"] != "Sign=WXPay" || data["timestamp"] != "1796954400" {
		t.Errorf("data = %v", data)
	}
	sig := data["sign"]
	delete(data, "sign")
	if sig != sign(data, testKey, "MD5") {
		t.Error("APP 调起参数签名不正确")
	}
}

func TestSubmitErrors(t *testing.T) {
	t.Run("业务失败", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/unifiedorder", func(req map[string]string) map[string]string {
			return map[string]string{"result_code": "FAIL", "err_code": "ORDERPAID", "err_code_des": "该订单已支付"}
		})
		p := newPlugin(s.srv.Client())
		_, err := p.Submit(context.Background(), &channel.PayRequest{Channel: testChannel(s.srv.URL, "1"), Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC})
		var ce *channel.Error
		if !errors.As(err, &ce) || ce.Code != "ORDERPAID" || !strings.Contains(ce.Msg, "该订单已支付") {
			t.Fatalf("err = %#v", err)
		}
	})
	t.Run("通信失败", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/unifiedorder", func(req map[string]string) map[string]string {
			return map[string]string{"return_code": "FAIL", "return_msg": "appid不存在"}
		})
		p := newPlugin(s.srv.Client())
		_, err := p.Submit(context.Background(), &channel.PayRequest{Channel: testChannel(s.srv.URL, "1"), Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC})
		var ce *channel.Error
		if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "appid不存在") {
			t.Fatalf("err = %#v", err)
		}
	})
	t.Run("应答签名错误", func(t *testing.T) {
		s := newWxServer(t)
		s.badSign = true
		s.on("/pay/unifiedorder", func(req map[string]string) map[string]string {
			return map[string]string{"code_url": "weixin://wxpay/bizpayurl?pr=evil"}
		})
		p := newPlugin(s.srv.Client())
		_, err := p.Submit(context.Background(), &channel.PayRequest{Channel: testChannel(s.srv.URL, "1"), Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC})
		if err == nil || !strings.Contains(err.Error(), "验签失败") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("配置缺失", func(t *testing.T) {
		p := newPlugin(http.DefaultClient)
		for key, want := range map[string]string{"appid": "APPID", "appmchid": "商户号", "appkey": "密钥"} {
			ch := testChannel("http://127.0.0.1:1", "1")
			ch.Config[key] = ""
			_, err := p.Submit(context.Background(), &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodWeb})
			var ce *channel.Error
			if !errors.As(err, &ce) || !strings.Contains(ce.Msg, want) {
				t.Errorf("缺 %s: err = %v", key, err)
			}
		}
	})
}

// ---------------------------------------------------------------- 付款码

func TestScanPay(t *testing.T) {
	paid := map[string]string{"transaction_id": "4200000000202612110000000001", "openid": "oUser1", "total_fee": "1230", "time_end": "20261211100005", "trade_state": "SUCCESS"}
	clone := func() map[string]string {
		m := map[string]string{}
		for k, v := range paid {
			m[k] = v
		}
		return m
	}
	userPaying := func(req map[string]string) map[string]string {
		return map[string]string{"result_code": "FAIL", "err_code": "USERPAYING", "err_code_des": "需要用户输入支付密码"}
	}

	t.Run("直接成功", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/micropay", func(req map[string]string) map[string]string { return clone() })
		p := newPlugin(s.srv.Client())
		res, err := p.Submit(context.Background(), &channel.PayRequest{Channel: testChannel(s.srv.URL), Order: testOrder(), Method: channel.MethodScan, AuthCode: "134567890123456789"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Type != channel.ResultScan || res.Paid.APITradeNo != "4200000000202612110000000001" || res.Paid.Buyer != "oUser1" ||
			res.Paid.Amount != 1230 || !res.Paid.PaidAt.Equal(time.Date(2026, 12, 11, 2, 0, 5, 0, time.UTC)) {
			t.Fatalf("paid = %+v", res.Paid)
		}
		if req := s.last().Req; req["auth_code"] != "134567890123456789" || req["total_fee"] != "1230" {
			t.Errorf("req = %v", req)
		}
	})
	t.Run("输入密码后轮询成功", func(t *testing.T) {
		s := newWxServer(t)
		n := 0
		s.on("/pay/micropay", userPaying)
		s.on("/pay/orderquery", func(req map[string]string) map[string]string {
			n++
			if n < 2 {
				return map[string]string{"trade_state": "USERPAYING"}
			}
			return clone()
		})
		p := newPlugin(s.srv.Client())
		res, err := p.Submit(context.Background(), &channel.PayRequest{Channel: testChannel(s.srv.URL), Order: testOrder(), Method: channel.MethodScan, AuthCode: "13"})
		if err != nil || res.Paid == nil || res.Paid.Amount != 1230 {
			t.Fatalf("res = %+v err = %v", res, err)
		}
	})
	t.Run("轮询超时后撤销（走双向 TLS）", func(t *testing.T) {
		s := newWxTLSServer(t)
		s.on("/pay/micropay", userPaying)
		s.on("/pay/orderquery", func(req map[string]string) map[string]string {
			return map[string]string{"trade_state": "USERPAYING"}
		})
		s.on("/secapi/pay/reverse", func(req map[string]string) map[string]string { return map[string]string{"recall": "N"} })
		// 普通接口不带客户端证书：服务端要求证书，所以这里给基础客户端也配上，便于同一服务承载两类接口。
		base := s.srv.Client()
		cert, key := clientCert(t)
		withCert, _, err := chutil.ClientWithCert(base, cert, key)
		if err != nil {
			t.Fatal(err)
		}
		p := newPlugin(withCert)
		p.scanAttempts = 2
		_, err = p.Submit(context.Background(), &channel.PayRequest{Channel: certChannel(t, s.srv.URL), Order: testOrder(), Method: channel.MethodScan, AuthCode: "13"})
		var ce *channel.Error
		if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "超时") {
			t.Fatalf("err = %v", err)
		}
		if got := s.paths(); got != "/pay/micropay,/pay/orderquery,/pay/orderquery,/secapi/pay/reverse" {
			t.Errorf("调用序列 = %s", got)
		}
	})
	t.Run("明确失败与缺付款码", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/micropay", func(req map[string]string) map[string]string {
			return map[string]string{"result_code": "FAIL", "err_code": "AUTH_CODE_INVALID", "err_code_des": "付款码无效"}
		})
		p := newPlugin(s.srv.Client())
		_, err := p.Submit(context.Background(), &channel.PayRequest{Channel: testChannel(s.srv.URL), Order: testOrder(), Method: channel.MethodScan, AuthCode: "13"})
		var ce *channel.Error
		if !errors.As(err, &ce) || ce.Code != "AUTH_CODE_INVALID" {
			t.Fatalf("err = %v", err)
		}
		if _, err = p.Submit(context.Background(), &channel.PayRequest{Channel: testChannel(s.srv.URL), Order: testOrder(), Method: channel.MethodScan}); !errors.As(err, &ce) {
			t.Fatalf("err = %v", err)
		}
	})
}

// ---------------------------------------------------------------- 通知

func TestNotify(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	with := func(k, v string) map[string]string {
		f := notifyFields()
		f[k] = v
		return f
	}
	tamper := func(k, v string) []byte {
		// 先签名再改字段：模拟被篡改的通知。
		f := notifyFields()
		f["sign"] = sign(f, testKey, "MD5")
		f[k] = v
		return cdataXML(f)
	}
	cases := []struct {
		name     string
		body     []byte
		mutateCh func(ch *channel.Channel)
		wantErr  string
		wantPaid bool
	}{
		{name: "支付成功(MD5)", body: signedNotify(notifyFields(), "MD5"), wantPaid: true},
		{name: "支付成功(HMAC-SHA256)", body: signedNotify(notifyFields(), "HMAC-SHA256"), wantPaid: true},
		{name: "绑定公众号的 appid", body: signedNotify(with("appid", "wxmp000000000001"), "MD5"),
			mutateCh: func(ch *channel.Channel) { ch.WxMP = &channel.WxAccount{AppID: "wxmp000000000001"} }, wantPaid: true},
		{name: "商户自带 appid（签名与商户号一致）", body: signedNotify(with("appid", "wxsub00000000001"), "MD5"), wantPaid: true},
		{name: "支付失败的通知", body: signedNotify(with("result_code", "FAIL"), "MD5")},
		{name: "金额被篡改", body: tamper("total_fee", "1"), wantErr: "签名校验失败"},
		{name: "订单号被篡改", body: tamper("out_trade_no", "2026121110000000002"), wantErr: "签名校验失败"},
		{name: "追加字段", body: tamper("attach", "x"), wantErr: "签名校验失败"},
		{name: "缺少签名", body: cdataXML(notifyFields()), wantErr: "签名校验失败"},
		{name: "用错误密钥签名", body: func() []byte {
			f := notifyFields()
			f["sign"] = sign(f, "ffffffffffffffffffffffffffffffff", "MD5")
			return cdataXML(f)
		}(), wantErr: "签名校验失败"},
		{name: "别的商户号（签名有效）", body: signedNotify(with("mch_id", "1900000002"), "MD5"), wantErr: "商户号"},
		{name: "return_code 失败", body: signedNotify(with("return_code", "FAIL"), "MD5"), wantErr: "通信标识"},
		{name: "缺微信订单号", body: signedNotify(with("transaction_id", ""), "MD5"), wantErr: "微信订单号"},
		{name: "金额不是整数分", body: signedNotify(with("total_fee", "12.30"), "MD5"), wantErr: "金额"},
		{name: "空报文", body: nil, wantErr: "报文格式"},
		{name: "非 XML", body: []byte("hello"), wantErr: "报文格式"},
		{name: "DOCTYPE 外部实体", body: []byte(`<?xml version="1.0"?><!DOCTYPE xml [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><xml><return_code>&xxe;</return_code></xml>`), wantErr: "报文格式"},
		{name: "超大报文", body: []byte("<xml><a>" + strings.Repeat("x", chutil.MaxXMLSize) + "</a></xml>"), wantErr: "报文格式"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := testChannel("")
			if tc.mutateCh != nil {
				tc.mutateCh(ch)
			}
			res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Method: "POST", Body: tc.body})
			if res == nil {
				t.Fatal("无论成败都应返回带应答的结果")
			}
			ack := string(res.Ack.Body)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want 含 %q", err, tc.wantErr)
				}
				if !strings.HasPrefix(ack, "<xml><return_code><![CDATA[FAIL]]></return_code>") || res.Paid != nil {
					t.Fatalf("失败应答不正确: %s paid=%v", ack, res.Paid)
				}
				return
			}
			if err != nil {
				t.Fatalf("Notify: %v", err)
			}
			if ack != "<xml><return_code><![CDATA[SUCCESS]]></return_code><return_msg><![CDATA[OK]]></return_msg></xml>" {
				t.Errorf("成功应答 = %s", ack)
			}
			if (res.Paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v", res.Paid)
			}
			if tc.wantPaid && (res.TradeNo != "2026121110000000001" || res.Paid.Amount != 1230 ||
				res.Paid.APITradeNo != "4200000000202612110000000001" || res.Paid.Buyer != "oTestOpenid0000000000000001" ||
				!res.Paid.PaidAt.Equal(time.Date(2026, 12, 11, 2, 0, 5, 0, time.UTC))) {
				t.Errorf("res = %+v paid = %+v", res, res.Paid)
			}
		})
	}
}

// ---------------------------------------------------------------- 查单 / 关单

func TestQuery(t *testing.T) {
	cases := []struct {
		name     string
		resp     map[string]string
		wantPaid bool
		wantErr  bool
	}{
		{"已支付", map[string]string{"trade_state": "SUCCESS", "transaction_id": "T1", "openid": "o1", "total_fee": "1230", "time_end": "20261211100005"}, true, false},
		{"未支付", map[string]string{"trade_state": "NOTPAY"}, false, false},
		{"已关闭", map[string]string{"trade_state": "CLOSED"}, false, false},
		{"订单不存在", map[string]string{"result_code": "FAIL", "err_code": "ORDERNOTEXIST", "err_code_des": "此交易订单号不存在"}, false, false},
		{"系统错误", map[string]string{"result_code": "FAIL", "err_code": "SYSTEMERROR", "err_code_des": "系统错误"}, false, true},
		{"金额异常", map[string]string{"trade_state": "SUCCESS", "transaction_id": "T1", "total_fee": "x"}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxServer(t)
			s.on("/pay/orderquery", func(req map[string]string) map[string]string { return tc.resp })
			p := newPlugin(s.srv.Client())
			paid, err := p.Query(context.Background(), testChannel(s.srv.URL), testOrder())
			if (err != nil) != tc.wantErr || (paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v err = %v", paid, err)
			}
			if tc.wantPaid && (paid.APITradeNo != "T1" || paid.Amount != 1230 || paid.Buyer != "o1") {
				t.Errorf("paid = %+v", paid)
			}
			if s.last().Req["out_trade_no"] != "2026121110000000001" {
				t.Errorf("req = %v", s.last().Req)
			}
		})
	}
}

func TestClose(t *testing.T) {
	cases := []struct {
		name    string
		resp    map[string]string
		wantErr bool
	}{
		{"成功", map[string]string{}, false},
		{"已关闭", map[string]string{"result_code": "FAIL", "err_code": "ORDERCLOSED", "err_code_des": "订单已关闭"}, false},
		{"不存在", map[string]string{"result_code": "FAIL", "err_code": "ORDERNOTEXIST", "err_code_des": "订单不存在"}, false},
		{"已支付", map[string]string{"result_code": "FAIL", "err_code": "ORDERPAID", "err_code_des": "订单已支付"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxServer(t)
			s.on("/pay/closeorder", func(req map[string]string) map[string]string { return tc.resp })
			p := newPlugin(s.srv.Client())
			if err := p.Close(context.Background(), testChannel(s.srv.URL), testOrder()); (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
			if s.paths() != "/pay/closeorder" {
				t.Errorf("paths = %s", s.paths())
			}
		})
	}
}

// ---------------------------------------------------------------- 退款（双向 TLS）

func refundReq(ch *channel.Channel) *channel.RefundRequest {
	o := testOrder()
	o.APITradeNo = "4200000000202612110000000001"
	return &channel.RefundRequest{Channel: ch, Order: o, RefundNo: "R2026121110000000001", Amount: 500, Reason: "测试退款"}
}

func TestRefund(t *testing.T) {
	cases := []struct {
		name       string
		resp       map[string]string
		wantStatus channel.RefundStatus
		wantMsg    string
		unknown    bool
	}{
		{name: "受理成功→处理中", resp: map[string]string{"refund_id": "50000000002026121100000001", "refund_fee": "500"}, wantStatus: channel.StatusProcessing},
		{name: "余额不足→失败", resp: map[string]string{"result_code": "FAIL", "err_code": "NOTENOUGH", "err_code_des": "余额不足"}, wantStatus: channel.StatusFailed, wantMsg: "[NOTENOUGH]余额不足"},
		{name: "通信失败→失败", resp: map[string]string{"return_code": "FAIL", "return_msg": "参数格式校验错误"}, wantStatus: channel.StatusFailed, wantMsg: "参数格式校验错误"},
		{name: "系统错误→未知", resp: map[string]string{"result_code": "FAIL", "err_code": "SYSTEMERROR", "err_code_des": "接口返回错误"}, unknown: true},
		{name: "需重试→未知", resp: map[string]string{"result_code": "FAIL", "err_code": "BIZERR_NEED_RETRY", "err_code_des": "退款业务流程错误"}, unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxTLSServer(t)
			s.on("/secapi/pay/refund", func(req map[string]string) map[string]string { return tc.resp })
			// Deps.HTTP 本身不带客户端证书；插件必须以它为模板、用通道里的证书内容构造双向 TLS 客户端。
			p := newPlugin(s.srv.Client())
			res, err := p.Refund(context.Background(), refundReq(certChannel(t, s.srv.URL)))
			if tc.unknown {
				var ce *channel.Error
				if err == nil || errors.As(err, &ce) || res != nil {
					t.Fatalf("结果未知时应返回非业务错误, got res=%+v err=%v", res, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.wantStatus || res.Msg != tc.wantMsg {
				t.Fatalf("res = %+v", res)
			}
			c := s.last()
			if !c.PeerCert {
				t.Error("退款请求必须携带客户端证书")
			}
			// 幂等参数：out_refund_no 等于平台退款单号；金额为分。
			want := map[string]string{"out_refund_no": "R2026121110000000001", "transaction_id": "4200000000202612110000000001",
				"total_fee": "1230", "refund_fee": "500", "refund_desc": "测试退款", "appid": testAppID, "mch_id": testMchID}
			for k, v := range want {
				if c.Req[k] != v {
					t.Errorf("%s = %q, want %q", k, c.Req[k], v)
				}
			}
			if _, ok := c.Req["out_trade_no"]; ok {
				t.Error("有微信订单号时不应再发送 out_trade_no")
			}
		})
	}
}

func TestRefundWithoutCert(t *testing.T) {
	s := newWxServer(t)
	p := newPlugin(s.srv.Client())
	var ce *channel.Error
	_, err := p.Refund(context.Background(), refundReq(testChannel(s.srv.URL)))
	if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "证书") {
		t.Fatalf("err = %v", err)
	}
	ch := testChannel(s.srv.URL)
	ch.Config["sslcert"], ch.Config["sslkey"] = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----", "garbage-key-content"
	_, err = p.Refund(context.Background(), refundReq(ch))
	if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "格式不正确") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "garbage-key-content") || strings.Contains(err.Error(), "AAAA") {
		t.Error("错误信息不得包含证书内容")
	}
	if s.paths() != "" {
		t.Error("证书问题不应请求上游")
	}
	req := refundReq(certChannel(t, s.srv.URL))
	req.Amount = 2000 // 超过订单金额
	if _, err := p.Refund(context.Background(), req); !errors.As(err, &ce) {
		t.Fatalf("err = %v", err)
	}
}

func TestRefundFallsBackToOutTradeNo(t *testing.T) {
	s := newWxTLSServer(t)
	s.on("/secapi/pay/refund", func(req map[string]string) map[string]string { return map[string]string{"refund_id": "r1"} })
	p := newPlugin(s.srv.Client())
	req := refundReq(certChannel(t, s.srv.URL))
	req.Order.APITradeNo = ""
	for i := 0; i < 2; i++ {
		if _, err := p.Refund(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	a, b := s.calls[0].Req, s.calls[1].Req
	for _, k := range []string{"out_refund_no", "out_trade_no", "total_fee", "refund_fee"} {
		if a[k] == "" || a[k] != b[k] {
			t.Errorf("%s 两次请求不一致: %q / %q", k, a[k], b[k])
		}
	}
}

func TestRefundQuery(t *testing.T) {
	multi := func(status string) map[string]string {
		return map[string]string{
			"refund_count": "2", "out_refund_no_0": "R-other", "refund_id_0": "id0", "refund_status_0": "SUCCESS",
			"out_refund_no_1": "R2026121110000000001", "refund_id_1": "id1", "refund_status_1": status, "refund_fee_1": "500",
		}
	}
	cases := []struct {
		name    string
		resp    map[string]string
		want    channel.RefundStatus
		wantErr bool
	}{
		{"成功（多笔退款中定位本单）", multi("SUCCESS"), channel.StatusSuccess, false},
		{"处理中", multi("PROCESSING"), channel.StatusProcessing, false},
		{"已关闭", multi("REFUNDCLOSE"), channel.StatusFailed, false},
		{"退款异常→异常待人工", multi("CHANGE"), channel.StatusAbnormal, false},
		{"退款单不存在", map[string]string{"result_code": "FAIL", "err_code": "REFUNDNOTEXIST", "err_code_des": "退款订单查询失败"}, channel.StatusFailed, false},
		{"未知状态", multi("WHAT"), 0, true},
		{"结果里没有本单", map[string]string{"refund_count": "1", "out_refund_no_0": "R-other", "refund_status_0": "SUCCESS"}, 0, true},
		{"系统错误", map[string]string{"result_code": "FAIL", "err_code": "SYSTEMERROR", "err_code_des": "系统错误"}, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxServer(t)
			s.on("/pay/refundquery", func(req map[string]string) map[string]string { return tc.resp })
			p := newPlugin(s.srv.Client())
			res, err := p.RefundQuery(context.Background(), refundReq(testChannel(s.srv.URL)))
			if tc.wantErr {
				if err == nil || res != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.want {
				t.Fatalf("res = %+v", res)
			}
			if res.NotFound != (tc.resp["err_code"] == "REFUNDNOTEXIST") {
				t.Errorf("NotFound = %v", res.NotFound)
			}
			if tc.resp["refund_count"] == "2" && res.APIRefundNo != "id1" {
				t.Errorf("APIRefundNo = %s", res.APIRefundNo)
			}
			if s.last().Req["out_refund_no"] != "R2026121110000000001" {
				t.Errorf("req = %v", s.last().Req)
			}
		})
	}
}

// ---------------------------------------------------------------- 代付

func transferReq(ch *channel.Channel) *channel.TransferRequest {
	return &channel.TransferRequest{Channel: ch, BizNo: "T2026121110000000001", Type: "wxpay", Account: "oUser1", Name: "张三", Amount: 10000, Remark: "结算打款"}
}

func TestTransfer(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(r *channel.TransferRequest)
		resp       map[string]string
		wantStatus channel.RefundStatus
		wantMsg    string
		unknown    bool
		wantBizErr string
		check      func(t *testing.T, req map[string]string)
	}{
		{name: "成功（校验姓名）", resp: map[string]string{"payment_no": "10000000002026121100000001", "payment_time": "2026-12-11 10:00:07"}, wantStatus: channel.StatusSuccess,
			check: func(t *testing.T, req map[string]string) {
				want := map[string]string{"mch_appid": testAppID, "mchid": testMchID, "partner_trade_no": "T2026121110000000001",
					"openid": "oUser1", "check_name": "FORCE_CHECK", "re_user_name": "张三", "amount": "10000", "desc": "结算打款"}
				for k, v := range want {
					if req[k] != v {
						t.Errorf("%s = %q, want %q", k, req[k], v)
					}
				}
				if _, ok := req["sign_type"]; ok {
					t.Error("企业付款接口不应携带 sign_type")
				}
			}},
		{name: "不校验姓名且默认备注", mutate: func(r *channel.TransferRequest) { r.Name = ""; r.Remark = "" }, resp: map[string]string{"payment_no": "p1"}, wantStatus: channel.StatusSuccess,
			check: func(t *testing.T, req map[string]string) {
				if req["check_name"] != "NO_CHECK" || req["re_user_name"] != "" || req["desc"] != "转账" {
					t.Errorf("req = %v", req)
				}
			}},
		{name: "余额不足→失败", resp: map[string]string{"result_code": "FAIL", "err_code": "NOTENOUGH", "err_code_des": "余额不足"}, wantStatus: channel.StatusFailed, wantMsg: "[NOTENOUGH]余额不足"},
		{name: "系统繁忙→未知", resp: map[string]string{"result_code": "FAIL", "err_code": "SYSTEMERROR", "err_code_des": "系统繁忙"}, unknown: true},
		{name: "付款错误→未知", resp: map[string]string{"result_code": "FAIL", "err_code": "SEND_FAILED", "err_code_des": "付款错误"}, unknown: true},
		{name: "处理中→未知", resp: map[string]string{"result_code": "FAIL", "err_code": "PAYMENT_IN_PROCESS", "err_code_des": "该笔付款正在处理中"}, unknown: true},
		{name: "参数不一致（之前受理过）→未知", resp: map[string]string{"result_code": "FAIL", "err_code": "FATAL_ERROR", "err_code_des": "两次请求参数不一致"}, unknown: true},
		{name: "没有错误码→未知", resp: map[string]string{"result_code": "FAIL", "err_code_des": "未知错误"}, unknown: true},
		{name: "没有见过的错误码→未知", resp: map[string]string{"result_code": "FAIL", "err_code": "SOMETHING_NEW"}, unknown: true},
		{name: "姓名不符→失败", resp: map[string]string{"result_code": "FAIL", "err_code": "NAME_MISMATCH", "err_code_des": "姓名校验出错"}, wantStatus: channel.StatusFailed, wantMsg: "[NAME_MISMATCH]姓名校验出错"},
		{name: "不支持银行卡", mutate: func(r *channel.TransferRequest) { r.Type = "bank" }, wantBizErr: "零钱"},
		{name: "金额为 0", mutate: func(r *channel.TransferRequest) { r.Amount = 0 }, wantBizErr: "金额"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxTLSServer(t)
			s.on("/mmpaymkttransfers/promotion/transfers", func(req map[string]string) map[string]string { return tc.resp })
			p := newPlugin(s.srv.Client())
			req := transferReq(certChannel(t, s.srv.URL))
			if tc.mutate != nil {
				tc.mutate(req)
			}
			res, err := p.Transfer(context.Background(), req)
			var ce *channel.Error
			switch {
			case tc.wantBizErr != "":
				if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.wantBizErr) || s.paths() != "" {
					t.Fatalf("err = %v paths = %s", err, s.paths())
				}
				return
			case tc.unknown:
				if err == nil || errors.As(err, &ce) || res != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.wantStatus || res.Msg != tc.wantMsg {
				t.Fatalf("res = %+v", res)
			}
			if !s.last().PeerCert {
				t.Error("企业付款必须携带客户端证书")
			}
			if tc.check != nil {
				tc.check(t, s.last().Req)
			}
		})
	}
}

func TestTransferWithoutCert(t *testing.T) {
	s := newWxServer(t)
	p := newPlugin(s.srv.Client())
	var ce *channel.Error
	if _, err := p.Transfer(context.Background(), transferReq(testChannel(s.srv.URL))); !errors.As(err, &ce) || !strings.Contains(ce.Msg, "证书") {
		t.Fatalf("err = %v", err)
	}
}

func TestTransferQuery(t *testing.T) {
	cases := []struct {
		name    string
		resp    map[string]string
		want    channel.RefundStatus
		wantMsg string
		wantErr bool
	}{
		{"成功", map[string]string{"status": "SUCCESS", "detail_id": "d1", "payment_time": "2026-12-11 10:00:07"}, channel.StatusSuccess, "", false},
		{"处理中", map[string]string{"status": "PROCESSING"}, channel.StatusProcessing, "", false},
		{"失败", map[string]string{"status": "FAILED", "reason": "用户未实名"}, channel.StatusFailed, "用户未实名", false},
		{"查无此单→处理中", map[string]string{"result_code": "FAIL", "err_code": "NOT_FOUND", "err_code_des": "指定单号数据不存在"}, channel.StatusProcessing, "查无此付款单", false},
		{"系统错误", map[string]string{"result_code": "FAIL", "err_code": "SYSTEMERROR", "err_code_des": "系统繁忙"}, 0, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxTLSServer(t)
			s.on("/mmpaymkttransfers/gettransferinfo", func(req map[string]string) map[string]string { return tc.resp })
			p := newPlugin(s.srv.Client())
			res, err := p.TransferQuery(context.Background(), transferReq(certChannel(t, s.srv.URL)))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("res = %+v", res)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.want || !strings.Contains(res.Msg, tc.wantMsg) {
				t.Fatalf("res = %+v", res)
			}
			if req := s.last().Req; req["partner_trade_no"] != "T2026121110000000001" || req["mch_id"] != testMchID || req["appid"] != testAppID {
				t.Errorf("req = %v", req)
			}
		})
	}
}

func TestBalanceNotSupported(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	if _, err := p.Balance(context.Background(), testChannel("")); !errors.Is(err, channel.ErrNotSupported) {
		t.Fatalf("err = %v", err)
	}
}

// ---------------------------------------------------------------- 网络错误

func TestTimeoutIsUnknownAndLeaksNothing(t *testing.T) {
	s := newWxTLSServer(t)
	s.delay = 300 * time.Millisecond
	client := s.srv.Client()
	client.Timeout = 50 * time.Millisecond
	p := newPlugin(client)
	ch := certChannel(t, s.srv.URL)
	res, err := p.Refund(context.Background(), refundReq(ch))
	var ne *chutil.NetError
	if res != nil || !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("应为超时错误, got res=%+v err=%T %v", res, err, err)
	}
	var ce *channel.Error
	if errors.As(err, &ce) {
		t.Error("超时不能被当作明确的业务失败")
	}
	for _, secret := range []string{testKey, "PRIVATE KEY", "sign"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("错误信息泄露了敏感内容: %q", secret)
		}
	}
}

func TestBadGatewayIsUnknown(t *testing.T) {
	s := newWxServer(t)
	s.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway)
	})
	p := newPlugin(s.srv.Client())
	if _, err := p.Query(context.Background(), testChannel(s.srv.URL), testOrder()); !chutil.IsUnknownOutcome(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestInfoAndCapabilities(t *testing.T) {
	p := New(channel.Deps{})
	info := p.Info()
	if info.Name != "wxpay" || !info.NeedWxMP || !info.NeedWxMini || len(info.AppTypes) != 4 {
		t.Fatalf("info = %+v", info)
	}
	keys := map[string]channel.Input{}
	for _, in := range info.Inputs {
		keys[in.Key] = in
	}
	for _, k := range []string{"appid", "appmchid", "appkey", "sslcert", "sslkey", "api_base"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("缺少参数 %s", k)
		}
	}
	if !keys["appkey"].Secret || !keys["sslkey"].Secret || keys["sslcert"].Type != channel.InputTextarea {
		t.Errorf("参数定义不正确")
	}
	caps := channel.CapsOf(p)
	if !caps.Query || !caps.Refund || !caps.Close || !caps.Transfer || caps.Complaint {
		t.Errorf("caps = %+v", caps)
	}
	// 默认随机源：两次 nonce 不同且为 32 位。
	a, b := p.nonce(), p.nonce()
	if len(a) != 32 || a == b {
		t.Errorf("nonce = %s / %s", a, b)
	}
}

// ---------------------------------------------------------------- 基准

func benchParams() map[string]string {
	return map[string]string{
		"appid": testAppID, "mch_id": testMchID, "nonce_str": strings.Repeat("0", 32), "body": "VIP会员",
		"out_trade_no": "2026121110000000001", "total_fee": "1230", "spbill_create_ip": "203.0.113.9",
		"notify_url": "https://pay.example.com/pay/notify/2026121110000000001", "trade_type": "NATIVE", "sign_type": "MD5",
	}
}

func BenchmarkSignMD5(b *testing.B) {
	params := benchParams()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		sign(params, testKey, "MD5")
	}
}

func BenchmarkSignHMACSHA256(b *testing.B) {
	params := benchParams()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		sign(params, testKey, "HMAC-SHA256")
	}
}

// BenchmarkNotify 衡量一次完整的通知处理：XML 解析 + 验签 + 字段校验。
func BenchmarkNotify(b *testing.B) {
	p := newPlugin(http.DefaultClient)
	ch := testChannel("")
	body := signedNotify(notifyFields(), "MD5")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Body: body}); err != nil {
			b.Fatal(err)
		}
	}
}
