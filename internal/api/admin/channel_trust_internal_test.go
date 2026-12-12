package admin

import (
	"slices"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/applyment/alipayauth"
	"github.com/nodeloc/goepay/internal/applyment/wxpaysp"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/alipay"
	"github.com/nodeloc/goepay/internal/channel/bepusdt"
	"github.com/nodeloc/goepay/internal/channel/epay"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/channel/paypal"
	"github.com/nodeloc/goepay/internal/channel/stripe"
	"github.com/nodeloc/goepay/internal/channel/wxpay"
	"github.com/nodeloc/goepay/internal/channel/wxpayn"
)

// 回归（安全审查 C3）：信任类输入（接口 / 网关地址、验签公钥 / 证书）按参数名与标题识别。
// 这里把全部内置插件的识别结果逐项钉住：新增插件或给插件加参数后，如果某个地址、公钥类参数没有被识别出来
// （或者普通参数被误判），这个测试会失败，提醒同步调整 channel_trust.go 里的规则。
func TestTrustInputs(t *testing.T) {
	d := channel.Deps{}.WithDefaults()
	cases := []struct {
		name   string
		inputs []channel.Input
		urls   []string // 值是 URL 的地址类输入（保存时校验格式；生产环境要求 https）
		trust  []string // 全部信任类输入（改动后要重新填写密钥）
	}{
		{"alipay", alipay.New(d).Info().Inputs, []string{"gateway_url"}, []string{"appkey", "app_cert", "alipay_cert", "root_cert", "gateway_url"}},
		{"wxpay", wxpay.New(d).Info().Inputs, []string{"api_base"}, []string{"api_base"}},
		{"wxpayn", wxpayn.New(d).Info().Inputs, []string{"api_base"}, []string{"mch_serial_no", "wechatpay_public_key_id", "wechatpay_public_key", "api_base"}},
		{"epay", epay.New(d).Info().Inputs, []string{"apiurl"}, []string{"apiurl"}},
		{"paypal", paypal.New(d).Info().Inputs, []string{"api_base"}, []string{"mode", "webhook_id", "api_base"}},
		{"stripe", stripe.New(d).Info().Inputs, []string{"api_base"}, []string{"api_base"}},
		{"bepusdt", bepusdt.New(d).Info().Inputs, []string{"apiurl"}, []string{"apiurl"}},
		{"mock", mock.New(d).Info().Inputs, nil, nil},
		{"applyment/wxpay_sp", wxpaysp.New(d, nil).Info().Inputs, nil, nil},
		{"applyment/alipay_auth", alipayauth.New(d, nil).Info().Inputs, []string{"auth_url"}, []string{"auth_url"}},
	}
	for _, c := range cases {
		var urls []string
		for _, in := range c.inputs {
			if isURLInput(in) {
				urls = append(urls, in.Key)
			}
			if in.Secret && isTrustInput(in) {
				t.Errorf("%s：密钥类输入 %s 不应被当作信任类输入（它本身就是要重新填写的对象）", c.name, in.Key)
			}
		}
		if !slices.Equal(urls, c.urls) {
			t.Errorf("%s：地址类输入应为 %v，实际 %v", c.name, c.urls, urls)
		}
		if got := trustInputKeys(c.inputs); !slices.Equal(got, append([]string{}, c.trust...)) {
			t.Errorf("%s：信任类输入应为 %v，实际 %v", c.name, c.trust, got)
		}
	}

	// 按下划线分段匹配，不被子串误伤
	for _, key := range []string{"security_level", "curiosity", "hostname_hint", "model", "currency", "environmental"} {
		if in := (channel.Input{Key: key, Label: "普通参数"}); isTrustInput(in) {
			t.Errorf("%s 不应被识别为信任类输入", key)
		}
	}
	for _, in := range []channel.Input{
		{Key: "notify_url", Label: "x"}, {Key: "apiurl", Label: "x"}, {Key: "gateway", Label: "x"}, {Key: "x", Label: "网关地址"},
		{Key: "api_host", Label: "x"}, {Key: "sandbox", Label: "x", Type: channel.InputRadio}, {Key: "x", Label: "平台公钥"}, {Key: "platform_cert", Label: "x"},
	} {
		if !isTrustInput(in) {
			t.Errorf("%s / %s 应被识别为信任类输入", in.Key, in.Label)
		}
	}
}

