package merchant_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestSessionRequiresLogin(t *testing.T) {
	e := setup(t)
	c := e.client()
	c.get("/auth/session").fail(http.StatusUnauthorized, 0)
	c.get("/orders").fail(http.StatusUnauthorized, 0)
	c.get("/no-such-route").fail(http.StatusNotFound, 0)
	// 公开配置不需要登录
	r := c.get("/auth/config").ok()
	if r.boolean("reg_open") {
		t.Fatalf("默认不应开放注册：%s", r.Raw)
	}
	// 未登录时注销同样成功（只清 Cookie）
	c.post("/auth/logout", nil).ok()
}

func TestRegisterClosedAndOpen(t *testing.T) {
	e := setup(t)
	c := e.client()
	body := map[string]any{"email": "New.User@Example.com", "password": testPassword}

	// 默认未开放注册
	c.post("/auth/register", body).fail(http.StatusUnprocessableEntity, 0)
	c.post("/auth/send-code", map[string]any{"email": "new.user@example.com", "scene": "register"}).fail(http.StatusUnprocessableEntity, 0)

	e.conf(map[string]string{sysconf.KeyRegOpen: "1"})
	// 输入校验
	c.post("/auth/register", map[string]any{"email": "not-an-email", "password": testPassword}).fail(http.StatusBadRequest, 0)
	c.post("/auth/register", map[string]any{"email": "a@example.com", "password": "short"}).fail(http.StatusBadRequest, 0)
	c.post("/auth/register", map[string]any{"email": "a@example.com", "password": testPassword, "unknown_field": 1}).fail(http.StatusBadRequest, 0)

	r := c.post("/auth/register", body).ok().noSecrets()
	id := int64(r.num("id"))
	if int16(r.num("status")) != model.MerchantNormal {
		t.Fatalf("未开启审核时新商户应为正常状态：%s", r.Raw)
	}
	m := e.merchant(id)
	if m.Email == nil || *m.Email != "new.user@example.com" {
		t.Fatalf("邮箱应规范化为小写，实际 %v", m.Email)
	}
	if !strings.HasPrefix(m.PasswordHash, "$argon2id$") {
		t.Fatalf("密码应以 argon2id 保存")
	}
	// API 密钥：随机 32 位字母数字，密文落库
	key, err := e.a.Secret.Open(m.APIKey)
	if err != nil {
		t.Fatalf("解密 API 密钥失败：%v", err)
	}
	if len(key) != account.APIKeyLen || m.APIKey == key {
		t.Fatalf("API 密钥应为 %d 位且密文保存", account.APIKeyLen)
	}
	if e.audits(id, account.ActionRegister) != 1 {
		t.Fatalf("注册应写入审计日志")
	}

	// 注册不自动登录；随后可用邮箱 + 密码登录
	c.get("/auth/session").fail(http.StatusUnauthorized, 0)
	lr := c.post("/auth/login", map[string]any{"account": "NEW.user@example.com", "password": testPassword}).ok().noSecrets(key)
	if int64(lr.num("merchant.id")) != id {
		t.Fatalf("登录返回的商户不一致：%s", lr.Raw)
	}

	// 重复注册
	e.client().post("/auth/register", body).fail(http.StatusConflict, 0)

	// 注册成功通知邮件在后台发送
	e.a.Account.Wait()
	if _, ok := e.mail.LastTo("new.user@example.com"); !ok {
		t.Fatalf("应发送注册成功邮件")
	}
}

