package merchant_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func growthRID(prefix string) string {
	return prefix + "-request-" + strconv.FormatInt(testutil.Seq(), 10)
}

func TestGrowthInnerTransferAPI(t *testing.T) {
	e := setup(t)
	a, b, c := e.newMerchant(), e.newMerchant(), e.newMerchant()
	e.give(a.ID, 100000)
	ca := e.as(a)

	ca.post("/inner-transfer/payee", map[string]any{"account": *b.Email}).fail(422, model.CodeFeatureClosed)
	e.conf(map[string]string{sysconf.KeyInnerTransferOpen: "1", sysconf.KeyInnerTransferRateBP: "0.50"})

	cfg := ca.get("/inner-transfer/config").ok()
	if !cfg.boolean("open") || cfg.str("rate_bp") != "0.50" || cfg.str("balance") != "1000.00" {
		t.Fatalf("配置：%s", cfg.Raw)
	}
	p := ca.post("/inner-transfer/payee", map[string]any{"account": *b.Email}).ok()
	if int64(p.num("id")) != b.ID || strings.Contains(string(p.Raw), *b.Email) {
		t.Fatalf("收款方应遮挡：%s", p.Raw)
	}

	key := growthRID("api")
	body := map[string]any{"to_id": b.ID, "amount": "100.00", "remark": "货款", "request_id": key, "password": "wrong-password"}
	ca.post("/inner-transfers", body).fail(422, 1101)
	body["password"] = testPassword
	r := ca.post("/inner-transfers", body).ok()
	if r.str("direction") != "out" || r.str("fee") != "0.50" || r.str("total") != "100.50" || r.boolean("replayed") {
		t.Fatalf("转账结果：%s", r.Raw)
	}
	no := r.str("transfer_no")
	if r2 := ca.post("/inner-transfers", body).ok(); r2.str("transfer_no") != no || !r2.boolean("replayed") {
		t.Fatalf("重复提交应返回同一笔：%s", r2.Raw)
	}
	body["amount"] = "1.00"
	ca.post("/inner-transfers", body).fail(409, model.CodeRequestReplay)
	if got := e.merchant(b.ID).Balance; got != 10000 {
		t.Fatalf("收款方余额 %s", got)
	}
	if e.audits(a.ID, growth.ActionInnerTransfer) != 1 {
		t.Fatal("应写一条转账审计")
	}

	// 收款方看到「转入」；第三方 404
	cb := e.as(b)
	in := cb.get("/inner-transfers?direction=in").ok()
	if items := in.list("items"); len(items) != 1 || in.str("items.0.direction") != "in" || in.str("items.0.fee") != "0.00" {
		t.Fatalf("收款方列表：%s", in.Raw)
	}
	cb.get("/inner-transfers/" + no).ok()
	cb.get("/inner-transfers?direction=sideways").fail(400, 0)
	e.as(c).get("/inner-transfers/"+no).fail(404, 0)
	if items := e.as(c).get("/inner-transfers").ok().list("items"); len(items) != 0 {
		t.Fatal("第三方不应看到别人的转账")
	}
	// 资金明细里能看到新的流水类型
	bal := ca.get("/balance-records?biz_type=" + model.BalInnerTransferOut).ok()
	if items := bal.list("items"); len(items) != 1 || bal.str("items.0.biz_type_name") != "站内转账转出" {
		t.Fatalf("资金明细：%s", bal.Raw)
	}
	if d := ca.get("/dict").ok(); !strings.Contains(string(d.Raw), `"inner_transfer_out"`) {
		t.Fatalf("字典应包含新的流水类型：%s", d.Raw)
	}
	// 未登录
	e.client().get("/inner-transfer/config").fail(401, 0)
}

