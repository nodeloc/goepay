package subchannel_test

import (
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/wxpayn"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/subchannel"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 显示条件引用平台通道参数的可覆盖项（wxpayn 的 sub_mchid / sub_appid 以 sp_mode=1 为条件）：
// 按平台通道的取值求值，成立时去掉条件照常显示，不成立时不出现在表单里，也不能保存。
func TestSubInputsResolveParentShowIf(t *testing.T) {
	registerPlugins()
	if _, ok := channel.Get("wxpayn"); !ok {
		channel.Register(wxpayn.New(channel.Deps{}))
	}
	e := newEnv(t)
	ctx := testutil.Ctx(t)
	// 商户直清通道：凭证类与标识类都可以由子通道覆盖，便于完整检验显示条件的求值
	wxChannelMode := func(spMode string, mode int16) *model.Channel {
		cfg := map[string]string{"appid": "wx0000000000000001", "appmchid": "1900000001"}
		if spMode != "" {
			cfg["sp_mode"] = spMode
		}
		sealed, err := e.a.Secret.SealJSON(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) {
			c.Plugin, c.PayTypeID, c.Config, c.Mode = "wxpayn", testutil.PayTypeWxpay, sealed, mode
		})
	}
	wxChannel := func(spMode string) *model.Channel { return wxChannelMode(spMode, model.ChannelModeDirect) }
	keys := func(in []channel.Input) map[string]channel.Input {
		out := map[string]channel.Input{}
		for _, i := range in {
			out[i.Key] = i
		}
		return out
	}

	// 服务商模式：子商户键出现且不再带显示条件。
	sp := wxChannel("1")
	_, in, err := e.s.SubInputs(ctx, sp.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := keys(in)
	for _, k := range []string{"sub_mchid", "sub_appid", "appid", "appmchid"} {
		if _, ok := got[k]; !ok {
			t.Errorf("服务商通道应可设置 %s：%v", k, got)
		}
	}
	if got["sub_mchid"].ShowIf != "" {
		t.Errorf("条件已在服务端求值，不应再交给前端：%+v", got["sub_mchid"])
	}
	sc, err := e.s.Create(ctx, subchannel.Input{ChannelID: sp.ID, MerchantID: e.m.ID, Name: str("子商户"),
		Config: map[string]string{"sub_mchid": "1900000109"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if v := e.s.View(ctx, sc, nil); v.Config["sub_mchid"] != "1900000109" {
		t.Errorf("view = %+v", v.Config)
	}

	// 普通模式（显式关闭、或未设置时取默认值 0）：子商户键不出现，提交也被拒绝。
	for _, mode := range []string{"0", ""} {
		plain := wxChannel(mode)
		_, in, err := e.s.SubInputs(ctx, plain.ID)
		if err != nil {
			t.Fatal(err)
		}
		got := keys(in)
		if _, ok := got["sub_mchid"]; ok {
			t.Errorf("sp_mode=%q 时不应出现子商户号：%v", mode, got)
		}
		if _, ok := got["appmchid"]; !ok {
			t.Errorf("其它可覆盖项应照常出现：%v", got)
		}
		_, err = e.s.Create(ctx, subchannel.Input{ChannelID: plain.ID, MerchantID: e.m.ID, Name: str("子商户"),
			Config: map[string]string{"sub_mchid": "1900000109"}}, false)
		wantStatus(t, err, http.StatusBadRequest)
	}

	// 平台代收的服务商通道：只能设置子商户 AppID；子商户号会改变收款方，服务商自己的商户号、密钥、验签公钥不能被子通道换掉
	spPlatform := wxChannelMode("1", model.ChannelModePlatform)
	_, in, err = e.s.SubInputs(ctx, spPlatform.ID)
	if err != nil {
		t.Fatal(err)
	}
	got = keys(in)
	if len(got) != 1 || got["sub_appid"].Key == "" {
		t.Errorf("平台代收的服务商通道只应出现子商户 AppID：%v", got)
	}
	if _, err := e.s.Create(ctx, subchannel.Input{ChannelID: spPlatform.ID, MerchantID: e.m.ID, Name: str("特约商户"),
		Config: map[string]string{"sub_appid": "wx0000000000000002"}}, false); err != nil {
		t.Fatalf("不改变收款方的子商户 AppID 应照常可用：%v", err)
	}
	for _, k := range []string{"sub_mchid", "appmchid", "apiv3_key", "mch_private_key", "wechatpay_public_key", "wechatpay_public_key_id", "mch_serial_no", "appid"} {
		_, err := e.s.Create(ctx, subchannel.Input{ChannelID: spPlatform.ID, MerchantID: e.m.ID, Name: str("换凭证" + k),
			Config: map[string]string{"sub_appid": "wx0000000000000003", k: "attacker-value"}}, false)
		wantStatus(t, err, http.StatusBadRequest)
	}
}
