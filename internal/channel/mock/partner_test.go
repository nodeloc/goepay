package mock

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
)

// 服务商模式的模拟：sub_mchid / app_auth_token 原样回显在下单结果里，未配置时结果不变。
func TestSubmitEchoesSubMerchantParams(t *testing.T) {
	p := newPlugin()
	submit := func(ch *channel.Channel, m channel.Method, d channel.Device) *channel.PayResult {
		t.Helper()
		res, err := p.Submit(context.Background(), &channel.PayRequest{Channel: ch, Order: testOrder(), Method: m, Device: d,
			SubOpenID: "oMock1", SiteURL: "https://pay.example.com/"})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	ch := testChannel("sub_mchid", "1900000109", "app_auth_token", "mock-auth-token-1")

	res := submit(ch, channel.MethodWeb, channel.DevicePC)
	u, err := url.Parse(res.QRCode)
	if err != nil || u.Path != "/pay/mock/2026121110000000001" || u.Query().Get("sub_mchid") != "1900000109" ||
		u.Query().Get("app_auth_token") != "mock-auth-token-1" {
		t.Errorf("二维码 = %q", res.QRCode)
	}
	if res := submit(ch, channel.MethodJump, channel.DeviceMobile); !strings.Contains(res.URL, "sub_mchid=1900000109") {
		t.Errorf("跳转 = %q", res.URL)
	}
	if res := submit(ch, channel.MethodWeb, channel.DeviceAlipay); !strings.Contains(res.HTML, `name="sub_mchid" value="1900000109"`) {
		t.Errorf("表单 = %q", res.HTML)
	}
	for _, m := range []channel.Method{channel.MethodJSAPI, channel.MethodApp} {
		d := submit(ch, m, "").Data.(map[string]string)
		if d["sub_mchid"] != "1900000109" || d["app_auth_token"] != "mock-auth-token-1" {
			t.Errorf("%s 调起参数 = %v", m, d)
		}
	}

	// 未配置：与原来完全一致。
	plain := testChannel()
	if res := submit(plain, channel.MethodWeb, channel.DevicePC); res.QRCode != "https://pay.example.com/pay/mock/2026121110000000001" {
		t.Errorf("二维码 = %q", res.QRCode)
	}
	if d := submit(plain, channel.MethodApp, "").Data.(map[string]string); len(d) != 4 {
		t.Errorf("APP 调起参数 = %v", d)
	}
}

func TestSubMerchantInputsAreSubOverridable(t *testing.T) {
	got := map[string]bool{}
	for _, in := range newPlugin().Info().SubInputs() {
		got[in.Key] = true
	}
	if !got["sub_mchid"] || !got["app_auth_token"] {
		t.Errorf("sub inputs = %v", got)
	}
}