func TestRegisterInviteAndReview(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyRegInviteRequired: "1", sysconf.KeyRegNeedReview: "1"})
	if _, err := store.InviteInsert(e.ctx, e.a.Pool, "INVITE-OK-1"); err != nil {
		t.Fatal(err)
	}
	c := e.client()
	reg := func(email, invite string) *resp {
		return c.post("/auth/register", map[string]any{"email": email, "password": testPassword, "invite_code": invite})
	}
	reg("inv1@example.com", "").fail(http.StatusBadRequest, 0)
	reg("inv1@example.com", "NO-SUCH-CODE").fail(http.StatusUnprocessableEntity, 0)

	r := reg("inv1@example.com", "INVITE-OK-1").ok()
	if int16(r.num("status")) != model.MerchantPending {
		t.Fatalf("开启审核时新商户应为待审核：%s", r.Raw)
	}
	ic, err := store.InviteGetByCode(e.ctx, e.a.Pool, "INVITE-OK-1")
	if err != nil || ic.Status != model.InviteUsed || ic.UsedBy == nil || *ic.UsedBy != int64(r.num("id")) {
		t.Fatalf("邀请码应被核销：%+v err=%v", ic, err)
	}
	// 邀请码只能用一次
	reg("inv2@example.com", "INVITE-OK-1").fail(http.StatusUnprocessableEntity, 0)
	if _, err := store.MerchantGetByEmail(e.ctx, e.a.Pool, "inv2@example.com"); err == nil {
		t.Fatalf("邀请码无效时不应创建商户")
	}

	// 待审核商户可以登录查看状态，但不能发起测试支付
	lc := e.client()
	lr := lc.post("/auth/login", map[string]any{"account": "inv1@example.com", "password": testPassword}).ok()
	lc.csrf = lr.str("csrf_token")
	if int16(lr.num("merchant.status")) != model.MerchantPending {
		t.Fatalf("会话应反映待审核状态：%s", lr.Raw)
	}
	e.conf(map[string]string{sysconf.KeyTestPayOpen: "1"})
	lc.post("/tools/test-pay", map[string]any{"amount": "1.00"}).fail(http.StatusForbidden, 0)
}

func TestRegisterEmailCode(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyRegEmailVerify: "1"})
	c := e.client()
	const email = "code@example.com"
	send := func() *resp { return c.post("/auth/send-code", map[string]any{"email": email, "scene": "register"}) }
	reg := func(code string) *resp {
		return c.post("/auth/register", map[string]any{"email": email, "password": testPassword, "email_code": code})
	}

	c.post("/auth/send-code", map[string]any{"email": email, "scene": "bogus"}).fail(http.StatusBadRequest, 0)
	c.post("/auth/send-code", map[string]any{"email": "bad", "scene": "register"}).fail(http.StatusBadRequest, 0)
	// 没有获取过验证码
	reg("123456").fail(http.StatusUnprocessableEntity, account.CodeBadCode)

	r := send().ok()
	if r.num("expires_in") != 300 {
		t.Fatalf("验证码有效期应为 300 秒：%s", r.Raw)
	}
	code := e.mail.LastCode(email)
	if len(code) != 6 {
		t.Fatalf("邮件中应包含 6 位验证码")
	}
	if strings.Contains(string(r.Raw), code) {
		t.Fatalf("验证码不应出现在接口响应里")
	}
	// 60 秒冷却
	send().fail(http.StatusTooManyRequests, 0)

	// 验证码错误
	wrong := "000000"
	if wrong == code {
		wrong = "000001"
	}
	reg(wrong).fail(http.StatusUnprocessableEntity, account.CodeBadCode)
	reg("12345").fail(http.StatusUnprocessableEntity, account.CodeBadCode)

	// 验证码过期
	e.mr.FastForward(6 * time.Minute)
	reg(code).fail(http.StatusUnprocessableEntity, account.CodeBadCode)

	// 重新获取后注册成功；验证码一次性
	send().ok()
	code2 := e.mail.LastCode(email)
	reg(code2).ok()
	reg(code2).fail(http.StatusUnprocessableEntity, account.CodeBadCode)
}

