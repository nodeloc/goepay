package growth_test

import (
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

func TestRealnameFlow(t *testing.T) {
	e := newEnv(t)
	m := e.merchant()
	in := growth.RealnameInput{MerchantID: m.ID, Kind: model.RealnamePersonal, Name: "王小明", IDNo: testIDNo}
	_, err := e.g.SubmitRealname(e.ctx, in)
	wantBiz(t, err, model.CodeFeatureClosed)
	e.conf(map[string]string{sysconf.KeyRealnameOpen: "1", sysconf.KeyRealnameCorpOpen: "0"})

	bad := in
	bad.IDNo = testIDNo[:17] + "0"
	if testIDNo[17] == '0' {
		bad.IDNo = testIDNo[:17] + "1"
	}
	_, err = e.g.SubmitRealname(e.ctx, bad)
	wantStatus(t, err, 400)
	corp := in
	corp.Kind, corp.CorpName, corp.CorpNo = model.RealnameCorp, "示例科技有限公司", "91110000MA00000000"
	_, err = e.g.SubmitRealname(e.ctx, corp)
	wantStatus(t, err, 422) // 未开放企业认证

	a, err := e.g.SubmitRealname(e.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	// 证件号密文落库、展示遮挡
	var raw string
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT id_no FROM realname_applications WHERE id = $1`, a.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw == testIDNo || strings.Contains(raw, testIDNo[6:14]) || !strings.HasPrefix(raw, "enc:") {
		t.Fatalf("证件号应加密存储：%q", raw)
	}
	if a.IDNoMask != testIDNo[:3]+"***********"+testIDNo[14:] {
		t.Fatalf("遮挡：%q", a.IDNoMask)
	}
	_, err = e.g.SubmitRealname(e.ctx, in)
	wantStatus(t, err, 409) // 已有待审核

	// 撤回后重新提交，驳回需要原因
	if err := e.g.WithdrawRealname(e.ctx, m.ID, ""); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.g.WithdrawRealname(e.ctx, m.ID, ""), 404)
	a, err = e.g.SubmitRealname(e.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.g.RejectRealname(e.ctx, a.ID, " ", "reviewer")
	wantStatus(t, err, 400)
	r, err := e.g.RejectRealname(e.ctx, a.ID, "姓名与证件不符", "reviewer")
	if err != nil || r.Status != model.RealnameRejected || r.Reason != "姓名与证件不符" {
		t.Fatalf("驳回：%+v %v", r, err)
	}
	_, err = e.g.ApproveRealname(e.ctx, a.ID, "reviewer")
	wantStatus(t, err, 409) // 已审核过

	a, _ = e.g.SubmitRealname(e.ctx, in)
	if _, err := e.g.ApproveRealname(e.ctx, a.ID, "reviewer"); err != nil {
		t.Fatal(err)
	}
	st, err := e.g.RealnameState(e.ctx, m.ID)
	if err != nil || !st.Verified || st.Current.ID != a.ID {
		t.Fatalf("实名状态：%+v %v", st, err)
	}
	idNo, _, err := e.g.RevealRealname(e.ctx, a.ID)
	if err != nil || idNo != testIDNo {
		t.Fatalf("解密：%q %v", idNo, err)
	}

	// 已实名的再次提交（升级为企业），通过后旧实名失效
	e.conf(map[string]string{sysconf.KeyRealnameCorpOpen: "1"})
	b, err := e.g.SubmitRealname(e.ctx, corp)
	if err != nil {
		t.Fatal(err)
	}
	if b.CorpNoMask != "9111**********0000" {
		t.Fatalf("信用代码遮挡：%q", b.CorpNoMask)
	}
	if _, err := e.g.ApproveRealname(e.ctx, b.ID, "reviewer"); err != nil {
		t.Fatal(err)
	}
	old, _ := store.RealnameGet(e.ctx, e.a.Pool, a.ID)
	if old.Status != model.RealnameRevoked {
		t.Fatalf("旧实名应失效：%d", old.Status)
	}
	// 同一证件号被其它商户使用时，后台详情给出提示
	other := e.merchant()
	c, err := e.g.SubmitRealname(e.ctx, growth.RealnameInput{MerchantID: other.ID, Kind: model.RealnamePersonal, Name: "王小明", IDNo: testIDNo})
	if err != nil {
		t.Fatal(err)
	}
	d, err := e.g.RealnameDetail(e.ctx, c.ID)
	if err != nil || d.SameIDOthers != 1 {
		t.Fatalf("查重：%+v %v", d, err)
	}

	// 后台撤销
	if err := e.g.RevokeRealname(e.ctx, m.ID, "", "reviewer"); err == nil {
		t.Fatal("撤销原因必填")
	}
	if err := e.g.RevokeRealname(e.ctx, m.ID, "资料造假", "reviewer"); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.g.RevokeRealname(e.ctx, m.ID, "再次", "reviewer"), 404)
}

// 未实名禁止收款：收款开关被系统关闭，实名通过后自动恢复。
func TestRealnameGatePay(t *testing.T) {
	e := newEnv(t)
	e.conf(map[string]string{sysconf.KeyRealnameOpen: "1", sysconf.KeyRealnameRequirePay: "1", sysconf.KeyRealnameRequireSettle: "1"})
	m := e.merchant(func(m *model.Merchant) { m.TransferEnabled = true })
	manual := e.merchant(func(m *model.Merchant) { m.PayStatus = model.StatusOff })
	n, err := e.g.ReconcileGates(e.ctx, 0)
	if err != nil || n < 3 {
		t.Fatalf("对账：n=%d err=%v", n, err)
	}
	mm := e.get(m.ID)
	if mm.PayStatus != model.StatusOff || mm.SettleStatus != model.StatusOff || mm.TransferEnabled {
		t.Fatalf("未实名应关闭收款、结算、代付：%+v", mm)
	}
	a, err := e.g.SubmitRealname(e.ctx, growth.RealnameInput{MerchantID: m.ID, Kind: model.RealnamePersonal, Name: "赵六", IDType: model.IDTypePassport, IDNo: "E12345678"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.ApproveRealname(e.ctx, a.ID, "reviewer"); err != nil {
		t.Fatal(err)
	}
	mm = e.get(m.ID)
	if mm.PayStatus != model.StatusOn || mm.SettleStatus != model.StatusOn || !mm.TransferEnabled {
		t.Fatalf("实名通过后应恢复：%+v", mm)
	}
	// 撤销实名后再次关闭
	if err := e.g.RevokeRealname(e.ctx, m.ID, "复核不通过", "reviewer"); err != nil {
		t.Fatal(err)
	}
	if mm := e.get(m.ID); mm.PayStatus != model.StatusOff {
		t.Fatal("撤销实名后应关闭收款")
	}
	// 关闭规则：只恢复系统关掉的开关
	e.conf(map[string]string{sysconf.KeyRealnameRequirePay: "0", sysconf.KeyRealnameRequireSettle: "0"})
	if _, err := e.g.ReconcileGates(e.ctx, 0); err != nil {
		t.Fatal(err)
	}
	if mm := e.get(m.ID); mm.PayStatus != model.StatusOn || mm.SettleStatus != model.StatusOn {
		t.Fatalf("规则关闭后应恢复：%+v", mm)
	}
	if mm := e.get(manual.ID); mm.PayStatus != model.StatusOff {
		t.Fatal("手动关闭的收款开关不应被恢复")
	}
	if n, _ := store.GateCount(e.ctx, e.a.Pool); n != 0 {
		t.Fatalf("门禁记录应全部清除，剩 %d", n)
	}
}
