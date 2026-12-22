package plugins

import (
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
)

func names() string {
	var out []string
	for _, info := range channel.All() {
		out = append(out, info.Name)
	}
	return strings.Join(out, ",")
}

func TestRegisterAll(t *testing.T) {
	channel.Reset()
	t.Cleanup(channel.Reset)

	RegisterAll(channel.Deps{}, false)
	if got := names(); got != "alipay,bepusdt,epay,paypal,stripe,wxpay,wxpayn" {
		t.Fatalf("未开启 mock 时注册了 %s", got)
	}
	if _, ok := channel.Get("mock"); ok {
		t.Fatal("mock 通道默认不应注册")
	}

	channel.Reset()
	RegisterAll(channel.Deps{}, true)
	if got := names(); got != "alipay,bepusdt,epay,mock,paypal,stripe,wxpay,wxpayn" {
		t.Fatalf("开启 mock 时注册了 %s", got)
	}

	// 每个插件的元信息都应自洽：参数 key 唯一、select/radio 带选项、默认值在选项内。
	for _, info := range channel.All() {
		if info.Title == "" || len(info.PayTypes) == 0 {
			t.Errorf("%s: 缺少标题或支付方式", info.Name)
		}
		seen := map[string]bool{}
		for _, in := range info.Inputs {
			if in.Key == "" || in.Label == "" || seen[in.Key] {
				t.Errorf("%s: 参数 %q 定义不完整或重复", info.Name, in.Key)
			}
			seen[in.Key] = true
			if in.Type == channel.InputSelect || in.Type == channel.InputRadio {
				ok := false
				for _, o := range in.Options {
					if o.Value == in.Default {
						ok = true
					}
				}
				if len(in.Options) == 0 || !ok {
					t.Errorf("%s: 参数 %s 的选项或默认值不正确", info.Name, in.Key)
				}
			}
			if in.ShowIf != "" {
				k, _, found := strings.Cut(in.ShowIf, "=")
				if !found || !seen[k] {
					t.Errorf("%s: 参数 %s 的 ShowIf 引用了未定义（或定义在其后）的字段", info.Name, in.Key)
				}
			}
		}
	}

	defer func() {
		if recover() == nil {
			t.Error("重复注册应 panic")
		}
	}()
	RegisterAll(channel.Deps{}, false)
}

// 平台代收通道下子通道可以覆盖的参数是一份白名单（Input.SubIdent 且不改变收款方，即没有 Input.SubPayee）：只有收款主体的标识，没有任何凭证。
// 新增可覆盖项时默认不在其中（只能用于商户直清通道）；确实要加进白名单时在这里登记，并确认它既不参与
// 请求签名，也不参与通知验签。
func TestSubIdentWhitelist(t *testing.T) {
	channel.Reset()
	t.Cleanup(channel.Reset)
	RegisterAll(channel.Deps{}, true)

	want := map[string]string{
		"alipay": "appmchid,app_auth_token",
		"wxpay":  "sub_mch_id,sub_appid",
		"wxpayn": "sub_mchid,sub_appid",
		"mock":   "refund_result,sub_mchid,app_auth_token",
		"epay":   "", "paypal": "", "stripe": "", "bepusdt": "",
	}
	// 会改变收款方的标识：只有商户直清通道的子通道能覆盖
	wantPayee := map[string]string{
		"alipay": "appmchid,app_auth_token",
		"wxpay":  "sub_mch_id",
		"wxpayn": "sub_mchid",
		"mock":   "sub_mchid,app_auth_token",
	}
	// 这些键是验签 / 签名所用的凭证，任何时候都不能进白名单
	credentials := map[string]bool{
		"appid": true, "appkey": true, "appsecret": true, "app_cert": true, "alipay_cert": true, "root_cert": true, "sign_type": true,
		"sslcert": true, "sslkey": true, "apiv3_key": true, "mch_serial_no": true, "mch_private_key": true,
		"wechatpay_public_key": true, "wechatpay_public_key_id": true, "secret": true, "key": true, "pid": true,
	}
	for _, info := range channel.All() {
		var ident []string
		for _, in := range info.Inputs {
			if in.SubIdent && !in.Sub {
				t.Errorf("%s: 参数 %s 标了 SubIdent 却不可由子通道覆盖", info.Name, in.Key)
			}
			if in.SubIdent {
				ident = append(ident, in.Key)
				if credentials[in.Key] {
					t.Errorf("%s: 凭证类参数 %s 不能标为 SubIdent", info.Name, in.Key)
				}
			}
		}
		exp, known := want[info.Name]
		if !known {
			t.Errorf("%s: 新插件请在本测试登记平台代收通道下子通道可覆盖的参数", info.Name)
			continue
		}
		if got := strings.Join(ident, ","); got != exp {
			t.Errorf("%s: 标识类参数 = %q，期望 %q", info.Name, got, exp)
		}
		var payee, free []string
		for _, in := range info.Inputs {
			if in.SubPayee && !in.SubIdent {
				t.Errorf("%s: 参数 %s 标了 SubPayee 却没有标 SubIdent", info.Name, in.Key)
			}
			if in.SubPayee {
				payee = append(payee, in.Key)
			} else if in.SubIdent {
				free = append(free, in.Key)
			}
		}
		if got := strings.Join(payee, ","); got != wantPayee[info.Name] {
			t.Errorf("%s: 会改变收款方的参数 = %q，期望 %q", info.Name, got, wantPayee[info.Name])
		}
		var forPlatform []string
		for _, in := range info.SubInputsFor(false) {
			forPlatform = append(forPlatform, in.Key)
		}
		if got := strings.Join(forPlatform, ","); got != strings.Join(free, ",") {
			t.Errorf("%s: SubInputsFor(false) = %q，期望 %q", info.Name, got, free)
		}
		if len(info.SubInputsFor(true)) != len(info.SubInputs()) {
			t.Errorf("%s: 商户直清通道下应可覆盖全部 Sub 项", info.Name)
		}
		over := map[string]string{}
		for _, in := range info.SubInputs() {
			over[in.Key] = "x"
		}
		if got := len(info.SubCredentialKeys(over)); got != len(info.SubInputs())-len(ident) {
			t.Errorf("%s: SubCredentialKeys 应返回全部非标识的可覆盖项，得到 %d 个", info.Name, got)
		}
	}
}