func TestEmailCodeAttemptsExhausted(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyRegEmailVerify: "1"})
	c := e.client()
	const email = "tries@example.com"
	c.post("/auth/send-code", map[string]any{"email": email, "scene": "register"}).ok()
	code := e.mail.LastCode(email)
	for i := 0; i < 5; i++ {
		wrong := fmt.Sprintf("%06d", (mustAtoi(t, code)+1+i)%1000000)
		c.post("/auth/register", map[string]any{"email": email, "password": testPassword, "email_code": wrong}).
			fail(http.StatusUnprocessableEntity, account.CodeBadCode)
	}
	// 连续错 5 次后，正确的验证码也作废
	c.post("/auth/register", map[string]any{"email": email, "password": testPassword, "email_code": code}).
		fail(http.StatusUnprocessableEntity, account.CodeBadCode)
	if _, err := store.MerchantGetByEmail(e.ctx, e.a.Pool, email); err == nil {
		t.Fatalf("验证码作废后不应注册成功")
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("不是数字：%q", s)
	}
	return n
}

func TestSendCodeRateLimits(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyRegEmailVerify: "1"})
	c := e.client()

	// 同一邮箱每小时 5 次（每次间隔超过冷却时间）
	const email = "limit@example.com"
	for i := 0; i < 5; i++ {
		c.post("/auth/send-code", map[string]any{"email": email, "scene": "register"}).ok()
		e.mr.FastForward(61 * time.Second)
	}
	c.post("/auth/send-code", map[string]any{"email": email, "scene": "register"}).fail(http.StatusTooManyRequests, 0)
	if e.mail.Count() != 5 {
		t.Fatalf("应只发出 5 封邮件，实际 %d", e.mail.Count())
	}

	// 接口级 IP 限速：10 分钟 10 次（上面已用 6 次）
	for i := 0; i < 4; i++ {
		c.post("/auth/send-code", map[string]any{"email": fmt.Sprintf("ip%d@example.com", i), "scene": "register"}).ok()
	}
	c.post("/auth/send-code", map[string]any{"email": "ip-over@example.com", "scene": "register"}).fail(http.StatusTooManyRequests, 0)
	if _, ok := e.mail.LastTo("ip-over@example.com"); ok {
		t.Fatalf("被限速的请求不应发信")
	}
}

func TestSendCodeMailFailure(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyRegEmailVerify: "1"})
	c := e.client()
	e.mail.FailWith(fmt.Errorf("smtp down"))
	c.post("/auth/send-code", map[string]any{"email": "fail@example.com", "scene": "register"}).fail(http.StatusBadGateway, 0)
	// 发信失败不占用冷却时间，可立即重试
	e.mail.FailWith(nil)
	c.post("/auth/send-code", map[string]any{"email": "fail@example.com", "scene": "register"}).ok()
}

func TestSendCodeWithoutSMTP(t *testing.T) {
	// 生产环境未配置邮件服务：明确报错
	e := setup(t, func(c *config.Config) { c.Env = config.EnvProd })
	e.a.Account.SetMailer(nil)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1"})
	e.client().post("/auth/send-code", map[string]any{"email": "prod@example.com", "scene": "register"}).
		fail(http.StatusServiceUnavailable, 0)
	if e.client().get("/auth/config").ok().boolean("mail_ready") {
		t.Fatalf("未配置邮件服务时 mail_ready 应为 false")
	}

	// 非生产环境：验证码写日志，接口返回成功
	d := setup(t)
	d.a.Account.SetMailer(nil)
	d.conf(map[string]string{sysconf.KeyRegOpen: "1"})
	d.client().post("/auth/send-code", map[string]any{"email": "dev@example.com", "scene": "register"}).ok()
}

