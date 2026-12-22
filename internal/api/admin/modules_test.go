package admin_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// ---------------------------------------------------------------- 商户组

func TestGroups(t *testing.T) {
	e := setup(t)
	ch := e.mockChannel(nil)
	admin := e.newAdmin(model.PermMerchantView, model.PermMerchantEdit)
	c := e.as(admin)
	viewer := e.as(e.newAdmin(model.PermMerchantView))

	r := c.post("/groups", map[string]any{"name": "VIP 商户", "remark": "低费率", "sort": 5, "settings": map[string]any{"settle_rate_bp": "0.50", "settle_fee_min": ""}}).ok()
	gid := int64(r.num("id"))
	if r.str("name") != "VIP 商户" || r.str("settings.settle_rate_bp") != "0.50" || r.at("settings.settle_fee_min") != nil {
		t.Fatalf("新增商户组响应不符：%s", r.Raw)
	}
	c.post("/groups", map[string]any{"remark": "缺名称"}).fail(http.StatusBadRequest, 0)
	c.post("/groups", map[string]any{"name": "坏设置", "settings": map[string]any{"settle_rate_bp": "abc"}}).fail(http.StatusBadRequest, 0)
	viewer.post("/groups", map[string]any{"name": "x"}).fail(http.StatusForbidden, 0)

	u := c.put("/groups/"+id(gid), map[string]any{"name": "VIP"}).ok()
	if u.str("name") != "VIP" || u.boolean("is_default") {
		t.Fatalf("编辑商户组响应不符：%s", u.Raw)
	}

	// 支付规则：整体替换
	rules := c.put("/groups/"+id(gid)+"/rules", map[string]any{"rules": []map[string]any{
		{"pay_type_id": testutil.PayTypeAlipay, "mode": model.RuleChannel, "channel_id": ch.ID, "rate_bp": "98.50"},
		{"pay_type_id": testutil.PayTypeWxpay, "mode": model.RuleOff},
	}}).ok()
	var ali, wx map[string]any
	for _, it := range rules.list("rules") {
		row := it.(map[string]any)
		switch int(row["pay_type_id"].(float64)) {
		case testutil.PayTypeAlipay:
			ali = row
		case testutil.PayTypeWxpay:
			wx = row
		}
	}
	if ali == nil || wx == nil || ali["channel_name"] != ch.Name || ali["rate_bp"] != "98.50" || ali["explicit"] != true ||
		int16(wx["mode"].(float64)) != model.RuleOff {
		t.Fatalf("支付规则不符：%s", rules.Raw)
	}
	// 指定了不属于该支付方式的通道
	c.put("/groups/"+id(gid)+"/rules", map[string]any{"rules": []map[string]any{
		{"pay_type_id": testutil.PayTypeWxpay, "mode": model.RuleChannel, "channel_id": ch.ID},
	}}).fail(http.StatusBadRequest, 0)
	// 只提交一条：另一条恢复默认
	c.put("/groups/"+id(gid)+"/rules", map[string]any{"rules": []map[string]any{
		{"pay_type_id": testutil.PayTypeAlipay, "mode": model.RuleAuto},
	}}).ok()
	if list, _ := store.GroupRulesList(e.ctx, e.a.Pool, gid); len(list) != 1 {
		t.Fatalf("规则应被整体替换：%+v", list)
	}
	if len(e.audits(admin.ID, "group.rules.update")) != 2 {
		t.Fatal("修改支付规则应写审计")
	}

	d := viewer.get("/groups/" + id(gid)).ok()
	if d.str("group.name") != "VIP" || len(d.list("rules")) < 2 {
		t.Fatalf("商户组详情不符：%s", d.Raw)
	}
	l := viewer.get("/groups").ok()
	if len(l.list("items")) < 2 {
		t.Fatalf("商户组列表应包含默认组与新组：%s", l.Raw)
	}

	// 删除：默认组、仍有商户的组都不能删
	c.del("/groups/0").fail(http.StatusUnprocessableEntity, 0)
	m := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.GroupID = gid })
	c.del("/groups/"+id(gid)).fail(http.StatusUnprocessableEntity, 0)
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"group_id": int64(0)}); err != nil {
		t.Fatal(err)
	}
	c.del("/groups/" + id(gid)).ok()
	c.get("/groups/"+id(gid)).fail(http.StatusNotFound, 0)
}

// ---------------------------------------------------------------- 支付通道

func TestChannelSecretsNotEchoed(t *testing.T) {
	e := setup(t)
	admin := e.newAdmin(model.PermChannelView, model.PermChannelEdit)
	c := e.as(admin)
	viewer := e.as(e.newAdmin(model.PermChannelView))
	const secret1, secret2 = "notify-secret-AAAAAAAAAAAAAAAA", "notify-secret-BBBBBBBBBBBBBBBB"

	// 插件列表带动态表单定义与能力
	p := c.get("/plugins").ok()
	raw, _ := json.Marshal(p.list("items"))
	if !strings.Contains(string(raw), `"name":"mock"`) || !strings.Contains(string(raw), `"inputs"`) || !strings.Contains(string(raw), `"capabilities"`) {
		t.Fatalf("插件列表不符：%s", raw)
	}

	// 新增：必填的密钥参数缺失被拒绝
	base := map[string]any{"pay_type_id": testutil.PayTypeAlipay, "plugin": "mock", "name": "测试通道 A", "rate_bp": "99.00", "cost_bp": "0.38", "status": 1}
	c.post("/channels", base).fail(http.StatusBadRequest, 0)
	withCfg := func(cfg map[string]string) map[string]any {
		out := map[string]any{}
		for k, v := range base {
			out[k] = v
		}
		out["config"] = cfg
		return out
	}
	c.post("/channels", map[string]any{"pay_type_id": testutil.PayTypeAlipay, "plugin": "no_such_plugin", "name": "x"}).fail(http.StatusBadRequest, 0)
	c.post("/channels", withCfg(map[string]string{"secret": secret1, "refund_result": "bogus"})).fail(http.StatusBadRequest, 0)
	viewer.post("/channels", withCfg(map[string]string{"secret": secret1})).fail(http.StatusForbidden, 0)

	r := c.post("/channels", withCfg(map[string]string{"secret": secret1, "balance": "88.00"})).ok().lacks(secret1)
	cid := int64(r.num("channel.id"))
	if r.str("config.secret") != "" || r.str("config_masked.secret") == "" || !r.boolean("config_set.secret") ||
		r.str("config.balance") != "88.00" || r.str("channel.rate_bp") != "99.00" || r.boolean("in_use") {
		t.Fatalf("新增通道响应不符：%s", r.Raw)
	}
	// 落库的是密文
	row, err := store.ChannelGet(e.ctx, e.a.Pool, cid)
	if err != nil || strings.Contains(row.Config, secret1) || row.Config == "" {
		t.Fatalf("通道参数应加密落库：%v", err)
	}
	stored := func() map[string]string {
		cur, err := store.ChannelGet(e.ctx, e.a.Pool, cid)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		if err := e.a.Secret.OpenJSON(cur.Config, &out); err != nil {
			t.Fatalf("通道参数解密失败：%v", err)
		}
		return out
	}
	if stored()["secret"] != secret1 {
		t.Fatal("密钥参数未保存")
	}

	// 详情、列表都不回显密钥
	d := viewer.get("/channels/" + id(cid)).ok().lacks(secret1)
	if d.str("config.secret") != "" || d.str("plugin.name") != "mock" {
		t.Fatalf("通道详情不符：%s", d.Raw)
	}
	l := viewer.get("/channels").ok().lacks(secret1, "\"config\"")
	if len(l.list("items")) != 1 || l.str("items.0.plugin_title") == "" {
		t.Fatalf("通道列表不符：%s", l.Raw)
	}

	// 编辑：不提交 config、密钥留空、原样提交掩码，都保持原密钥
	c.put("/channels/"+id(cid), map[string]any{"name": "测试通道 A2"}).ok().lacks(secret1)
	c.put("/channels/"+id(cid), map[string]any{"config": map[string]string{"secret": "", "balance": "66.00"}}).ok().lacks(secret1)
	c.put("/channels/"+id(cid), map[string]any{"config": map[string]string{"secret": d.str("config_masked.secret")}}).ok().lacks(secret1)
	if got := stored(); got["secret"] != secret1 || got["balance"] != "66.00" {
		t.Fatalf("密钥应保持不变、其它参数应更新：%v", got)
	}
	// 提交新密钥才更换；审计只记字段名不记值
	c.put("/channels/"+id(cid), map[string]any{"config": map[string]string{"secret": secret2}}).ok().lacks(secret1, secret2)
	if stored()["secret"] != secret2 {
		t.Fatal("新密钥未保存")
	}
	logs := e.audits(admin.ID, "channel.update")
	if len(logs) != 4 {
		t.Fatalf("应有 4 条通道修改审计：%d", len(logs))
	}
	for i, lg := range logs {
		var detail struct {
			SecretsChanged []string `json:"secrets_changed"`
		}
		if err := json.Unmarshal(lg.Detail, &detail); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(lg.Detail), secret1) || strings.Contains(string(lg.Detail), secret2) {
			t.Fatalf("审计日志不应包含密钥值：%s", lg.Detail)
		}
		if want := i == 3; (len(detail.SecretsChanged) == 1 && detail.SecretsChanged[0] == "secret") != want {
			t.Fatalf("第 %d 条审计的 secrets_changed 不符：%s", i+1, lg.Detail)
		}
	}
	c.put("/channels/"+id(cid), map[string]any{"plugin": "alipay"}).fail(http.StatusBadRequest, 0)
	c.put("/channels/"+id(cid), map[string]any{"rate_bp": "101"}).fail(http.StatusBadRequest, 0)

	// 复制：副本默认关闭，参数一并复制但同样不回显
	cp := c.post("/channels/"+id(cid)+"/copy", nil).ok().lacks(secret2)
	copyID := int64(cp.num("channel.id"))
	if copyID == cid || int16(cp.num("channel.status")) != model.StatusOff || !strings.HasSuffix(cp.str("channel.name"), "（副本）") {
		t.Fatalf("复制通道响应不符：%s", cp.Raw)
	}

	// 开关
	if s := c.post("/channels/"+id(copyID)+"/status", map[string]any{"status": 1}).ok(); int16(s.num("status")) != model.StatusOn {
		t.Fatalf("开启通道响应不符：%s", s.Raw)
	}
	c.post("/channels/"+id(copyID)+"/status", map[string]any{"status": 5}).fail(http.StatusBadRequest, 0)
	viewer.post("/channels/"+id(copyID)+"/status", map[string]any{"status": 0}).fail(http.StatusForbidden, 0)

	// 删除未被引用的通道
	c.del("/channels/" + id(copyID)).ok()
	c.get("/channels/"+id(copyID)).fail(http.StatusNotFound, 0)
}