func TestGrowthGroupAndDepositAPI(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	e.give(m.ID, 100000)
	g := testutil.NewGroup(t, e.a.Pool, func(g *model.MerchantGroup) { g.Name = "VIP" })
	if _, err := e.a.Growth.SetGroupPlan(e.ctx, growth.GroupPlanInput{GroupID: g.ID, Buyable: true, Price: 3000, DurationDays: 30}); err != nil {
		t.Fatal(err)
	}
	cm := e.as(m)
	if ov := cm.get("/group").ok(); ov.boolean("open") || len(ov.list("plans")) != 0 {
		t.Fatalf("未开放时不列出可购买的组：%s", ov.Raw)
	}
	e.conf(map[string]string{sysconf.KeyGroupBuyOpen: "1", sysconf.KeyDepositOpen: "1", sysconf.KeyDepositDefaultRequired: "50.00"})
	ov := cm.get("/group").ok()
	if len(ov.list("plans")) != 1 || ov.str("plans.0.quote.amount") != "30.00" {
		t.Fatalf("用户组概览：%s", ov.Raw)
	}
	cm.get("/group/quote?group_id=" + strconv.FormatInt(g.ID, 10) + "&periods=2").ok()
	buy := map[string]any{"group_id": g.ID, "periods": 2, "request_id": growthRID("g"), "password": "bad"}
	cm.post("/group/buy", buy).fail(422, 1101)
	buy["password"] = testPassword
	if o := cm.post("/group/buy", buy).ok(); o.str("amount") != "60.00" || int(o.num("kind")) != model.GroupOrderBuy {
		t.Fatalf("购买：%s", o.Raw)
	}
	if e.merchant(m.ID).GroupID != g.ID {
		t.Fatal("应已改组")
	}
	if items := cm.get("/group/orders").ok().list("items"); len(items) != 1 {
		t.Fatal("购买记录")
	}

	dv := cm.get("/deposit").ok()
	if dv.str("shortfall") != "50.00" {
		t.Fatalf("保证金：%s", dv.Raw)
	}
	pay := map[string]any{"amount": "20.00", "request_id": growthRID("d"), "password": testPassword}
	if r := cm.post("/deposit/pay", pay).ok(); r.str("record.balance_after") != "20.00" {
		t.Fatalf("缴纳：%s", r.Raw)
	}
	if r := cm.post("/deposit/pay", pay).ok(); !r.boolean("replayed") {
		t.Fatal("重复缴纳应返回第一次的结果")
	}
	if items := cm.get("/deposit/records").ok().list("items"); len(items) != 1 {
		t.Fatal("保证金流水")
	}
	cm.get("/deposit/records?biz_type=nope").fail(400, 0)
	if got := e.merchant(m.ID).Balance; got != 100000-6000-2000 {
		t.Fatalf("余额 %s", got)
	}
}

func TestGrowthInviteAPI(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyInviteCodeQuota: "1"})
	inviter := e.newMerchant()
	ci := e.as(inviter)
	ov := ci.get("/invite").ok()
	code := ov.str("code")
	if code == "" || !strings.HasSuffix(ov.str("link"), "ref="+code) {
		t.Fatalf("邀请概览：%s", ov.Raw)
	}
	// 通过邀请链接注册
	e.client().post("/auth/register", map[string]any{
		"email": "invitee@example.com", "password": testPassword, "ref": code,
	}).ok()
	invitee, err := store.MerchantGetByEmail(e.ctx, e.a.Pool, "invitee@example.com")
	if err != nil || invitee.ParentID != inviter.ID {
		t.Fatalf("邀请关系：%+v %v", invitee, err)
	}
	list := ci.get("/invite/invitees").ok()
	if items := list.list("items"); len(items) != 1 || strings.Contains(string(list.Raw), "invitee@example.com") {
		t.Fatalf("被邀请商户应遮挡：%s", list.Raw)
	}
	ci.get("/invite/rebates").ok()

	// 邀请码：配额 1
	ic := ci.post("/invite/codes", nil).ok()
	ci.post("/invite/codes", nil).fail(422, model.CodeLimitExceeded)
	id := strconv.FormatInt(int64(ic.num("id")), 10)
	e.as(invitee).del("/invite/codes/"+id).fail(404, 0) // 别人的码
	ci.del("/invite/codes/" + id).ok()
}

func TestGrowthRealnameAPI(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	cm := e.as(m)
	idNo := "11010119900307123" + "X"
	// 计算合法校验位
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	sum := 0
	for i := 0; i < 17; i++ {
		sum += int(idNo[i]-'0') * weights[i]
	}
	idNo = idNo[:17] + string("10X98765432"[sum%11])

	req := map[string]any{"kind": 1, "name": "张三", "id_no": idNo, "password": testPassword}
	cm.post("/realname", req).fail(422, model.CodeFeatureClosed)
	e.conf(map[string]string{sysconf.KeyRealnameOpen: "1"})
	req["password"] = "bad"
	cm.post("/realname", req).fail(422, 1101)
	req["password"] = testPassword
	r := cm.post("/realname", req).ok().noSecrets(idNo)
	if r.str("id_no_mask") == "" || int(r.num("status")) != model.RealnamePending {
		t.Fatalf("提交：%s", r.Raw)
	}
	cm.post("/realname", req).fail(409, 0)
	v := cm.get("/realname").ok().noSecrets(idNo)
	if v.boolean("verified") || v.str("latest.status_name") != "待审核" {
		t.Fatalf("实名状态：%s", v.Raw)
	}
	cm.post("/realname/withdraw", nil).ok()
	cm.post("/realname/withdraw", nil).fail(404, 0)
}