func TestPasswordLogin(t *testing.T) {
	e := setup(t)
	phone := "13800000001"
	m := e.newMerchant(func(m *model.Merchant) { m.Phone = &phone })
	c := e.client()

	// 账号不存在与密码错误返回同样的提示
	r1 := c.post("/auth/login", map[string]any{"account": *m.Email, "password": "wrong-password"}).fail(http.StatusUnauthorized, 0)
	r2 := c.post("/auth/login", map[string]any{"account": "nobody@example.com", "password": "wrong-password"}).fail(http.StatusUnauthorized, 0)
	r3 := c.post("/auth/login", map[string]any{"account": "???", "password": "wrong-password"}).fail(http.StatusUnauthorized, 0)
	if r1.Msg != r2.Msg || r1.Msg != r3.Msg || r1.Code != r2.Code {
		t.Fatalf("登录失败提示应一致：%q / %q / %q", r1.Msg, r2.Msg, r3.Msg)
	}
	c.post("/auth/login", map[string]any{"account": "", "password": ""}).fail(http.StatusBadRequest, 0)
	// 必须是 JSON
	c.doWith(http.MethodPost, "/auth/login", "account=a&password=b", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}).
		fail(http.StatusBadRequest, 0)

	r := c.post("/auth/login", map[string]any{"account": strings.ToUpper(*m.Email), "password": testPassword}).ok().noSecrets(testutil.TestAPIKey)
	c.csrf = r.str("csrf_token")
	if int64(r.num("merchant.id")) != m.ID || r.str("merchant.email") != *m.Email || r.str("merchant.balance") != "0.00" ||
		r.boolean("merchant.totp_enabled") || len(r.list("permissions")) != 0 || c.csrf == "" {
		t.Fatalf("登录响应不符合约定：%s", r.Raw)
	}
	cookie := r.Header.Get("Set-Cookie")
	if !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "SameSite=Lax") {
		t.Fatalf("会话 Cookie 应为 HttpOnly + SameSite=Lax：%s", cookie)
	}
	s := c.get("/auth/session").ok().noSecrets(testutil.TestAPIKey)
	if s.str("csrf_token") != c.csrf || int64(s.num("merchant.id")) != m.ID || s.str("merchant.phone") != phone {
		t.Fatalf("会话接口不符合约定：%s", s.Raw)
	}
	if e.audits(m.ID, auth.ActionLogin) != 1 || e.audits(m.ID, auth.ActionLoginFail) != 1 {
		t.Fatalf("登录成功 / 失败应写入审计日志")
	}

	// 手机号登录
	e.client().post("/auth/login", map[string]any{"account": phone, "password": testPassword}).ok()

	// 注销后会话失效
	c.post("/auth/logout", nil).ok()
	c.get("/auth/session").fail(http.StatusUnauthorized, 0)
}

// failLogins 连续提交 n 次错误的登录：前 n-1 次返回 401，触发锁定的那一次直接返回 429。
func failLogins(t *testing.T, c *client, body map[string]any, n int) {
	t.Helper()
	for i := 0; i < n-1; i++ {
		c.post("/auth/login", body).fail(http.StatusUnauthorized, 0)
	}
	c.post("/auth/login", body).fail(http.StatusTooManyRequests, model.CodeLoginLocked)
}

func TestLoginLockout(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.client()
	failLogins(t, c, map[string]any{"account": *m.Email, "password": "wrong-password"}, 5)
	// 连续 5 次失败后账号被临时锁定：正确的密码也不能登录
	c.post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).fail(http.StatusTooManyRequests, model.CodeLoginLocked)
	// 锁定不影响其它账号
	other := e.newMerchant()
	e.client().post("/auth/login", map[string]any{"account": *other.Email, "password": testPassword}).ok()
	// 锁定到期后恢复
	e.mr.FastForward(61 * time.Second)
	c.post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).ok()
}

func TestLoginLegacyHashUpgrade(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	legacy := auth.LegacyMD5Prefix + auth.LegacyMD5Hash(testPassword, strconv.FormatInt(m.ID, 10))
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"password_hash": legacy}); err != nil {
		t.Fatal(err)
	}
	c := e.client()
	c.post("/auth/login", map[string]any{"account": *m.Email, "password": "wrong-password"}).fail(http.StatusUnauthorized, 0)
	if e.merchant(m.ID).PasswordHash != legacy {
		t.Fatalf("密码错误时不应改写哈希")
	}
	c.post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).ok().noSecrets()
	upgraded := e.merchant(m.ID).PasswordHash
	if !strings.HasPrefix(upgraded, "$argon2id$") {
		t.Fatalf("旧哈希登录成功后应升级为 argon2id")
	}
	// 升级后仍可登录，且哈希不再变化
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).ok()
	if e.merchant(m.ID).PasswordHash != upgraded {
		t.Fatalf("已是 argon2id 的哈希不应再次改写")
	}
}