func TestChannelTestAndDelete(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := e.mockChannel(map[string]string{"secret": "notify-secret-CCCCCCCCCCCCCCCC", "balance": "123.45"})
	c, admin := e.super()

	// 测试下单：没有指定收款商户、也没有配置测试商户时拒绝
	c.post("/channels/"+id(ch.ID)+"/test", nil).fail(http.StatusUnprocessableEntity, 0)
	r := c.post("/channels/"+id(ch.ID)+"/test", map[string]any{"amount": "0.10", "merchant_id": m.ID}).skipIfNotImplemented().ok()
	no := r.str("trade_no")
	o := e.order(no)
	if o.BizType != model.BizTest || o.ChannelID != ch.ID || o.Amount != 10 || o.MerchantID != m.ID || !strings.Contains(r.str("pay_url"), no) {
		t.Fatalf("测试订单不符：%+v %s", o, r.Raw)
	}
	if len(e.audits(admin.ID, "channel.test")) != 1 {
		t.Fatal("通道测试应写审计")
	}
	// 配置了测试商户后可以不传
	e.conf(map[string]string{sysconf.KeyTestPayMerchantID: id(m.ID)})
	c.post("/channels/"+id(ch.ID)+"/test", nil).ok()
	c.post("/channels/"+id(ch.ID)+"/test", map[string]any{"amount": "1000.01", "merchant_id": m.ID}).fail(http.StatusBadRequest, 0)

	// 已有订单的通道不能删除
	del := c.del("/channels/" + id(ch.ID))
	del.fail(http.StatusUnprocessableEntity, 0)
	if !strings.Contains(del.Msg, "已有订单") {
		t.Fatalf("应说明不能删除的原因：%s", del.Msg)
	}
	if d := c.get("/channels/" + id(ch.ID)).ok(); !d.boolean("in_use") || !d.boolean("refs.orders") {
		t.Fatalf("通道详情应标出被引用：%s", d.Raw)
	}

	// 通道余额
	b := c.get("/channels/" + id(ch.ID) + "/balance").ok()
	if b.str("balance") != "123.45" {
		t.Fatalf("通道余额不符：%s", b.Raw)
	}
	// 查询余额需要代付操作权限
	e.as(e.newAdmin(model.PermChannelView, model.PermChannelEdit)).get("/channels/"+id(ch.ID)+"/balance").fail(http.StatusForbidden, 0)

	// 列表里的今日用量
	l := c.get("/channels").ok()
	if len(l.list("items")) != 1 || l.at("items.0.today") == nil {
		t.Fatalf("通道列表不符：%s", l.Raw)
	}
}

func TestPayTypesRollsWxAccounts(t *testing.T) {
	e := setup(t)
	ch := e.mockChannel(nil)
	admin := e.newAdmin(model.PermChannelView, model.PermChannelEdit)
	c := e.as(admin)
	viewer := e.as(e.newAdmin(model.PermChannelView))

	// 支付方式
	if l := viewer.get("/pay-types").ok(); len(l.list("items")) < 2 {
		t.Fatalf("应有内置支付方式：%s", l.Raw)
	}
	pt := c.post("/pay-types", map[string]any{"name": "testpay", "show_name": "测试支付", "sort": 9, "status": 1}).ok()
	ptID := int64(pt.num("id"))
	c.post("/pay-types", map[string]any{"name": "testpay", "show_name": "重复"}).fail(http.StatusConflict, 0)
	c.post("/pay-types", map[string]any{"name": "Bad Name", "show_name": "x"}).fail(http.StatusBadRequest, 0)
	viewer.post("/pay-types", map[string]any{"name": "nope", "show_name": "x"}).fail(http.StatusForbidden, 0)
	if u := c.put("/pay-types/"+id(ptID), map[string]any{"show_name": "测试支付2", "status": 0}).ok(); u.str("show_name") != "测试支付2" {
		t.Fatalf("编辑支付方式不符：%s", u.Raw)
	}
	c.del("/pay-types/" + id(ptID)).ok()
	c.del("/pay-types/"+id(testutil.PayTypeAlipay)).fail(http.StatusUnprocessableEntity, 0) // 仍有通道

	// 轮询组
	ro := c.post("/rolls", map[string]any{
		"pay_type_id": testutil.PayTypeAlipay, "name": "支付宝轮询", "kind": model.RollWeighted, "status": 1,
		"items": []map[string]any{{"channel_id": ch.ID, "weight": 3}},
	}).ok()
	rollID := int64(ro.num("id"))
	if ro.str("items.0.channel_name") != ch.Name || ro.num("items.0.weight") != 3 || ro.str("kind_text") == "" {
		t.Fatalf("新增轮询组响应不符：%s", ro.Raw)
	}
	c.post("/rolls", map[string]any{"pay_type_id": testutil.PayTypeWxpay, "name": "错配", "items": []map[string]any{{"channel_id": ch.ID}}}).fail(http.StatusBadRequest, 0)
	c.post("/rolls", map[string]any{"pay_type_id": testutil.PayTypeAlipay, "name": "空"}).fail(http.StatusBadRequest, 0)
	c.put("/rolls/"+id(rollID), map[string]any{"name": "支付宝轮询 B", "kind": model.RollSequential}).ok()
	if l := viewer.get("/rolls?pay_type_id=1").ok(); len(l.list("items")) != 1 || l.str("items.0.name") != "支付宝轮询 B" {
		t.Fatalf("轮询组列表不符：%s", l.Raw)
	}
	// 被商户组规则引用的轮询组不能删除；在轮询组里的通道也不能删除
	g := testutil.NewGroup(t, e.a.Pool)
	testutil.NewGroupRule(t, e.a.Pool, model.GroupPayRule{GroupID: g.ID, PayTypeID: testutil.PayTypeAlipay, Mode: model.RuleRoll, RollID: &rollID})
	c.del("/rolls/"+id(rollID)).fail(http.StatusUnprocessableEntity, 0)
	c.del("/channels/"+id(ch.ID)).fail(http.StatusUnprocessableEntity, 0)
	if _, err := store.GroupRuleDelete(e.ctx, e.a.Pool, g.ID, testutil.PayTypeAlipay); err != nil {
		t.Fatal(err)
	}
	c.del("/rolls/" + id(rollID)).ok()

	// 公众号 / 小程序：AppSecret 不回显，留空表示不修改
	const appSecret = "wx-app-secret-0123456789abcdef"
	c.post("/wx-accounts", map[string]any{"kind": 0, "name": "测试公众号", "appid": "wx0000000000000001"}).fail(http.StatusBadRequest, 0)
	wx := c.post("/wx-accounts", map[string]any{"kind": 0, "name": "测试公众号", "appid": "wx0000000000000001", "appsecret": appSecret, "status": 1}).ok().lacks(appSecret)
	wxID := int64(wx.num("id"))
	if !wx.boolean("appsecret_set") || wx.str("appsecret_masked") == "" {
		t.Fatalf("新增公众号响应不符：%s", wx.Raw)
	}
	viewer.get("/wx-accounts").ok().lacks(appSecret)
	c.put("/wx-accounts/"+id(wxID), map[string]any{"name": "测试公众号 2", "appsecret": ""}).ok().lacks(appSecret)
	acc, err := store.WxAccountGet(e.ctx, e.a.Pool, wxID)
	if err != nil || acc.Name != "测试公众号 2" {
		t.Fatalf("公众号未更新：%v", err)
	}
	if plain, err := e.a.Secret.Open(acc.AppSecret); err != nil || plain != appSecret {
		t.Fatalf("AppSecret 应加密落库且留空不修改：%v", err)
	}
	// 绑定到通道后不能删除
	c.put("/channels/"+id(ch.ID), map[string]any{"wx_mp_id": wxID}).ok()
	c.del("/wx-accounts/"+id(wxID)).fail(http.StatusUnprocessableEntity, 0)
	c.put("/channels/"+id(ch.ID), map[string]any{"wx_mp_id": nil}).ok()
	c.del("/wx-accounts/" + id(wxID)).ok()
}

