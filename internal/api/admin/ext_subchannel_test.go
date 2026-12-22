package admin_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/testutil"
)

const subTestSecret = "sub-secret-abcdefghijklmn"

func TestAdminSubChannelCRUD(t *testing.T) {
	e := setup(t)
	c, a := e.super()
	m := testutil.NewMerchant(t, e.a.Pool)
	// 覆盖通知密钥这类收款凭证只在商户直清通道下允许
	ch := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Mode = model.ChannelModeDirect })

	// 可覆盖输入项
	in := c.get("/channels/" + id(ch.ID) + "/sub-inputs").ok()
	if len(in.list("inputs")) == 0 {
		t.Fatalf("mock 应声明可覆盖的输入项：%s", in.Raw)
	}

	// 不可覆盖的键被拒绝
	c.post("/sub-channels", map[string]any{"channel_id": ch.ID, "merchant_id": m.ID, "name": "A",
		"config": map[string]string{"submit_result": "error"}}).fail(http.StatusBadRequest, 0)

	r := c.post("/sub-channels", map[string]any{"channel_id": ch.ID, "merchant_id": m.ID, "name": "自有商户号",
		"weight": 3, "pay_max": "100.00", "config": map[string]string{"secret": subTestSecret, "refund_result": "fail"}}).ok()
	r.lacks(subTestSecret)
	sid := int64(r.num("sub_channel.id"))
	if r.str("sub_channel.config.refund_result") != "fail" || r.str("sub_channel.config.secret") != "" ||
		r.str("sub_channel.config_masked.secret") == "" || r.str("sub_channel.pay_max") != "100.00" {
		t.Fatalf("新增结果不符：%s", r.Raw)
	}
	if len(e.audits(a.ID, "subchannel.create")) != 1 {
		t.Fatal("缺少审计")
	}
	if logs := e.audits(a.ID, "subchannel.create"); len(logs) == 1 && strings.Contains(string(logs[0].Detail), subTestSecret) {
		t.Fatal("审计里不应出现密钥值")
	}

	list := c.get("/sub-channels?merchant_id=" + id(m.ID)).ok()
	if list.num("total") != 1 || list.str("items.0.merchant_name") == "" || list.str("items.0.channel_name") == "" {
		t.Fatalf("列表不符：%s", list.Raw)
	}
	list.lacks(subTestSecret)
	c.get("/sub-channels/" + id(sid)).ok().lacks(subTestSecret)

	// 修改：清空上限、提交掩码保持密钥不变；改密钥时审计只记字段名
	masked := r.str("sub_channel.config_masked.secret")
	u := c.put("/sub-channels/"+id(sid), map[string]any{"pay_max": nil, "config": map[string]string{"secret": masked}}).ok()
	if u.at("sub_channel.pay_max") != nil {
		t.Fatalf("应清空金额上限：%s", u.Raw)
	}
	c.put("/sub-channels/"+id(sid), map[string]any{"config": map[string]string{"secret": "new-sub-secret-0123456789"}}).ok()
	logs := e.audits(a.ID, "subchannel.update")
	if len(logs) != 2 || !strings.Contains(string(logs[1].Detail), "secrets_changed") || strings.Contains(string(logs[1].Detail), "new-sub-secret") {
		t.Fatalf("修改审计不符：%+v", logs)
	}

	// 启停
	if s := c.post("/sub-channels/"+id(sid)+"/status", map[string]any{"enabled": false}).ok(); s.num("sub_channel.status") != model.SubChannelOff {
		t.Fatalf("停用失败：%s", s.Raw)
	}
	// 审核只对待审核有效
	c.post("/sub-channels/"+id(sid)+"/review", map[string]any{"approve": true}).fail(http.StatusUnprocessableEntity, 0)
	if n := c.get("/sub-channels/pending-count").ok().num("count"); n != 0 {
		t.Fatalf("待审核数量 = %v", n)
	}

	// 用过的不能删
	testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID; o.SubChannelID = sid })
	c.del("/sub-channels/"+id(sid)).fail(http.StatusUnprocessableEntity, 0)
	free := c.post("/sub-channels", map[string]any{"channel_id": ch.ID, "merchant_id": m.ID, "name": "B",
		"config": map[string]string{"secret": subTestSecret}}).ok()
	c.del("/sub-channels/" + id(int64(free.num("sub_channel.id")))).ok()
	c.get("/sub-channels/"+id(int64(free.num("sub_channel.id")))).fail(http.StatusNotFound, 0)

	// 通道开关
	f := c.put("/channels/"+id(ch.ID)+"/features", map[string]any{"profit_sharing": true, "sub_required": true}).ok()
	if !f.boolean("profit_sharing") || !f.boolean("sub_required") || f.boolean("sub_self_service") {
		t.Fatalf("开关不符：%s", f.Raw)
	}
	// 自助添加只能在商户直清通道上开放
	plat := testutil.NewChannel(t, e.a.Pool)
	c.put("/channels/"+id(plat.ID)+"/features", map[string]any{"sub_self_service": true}).fail(http.StatusUnprocessableEntity, 0)

	// 平台代收通道：只列出标识类输入项；带凭证的请求被拒绝，只填标识的可以保存
	pin := c.get("/channels/" + id(plat.ID) + "/sub-inputs").ok()
	if n := len(pin.list("inputs")); n == 0 || n >= len(in.list("inputs")) {
		t.Fatalf("平台代收通道应只列出标识类输入项：%s", pin.Raw)
	}
	pin.lacks(`"key":"secret"`)
	c.post("/sub-channels", map[string]any{"channel_id": plat.ID, "merchant_id": m.ID, "name": "代收-凭证",
		"config": map[string]string{"secret": subTestSecret}}).fail(http.StatusBadRequest, 0)
	c.post("/sub-channels", map[string]any{"channel_id": plat.ID, "merchant_id": m.ID, "name": "代收-凭证2",
		"config": map[string]string{"refund_result": "success", "secret": subTestSecret}}).fail(http.StatusBadRequest, 0)
	ps := c.post("/sub-channels", map[string]any{"channel_id": plat.ID, "merchant_id": m.ID, "name": "代收-子商户号",
		"config": map[string]string{"refund_result": "success"}}).ok()
	c.put("/sub-channels/"+id(int64(ps.num("sub_channel.id"))), map[string]any{
		"config": map[string]string{"secret": subTestSecret}}).fail(http.StatusBadRequest, 0)
}

func TestAdminSubChannelPerms(t *testing.T) {
	e := setup(t)
	viewer := e.as(e.newAdmin(model.PermSubChannelView))
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := testutil.NewChannel(t, e.a.Pool)
	viewer.get("/sub-channels").ok()
	viewer.post("/sub-channels", map[string]any{"channel_id": ch.ID, "merchant_id": m.ID, "name": "A",
		"config": map[string]string{"secret": subTestSecret}}).fail(http.StatusForbidden, 0)
	viewer.put("/channels/"+id(ch.ID)+"/features", map[string]any{"sub_required": true}).fail(http.StatusForbidden, 0)

	other := e.as(e.newAdmin(model.PermOrderView))
	other.get("/sub-channels").fail(http.StatusForbidden, 0)
}