func TestKeyLogin(t *testing.T) {
	e := setup(t)
	on := e.newMerchant(func(m *model.Merchant) { m.KeyLogin = true })
	off := e.newMerchant()
	rsaOnly := e.newMerchant(func(m *model.Merchant) { m.KeyLogin = true; m.KeyType = model.KeyTypeRSAOnly })
	c := e.client()
	login := func(pid any, key string) *resp { return c.post("/auth/login", map[string]any{"pid": pid, "key": key}) }

	// 系统未开放密钥登录
	login(on.ID, testutil.TestAPIKey).fail(http.StatusForbidden, 0)

	e.conf(map[string]string{sysconf.KeyKeyLoginOpen: "1"})
	// 密钥错误 / 商户不存在：同样的提示
	r1 := login(on.ID, strings.Repeat("x", 32)).fail(http.StatusUnauthorized, 0)
	r2 := login(99999999, testutil.TestAPIKey).fail(http.StatusUnauthorized, 0)
	if r1.Msg != r2.Msg {
		t.Fatalf("密钥登录失败提示应一致：%q / %q", r1.Msg, r2.Msg)
	}
	// 未开启 key_login 的商户、仅 RSA 的商户不能用密钥登录
	login(off.ID, testutil.TestAPIKey).fail(http.StatusForbidden, 0)
	login(rsaOnly.ID, testutil.TestAPIKey).fail(http.StatusForbidden, 0)

	r := login(on.ID, testutil.TestAPIKey).ok().noSecrets(testutil.TestAPIKey)
	if int64(r.num("merchant.id")) != on.ID {
		t.Fatalf("密钥登录返回的商户不一致：%s", r.Raw)
	}
	// 表单里的商户 ID 可能是字符串
	e.client().post("/auth/login", map[string]any{"pid": strconv.FormatInt(on.ID, 10), "key": testutil.TestAPIKey}).ok()
	e.client().post("/auth/login", map[string]any{"pid": "abc", "key": testutil.TestAPIKey}).fail(http.StatusBadRequest, 0)
}

func TestKeyLoginLockout(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyKeyLoginOpen: "1"})
	m := e.newMerchant(func(m *model.Merchant) { m.KeyLogin = true })
	c := e.client()
	failLogins(t, c, map[string]any{"pid": m.ID, "key": strings.Repeat("y", 32)}, 5)
	c.post("/auth/login", map[string]any{"pid": m.ID, "key": testutil.TestAPIKey}).fail(http.StatusTooManyRequests, model.CodeLoginLocked)
}

