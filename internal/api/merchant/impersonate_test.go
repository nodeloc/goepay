package merchant_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/api/merchant"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// impersonate 返回管理员以商户身份登录的客户端。
func (e *env) impersonate(m *model.Merchant, a *model.AdminUser) *client {
	e.t.Helper()
	st, err := store.AdminAuthState(e.ctx, e.a.Pool, a.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	token, sess, err := e.a.Auth.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: m.ID, Name: "x",
		Impersonator: &auth.Impersonator{AdminID: a.ID, Name: a.Username, Ver: st.SessionVersion}})
	if err != nil {
		e.t.Fatal(err)
	}
	c := e.client()
	u, _ := url.Parse(e.srv.URL)
	c.hc.Jar.SetCookies(u, []*http.Cookie{{Name: auth.CookieName(auth.KindMerchant), Value: token, Path: "/"}})
	c.csrf = sess.CSRF
	return c
}

// 回归（控制台审查 6）：以商户身份登录的会话跟随管理员的状态、有效期短，审计标明是哪位管理员。
// 修复前它与普通商户会话没有区别：管理员被停用后仍能用 7 天，操作全部记在商户名下。
func TestImpersonationSession(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	newAdmin := func() *model.AdminUser { return testutil.NewAdmin(t, e.a.Pool) }

	a := newAdmin()
	c := e.impersonate(m, a)
	c.get("/overview").ok()
	c.put("/account/profile", map[string]any{"qq": "10001"}).ok()
	c.post("/auth/logout", nil).ok()
	var total, named int
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT count(*), count(*) FILTER (WHERE (detail->>'impersonated_by')::bigint = $2 AND detail->>'impersonated_by_name' = $3)
		FROM audit_logs WHERE actor_type = $4 AND actor_id = $1`, m.ID, a.ID, a.Username, model.ActorMerchant).Scan(&total, &named); err != nil {
		t.Fatal(err)
	}
	if total < 2 || named != total {
		t.Fatalf("以商户身份操作的审计都应标明管理员：%d / %d", named, total)
	}

	// 管理员停用、降权、改密后，下一个请求就失效
	for name, change := range map[string]func(id int64) error{
		"停用": func(id int64) error {
			_, err := store.AdminUpdate(e.ctx, e.a.Pool, id, store.Fields{"status": int16(model.StatusOff)})
			return err
		},
		"降权": func(id int64) error {
			_, err := store.AdminUpdate(e.ctx, e.a.Pool, id, store.Fields{"is_super": false})
			return err
		},
		"改密": func(id int64) error { return e.a.Auth.AdminSetPassword(e.ctx, id, "Another-Passw0rd") },
	} {
		a := newAdmin()
		c := e.impersonate(m, a)
		c.get("/overview").ok()
		if err := change(a.ID); err != nil {
			t.Fatal(err)
		}
		if r := c.get("/overview"); r.Status != http.StatusUnauthorized {
			t.Fatalf("管理员%s后会话应失效：HTTP %d", name, r.Status)
		}
		// 不经过 RequireMerchant 的接口同样不认
		c.post("/auth/send-code", map[string]any{"email": "new@example.com", "scene": "bind"}).fail(http.StatusUnauthorized, 0)
	}

	// 30 分钟无操作即失效；普通商户会话不受影响
	c, own := e.impersonate(m, newAdmin()), e.as(m)
	e.mr.FastForward(31 * time.Minute)
	c.get("/overview").fail(http.StatusUnauthorized, 0)
	own.get("/overview").ok()

	// 绝对有效期 1 小时
	_, sess, err := e.a.Auth.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: m.ID,
		Impersonator: &auth.Impersonator{AdminID: a.ID}})
	if err != nil || sess.ExpiresAt.Sub(sess.CreatedAt) > time.Hour {
		t.Fatalf("有效期应不超过 1 小时：%+v %v", sess, err)
	}
}

// 回归（控制台审查 7）：验证码只能在申请它的浏览器里使用；标识 Cookie 不可被脚本读取。
func TestCodeBoundToRequestingBrowser(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	owner, stranger := e.client(), e.client()
	r := owner.post("/auth/send-code", map[string]any{"email": *m.Email, "scene": "reset"}).ok()
	sc := r.Header.Get("Set-Cookie")
	if !strings.HasPrefix(sc, "gp_code=") || !strings.Contains(sc, "HttpOnly") || !strings.Contains(sc, "Path="+merchant.Prefix) {
		t.Fatalf("申请者 Cookie 属性不正确：%s", sc)
	}
	e.a.Account.Wait()
	code := e.mail.LastCode(*m.Email)
	body := map[string]any{"email": *m.Email, "email_code": code, "password": "New-Passw0rd-1"}
	stranger.post("/auth/reset-password", body).fail(http.StatusUnprocessableEntity, account.CodeBadCode)
	owner.post("/auth/reset-password", body).ok()
}
