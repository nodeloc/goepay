package admin_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/notice"
	"github.com/nodeloc/goepay/internal/sign"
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
	c.post(base+"/reset-totp", map[string]any{"admin_password": testPassword}).ok()
	if _, err := e.a.Auth.GetSession(e.ctx, auth.KindMerchant, token); err == nil {
		t.Fatal("关闭二次验证后商户会话应被注销")
	}

	c.put(base, map[string]any{"settle_account": "old-account@example.com", "settle_name": "张三", "admin_password": testPassword}).ok()
	c.put(base, map[string]any{"settle_account": "new-account@example.com", "admin_password": testPassword}).ok()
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

// securityEvents 返回已登记的「安全告警」事件的 action 列表。
func (e *env) securityEvents() []string {
	e.t.Helper()
	rows, err := e.a.Pool.Query(e.ctx, `SELECT payload->>'action' FROM notice_events WHERE event = $1 ORDER BY id`, notice.EventAdminSecurity)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// 回归（安全审查 M-1）：只有 merchant.edit 的普通管理员不能接管商户——重置登录密码 / API 密钥 / 二次验证、
// 设置 RSA 公钥、打开代付 / 密钥登录、改结算账户都需要新的 merchant.security 权限，并再次输入本人密码；
// 设置公钥与打开代付发出安全告警。修复前 editor 的这些请求全部成功。
func TestMerchantSecurityRequiresPermAndReauth(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	base := "/merchants/" + id(m.ID)
	_, pub, err := sign.GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}

	// 只有 merchant.edit：安全操作一律 403，普通字段照常可改；带上与当前相同的安全字段值不算修改
	editor := e.as(e.newAdmin(model.PermMerchantView, model.PermMerchantEdit))
	pw := map[string]any{"admin_password": testPassword}
	editor.post(base+"/reset-password", pw).fail(http.StatusForbidden, 0)
	editor.post(base+"/reset-key", pw).fail(http.StatusForbidden, 0)
	editor.put(base+"/public-key", map[string]any{"public_key": pub, "admin_password": testPassword}).fail(http.StatusForbidden, 0)
	editor.post(base+"/reset-totp", pw).fail(http.StatusForbidden, 0)
	for _, f := range []map[string]any{
		{"transfer_enabled": true}, {"key_login": true}, {"settle_account": "attacker@example.com"},
		{"settle_name": "某某"}, {"settle_type": model.SettleWxpay},
	} {
		f["admin_password"] = testPassword
		editor.put(base, f).fail(http.StatusForbidden, 0)
	}
	editor.post("/merchants", map[string]any{"email": "x1@example.com", "transfer_enabled": true}).fail(http.StatusForbidden, 0)
	editor.put(base, map[string]any{"remark": "普通修改", "transfer_enabled": false, "settle_account": m.SettleAccount}).ok()
	if got := e.merchant(m.ID); got.PublicKey != "" || got.TransferEnabled || got.KeyLogin {
		t.Fatalf("被拒绝的修改不应生效：%+v", got)
	}

	// 有 merchant.security：必须再次输入本人密码
	secAdmin := e.newAdmin(model.PermMerchantView, model.PermMerchantEdit, model.PermMerchantSecurity)
	sec := e.as(secAdmin)
	sec.post(base+"/reset-key", nil).fail(http.StatusUnprocessableEntity, 0)
	sec.post(base+"/reset-key", map[string]any{"admin_password": "wrong-password"}).fail(http.StatusUnprocessableEntity, 0)
	sec.put(base+"/public-key", map[string]any{"public_key": pub}).fail(http.StatusUnprocessableEntity, 0)
	sec.put(base, map[string]any{"transfer_enabled": true}).fail(http.StatusUnprocessableEntity, 0)
	if len(e.audits(secAdmin.ID, "admin.reauth.fail")) != 1 {
		t.Fatal("二次验证密码错误应写审计")
	}
	if got := e.merchant(m.ID); got.PublicKey != "" || got.TransferEnabled {
		t.Fatal("二次验证失败时不应修改")
	}

	sec.put(base+"/public-key", map[string]any{"public_key": pub, "admin_password": testPassword}).ok()
	sec.put(base, map[string]any{"transfer_enabled": true, "admin_password": testPassword}).ok()
	sec.post(base+"/reset-key", pw).ok()
	if got := e.merchant(m.ID); got.PublicKey == "" || !got.TransferEnabled {
		t.Fatalf("带上本人密码应能修改：%+v", got)
	}
	if len(e.audits(secAdmin.ID, "merchant.public_key.admin_update")) != 1 || len(e.audits(secAdmin.ID, "merchant.key.admin_reset")) != 1 {
		t.Fatal("安全操作应写审计")
	}
	logs := e.audits(secAdmin.ID, "merchant.update")
	if len(logs) != 1 || !strings.Contains(string(logs[0].Detail), "transfer_enabled") {
		t.Fatalf("打开代付的审计应标出安全字段：%+v", logs)
	}
	ev := e.securityEvents()
	if len(ev) != 2 || !strings.Contains(ev[0], "公钥") || !strings.Contains(ev[1], "代付") {
		t.Fatalf("设置公钥与打开代付应各登记一条安全告警：%v", ev)
	}

	// 超管天然拥有该权限，但同样要输入密码
	su, _ := e.super()
	su.post(base+"/reset-totp", nil).fail(http.StatusUnprocessableEntity, 0)
	su.post(base+"/reset-totp", pw).ok()

	// 权限点出现在权限列表里，供「管理员与权限」页勾选
	found := false
	for _, it := range su.get("/perms").ok().list("items") {
		if it.(map[string]any)["key"] == model.PermMerchantSecurity {
			found = true
		}
	}
	if !found {
		t.Fatal("权限列表应包含 merchant.security")
	}
}

