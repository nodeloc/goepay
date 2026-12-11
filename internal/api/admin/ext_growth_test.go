package admin_test

import (
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/testutil"
)

// growthIDNo 生成格式合法的虚构身份证号。
func growthIDNo(body string) string {
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	sum := 0
	for i := 0; i < 17; i++ {
		sum += int(body[i]-'0') * weights[i]
	}
	return body + string("10X98765432"[sum%11])
}

func TestGrowthAdminPermissions(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	viewer := e.as(e.newAdmin(model.PermMerchantView))
	viewer.get("/inner-transfers").fail(403, 0)
	viewer.get("/deposits").fail(403, 0)
	viewer.get("/invite-rebates").fail(403, 0)
	viewer.get("/realname").fail(403, 0)
	viewer.post("/deposits/"+id(m.ID)+"/penalty", map[string]any{"amount": "1.00", "reason": "x"}).fail(403, 0)
	viewer.get("/group-plans").ok()
	viewer.get("/merchants/" + id(m.ID) + "/growth").ok()
	if n := viewer.get("/growth/badges").ok().num("realname_pending"); n != 0 {
		t.Fatalf("没有实名权限时角标为 0：%v", n)
	}
	e.client().get("/growth/badges").fail(401, 0)
	if d := viewer.get("/growth/dict").ok(); len(d.list("realname_status")) != 5 || len(d.list("balance_biz")) != 8 {
		t.Fatalf("增值字典：%s", d.Raw)
	}
}

func TestGrowthAdminDepositAndRealname(t *testing.T) {
	e := setup(t)
	c, adm := e.super()
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 10000)
	e.conf(map[string]string{sysconf.KeyDepositOpen: "1", sysconf.KeyRealnameOpen: "1"})

	// 设置应缴额度 → 商户缴纳 → 后台扣罚 / 退还
	c.put("/deposits/"+id(m.ID)+"/required", map[string]any{"required": "30.00"}).ok()
	if _, _, err := e.a.Growth.PayDeposit(e.ctx, growth.DepositPayInput{MerchantID: m.ID, Amount: 3000, RequestID: "pay-request-0001"}); err != nil {
		t.Fatal(err)
	}
	c.post("/deposits/"+id(m.ID)+"/penalty", map[string]any{"amount": "5.00"}).fail(400, 0) // 原因必填
	r := c.post("/deposits/"+id(m.ID)+"/penalty", map[string]any{"amount": "5.00", "reason": "违规扣罚"}).ok()
	if r.str("deposit.balance") != "25.00" {
		t.Fatalf("扣罚：%s", r.Raw)
	}
	c.post("/deposits/"+id(m.ID)+"/refund", map[string]any{"amount": "25.00", "reason": "清退"}).ok()
	if got := e.merchant(m.ID).Balance; got != 10000-3000+2500 {
		t.Fatalf("退还后余额 %s", got)
	}
	c.post("/deposits/"+id(m.ID)+"/steal", map[string]any{"amount": "1.00", "reason": "x"}).fail(404, 0)
	list := c.get("/deposits").ok()
	if len(list.list("items")) != 1 {
		t.Fatalf("保证金账户：%s", list.Raw)
	}
	if recs := c.get("/deposit-records?merchant_id=" + id(m.ID)).ok().list("items"); len(recs) != 3 {
		t.Fatalf("保证金流水 %d 条", len(recs))
	}
	if len(e.audits(adm.ID, "deposit.penalty")) != 1 || len(e.audits(adm.ID, "deposit.refund")) != 1 {
		t.Fatal("保证金操作应写审计")
	}
	if err := e.a.Growth.VerifyDeposit(e.ctx, e.a.Pool, m.ID); err != nil {
		t.Fatal(err)
	}
	e.verify(m.ID)

	// 实名：列表 → 详情（遮挡）→ 查看完整证件号（需要密码）→ 驳回 / 通过
	idNo := growthIDNo("11010119850101123")
	a, err := e.a.Growth.SubmitRealname(e.ctx, growth.RealnameInput{MerchantID: m.ID, Kind: model.RealnamePersonal, Name: "张三", IDNo: idNo})
	if err != nil {
		t.Fatal(err)
	}
	if n := c.get("/growth/badges").ok().num("realname_pending"); n != 1 {
		t.Fatalf("待审核角标：%v", n)
	}
	lst := c.get("/realname?status=0").ok()
	if len(lst.list("items")) != 1 || strings.Contains(string(lst.Raw), idNo) {
		t.Fatalf("实名列表应遮挡：%s", lst.Raw)
	}
	det := c.get("/realname/" + id(a.ID)).ok()
	if strings.Contains(string(det.Raw), idNo) {
		t.Fatalf("详情应遮挡：%s", det.Raw)
	}
	c.post("/realname/"+id(a.ID)+"/reveal", map[string]any{"password": "bad"}).fail(422, 0)
	if rv := c.post("/realname/"+id(a.ID)+"/reveal", map[string]any{"password": testPassword}).ok(); rv.str("id_no") != idNo {
		t.Fatalf("解密：%s", rv.Raw)
	}
	if logs := e.audits(adm.ID, "realname.reveal"); len(logs) != 1 || strings.Contains(string(logs[0].Detail), idNo) {
		t.Fatal("查看证件号应写审计且不记录明文")
	}
	c.post("/realname/"+id(a.ID)+"/reject", map[string]any{"reason": ""}).fail(400, 0)
	c.post("/realname/"+id(a.ID)+"/approve", nil).ok()
	c.post("/realname/"+id(a.ID)+"/approve", nil).fail(409, 0)
	if g := c.get("/merchants/" + id(m.ID) + "/growth").ok(); !g.boolean("realname.verified") {
		t.Fatalf("商户增值信息：%s", g.Raw)
	}
	c.post("/merchants/"+id(m.ID)+"/realname/revoke", map[string]any{"reason": "复核"}).ok()
	c.post("/merchants/"+id(m.ID)+"/realname/exempt", map[string]any{"reason": "老商户"}).ok()
}

