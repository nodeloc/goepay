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
	if got := names(); got != "alipay,epay,paypal,stripe,wxpay,wxpayn" {
		t.Fatalf("未开启 mock 时注册了 %s", got)
	}
	if _, ok := channel.Get("mock"); ok {
		t.Fatal("mock 通道默认不应注册")
	}

	channel.Reset()
	RegisterAll(channel.Deps{}, true)
	if got := names(); got != "alipay,epay,mock,paypal,stripe,wxpay,wxpayn" {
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