func TestSecretsToReenter(t *testing.T) {
	inputs := []channel.Input{
		{Key: "api_base", Label: "接口地址"},
		{Key: "public_key", Label: "平台公钥", Type: channel.InputTextarea},
		{Key: "mchid", Label: "商户号"},
		{Key: "key", Label: "商户密钥", Secret: true},
		{Key: "cert_key", Label: "证书私钥", Secret: true},
		{Key: "unset_key", Label: "没填过的密钥", Secret: true},
	}
	old := storedFromPlain(inputs, map[string]string{
		"api_base": "https://api.example.com", "public_key": "PUB-OLD", "mchid": "1900000001",
		"key": "key-AAAAAAAAAAAAAAAA", "cert_key": "cert-BBBBBBBBBBBBBBBB",
	})
	keys := func(defs []channel.Input) string {
		var out []string
		for _, d := range defs {
			out = append(out, d.Key)
		}
		return strings.Join(out, ",")
	}
	cases := []struct {
		name             string
		in               map[string]string
		changed, missing string
	}{
		{"没有提交信任类输入", map[string]string{"mchid": "1900000002"}, "", ""},
		{"信任类输入原样提交", map[string]string{"api_base": " https://api.example.com ", "public_key": "PUB-OLD"}, "", ""},
		{"改地址、密钥留空", map[string]string{"api_base": "https://evil.example.net"}, "api_base", "key,cert_key"},
		{"改地址、密钥原样提交掩码", map[string]string{"api_base": "https://evil.example.net", "key": old.masked["key"], "cert_key": ""}, "api_base", "key,cert_key"},
		{"改地址、只重填了一个密钥", map[string]string{"api_base": "https://evil.example.net", "key": "key-AAAAAAAAAAAAAAAA"}, "api_base", "cert_key"},
		{"改公钥、密钥全部重填", map[string]string{"public_key": "PUB-NEW", "key": "k2-CCCCCCCCCCCCCCCC", "cert_key": "c2-DDDDDDDDDDDDDDDD"}, "public_key", ""},
		{"清空地址（回到插件内置的官方地址）不算改动", map[string]string{"api_base": ""}, "", ""},
		{"清空公钥算改动", map[string]string{"public_key": ""}, "public_key", "key,cert_key"},
	}
	for _, c := range cases {
		changed, missing := secretsToReenter(inputs, old, c.in)
		if keys(changed) != c.changed || keys(missing) != c.missing {
			t.Errorf("%s：changed=%q missing=%q，期望 %q / %q", c.name, keys(changed), keys(missing), c.changed, c.missing)
		}
	}
	err := checkSecretReentry(inputs, old, map[string]string{"api_base": "https://evil.example.net"})
	if err == nil || !strings.Contains(err.Error(), "接口地址") || !strings.Contains(err.Error(), "商户密钥") || !strings.Contains(err.Error(), "证书私钥") {
		t.Fatalf("提示应列出改动项与要重填的密钥：%v", err)
	}
	if strings.Contains(err.Error(), "AAAA") || strings.Contains(err.Error(), "evil.example.net") {
		t.Fatalf("提示里不应出现参数值：%v", err)
	}
}

func TestCheckEndpointValues(t *testing.T) {
	inputs := []channel.Input{{Key: "api_base", Label: "接口地址"}, {Key: "mode", Label: "运行环境", Type: channel.InputSelect}, {Key: "mchid", Label: "商户号"}}
	ok := func(v string, https bool) {
		t.Helper()
		if err := checkEndpointValues(inputs, map[string]string{"api_base": v, "mode": "live", "mchid": "http://not-a-url-field"}, https); err != nil {
			t.Errorf("%q（https=%v）应通过：%v", v, https, err)
		}
	}
	bad := func(v string, https bool) {
		t.Helper()
		if err := checkEndpointValues(inputs, map[string]string{"api_base": v}, https); err == nil {
			t.Errorf("%q（https=%v）应被拒绝", v, https)
		}
	}
	ok("", true)
	ok("https://api.example.com/v3", true)
	ok("http://127.0.0.1:8080", false) // 开发环境可以用 http 指向本地模拟上游
	bad("http://api.example.com", true)
	bad("api.example.com", false)
	bad("ftp://api.example.com", false)
	bad("https://", false)
	bad("https://user:pass@api.example.com", false)
	bad("https://token@api.example.com", true)
}