func TestTOTPFlow(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.as(m)

	// 绑定：先验证密码拿到密钥，再用动态码确认
	c.post("/account/totp/setup", map[string]any{"password": "wrong-password"}).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	c.post("/account/totp/enable", map[string]any{"code": "123456"}).fail(http.StatusUnprocessableEntity, 0)
	sr := c.post("/account/totp/setup", map[string]any{"password": testPassword}).ok()
	secret := sr.str("secret")
	if secret == "" || !strings.HasPrefix(sr.str("otpauth_url"), "otpauth://totp/") || !strings.HasPrefix(sr.str("qrcode"), "data:image/png;base64,") {
		t.Fatalf("绑定响应不符合约定")
	}
	if e.merchant(m.ID).TOTPEnabled {
		t.Fatalf("确认之前不应开启二次验证")
	}
	code := func() string {
		s, err := auth.TOTPCode(secret, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	bad := func() string { return fmt.Sprintf("%06d", (mustAtoi(t, code())+1)%1000000) }
	c.post("/account/totp/enable", map[string]any{"code": bad()}).fail(http.StatusUnprocessableEntity, 0)
	c.post("/account/totp/enable", map[string]any{"code": code()}).ok().noSecrets(secret)
	got := e.merchant(m.ID)
	if !got.TOTPEnabled || got.TOTPSecret == nil || *got.TOTPSecret == secret {
		t.Fatalf("二次验证应已开启，且密钥密文保存")
	}
	if e.audits(m.ID, account.ActionTOTPEnable) != 1 {
		t.Fatalf("开启二次验证应写入审计日志")
	}
	if !c.get("/auth/session").ok().noSecrets(secret).boolean("merchant.totp_enabled") {
		t.Fatalf("会话应反映二次验证已开启")
	}
	c.get("/account/profile").ok().noSecrets(secret)

	// 登录：缺动态码 → 401 + data.totp_required
	c2 := e.client()
	r := c2.post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).fail(http.StatusUnauthorized, model.CodeNeedTOTP)
	if !r.boolean("totp_required") {
		t.Fatalf("缺少 totp_required：%s", r.Raw)
	}
	c2.get("/auth/session").fail(http.StatusUnauthorized, 0)
	r = c2.post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword, "totp_code": bad()}).fail(http.StatusUnauthorized, model.CodeNeedTOTP)
	if !r.boolean("totp_required") {
		t.Fatalf("动态码错误时也应带 totp_required：%s", r.Raw)
	}
	// 密码错误时不提示需要二次验证（不泄露密码是否正确）
	r = c2.post("/auth/login", map[string]any{"account": *m.Email, "password": "wrong-password", "totp_code": code()}).fail(http.StatusUnauthorized, 0)
	if r.Code == model.CodeNeedTOTP {
		t.Fatalf("密码错误时不应返回二次验证提示")
	}
	// 绑定时用过的动态码不能重放
	c2.post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword, "totp_code": code()}).fail(http.StatusUnauthorized, model.CodeNeedTOTP)
	e.mr.FastForward(2 * time.Minute)
	lr := c2.post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword, "totp_code": code()}).ok()
	c2.csrf = lr.str("csrf_token")

	// 解绑：需要密码 + 当前动态码
	e.mr.FastForward(2 * time.Minute)
	c2.post("/account/totp/disable", map[string]any{"password": "wrong-password", "code": code()}).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	c2.post("/account/totp/disable", map[string]any{"password": testPassword, "code": bad()}).fail(http.StatusUnprocessableEntity, 0)
	if !e.merchant(m.ID).TOTPEnabled {
		t.Fatalf("验证失败时不应解绑")
	}
	c2.post("/account/totp/disable", map[string]any{"password": testPassword, "code": code()}).ok()
	got = e.merchant(m.ID)
	if got.TOTPEnabled || (got.TOTPSecret != nil && *got.TOTPSecret != "") {
		t.Fatalf("解绑后应清除密钥")
	}
	if e.audits(m.ID, account.ActionTOTPDisable) != 1 {
		t.Fatalf("解绑二次验证应写入审计日志")
	}
	// 解绑后其它会话被吊销，当前会话保留
	c.get("/auth/session").fail(http.StatusUnauthorized, 0)
	c2.get("/auth/session").ok()
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).ok()
}

func TestCSRFRequired(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.as(m)
	token := c.csrf

	c.csrf = ""
	c.post("/developer/domains", map[string]any{"domain": "shop.example.com"}).fail(http.StatusForbidden, 0)
	c.post("/auth/logout", nil).fail(http.StatusForbidden, 0)
	c.csrf = "forged-token"
	c.put("/account/profile", map[string]any{"qq": "10001"}).fail(http.StatusForbidden, 0)
	// GET 不需要 CSRF 令牌
	c.get("/developer/domains").ok()
	if len(c.get("/developer/domains").ok().list("items")) != 0 {
		t.Fatalf("缺少 CSRF 令牌的写请求不应生效")
	}
	c.csrf = token
	c.post("/developer/domains", map[string]any{"domain": "shop.example.com"}).ok()
}