// ---------------------------------------------------------------- 结算

func TestSettlementFlow(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeySettleRateBP: "1.00"})
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 1000_00)
	admin := e.newAdmin(model.PermSettleView, model.PermSettleOperate)
	c := e.as(admin)
	viewer := e.as(e.newAdmin(model.PermSettleView))
	create := func(amount string) int64 {
		t.Helper()
		r := c.post("/settlements", map[string]any{"merchant_id": m.ID, "amount": amount}).ok()
		return int64(r.num("settlement.id"))
	}

	// 手动生成结算单：扣余额，手续费 1%
	viewer.post("/settlements", map[string]any{"merchant_id": m.ID, "amount": "100.00"}).fail(http.StatusForbidden, 0)
	c.post("/settlements", map[string]any{"merchant_id": m.ID, "amount": "5000.00"}).fail(http.StatusUnprocessableEntity, 0)
	c.post("/settlements", map[string]any{"amount": "1.00"}).fail(http.StatusBadRequest, 0)
	r := c.post("/settlements", map[string]any{"merchant_id": m.ID, "amount": "100.00"}).ok()
	s1 := int64(r.num("settlement.id"))
	if r.str("settlement.amount") != "100.00" || r.str("settlement.fee") != "1.00" || r.str("settlement.real_amount") != "99.00" ||
		int16(r.num("settlement.status")) != model.SettlePending || !r.boolean("actions.pay") || len(r.list("balance_records")) != 1 {
		t.Fatalf("结算单不符：%s", r.Raw)
	}
	if e.merchant(m.ID).Balance != 900_00 {
		t.Fatalf("生成结算单应扣余额：%s", e.merchant(m.ID).Balance)
	}

	// 驳回：退回余额；重复驳回不会重复退
	viewer.post("/settlements/"+id(s1)+"/reject", map[string]any{"reason": "x"}).fail(http.StatusForbidden, 0)
	c.post("/settlements/"+id(s1)+"/reject", map[string]any{}).fail(http.StatusBadRequest, 0)
	rj := c.post("/settlements/"+id(s1)+"/reject", map[string]any{"reason": "收款账号有误"}).ok()
	if int16(rj.num("settlement.status")) != model.SettleRejected || e.merchant(m.ID).Balance != 1000_00 {
		t.Fatalf("驳回后应退回余额：%s 余额 %s", rj.Raw, e.merchant(m.ID).Balance)
	}
	c.post("/settlements/"+id(s1)+"/reject", map[string]any{"reason": "再驳回一次"}).fail(http.StatusConflict, 0)
	c.post("/settlements/"+id(s1)+"/complete", nil).fail(http.StatusConflict, 0)
	if e.merchant(m.ID).Balance != 1000_00 || len(e.records(m.ID, model.BalSettleReturn)) != 1 {
		t.Fatal("重复驳回不应重复退款")
	}

	// 标记完成
	s2 := create("200.00")
	done := c.post("/settlements/"+id(s2)+"/complete", map[string]any{"result": "线下已转账"}).ok()
	if int16(done.num("settlement.status")) != model.SettleDone || done.str("settlement.result") != "线下已转账" || done.boolean("actions.reject") {
		t.Fatalf("标记完成不符：%s", done.Raw)
	}
	c.post("/settlements/"+id(s2)+"/reject", map[string]any{"reason": "已完成的不能驳回"}).fail(http.StatusConflict, 0)
	c.post("/settlements/999999999/complete", nil).fail(http.StatusNotFound, 0)

	// 一键打款：成功 → 自动完成并关联代付单；商户余额不再变化
	ch := e.mockChannel(nil)
	s3 := create("300.00")
	bal := e.merchant(m.ID).Balance
	pay := c.post("/settlements/"+id(s3)+"/pay", map[string]any{"channel_id": ch.ID}).ok()
	if int16(pay.num("settlement.status")) != model.SettleDone || pay.str("transfer.biz_no") == "" || pay.str("transfer.amount") != "297.00" ||
		int16(pay.num("transfer.source")) != model.TransferSourceSettle || e.merchant(m.ID).Balance != bal {
		t.Fatalf("结算打款不符：%s", pay.Raw)
	}
	c.post("/settlements/"+id(s3)+"/pay", map[string]any{"channel_id": ch.ID}).fail(http.StatusConflict, 0)
	if len(e.audits(admin.ID, "settle.pay")) != 1 {
		t.Fatal("打款应写审计")
	}
	// 打款失败：退回待结算，可改走驳回
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"settle_account": "fail@example.com"}); err != nil {
		t.Fatal(err)
	}
	s4 := create("50.00")
	failed := c.post("/settlements/"+id(s4)+"/pay", map[string]any{"channel_id": ch.ID}).ok()
	if int16(failed.num("settlement.status")) != model.SettlePending || int16(failed.num("transfer.status")) != model.TransferFailed {
		t.Fatalf("打款失败后应退回待结算：%s", failed.Raw)
	}

	// 列表、合计、导出
	l := viewer.get("/settlements?merchant_id=" + id(m.ID)).ok()
	counts := l.list("status_counts")
	if l.num("total") != 4 || l.at("summary") == nil || len(counts) != 4 || counts[model.SettlePending] != float64(1) ||
		counts[model.SettleDone] != float64(2) || counts[model.SettleRejected] != float64(1) {
		t.Fatalf("结算列表不符：%s", l.Raw)
	}
	if n := viewer.get("/settlements?status=1").ok().num("total"); n != 2 {
		t.Fatalf("按状态筛选应有 2 条：%v", n)
	}
	if body := viewer.get("/settlements/export?merchant_id=" + id(m.ID)).csv(); strings.Count(body, "\n") != 5 {
		t.Fatalf("结算导出不符：%s", body)
	}
	if d := viewer.get("/settlements/" + id(s3)).ok(); d.str("transfer.biz_no") != pay.str("transfer.biz_no") {
		t.Fatalf("结算详情应带关联的代付单：%s", d.Raw)
	}
	e.verify(m.ID)
}

func TestSettlementConcurrentDecision(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 500_00)
	c, _ := e.super()
	sid := int64(c.post("/settlements", map[string]any{"merchant_id": m.ID, "amount": "200.00"}).ok().num("settlement.id"))

	// 同一张结算单并发「完成」与「驳回」：只有一个生效，余额与最终状态一致
	const n = 12
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				codes[i] = c.post("/settlements/"+id(sid)+"/complete", nil).Status
			} else {
				codes[i] = c.post("/settlements/"+id(sid)+"/reject", map[string]any{"reason": "并发驳回"}).Status
			}
		}(i)
	}
	wg.Wait()
	okN := 0
	for _, s := range codes {
		if s == http.StatusOK {
			okN++
		} else if s != http.StatusConflict {
			t.Fatalf("意外的状态码 %d", s)
		}
	}
	st, err := store.SettlementGet(e.ctx, e.a.Pool, sid)
	if err != nil {
		t.Fatal(err)
	}
	want := money.Amount(300_00)
	if st.Status == model.SettleRejected {
		want = 500_00
	}
	// 「完成」是幂等的：已完成后再次完成仍返回成功；「驳回」只能成功一次
	if okN < 1 || e.merchant(m.ID).Balance != want || len(e.records(m.ID, model.BalSettleReturn)) > 1 {
		t.Fatalf("并发处理结果不一致：成功 %d 次，状态 %d，余额 %s", okN, st.Status, e.merchant(m.ID).Balance)
	}
	if st.Status == model.SettleRejected && okN != 1 {
		t.Fatalf("驳回生效时只应有一个请求成功：%d", okN)
	}
	e.verify(m.ID)
}