// 回归（安全审查 L-5）：管理员会话不再沿用登录时的权限快照——权限 / 超管身份 / 状态在库里一改、账号被删除、
// 被重置密码或二次验证，已登录的会话立即失效，即使 Redis 里的会话没有被吊销。修复前直接改库后旧会话照常可用。
func TestAdminSessionVersion(t *testing.T) {
	e := setup(t)
	op := e.newAdmin(model.PermOrderView, model.PermMerchantView)
	c := e.as(op)
	c.get("/merchants").ok()

	// 直接改库（绕过后台接口，不吊销 Redis 里的会话）：撤掉商户查看权限 → 立即 401
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE admin_users SET permissions = $2 WHERE id = $1`, op.ID, []string{model.PermOrderView}); err != nil {
		t.Fatal(err)
	}
	c.get("/orders").fail(http.StatusUnauthorized, 0)
	c = e.as(op)
	c.get("/orders").ok()
	c.get("/merchants").fail(http.StatusForbidden, 0)

	// 停用
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE admin_users SET status = 0 WHERE id = $1`, op.ID); err != nil {
		t.Fatal(err)
	}
	c.get("/orders").fail(http.StatusUnauthorized, 0)
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE admin_users SET status = 1 WHERE id = $1`, op.ID); err != nil {
		t.Fatal(err)
	}
	c = e.as(op)

	// 与权限无关的字段（如最近登录时间、二次验证开关）不影响会话
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE admin_users SET last_login_ip = '192.0.2.1' WHERE id = $1`, op.ID); err != nil {
		t.Fatal(err)
	}
	c.get("/orders").ok()

	// 超管重置他人二次验证 / 密码：会话失效
	su0, suAdmin := e.super()
	su := su0.sudo() // 管理员账号管理每次都要本人密码
	su.post("/admins/"+id(op.ID)+"/reset-totp", nil).ok()
	c.get("/orders").fail(http.StatusUnauthorized, 0)
	c = e.as(op)
	su.post("/admins/"+id(op.ID)+"/reset-password", map[string]any{"password": testPassword}).ok()
	c.get("/orders").fail(http.StatusUnauthorized, 0)

	// 删除
	c = e.as(op)
	su.del("/admins/" + id(op.ID)).ok()
	c.get("/orders").fail(http.StatusUnauthorized, 0)

	// 超管修改自己的用户名 / 权限列表不会把自己踢下线
	su.put("/admins/"+id(suAdmin.ID), map[string]any{"permissions": []string{model.PermOrderView}}).ok()
	su.get("/auth/session").ok()
}

// 回归（安全审查 L-8）：CSRF 校验失败有专用业务码，前端据此重新取令牌重试，而不是当作「没有权限」。
func TestCSRFFailureCode(t *testing.T) {
	e := setup(t)
	c, _ := e.super()
	good := c.csrf
	c.csrf = "stale-token"
	r := c.post("/merchants", map[string]any{"email": "csrf@example.com"}).fail(http.StatusForbidden, model.CodeCSRF)
	if r.Code == http.StatusForbidden {
		t.Fatal("CSRF 失败的业务码不应与「没有权限」相同")
	}
	c.csrf = good
	e.as(e.newAdmin(model.PermOrderView)).post("/merchants", map[string]any{"email": "x@example.com"}).fail(http.StatusForbidden, http.StatusForbidden)
}