func TestBannedMerchant(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.as(m)
	c.get("/overview").ok()

	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"status": model.MerchantBanned}); err != nil {
		t.Fatal(err)
	}
	// 已登录的会话立即失效（不依赖会话快照）
	c.get("/overview").fail(http.StatusUnauthorized, 0)
	c.get("/auth/session").fail(http.StatusUnauthorized, 0)
	// 停用的账号不能登录
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).fail(http.StatusForbidden, 0)
	// 密码错误时不暴露账号已停用
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": "wrong-password"}).fail(http.StatusUnauthorized, 0)
}

func TestResetPassword(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	old := e.as(m)
	c := e.client()
	const newPassword = "Another-Passw0rd"

	// 未注册的邮箱：响应与正常情况一致，但不发信
	r0 := c.post("/auth/send-code", map[string]any{"email": "ghost@example.com", "scene": "reset"}).ok()
	r1 := c.post("/auth/send-code", map[string]any{"email": *m.Email, "scene": "reset"}).ok()
	if string(r0.Raw) != string(r1.Raw) {
		t.Fatalf("找回密码发码的响应不应区分邮箱是否注册：%s / %s", r0.Raw, r1.Raw)
	}
	e.a.Account.Wait()
	if _, ok := e.mail.LastTo("ghost@example.com"); ok {
		t.Fatalf("未注册的邮箱不应收到邮件")
	}
	code := e.mail.LastCode(*m.Email)
	if len(code) != 8 {
		t.Fatalf("应向已注册邮箱发送 8 位验证码：%q", code)
	}

	reset := func(email, code, pw string) *resp {
		return c.post("/auth/reset-password", map[string]any{"email": email, "email_code": code, "password": pw})
	}
	// 未注册邮箱与验证码错误返回同样的错误
	g := reset("ghost@example.com", "12345678", newPassword).fail(http.StatusUnprocessableEntity, account.CodeBadCode)
	wrong := fmt.Sprintf("%08d", (mustAtoi(t, code)+1)%100000000)
	w := reset(*m.Email, wrong, newPassword).fail(http.StatusUnprocessableEntity, account.CodeBadCode)
	if g.Msg != w.Msg {
		t.Fatalf("错误提示应一致：%q / %q", g.Msg, w.Msg)
	}
	reset(*m.Email, code, "short").fail(http.StatusBadRequest, 0)
	// 注册场景的验证码不能用于找回密码（场景绑定），这里直接验证正确流程
	// 成功的响应列出重设密码后仍然有效的其它登录方式（这里没有）
	if rr := reset(*m.Email, code, newPassword).ok(); len(rr.list("bindings")) != 0 || rr.boolean("key_login") || rr.boolean("reclaimed") {
		t.Fatalf("重置密码的响应不正确：%s", rr.Raw)
	}
	reset(*m.Email, code, newPassword).fail(http.StatusUnprocessableEntity, account.CodeBadCode)

	// 旧会话全部失效；旧密码不可用，新密码可用
	old.get("/auth/session").fail(http.StatusUnauthorized, 0)
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).fail(http.StatusUnauthorized, 0)
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": newPassword}).ok()
	if e.audits(m.ID, account.ActionPasswordReset) != 1 {
		t.Fatalf("重置密码应写入审计日志")
	}
}

func TestResetPasswordUnlocksLogin(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.client()
	failLogins(t, c, map[string]any{"account": *m.Email, "password": "wrong-password"}, 5)
	c.post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).fail(http.StatusTooManyRequests, 0)
	c.post("/auth/send-code", map[string]any{"email": *m.Email, "scene": "reset"}).ok()
	e.a.Account.Wait()
	const newPassword = "Another-Passw0rd"
	c.post("/auth/reset-password", map[string]any{"email": *m.Email, "email_code": e.mail.LastCode(*m.Email), "password": newPassword}).ok()
	c.post("/auth/login", map[string]any{"account": *m.Email, "password": newPassword}).ok()
}