func TestSettleBatches(t *testing.T) {
	e := setup(t)
	m1 := testutil.NewMerchant(t, e.a.Pool)
	m2 := testutil.NewMerchant(t, e.a.Pool)
	e.give(m1.ID, 100_00)
	e.give(m2.ID, 100_00)
	admin := e.newAdmin(model.PermSettleView, model.PermSettleOperate)
	c := e.as(admin)
	c.post("/settlements", map[string]any{"merchant_id": m1.ID, "amount": "60.00"}).ok()
	c.post("/settlements", map[string]any{"merchant_id": m2.ID}).ok() // 不传金额 = 全部余额

	// 自动结算：没有开启时不产生结算单，但接口可用
	c.post("/settlements/auto-run", nil).ok()

	b := c.post("/settle-batches", nil).ok()
	no := b.str("batch_no")
	if no == "" || b.num("count") != 2 || b.str("total_amount") != "160.00" {
		t.Fatalf("生成批次不符：%s", b.Raw)
	}
	// 没有待归批的结算单时不能再生成
	c.post("/settle-batches", nil).fail(http.StatusUnprocessableEntity, 0)
	e.as(e.newAdmin(model.PermSettleView)).post("/settle-batches", nil).fail(http.StatusForbidden, 0)

	if l := c.get("/settle-batches").ok(); l.num("total") != 1 || l.str("items.0.batch_no") != no {
		t.Fatalf("批次列表不符：%s", l.Raw)
	}
	d := c.get("/settle-batches/" + no).ok()
	if len(d.list("items")) != 2 || d.str("batch.batch_no") != no {
		t.Fatalf("批次详情不符：%s", d.Raw)
	}
	if n := c.get("/settlements?batch_no=" + no).ok().num("total"); n != 2 {
		t.Fatalf("按批次筛选应有 2 条：%v", n)
	}
	body := c.get("/settle-batches/" + no + "/export").csv()
	if strings.Count(body, "\n") != 3 || !strings.Contains(body, m1.SettleAccount) || !strings.Contains(body, no) {
		t.Fatalf("批次导出不符：%s", body)
	}
	// 已归批的结算单不能再在线打款
	sid := id(int64(d.num("items.0.id")))
	if det := c.get("/settlements/" + sid).ok(); det.boolean("actions.pay") {
		t.Fatalf("已归批的结算单不应提供在线打款：%s", det.Raw)
	}
	c.post("/settlements/"+sid+"/pay", nil).fail(http.StatusUnprocessableEntity, 0)
	if n := c.post("/settle-batches/"+no+"/complete", nil).ok().num("completed"); n != 2 {
		t.Fatalf("应完成 2 张结算单：%v", n)
	}
	// 已完成的不再出现在导出文件里（否则重复导出会重复打款）
	if body := c.get("/settle-batches/" + no + "/export").csv(); strings.Count(body, "\n") != 1 || strings.Contains(body, m1.SettleAccount) {
		t.Fatalf("完成后导出不应再包含结算单：%s", body)
	}
	// 再次完成：幂等，不再有可完成的
	if n := c.post("/settle-batches/"+no+"/complete", nil).ok().num("completed"); n != 0 {
		t.Fatalf("重复完成批次不应再处理：%v", n)
	}
	c.get("/settle-batches/20990101000000").fail(http.StatusNotFound, 0)
	if e.merchant(m1.ID).Balance != 40_00 || e.merchant(m2.ID).Balance != 0 {
		t.Fatal("完成批次不应再改动余额")
	}
	e.verify(m1.ID)
	e.verify(m2.ID)
}

// ---------------------------------------------------------------- 转账付款

