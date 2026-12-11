package merchant_test

import (
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// 待审核商户只能访问白名单接口（会话、概览、账户资料与安全、实名），其余接口一律 403；审核通过后同一会话立即放开。
func TestPendingMerchantAllowlist(t *testing.T) {
	e := setup(t)
	m := e.newMerchant(func(m *model.Merchant) { m.Status = model.MerchantPending })
	c := e.as(m)

	for _, p := range []string{
		"/auth/session", "/overview", "/announcements", "/dict", "/settle/config",
		"/account/profile", "/account/sessions", "/account/login-logs", "/account/phone", "/account/oauth", "/realname",
	} {
		c.get(p).ok()
	}
	// 账户自身的写操作可用（这里用错误的旧密码：走到业务校验即说明没有被白名单拦截）
	if r := c.post("/account/password", map[string]any{"old_password": "wrong-password-1", "new_password": "New-Passw0rd-123"}); r.Status == http.StatusForbidden {
		t.Fatalf("待审核商户应能修改自己的密码：%d %s", r.Status, r.Raw)
	}

	deny := func(r *resp) {
		t.Helper()
		r.fail(http.StatusForbidden, 0)
	}
	for _, p := range []string{
		"/orders", "/refunds", "/balance-records", "/settlements", "/complaints", "/developer/info", "/developer/domains",
		"/tools/config", "/invite", "/invite/codes", "/notice/config", "/notice/receivers", "/applyments", "/sub-channels",
		"/profit-share/receivers", "/stats/daily", "/group", "/deposit", "/inner-transfer/config",
	} {
		deny(c.get(p))
	}
	deny(c.post("/invite/codes", map[string]any{}))
	deny(c.post("/applyments/upload", map[string]any{}))
	deny(c.post("/applyments", map[string]any{}))
	deny(c.post("/notice/receivers", map[string]any{"kind": "webhook", "name": "x", "url": "https://hook.example.com/x", "secret": "0123456789abcdef", "password": testPassword}))
	deny(c.post("/developer/domains", map[string]any{"domain": "shop.example.com"}))
	deny(c.post("/developer/key/reveal", map[string]any{"password": testPassword}))
	deny(c.post("/developer/key/reset", map[string]any{"password": testPassword}))
	deny(c.put("/developer/key-login", map[string]any{"enabled": true, "password": testPassword}))
	deny(c.put("/settle/account", map[string]any{"settle_type": 1, "settle_account": "a@example.com", "settle_name": "张三", "password": testPassword}))
	deny(c.post("/settle/apply", map[string]any{"password": testPassword}))
	deny(c.post("/sub-channels", map[string]any{}))
	deny(c.post("/profit-share/receivers", map[string]any{}))

	var n int
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT (SELECT count(*) FROM invite_codes WHERE owner_id = $1) + (SELECT count(*) FROM merchant_domains WHERE merchant_id = $1) +
		(SELECT count(*) FROM notice_receivers WHERE merchant_id = $1)`, m.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("待审核商户不应写入任何数据：n=%d err=%v", n, err)
	}

	// 审核通过：同一会话立即可用（每次请求重新读取商户行）
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"status": model.MerchantNormal}); err != nil {
		t.Fatal(err)
	}
	c.get("/orders").ok()
	c.get("/developer/info").ok()

	// 退出登录不受审核状态影响
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"status": model.MerchantPending}); err != nil {
		t.Fatal(err)
	}
	c.post("/auth/logout", nil).ok()
}
