package merchant_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/subchannel"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/testutil"
)

const mySubSecret = "my-sub-secret-abcdefghijkl"

func sid(n float64) string { return strconv.FormatInt(int64(n), 10) }

func TestMerchantSubChannels(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.as(m)
	ctx := testutil.Ctx(t)

	direct := testutil.NewChannel(t, e.a.Pool, func(ch *model.Channel) { ch.Mode = model.ChannelModeDirect })
	platform := testutil.NewChannel(t, e.a.Pool)
	yes := true
	if _, err := e.a.SubChannel.SetChannelFeatures(ctx, direct.ID, subchannel.Features{SubSelfService: &yes}); err != nil {
		t.Fatal(err)
	}

	// 未开放自助
	cfg := c.get("/sub-channels/config").ok()
	if cfg.boolean("self_service") || len(cfg.list("channels")) != 0 {
		t.Fatalf("未开放时不应列出通道：%s", cfg.Raw)
	}
	c.post("/sub-channels", map[string]any{"channel_id": direct.ID, "name": "A", "password": testPassword,
		"config": map[string]string{"secret": mySubSecret}}).fail(http.StatusUnprocessableEntity, 0)

	e.conf(map[string]string{sysconf.KeySubChannelSelfService: "1"})
	cfg = c.get("/sub-channels/config").ok()
	if !cfg.boolean("self_service") || len(cfg.list("channels")) != 1 || int64(cfg.num("channels.0.id")) != direct.ID ||
		len(cfg.list("channels.0.inputs")) == 0 || !cfg.boolean("review") {
		t.Fatalf("自助配置不符：%s", cfg.Raw)
	}

	// 需要登录密码
	c.post("/sub-channels", map[string]any{"channel_id": direct.ID, "name": "A",
		"config": map[string]string{"secret": mySubSecret}}).fail(http.StatusBadRequest, 0)
	// 平台代收通道不能自助
	c.post("/sub-channels", map[string]any{"channel_id": platform.ID, "name": "A", "password": testPassword,
		"config": map[string]string{"secret": mySubSecret}}).fail(http.StatusUnprocessableEntity, 0)

	r := c.post("/sub-channels", map[string]any{"channel_id": direct.ID, "name": "我的商户号", "password": testPassword,
		"pay_min": "1.00", "config": map[string]string{"secret": mySubSecret}}).ok().noSecrets(mySubSecret)
	id := r.num("sub_channel.id")
	if r.num("sub_channel.status") != model.SubChannelPending || r.num("sub_channel.source") != model.SubSourceMerchant ||
		r.str("sub_channel.config_masked.secret") == "" || r.str("sub_channel.pay_min") != "1.00" || !r.boolean("sub_channel.editable") {
		t.Fatalf("新增结果不符：%s", r.Raw)
	}
	if e.audits(m.ID, "merchant.subchannel.create") != 1 {
		t.Fatal("缺少审计")
	}
	list := c.get("/sub-channels").ok().noSecrets(mySubSecret)
	if len(list.list("items")) != 1 || list.str("items.0.channel_name") == "" {
		t.Fatalf("列表不符：%s", list.Raw)
	}
	if _, ok := list.obj()["items"].([]any)[0].(map[string]any)["merchant_id"]; ok {
		t.Fatal("DTO 不应带内部字段 merchant_id")
	}

	// 待审核时不能启用
	c.post("/sub-channels/"+sid(id)+"/status", map[string]any{"enabled": true}).fail(http.StatusUnprocessableEntity, 0)
	// 修改（清空下限）
	u := c.put("/sub-channels/"+sid(id), map[string]any{"pay_min": nil, "remark": "备注", "password": testPassword}).ok()
	if u.at("sub_channel.pay_min") != nil || u.str("sub_channel.remark") != "备注" {
		t.Fatalf("修改不符：%s", u.Raw)
	}
	// 停用
	if s := c.post("/sub-channels/"+sid(id)+"/status", map[string]any{"enabled": false}).ok(); s.num("sub_channel.status") != model.SubChannelOff {
		t.Fatalf("停用不符：%s", s.Raw)
	}

	// 别的商户看不到、改不了
	other := e.as(e.newMerchant())
	other.get("/sub-channels/"+sid(id)).fail(http.StatusNotFound, 0)
	other.put("/sub-channels/"+sid(id), map[string]any{"name": "x", "password": testPassword}).fail(http.StatusNotFound, 0)
	other.del("/sub-channels/"+sid(id)).fail(http.StatusNotFound, 0)
	if n := len(other.get("/sub-channels").ok().list("items")); n != 0 {
		t.Fatalf("其它商户的列表应为空：%d", n)
	}

	// 平台添加的不能由商户删除
	// 平台代收通道下的子通道只能填标识类参数，不能覆盖通知密钥这类收款凭证
	if _, err := e.a.SubChannel.Create(ctx, subchannel.Input{ChannelID: platform.ID, MerchantID: m.ID, Name: strp("平台配置"),
		Config: map[string]string{"secret": mySubSecret}}, false); err == nil {
		t.Fatal("平台代收通道下的子通道不应允许覆盖通知密钥")
	}
	admin, err := e.a.SubChannel.Create(ctx, subchannel.Input{ChannelID: platform.ID, MerchantID: m.ID, Name: strp("平台配置"),
		Config: map[string]string{"refund_result": "success"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	c.del("/sub-channels/"+sid(float64(admin.ID))).fail(http.StatusUnprocessableEntity, 0)
	if d := c.get("/sub-channels/" + sid(float64(admin.ID))).ok(); d.boolean("sub_channel.editable") {
		t.Fatalf("平台代收通道下的子通道不可自助编辑：%s", d.Raw)
	}

	// 自助添加的可删除
	c.del("/sub-channels/" + sid(id)).ok()
	c.get("/sub-channels/"+sid(id)).fail(http.StatusNotFound, 0)
}

func strp(s string) *string { return &s }