func TestTransfers(t *testing.T) {
	e := setup(t)
	// 指定商户出资时与商户自助代付适用同一套规则（开关、限额、手续费）
	e.conf(map[string]string{
		sysconf.KeyTransferOpen: "1", sysconf.KeyTransferRateBP: "1.00", sysconf.KeyTransferFeeMin: "1.00",
		sysconf.KeyTransferMinAmount: "1.00", sysconf.KeyTransferMaxAmount: "2000.00",
	})
	ch := e.mockChannel(nil)
	m := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.TransferEnabled = true })
	e.give(m.ID, 1000_00)
	admin := e.newAdmin(model.PermTransferView, model.PermTransferOperate)
	c := e.as(admin)
	viewer := e.as(e.newAdmin(model.PermTransferView))
	in := func(account, amount string, extra map[string]any) map[string]any {
		out := map[string]any{"pay_type": "alipay", "channel_id": ch.ID, "account": account, "name": "测试收款人", "amount": amount}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}

	if l := viewer.get("/transfers/channels").ok(); len(l.list("items")) != 1 {
		t.Fatalf("可用代付通道不符：%s", l.Raw)
	}
	viewer.post("/transfers", in("payee@example.com", "10.00", nil)).fail(http.StatusForbidden, 0)
	c.post("/transfers", in("payee@example.com", "0", nil)).fail(http.StatusBadRequest, 0)
	c.post("/transfers", in("", "10.00", nil)).fail(http.StatusBadRequest, 0)

	// 平台出资：不扣任何商户余额
	r := c.post("/transfers", in("payee@example.com", "10.00", map[string]any{"remark": "平台付款"})).ok()
	if int16(r.num("transfer.status")) != model.TransferSuccess || r.num("transfer.merchant_id") != 0 || r.str("transfer.cost_amount") != "0.00" ||
		int16(r.num("transfer.source")) != model.TransferSourceAdmin || len(r.list("balance_records")) != 0 {
		t.Fatalf("平台出资的转账不符：%s", r.Raw)
	}
	if len(e.audits(admin.ID, "transfer.create")) != 1 {
		t.Fatal("发起转账应写审计")
	}

	// 指定商户出资：扣金额 + 手续费；out_biz_no 幂等
	body := in("payee@example.com", "100.00", map[string]any{"merchant_id": m.ID, "out_biz_no": "ADM-0001"})
	r = c.post("/transfers", body).ok()
	bizNo := r.str("transfer.biz_no")
	if r.str("transfer.cost_amount") != "101.00" || e.merchant(m.ID).Balance != 899_00 {
		t.Fatalf("商户出资的转账不符：%s 余额 %s", r.Raw, e.merchant(m.ID).Balance)
	}
	if again := c.post("/transfers", body).ok(); again.str("transfer.biz_no") != bizNo || e.merchant(m.ID).Balance != 899_00 {
		t.Fatalf("重复提交应幂等：%s", again.Raw)
	}
	c.post("/transfers", in("payee@example.com", "5000.00", map[string]any{"merchant_id": m.ID})).fail(http.StatusUnprocessableEntity, 0)

	// 上游明确失败：置失败并退回
	f := c.post("/transfers", in("fail@example.com", "20.00", map[string]any{"merchant_id": m.ID})).ok()
	if int16(f.num("transfer.status")) != model.TransferFailed || e.merchant(m.ID).Balance != 899_00 {
		t.Fatalf("失败的转账应退回扣款：%s", f.Raw)
	}

	// 处理中 → 手动同步成功
	p := c.post("/transfers", in("pending@example.com", "30.00", map[string]any{"merchant_id": m.ID})).ok()
	if int16(p.num("transfer.status")) != model.TransferProcessing || !p.boolean("actions.sync") || e.merchant(m.ID).Balance != 868_00 {
		t.Fatalf("处理中的转账不符：%s", p.Raw)
	}
	viewer.post("/transfers/"+p.str("transfer.biz_no")+"/sync", nil).fail(http.StatusForbidden, 0)
	s := c.post("/transfers/"+p.str("transfer.biz_no")+"/sync", nil).ok()
	if int16(s.num("transfer.status")) != model.TransferSuccess {
		t.Fatalf("同步后应成功：%s", s.Raw)
	}

	// 一直处理中 → 人工作废并退回；重复作废不会重复退
	hang := c.post("/transfers", in("pendingforever@example.com", "40.00", map[string]any{"merchant_id": m.ID})).ok()
	hangNo := hang.str("transfer.biz_no")
	if e.merchant(m.ID).Balance != 827_00 {
		t.Fatalf("处理中应保持扣款：%s", e.merchant(m.ID).Balance)
	}
	if st := c.post("/transfers/"+hangNo+"/sync", nil).ok(); int16(st.num("transfer.status")) != model.TransferProcessing {
		t.Fatalf("上游仍在处理时应保持处理中：%s", st.Raw)
	}
	c.post("/transfers/"+hangNo+"/fail", map[string]any{}).fail(http.StatusBadRequest, 0)
	// 上游仍在处理：不能作废，勾选「已核实」也不行
	c.post("/transfers/"+hangNo+"/fail", map[string]any{"reason": "上游确认未出款", "force": true}).fail(http.StatusConflict, 0)
	if e.merchant(m.ID).Balance != 827_00 {
		t.Fatalf("拒绝作废时不应退款：%s", e.merchant(m.ID).Balance)
	}
	// 上游关单后再作废：按上游结果收敛为失败
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE transfers SET account = 'pendingfail@example.com' WHERE biz_no = $1`, hangNo); err != nil {
		t.Fatal(err)
	}
	fl := c.post("/transfers/"+hangNo+"/fail", map[string]any{"reason": "上游确认未出款"}).ok()
	if int16(fl.num("transfer.status")) != model.TransferFailed || e.merchant(m.ID).Balance != 868_00 {
		t.Fatalf("作废后应退回扣款：%s 余额 %s", fl.Raw, e.merchant(m.ID).Balance)
	}
	c.post("/transfers/"+hangNo+"/fail", map[string]any{"reason": "再来一次"}).fail(http.StatusConflict, 0)
	c.post("/transfers/"+bizNo+"/fail", map[string]any{"reason": "已成功的不能作废"}).fail(http.StatusConflict, 0)
	if e.merchant(m.ID).Balance != 868_00 || len(e.records(m.ID, model.BalTransferReturn)) != 2 {
		t.Fatal("重复作废不应重复退款")
	}
	e.verify(m.ID)

	// 列表与详情
	l := viewer.get("/transfers?merchant_id=" + id(m.ID)).ok()
	if l.num("total") != 4 || len(l.list("status_counts")) != 3 {
		t.Fatalf("转账列表不符：%s", l.Raw)
	}
	if n := viewer.get("/transfers?status=2").ok().num("total"); n != 2 {
		t.Fatalf("按状态筛选应有 2 条失败：%v", n)
	}
	d := viewer.get("/transfers/" + hangNo).ok()
	if d.str("transfer.biz_no") != hangNo || len(d.list("balance_records")) != 2 || d.boolean("actions.fail") {
		t.Fatalf("转账详情不符：%s", d.Raw)
	}
	viewer.get("/transfers/2099010100000000001").fail(http.StatusNotFound, 0)
}

// ---------------------------------------------------------------- 投诉

func TestComplaints(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	third := "CP" + testutil.NewNo()
	ch := e.mockChannel(nil)
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	items, _ := json.Marshal([]map[string]any{{"third_id": third, "trade_no": o.TradeNo, "title": "未收到商品", "content": "付款后一直没有发货", "amount": "10.00"}})
	cfg, _ := json.Marshal(map[string]string{"complaints": string(items)})
	if _, err := store.ChannelUpdate(e.ctx, e.a.Pool, ch.ID, store.Fields{"config": string(cfg)}); err != nil {
		t.Fatal(err)
	}
	admin := e.newAdmin(model.PermComplaintView, model.PermComplaintOperate)
	c := e.as(admin)
	viewer := e.as(e.newAdmin(model.PermComplaintView))

	viewer.post("/complaints/sync", nil).fail(http.StatusForbidden, 0)
	s := c.post("/complaints/sync", map[string]any{"channel_id": ch.ID}).ok()
	if s.num("created") != 1 || s.num("failed") != 0 {
		t.Fatalf("同步结果不符：%s", s.Raw)
	}
	l := viewer.get("/complaints?status=0").ok()
	if l.num("total") != 1 || l.str("items.0.third_id") != third || l.num("items.0.merchant_id") != float64(m.ID) || len(l.list("status_counts")) != 3 {
		t.Fatalf("投诉列表不符：%s", l.Raw)
	}
	cid := int64(l.num("items.0.id"))
	if b := viewer.get("/badges").ok(); b.num("complaints") != 1 {
		t.Fatalf("待办角标应有 1 条投诉：%s", b.Raw)
	}

	d := viewer.get("/complaints/" + id(cid)).ok()
	if d.str("complaint.title") != "未收到商品" || d.str("complaint.order.trade_no") != o.TradeNo || !d.boolean("actions.reply") {
		t.Fatalf("投诉详情不符：%s", d.Raw)
	}
	viewer.post("/complaints/"+id(cid)+"/reply", map[string]any{"content": "x"}).fail(http.StatusForbidden, 0)
	c.post("/complaints/"+id(cid)+"/reply", map[string]any{"content": "  "}).fail(http.StatusBadRequest, 0)
	rp := c.post("/complaints/"+id(cid)+"/reply", map[string]any{"content": "已联系买家补发"}).ok()
	raw, _ := json.Marshal(rp.at("complaint.replies"))
	if !strings.Contains(string(raw), "已联系买家补发") {
		t.Fatalf("回复应出现在时间线里：%s", rp.Raw)
	}
	done := c.post("/complaints/"+id(cid)+"/complete", nil).ok()
	if int16(done.num("complaint.status")) != model.ComplaintDone || done.boolean("actions.reply") {
		t.Fatalf("处理完成后状态不符：%s", done.Raw)
	}
	c.post("/complaints/"+id(cid)+"/complete", nil).ok() // 幂等
	c.get("/complaints/999999999").fail(http.StatusNotFound, 0)
	if len(e.audits(admin.ID, "complaint.reply")) != 1 || len(e.audits(admin.ID, "complaint.complete")) != 2 {
		t.Fatal("回复 / 完成应写审计")
	}
}

// ---------------------------------------------------------------- 风控

func TestRiskModule(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	risk := e.as(e.newAdmin(model.PermRiskManage))
	edit := e.as(e.newAdmin(model.PermMerchantView, model.PermMerchantEdit))
	view := e.as(e.newAdmin(model.PermMerchantView))

	// 黑名单
	b := risk.post("/blacklist", map[string]any{"kind": model.BlackIP, "content": "192.0.2.77", "remark": "恶意刷单", "expire_days": 7}).ok()
	bid := int64(b.num("id"))
	if b.str("content") != "192.0.2.77" || b.at("expire_at") == nil || b.str("kind_text") != "IP地址" {
		t.Fatalf("新增黑名单不符：%s", b.Raw)
	}
	risk.post("/blacklist", map[string]any{"kind": 9, "content": "x"}).fail(http.StatusBadRequest, 0)
	risk.post("/blacklist", map[string]any{"kind": 0, "content": ""}).fail(http.StatusBadRequest, 0)
	view.post("/blacklist", map[string]any{"kind": 0, "content": "buyer@example.com"}).fail(http.StatusForbidden, 0)
	if l := risk.get("/blacklist?kind=1&keyword=192.0.2").ok(); l.num("total") != 1 {
		t.Fatalf("黑名单列表不符：%s", l.Raw)
	}
	risk.del("/blacklist/" + id(bid)).ok()
	risk.del("/blacklist/"+id(bid)).fail(http.StatusNotFound, 0)

	// 风控记录
	if err := store.RiskEventInsert(e.ctx, e.a.Pool, &model.RiskEvent{MerchantID: m.ID, Kind: model.RiskKeyword, Content: "违禁商品名", URL: "https://shop.example.com/item/1"}); err != nil {
		t.Fatal(err)
	}
	ev := risk.get("/risk-events?merchant_id=" + id(m.ID)).ok()
	if ev.num("total") != 1 || ev.str("items.0.kind") != model.RiskKeyword || ev.str("items.0.merchant_name") == "" {
		t.Fatalf("风控记录不符：%s", ev.Raw)
	}
	view.get("/risk-events").fail(http.StatusForbidden, 0)

	// 域名审核
	pending := &model.MerchantDomain{MerchantID: m.ID, Domain: "shop.example.com", Status: model.DomainPending}
	if err := store.DomainInsert(e.ctx, e.a.Pool, pending); err != nil {
		t.Fatal(err)
	}
	dl := view.get("/domains?status=0").ok()
	if dl.num("total") != 1 || dl.str("items.0.domain") != "shop.example.com" || len(dl.list("status_counts")) != 3 {
		t.Fatalf("域名列表不符：%s", dl.Raw)
	}
	view.post("/domains/"+id(pending.ID)+"/approve", nil).fail(http.StatusForbidden, 0)
	if a := edit.post("/domains/"+id(pending.ID)+"/approve", nil).ok(); int16(a.num("status")) != model.DomainApproved {
		t.Fatalf("审核通过不符：%s", a.Raw)
	}
	if ok, _ := store.DomainApproved(e.ctx, e.a.Pool, m.ID, "shop.example.com"); !ok {
		t.Fatal("域名应已通过")
	}
	if a := edit.post("/domains/"+id(pending.ID)+"/reject", nil).ok(); int16(a.num("status")) != model.DomainRejected {
		t.Fatalf("审核拒绝不符：%s", a.Raw)
	}
	add := edit.post("/domains", map[string]any{"merchant_id": m.ID, "domain": "Pay.Example.com"}).ok()
	if add.str("domain") != "pay.example.com" || int16(add.num("status")) != model.DomainApproved {
		t.Fatalf("后台添加域名不符：%s", add.Raw)
	}
	edit.post("/domains", map[string]any{"merchant_id": m.ID, "domain": "pay.example.com"}).fail(http.StatusConflict, 0)
	edit.post("/domains", map[string]any{"merchant_id": 999999999, "domain": "a.example.com"}).fail(http.StatusNotFound, 0)
	edit.del("/domains/" + id(pending.ID)).ok()
	edit.del("/domains/"+id(pending.ID)).fail(http.StatusNotFound, 0)

	// 邀请码
	inv := edit.post("/invite-codes", map[string]any{"count": 3}).ok()
	if len(inv.list("items")) != 3 || inv.str("items.0.code") == "" {
		t.Fatalf("生成邀请码不符：%s", inv.Raw)
	}
	edit.post("/invite-codes", map[string]any{"count": 101}).fail(http.StatusBadRequest, 0)
	view.post("/invite-codes", map[string]any{"count": 1}).fail(http.StatusForbidden, 0)
	il := view.get("/invite-codes?status=0").ok()
	if il.num("total") != 3 || len(il.list("status_counts")) != 2 {
		t.Fatalf("邀请码列表不符：%s", il.Raw)
	}
	edit.del("/invite-codes/" + id(int64(inv.num("items.0.id")))).ok()
	if n := view.get("/invite-codes").ok().num("total"); n != 2 {
		t.Fatalf("删除后应剩 2 个邀请码：%v", n)
	}
}

// ---------------------------------------------------------------- 系统

func TestSettings(t *testing.T) {
	e := setup(t)
	c, admin := e.super()
	conf := e.as(e.newAdmin(model.PermSystemConfig))
	const smtpPass = "smtp-password-for-test-0001"

	g := c.get("/settings").ok()
	raw := string(g.Raw)
	if len(g.list("groups")) < 5 || !strings.Contains(raw, sysconf.KeySiteName) || strings.Contains(raw, sysconf.KeyPlatformPrivateKey) {
		t.Fatalf("系统设置列表不符（隐藏项不应出现）：%s", raw)
	}

	// 保存：类型校验、未知项、隐藏项
	c.put("/settings", map[string]any{"values": map[string]any{sysconf.KeyOrderExpireMinutes: "abc"}}).fail(http.StatusBadRequest, 0)
	c.put("/settings", map[string]any{"values": map[string]any{sysconf.KeyOrderExpireMinutes: 100000}}).fail(http.StatusBadRequest, 0)
	c.put("/settings", map[string]any{"values": map[string]any{"no_such_key": "1"}}).fail(http.StatusBadRequest, 0)
	c.put("/settings", map[string]any{"values": map[string]any{sysconf.KeyPlatformPrivateKey: "x"}}).fail(http.StatusBadRequest, 0)
	c.put("/settings", map[string]any{"values": map[string]any{}}).fail(http.StatusBadRequest, 0)
	// 一项不合法时整批不保存
	c.put("/settings", map[string]any{"values": map[string]any{sysconf.KeySiteName: "不应保存", sysconf.KeyOrderExpireMinutes: "abc"}}).fail(http.StatusBadRequest, 0)
	if e.a.Conf.GetString(e.ctx, sysconf.KeySiteName) == "不应保存" {
		t.Fatal("校验失败时不应部分保存")
	}

	// 字符串 / 数字 / 布尔三种写法都接受
	c.put("/settings", map[string]any{"values": map[string]any{
		sysconf.KeySiteName: "测试站点", sysconf.KeyOrderExpireMinutes: 45, sysconf.KeyTransferOpen: true, sysconf.KeySMTPPass: smtpPass,
	}}).ok().lacks(smtpPass)
	if e.a.Conf.GetString(e.ctx, sysconf.KeySiteName) != "测试站点" || e.a.Conf.GetInt(e.ctx, sysconf.KeyOrderExpireMinutes) != 45 ||
		!e.a.Conf.GetBool(e.ctx, sysconf.KeyTransferOpen) || e.a.Conf.GetString(e.ctx, sysconf.KeySMTPPass) != smtpPass {
		t.Fatal("配置未保存")
	}
	// 密文项不回显，只给出是否已设置
	g = c.get("/settings").ok().lacks(smtpPass)
	found := false
	for _, grp := range g.list("groups") {
		for _, it := range grp.(map[string]any)["items"].([]any) {
			row := it.(map[string]any)
			if row["key"] == sysconf.KeySMTPPass {
				found = true
				if row["value"] != "" || row["is_set"] != true || row["secret"] != true {
					t.Fatalf("密文项不应回显：%v", row)
				}
			}
		}
	}
	if !found {
		t.Fatal("设置列表里应有 SMTP 密码项")
	}
	// 密文项提交空串 = 不修改
	c.put("/settings", map[string]any{"values": map[string]any{sysconf.KeySMTPPass: "", sysconf.KeySiteName: "测试站点 2"}}).ok()
	if e.a.Conf.GetString(e.ctx, sysconf.KeySMTPPass) != smtpPass {
		t.Fatal("密文项留空不应清除原值")
	}
	// 审计：只记键名与非密文的值
	logs := e.audits(admin.ID, "system.config.update")
	if len(logs) != 2 || !strings.Contains(string(logs[0].Detail), sysconf.KeySMTPPass) || strings.Contains(string(logs[0].Detail), smtpPass) ||
		strings.Contains(string(logs[1].Detail), sysconf.KeySMTPPass) {
		t.Fatalf("配置修改的审计不符：%s / %s", logs[0].Detail, logs[1].Detail)
	}

	// 非超管：可以改普通项，不能改密钥类配置
	conf.put("/settings", map[string]any{"values": map[string]any{sysconf.KeySiteName: "普通管理员改的"}}).ok()
	conf.put("/settings", map[string]any{"values": map[string]any{sysconf.KeySMTPPass: "x"}}).fail(http.StatusForbidden, 0)
	conf.del("/settings/"+sysconf.KeySMTPPass).fail(http.StatusForbidden, 0)

	// 清除：恢复默认值
	c.del("/settings/" + sysconf.KeySiteName).ok()
	if e.a.Conf.GetString(e.ctx, sysconf.KeySiteName) != "GoePay" {
		t.Fatalf("清除后应恢复默认值：%q", e.a.Conf.GetString(e.ctx, sysconf.KeySiteName))
	}
	c.del("/settings/" + sysconf.KeySMTPPass).ok()
	c.del("/settings/no_such_key").fail(http.StatusBadRequest, 0)
	c.del("/settings/"+sysconf.KeyPlatformPrivateKey).fail(http.StatusBadRequest, 0)
}

func TestPlatformKey(t *testing.T) {
	e := setup(t)
	c, admin := e.super()
	conf := e.as(e.newAdmin(model.PermSystemConfig))

	k := conf.get("/platform-key").ok()
	old := k.str("public_key")
	if !k.boolean("is_set") || old == "" || !strings.Contains(k.str("public_key_pem"), "BEGIN PUBLIC KEY") || k.str("fingerprint") == "" ||
		strings.Contains(string(k.Raw), "PRIVATE") {
		t.Fatalf("平台公钥不符：%s", k.Raw)
	}
	// 重新生成：仅超管 + 确认词 + 登录密码
	body := map[string]any{"password": testPassword, "confirm": "REGENERATE"}
	conf.post("/platform-key/regenerate", body).fail(http.StatusForbidden, 0)
	c.post("/platform-key/regenerate", map[string]any{"password": testPassword}).fail(http.StatusBadRequest, 0)
	c.post("/platform-key/regenerate", map[string]any{"password": "wrong-password", "confirm": "REGENERATE"}).fail(http.StatusUnprocessableEntity, 0)
	if e.a.Conf.PlatformPublicKey(e.ctx) != old {
		t.Fatal("被拒绝的请求不应更换密钥")
	}
	r := c.post("/platform-key/regenerate", body).ok()
	if r.str("public_key") == old || r.str("public_key") != e.a.Conf.PlatformPublicKey(e.ctx) || strings.Contains(string(r.Raw), "PRIVATE") {
		t.Fatalf("重新生成后公钥应变化且不返回私钥：%s", r.Raw)
	}
	if _, err := e.a.Conf.PlatformPrivateKey(e.ctx); err != nil {
		t.Fatalf("新私钥应可用：%v", err)
	}
	logs := e.audits(admin.ID, "system.platform_key.regenerate")
	if len(logs) != 1 || !strings.Contains(string(logs[0].Detail), k.str("fingerprint")) || !strings.Contains(string(logs[0].Detail), r.str("fingerprint")) {
		t.Fatalf("重新生成平台密钥必须写审计（含新旧指纹）：%+v", logs)
	}
}

func TestAnnouncementsJobsInfoAudit(t *testing.T) {
	e := setup(t)
	admin := e.newAdmin(model.PermSystemConfig, model.PermSystemLog)
	c := e.as(admin)

	// 公告
	a := c.post("/announcements", map[string]any{"content": "系统将于今晚维护", "color": "#ff5500", "sort": 1}).ok()
	aid := int64(a.num("id"))
	if a.str("content") != "系统将于今晚维护" || int16(a.num("status")) != model.StatusOn {
		t.Fatalf("新增公告不符：%s", a.Raw)
	}
	c.post("/announcements", map[string]any{"content": ""}).fail(http.StatusBadRequest, 0)
	c.post("/announcements", map[string]any{"content": "x", "color": "red;background:url(x)"}).fail(http.StatusBadRequest, 0)
	if u := c.put("/announcements/"+id(aid), map[string]any{"status": 0}).ok(); int16(u.num("status")) != model.StatusOff || u.str("content") != "系统将于今晚维护" {
		t.Fatalf("编辑公告不符：%s", u.Raw)
	}
	c.put("/announcements/999999999", map[string]any{"status": 0}).fail(http.StatusNotFound, 0)
	if l := c.get("/announcements").ok(); len(l.list("items")) != 1 {
		t.Fatalf("公告列表不符：%s", l.Raw)
	}
	c.del("/announcements/" + id(aid)).ok()
	c.del("/announcements/"+id(aid)).fail(http.StatusNotFound, 0)

	// 定时任务
	if err := store.JobEnsure(e.ctx, e.a.Pool, "test_job", "测试任务", 60); err != nil {
		t.Fatal(err)
	}
	jl := c.get("/jobs").ok()
	rawJobs, _ := json.Marshal(jl.list("items"))
	if !strings.Contains(string(rawJobs), `"name":"test_job"`) || !strings.Contains(string(rawJobs), `"last_status_name":"未运行"`) {
		t.Fatalf("任务列表不符：%s", jl.Raw)
	}
	// 启停任务、改间隔仅超级管理员（见 TestJobsSuperOnlyAndDestructiveRun）
	c.put("/jobs/test_job", map[string]any{"enabled": false}).fail(http.StatusForbidden, 0)
	su, _ := e.super()
	j := su.put("/jobs/test_job", map[string]any{"enabled": false, "interval_seconds": 300}).ok()
	if j.boolean("enabled") || j.num("interval_seconds") != 300 {
		t.Fatalf("修改任务不符：%s", j.Raw)
	}
	su.put("/jobs/test_job", map[string]any{"interval_seconds": 1}).fail(http.StatusBadRequest, 0)
	su.put("/jobs/test_job", map[string]any{}).fail(http.StatusBadRequest, 0)
	su.put("/jobs/no_such_job", map[string]any{"enabled": true}).fail(http.StatusNotFound, 0)
	run := c.post("/jobs/test_job/run", nil).ok()
	if run.at("next_run_at") == nil {
		t.Fatalf("立即运行应把下次运行时间置为现在：%s", run.Raw)
	}
	c.post("/jobs/no_such_job/run", nil).fail(http.StatusNotFound, 0)

	// 系统信息
	info := c.get("/system/info").ok()
	rawInfo := string(info.Raw)
	if info.str("version") == "" || !info.boolean("healthy") || !info.boolean("postgres.ok") || !info.boolean("redis.ok") ||
		len(info.list("migrations.items")) == 0 || info.num("migrations.pending") != 0 || !strings.Contains(rawInfo, `"name":"mock"`) {
		t.Fatalf("系统信息不符：%s", rawInfo)
	}
	if strings.Contains(rawInfo, "goepay_dev") || strings.Contains(rawInfo, "postgres://") {
		t.Fatalf("系统信息不应包含连接串：%s", rawInfo)
	}

	// 操作日志
	al := c.get("/audit-logs?action=announcement.%25").ok()
	if al.num("total") != 3 || al.str("items.0.actor_name") != admin.Username || al.str("items.0.actor_type_name") != "管理员" {
		t.Fatalf("操作日志不符：%s", al.Raw)
	}
	if n := c.get("/audit-logs?actor_type=1&actor_id=" + id(admin.ID) + "&action=job.run").ok().num("total"); n != 1 {
		t.Fatalf("按操作者与动作筛选应有 1 条：%v", n)
	}
	e.as(e.newAdmin(model.PermSystemConfig)).get("/audit-logs").fail(http.StatusForbidden, 0)
}

func TestAdminManagement(t *testing.T) {
	e := setup(t)
	c0, me := e.super()
	c := c0.sudo() // 管理员账号管理每次都要本人密码（见 TestAdminManagementReauth）

	// 仅超管：即使拥有 system.admin 权限点的普通管理员也不行
	e.as(e.newAdmin(model.PermSystemAdmin, model.PermSystemConfig)).get("/admins").fail(http.StatusForbidden, 0)

	if p := c.get("/perms").ok(); len(p.list("items")) != len(model.AllPerms()) {
		t.Fatalf("权限字典不符：%s", p.Raw)
	}
	// 新增
	c.post("/admins", map[string]any{"username": "ab", "password": "Passw0rd-new-1"}).fail(http.StatusBadRequest, 0)
	c.post("/admins", map[string]any{"username": "ops_user", "password": "short"}).fail(http.StatusBadRequest, 0)
	c.post("/admins", map[string]any{"username": "ops_user", "password": "Passw0rd-new-1", "permissions": []string{"no.such.perm"}}).fail(http.StatusBadRequest, 0)
	r := c.post("/admins", map[string]any{"username": "ops_user", "password": "Passw0rd-new-1", "permissions": []string{model.PermOrderView, model.PermOrderView}}).ok().
		lacks("Passw0rd-new-1", "password_hash", "argon2")
	aid := int64(r.num("id"))
	if r.str("username") != "ops_user" || r.boolean("is_super") || len(r.list("permissions")) != 1 || r.boolean("is_me") {
		t.Fatalf("新增管理员不符：%s", r.Raw)
	}
	c.post("/admins", map[string]any{"username": "ops_user", "password": "Passw0rd-new-1"}).fail(http.StatusConflict, 0)
	if l := c.get("/admins").ok().lacks("password_hash", "argon2", "totp_secret"); len(l.list("items")) != 3 {
		t.Fatalf("管理员列表不符：%s", l.Raw)
	}

	// 新管理员登录后只能访问被授权的模块
	ops := e.client()
	lg := ops.post("/auth/login", map[string]any{"username": "ops_user", "password": "Passw0rd-new-1"}).ok()
	ops.csrf = lg.str("csrf_token")
	ops.get("/orders").ok()
	ops.get("/merchants").fail(http.StatusForbidden, 0)

	// 改权限：对方的会话立即失效（会话里的权限是登录时快照），重新登录后生效
	u := c.put("/admins/"+id(aid), map[string]any{"permissions": []string{model.PermMerchantView}}).ok()
	if len(u.list("permissions")) != 1 || u.str("permissions.0") != model.PermMerchantView {
		t.Fatalf("修改权限不符：%s", u.Raw)
	}
	ops.get("/orders").fail(http.StatusUnauthorized, 0)
	lg = ops.post("/auth/login", map[string]any{"username": "ops_user", "password": "Passw0rd-new-1"}).ok()
	ops.csrf = lg.str("csrf_token")
	ops.get("/merchants").ok()
	ops.get("/orders").fail(http.StatusForbidden, 0)
	c.put("/admins/"+id(aid), map[string]any{"password": "Another-Passw0rd"}).fail(http.StatusBadRequest, 0)
	c.put("/admins/"+id(aid), map[string]any{}).fail(http.StatusBadRequest, 0)

	// 强制下线
	if n := c.post("/admins/"+id(aid)+"/kick", nil).ok().num("revoked"); n != 1 {
		t.Fatalf("应下线 1 个会话：%v", n)
	}
	ops.get("/merchants").fail(http.StatusUnauthorized, 0)

	// 重置密码：随机密码只返回一次，旧密码失效
	rp := c.post("/admins/"+id(aid)+"/reset-password", nil).ok()
	newPw := rp.str("password")
	if !rp.boolean("generated") || len(newPw) < 12 {
		t.Fatalf("重置密码不符：%s", rp.Raw)
	}
	ops.post("/auth/login", map[string]any{"username": "ops_user", "password": "Passw0rd-new-1"}).fail(http.StatusUnauthorized, 0)
	ops.post("/auth/login", map[string]any{"username": "ops_user", "password": newPw}).ok()
	for _, l := range e.audits(me.ID, "admin.password.reset") {
		if strings.Contains(string(l.Detail), newPw) {
			t.Fatal("审计日志不应包含口令")
		}
	}

	// 停用：不能登录
	c.put("/admins/"+id(aid), map[string]any{"status": 0}).ok()
	ops.post("/auth/login", map[string]any{"username": "ops_user", "password": newPw}).fail(http.StatusUnauthorized, 0)
	c.post("/admins/"+id(aid)+"/reset-totp", nil).ok()

	// 不能对自己做危险操作
	c.put("/admins/"+id(me.ID), map[string]any{"status": 0}).fail(http.StatusUnprocessableEntity, 0)
	c.put("/admins/"+id(me.ID), map[string]any{"is_super": false}).fail(http.StatusUnprocessableEntity, 0)
	c.del("/admins/"+id(me.ID)).fail(http.StatusUnprocessableEntity, 0)
	c.post("/admins/"+id(me.ID)+"/reset-password", nil).fail(http.StatusUnprocessableEntity, 0)
	c.post("/admins/"+id(me.ID)+"/kick", nil).fail(http.StatusUnprocessableEntity, 0)
	c.get("/auth/session").ok()

	// 删除
	c.del("/admins/" + id(aid)).ok()
	c.del("/admins/"+id(aid)).fail(http.StatusNotFound, 0)
	if len(e.audits(me.ID, "admin.create")) != 1 || len(e.audits(me.ID, "admin.update")) != 2 || len(e.audits(me.ID, "admin.delete")) != 1 {
		t.Fatal("管理员的增删改应写审计")
	}
}

func TestLastSuperAdminProtected(t *testing.T) {
	e := setup(t)
	// 两个超管并发互相取消对方的超管身份：至少保留一个
	a1, a2 := e.newAdmin(), e.newAdmin()
	c1, c2 := e.as(a1).sudo(), e.as(a2).sudo()
	var wg sync.WaitGroup
	var s1, s2 int
	wg.Add(2)
	go func() {
		defer wg.Done()
		s1 = c1.put("/admins/"+id(a2.ID), map[string]any{"is_super": false}).Status
	}()
	go func() {
		defer wg.Done()
		s2 = c2.put("/admins/"+id(a1.ID), map[string]any{"is_super": false}).Status
	}()
	wg.Wait()
	n, err := store.AdminCount(e.ctx, e.a.Pool, true)
	if err != nil {
		t.Fatal(err)
	}
	if n < 1 {
		t.Fatalf("至少应保留一个启用的超级管理员（两个请求的状态码 %d / %d）", s1, s2)
	}
}

func TestProfile(t *testing.T) {
	e := setup(t)
	a := e.newAdmin(model.PermOrderView)
	c := e.as(a)
	other := e.as(a) // 同一账号的另一处登录

	if l := c.get("/profile/sessions").ok(); len(l.list("items")) != 2 {
		t.Fatalf("应有 2 个会话：%s", l.Raw)
	}
	if l := c.get("/profile/login-logs").ok(); l.num("total") != 2 {
		t.Fatalf("应有 2 条登录日志：%s", l.Raw)
	}
	// 下线另一处登录；当前会话不受影响
	third := e.as(a)
	var victim string
	for _, it := range c.get("/profile/sessions").ok().list("items") {
		row := it.(map[string]any)
		if row["current"] != true {
			victim, _ = row["id"].(string)
		}
	}
	c.del("/profile/sessions/" + victim).ok()
	c.del("/profile/sessions/"+victim).fail(http.StatusNotFound, 0)
	if l := c.get("/profile/sessions").ok(); len(l.list("items")) != 2 {
		t.Fatalf("下线后应剩 2 个会话：%s", l.Raw)
	}
	alive := 0
	for _, cl := range []*client{other, third} {
		if cl.get("/auth/session").Status == http.StatusOK {
			alive++
		}
	}
	if alive != 1 {
		t.Fatalf("被下线的会话应失效、另一个仍有效：%d", alive)
	}
	// 修改密码：旧密码错误被拒绝；成功后全部会话失效
	c.post("/profile/password", map[string]any{"old_password": "wrong-password", "new_password": "Brand-New-Passw0rd"}).fail(http.StatusUnprocessableEntity, model.CodeReauthFailed)
	c.post("/profile/password", map[string]any{"old_password": testPassword, "new_password": "short"}).fail(http.StatusBadRequest, 0)
	r := c.post("/profile/password", map[string]any{"old_password": testPassword, "new_password": "Brand-New-Passw0rd"}).ok()
	if !r.boolean("relogin") {
		t.Fatalf("改密后应提示重新登录：%s", r.Raw)
	}
	c.get("/auth/session").fail(http.StatusUnauthorized, 0)
	other.get("/auth/session").fail(http.StatusUnauthorized, 0)
	e.client().post("/auth/login", map[string]any{"username": a.Username, "password": testPassword}).fail(http.StatusUnauthorized, 0)
	e.client().post("/auth/login", map[string]any{"username": a.Username, "password": "Brand-New-Passw0rd"}).ok()
	if len(e.audits(a.ID, auth.ActionPasswordChange)) != 1 {
		t.Fatal("修改密码应写审计")
	}
}

// ---------------------------------------------------------------- 仪表盘 / 统计 / 字典

func TestDashboardAndStats(t *testing.T) {
	e := setup(t)
	ms := testutil.NewMerchantServer(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := e.mockChannel(map[string]string{"query_paid": "1"})
	o := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID; o.NotifyURL = ms.NotifyURL() })
	super, _ := e.super()
	// 走真实的入账流程产生统计数据
	super.post("/orders/"+o.TradeNo+"/sync", nil).skipIfNotImplemented().ok()
	c := e.as(e.newAdmin(model.PermDashboardView))

	d := c.get("/dashboard").ok()
	if d.str("today.paid_amount") != "10.00" || d.num("today.paid_count") != 1 || d.num("merchant_count") != 1 ||
		len(d.list("trend.days")) == 0 || len(d.list("recent_orders")) != 1 || d.at("todo") == nil {
		t.Fatalf("仪表盘不符：%s", d.Raw)
	}
	if tr := c.get("/dashboard/trend?days=30").ok(); len(tr.list("days")) != 30 {
		t.Fatalf("趋势应返回 30 天：%s", tr.Raw)
	}
	// 天数超出上限时按上限截断
	if tr := c.get("/dashboard/trend?days=9999").ok(); len(tr.list("days")) > 366 {
		t.Fatalf("趋势天数应有上限：%d", len(tr.list("days")))
	}

	for _, dim := range []string{"day", "merchant", "channel", "pay_type"} {
		rep := c.get("/stats/report?dim=" + dim).ok()
		if rep.str("dim") != dim || rep.str("total.paid_amount") != "10.00" || len(rep.list("rows")) == 0 {
			t.Fatalf("按 %s 的报表不符：%s", dim, rep.Raw)
		}
	}
	c.get("/stats/report?dim=bogus").fail(http.StatusBadRequest, 0)
	c.get("/stats/report?from=2026-13-01").fail(http.StatusBadRequest, 0)
	if rep := c.get("/stats/report?dim=merchant&merchant_id=" + id(m.ID+999)).ok(); rep.str("total.paid_amount") != "0.00" {
		t.Fatalf("按其它商户筛选应为 0：%s", rep.Raw)
	}
	c.get("/stats/overview").ok()
	if tr := c.get("/stats/trend").ok(); len(tr.list("days")) != 7 {
		t.Fatalf("默认趋势应为最近 7 天：%s", tr.Raw)
	}
	body := c.get("/stats/report/export?dim=channel").csv()
	if !strings.Contains(body, ch.Name) || !strings.Contains(body, "10.00") {
		t.Fatalf("报表导出不符：%s", body)
	}

	// 角标：没有对应查看权限的项为 0
	if b := c.get("/badges").ok(); b.num("settlements") != 0 {
		t.Fatalf("角标不符：%s", b.Raw)
	}
	// 重算统计需要系统配置权限
	today := model.DateOf(e.a.Now()).String()
	c.post("/stats/recalc", map[string]any{"day": today}).fail(http.StatusForbidden, 0)
	// 聚合与订单事实一致时，重算不改写任何行
	if rc := super.post("/stats/recalc", map[string]any{"day": today}).ok(); rc.num("rows") != 0 {
		t.Fatalf("聚合本应与订单事实一致：%s", rc.Raw)
	}
	// 人为弄坏聚合后，重算能修复
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE stats_daily SET paid_amount = paid_amount + 12345, paid_count = paid_count + 3 WHERE merchant_id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if rc := super.post("/stats/recalc", map[string]any{"day": today}).ok(); rc.num("rows") != 1 {
		t.Fatalf("重算应改写 1 行：%s", rc.Raw)
	}
	super.post("/stats/recalc", map[string]any{"day": "2099-01-01"}).fail(http.StatusBadRequest, 0)
	e.mr.FlushAll() // 清掉 30 秒的报表缓存（会话也一并清空，下面重新登录）
	if d2 := e.as(e.newAdmin(model.PermDashboardView)).get("/stats/report?dim=day").ok(); d2.str("total.paid_amount") != "10.00" || d2.num("total.paid_count") != 1 {
		t.Fatalf("重算后统计应恢复：%s", d2.Raw)
	}
}

func TestDict(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	g := testutil.NewGroup(t, e.a.Pool)
	ch := e.mockChannel(map[string]string{"secret": "notify-secret-DDDDDDDDDDDDDDDD"})
	c := e.as(e.newAdmin(model.PermOrderView))

	d := c.get("/dict").ok().lacks("notify-secret-DDDDDDDDDDDDDDDD", "\"config\"")
	raw := string(d.Raw)
	for _, key := range []string{"order_status", "refund_status", "settle_status", "transfer_status", "complaint_status", "merchant_status", "balance_biz", "channel_mode"} {
		if l := d.list("enums." + key); len(l) == 0 {
			t.Fatalf("字典缺少 %s：%s", key, raw)
		}
	}
	if d.str("enums.order_status.1.label") != "已支付" || len(d.list("pay_types")) < 2 || !strings.Contains(raw, ch.Name) || !strings.Contains(raw, g.Name) {
		t.Fatalf("字典内容不符：%s", raw)
	}
	c.get("/dict/enums").ok()
	if l := c.get("/dict/pay-types").ok(); len(l.list("items")) < 2 {
		t.Fatalf("支付方式字典不符：%s", l.Raw)
	}
	if l := c.get("/dict/channels").ok(); len(l.list("items")) != 1 || l.str("items.0.plugin") != "mock" {
		t.Fatalf("通道字典不符：%s", l.Raw)
	}
	if l := c.get("/dict/groups").ok(); len(l.list("items")) < 2 {
		t.Fatalf("商户组字典不符：%s", l.Raw)
	}
	s := c.get("/dict/merchants?q=" + id(m.ID)).ok().lacks(testutil.TestAPIKey)
	if len(s.list("items")) != 1 || s.num("items.0.id") != float64(m.ID) {
		t.Fatalf("商户搜索不符：%s", s.Raw)
	}
}
