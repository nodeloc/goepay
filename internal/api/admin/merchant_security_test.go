package admin_test

import (
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 回归（安全审查 L3）：管理员关闭商户二次验证后注销该商户全部会话；修改结算账号的审计记录新旧值（打码）。
func TestMerchantTOTPResetRevokesAndSettleAudit(t *testing.T) {
	e := setup(t)
	c, admin := e.super()
	m := testutil.NewMerchant(t, e.a.Pool)
	base := "/merchants/" + id(m.ID)

	token, _, err := e.a.Auth.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: m.ID, Name: "m"})
	if err != nil {
		t.Fatal(err)
	}
	c.post(base+"/reset-totp", nil).ok()
	if _, err := e.a.Auth.GetSession(e.ctx, auth.KindMerchant, token); err == nil {
		t.Fatal("关闭二次验证后商户会话应被注销")
	}

	c.put(base, map[string]any{"settle_account": "old-account@example.com", "settle_name": "张三"}).ok()
	c.put(base, map[string]any{"settle_account": "new-account@example.com"}).ok()
	logs := e.audits(admin.ID, "merchant.update")
	if len(logs) == 0 {
		t.Fatal("应写审计")
	}
	d := ""
	for _, l := range logs {
		d += string(l.Detail) + "\n"
	}
	if !strings.Contains(d, `"old": "old****com"`) || !strings.Contains(d, `"new": "new****com"`) {
		t.Fatalf("审计应记录打码后的新旧结算账号：%s", d)
	}
	if strings.Contains(d, "old-account@example.com") || strings.Contains(d, "new-account@example.com") {
		t.Fatalf("审计不应出现完整结算账号：%s", d)
	}
}