func TestGrowthAdminGroupInviteTransfer(t *testing.T) {
	e := setup(t)
	c, adm := e.super()
	g := testutil.NewGroup(t, e.a.Pool)
	c.put("/group-plans/"+id(g.ID), map[string]any{"buyable": true, "price": "30.00", "duration_days": 30, "description": "高级版"}).ok()
	c.put("/group-plans/0", map[string]any{"buyable": true, "price": "1.00", "duration_days": 30}).fail(422, 0)
	plans := c.get("/group-plans").ok()
	found := false
	for _, it := range plans.list("items") {
		row := it.(map[string]any)
		if int64(row["group_id"].(float64)) == g.ID && row["buyable"] == true && row["price"] == "30.00" {
			found = true
		}
	}
	if !found {
		t.Fatalf("售卖配置：%s", plans.Raw)
	}
	if len(e.audits(adm.ID, "group.plan.update")) != 1 {
		t.Fatal("售卖配置应写审计")
	}

	a, b := testutil.NewMerchant(t, e.a.Pool), testutil.NewMerchant(t, e.a.Pool)
	c.put("/merchants/"+id(b.ID)+"/inviter", map[string]any{"inviter_id": a.ID}).ok()
	c.put("/merchants/"+id(a.ID)+"/inviter", map[string]any{"inviter_id": b.ID}).fail(422, 0) // 成环
	c.put("/merchants/"+id(a.ID)+"/inviter", map[string]any{"inviter_id": a.ID}).fail(422, 0) // 自邀
	inv := c.get("/invites?inviter_id=" + id(a.ID)).ok()
	if items := inv.list("items"); len(items) != 1 || inv.str("items.0.source_name") != "后台指定" {
		t.Fatalf("邀请关系：%s", inv.Raw)
	}

	// 站内转账记录
	e.conf(map[string]string{sysconf.KeyInnerTransferOpen: "1"})
	e.give(a.ID, 10000)
	tr, _, err := e.a.Growth.Transfer(e.ctx, growth.TransferInput{FromID: a.ID, ToID: b.ID, Amount: 1000, RequestID: "admin-test-0001"})
	if err != nil {
		t.Fatal(err)
	}
	lst := c.get("/inner-transfers?merchant_id=" + id(b.ID)).ok()
	if len(lst.list("items")) != 1 || lst.str("summary.amount") != "10.00" {
		t.Fatalf("转账列表：%s", lst.Raw)
	}
	c.get("/inner-transfers/" + tr.TransferNo).ok()
	c.get("/inner-transfers/NOPE123").fail(404, 0)
}
