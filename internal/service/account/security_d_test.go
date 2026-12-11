package account_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// resetCode 发送找回密码验证码并取回明文。
func (e *env) resetCode(email, ip string) string {
	e.t.Helper()
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: email, Scene: account.SceneReset, IP: ip}); err != nil {
		e.t.Fatalf("发送找回密码验证码失败：%v", err)
	}
	e.a.Account.Wait()
	code := e.mail.LastCode(email)
	if code == "" {
		e.t.Fatal("未收到验证码邮件")
	}
	return code
}

// wrongCode 返回一个与 code 位数相同但一定不相等的验证码。
func wrongCode(code string) string {
	b := []byte(code)
	b[0] = '0' + (b[0]-'0'+1)%10
	return string(b)
}

// 回归（安全审查 D2）：找回密码的邮箱验证码是 8 位；校验失败跨验证码累计，24 小时内错 10 次后该邮箱的找回密码
// 暂停 24 小时（不能校验、不再发码），并给账号主人发提醒邮件。修复前每个验证码可错 5 次、每小时可发 5 个，
// 6 位验证码一天能猜 600 次。
func TestResetCodeLockAcrossCodes(t *testing.T) {
	e := setup(t)
	m := e.merchantWithPassword()
	email := *m.Email
	reset := func(code, ip string) error {
		return e.a.Account.ResetPassword(e.ctx, account.ResetPasswordInput{Email: email, EmailCode: code, Password: "New-Passw0rd-1", IP: ip})
	}

	code := e.resetCode(email, "192.0.2.10")
	if len(code) != 8 {
		t.Fatalf("找回密码的验证码应为 8 位：%q", code)
	}
	bad := wrongCode(code)
	for i := 0; i < 5; i++ {
		wantBiz(t, reset(bad, fmt.Sprintf("198.51.100.%d", i+1)), 422, account.CodeBadCode)
	}
	// 没填验证码不算一次猜测
	wantBiz(t, reset("", "198.51.100.9"), 422, account.CodeBadCode)

	e.mr.FastForward(61 * time.Second) // 过冷却时间，换一个新验证码：单码的次数清零，但累计失败次数保留
	code2 := e.resetCode(email, "192.0.2.10")
	bad2 := wrongCode(code2)
	for i := 0; i < 4; i++ {
		wantBiz(t, reset(bad2, fmt.Sprintf("198.51.100.%d", i+11)), 422, account.CodeBadCode)
	}
	e.mail.Reset()
	wantBiz(t, reset(bad2, "198.51.100.20"), 429, 0) // 第 10 次：暂停
	wantBiz(t, reset(code2, "192.0.2.10"), 429, 0)   // 暂停期间正确的验证码也不行
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: email, Scene: account.SceneReset, IP: "192.0.2.10"}); err == nil {
		t.Fatal("暂停期间不应再发码")
	} else {
		wantBiz(t, err, 429, 0)
	}
	e.a.Account.Wait()
	msg, ok := e.mail.LastTo(email)
	if !ok || !strings.Contains(msg.Subject, "找回密码已暂停") || !strings.Contains(msg.Text, "没有被修改") {
		t.Fatalf("应给账号主人发提醒邮件：%+v", msg)
	}
	if e.mail.Count() != 1 {
		t.Fatalf("提醒邮件只发一次：%d", e.mail.Count())
	}
	// 密码没有被改动
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: email, Password: testPassword, IP: "192.0.2.10"}); err != nil {
		t.Fatalf("原密码应仍然有效：%v", err)
	}
	// 其它场景不受影响；24 小时后恢复
	e.mr.FastForward(24*time.Hour + time.Minute)
	code3 := e.resetCode(email, "192.0.2.10")
	if err := reset(code3, "192.0.2.10"); err != nil {
		t.Fatalf("暂停结束后应能找回密码：%v", err)
	}
}

// 回归（安全审查 D2）：邮箱没有注册过时，校验失败同样计数、同样暂停——不能据此判断邮箱是否注册过。
func TestResetCodeLockNoEnumeration(t *testing.T) {
	e := setup(t)
	const email = "nobody@example.com"
	var err error
	for i := 0; i < 10; i++ {
		err = e.a.Account.ResetPassword(e.ctx, account.ResetPasswordInput{Email: email, EmailCode: "12345678", Password: "New-Passw0rd-1", IP: fmt.Sprintf("198.51.100.%d", i+1)})
		if i < 9 {
			wantBiz(t, err, 422, account.CodeBadCode)
		}
	}
	wantBiz(t, err, 429, 0)
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: email, Scene: account.SceneReset, IP: "192.0.2.10"})
	wantBiz(t, err, 429, 0)
	e.a.Account.Wait()
	if e.mail.Count() != 0 {
		t.Fatalf("未注册的邮箱不应收到任何邮件：%d", e.mail.Count())
	}
}

// 回归（安全审查 D2）：猜找回密码的验证码与猜密码是一回事，失败要计入登录限速：同一来源连续猜错后，
// 这个来源在该账号上的登录也被锁定。
func TestResetCodeFailuresFeedLoginThrottle(t *testing.T) {
	e := setup(t)
	m := e.merchantWithPassword()
	const attacker = "203.0.113.77"
	code := e.resetCode(*m.Email, "192.0.2.10")
	for i := 0; i < 5; i++ {
		err := e.a.Account.ResetPassword(e.ctx, account.ResetPasswordInput{Email: *m.Email, EmailCode: wrongCode(code), Password: "New-Passw0rd-1", IP: attacker})
		wantBiz(t, err, 422, account.CodeBadCode)
	}
	err := e.a.Auth.Check(e.ctx, auth.LoginSubject(auth.KindMerchant, *m.Email), attacker)
	if be, ok := model.AsBizError(err); !ok || be.Code != model.CodeLoginLocked {
		t.Fatalf("猜错验证码的来源应被登录限速锁定：%v", err)
	}
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: testPassword, IP: attacker}); err == nil {
		t.Fatal("被锁定的来源不应能登录")
	}
	// 账号主人从别的来源不受影响
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: testPassword, IP: "192.0.2.10"}); err != nil {
		t.Fatalf("账号主人应能登录：%v", err)
	}
}

// 回归（安全审查 D2）：按来源限制发码次数时 IPv6 按 /64 聚合。修复前按完整地址计数，
// 一个 /64 里有 2^64 个地址，等于不限。
func TestSendCodeIPv6Prefix(t *testing.T) {
	e := setup(t)
	send := func(i int, ip string) error {
		_, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: fmt.Sprintf("v6-%d@example.com", i), Scene: account.SceneReset, IP: ip})
		return err
	}
	for i := 0; i < 20; i++ {
		if err := send(i, fmt.Sprintf("2001:db8:1:2::%x", i+1)); err != nil {
			t.Fatalf("第 %d 次发码应成功：%v", i+1, err)
		}
	}
	wantBiz(t, send(100, "2001:db8:1:2:ffff::1"), 429, 0)
	if err := send(101, "2001:db8:1:3::1"); err != nil {
		t.Fatalf("另一个 /64 不应受影响：%v", err)
	}
}

// 回归（安全审查 D3）：邮箱注册没有经过验证码时，账号标记为「邮箱未验证」：验证之前不能开启密钥登录、
// 不能绑定手机号 / 第三方账号；用发往该邮箱的验证码补做验证后解除。
func TestUnverifiedEmailCannotAddLoginMethods(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyRegEmailVerify: "0", sysconf.KeyKeyLoginOpen: "1"})
	const email = "squat@example.com"
	m, err := e.a.Account.Register(e.ctx, account.RegisterInput{Email: email, Password: testPassword, IP: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := store.MerchantGet(e.ctx, e.a.Pool, m.ID); !got.EmailUnverified {
		t.Fatal("未经验证码注册的邮箱应标记为未验证")
	}
	_, err = e.a.Account.SetKeyLogin(e.ctx, m.ID, true, testPassword, "192.0.2.10")
	wantBiz(t, err, 422, account.CodeEmailUnverified)
	wantBiz(t, e.a.Account.RequireVerifiedEmail(e.ctx, m.ID), 422, account.CodeEmailUnverified)
	e.withSMS()
	err = e.a.Account.ChangePhone(e.ctx, m.ID, account.ChangePhoneInput{Phone: "13800138000", SMSCode: "123456", Password: testPassword, IP: "192.0.2.10"})
	wantBiz(t, err, 422, account.CodeEmailUnverified)

	// 补做验证：给当前邮箱发 bind 验证码
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: email, Scene: account.SceneBind, MerchantID: m.ID, IP: "192.0.2.10"}); err != nil {
		t.Fatalf("未验证的邮箱应能给自己发验证码：%v", err)
	}
	code := e.mail.LastCode(email)
	if len(code) != 6 {
		t.Fatalf("绑定场景的验证码应为 6 位：%q", code)
	}
	if err := e.a.Account.ChangeEmail(e.ctx, m.ID, account.ChangeEmailInput{Email: email, EmailCode: code, Password: testPassword, IP: "192.0.2.10"}); err != nil {
		t.Fatalf("补做邮箱验证失败：%v", err)
	}
	if got, _ := store.MerchantGet(e.ctx, e.a.Pool, m.ID); got.EmailUnverified {
		t.Fatal("验证后应清除未验证标记")
	}
	if _, err := e.a.Account.SetKeyLogin(e.ctx, m.ID, true, testPassword, "192.0.2.10"); err != nil {
		t.Fatalf("验证邮箱后应能开启密钥登录：%v", err)
	}
	// 已验证的邮箱不能再「换成」自己
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: email, Scene: account.SceneBind, MerchantID: m.ID, IP: "192.0.2.10"})
	wantBiz(t, err, 400, 0)

	// 经过验证码注册的账号直接是已验证
	e.conf(map[string]string{sysconf.KeyRegEmailVerify: "1"})
	const email2 = "verified@example.com"
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: email2, Scene: account.SceneRegister, IP: "192.0.2.11"}); err != nil {
		t.Fatal(err)
	}
	m2, err := e.a.Account.Register(e.ctx, account.RegisterInput{Email: email2, EmailCode: e.mail.LastCode(email2), Password: testPassword, IP: "192.0.2.11"})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := store.MerchantGet(e.ctx, e.a.Pool, m2.ID); got.EmailUnverified {
		t.Fatal("经过验证码注册的邮箱应为已验证")
	}
}

// 回归（安全审查 D3）：别人用受害者的邮箱抢注（未验证）并留下了登录方式。受害者第一次用邮箱验证码找回密码时
// 收回账号：第三方绑定、手机号、二次验证、密钥登录全部清除，接口密钥更换；之后的找回密码不再清除。
func TestResetReclaimsUnverifiedAccount(t *testing.T) {
	e := setup(t)
	m := e.merchantWithPassword()
	email := *m.Email
	phone := "13800138001"
	// 直接写库模拟抢注者留下的状态（现在的接口已不允许未验证邮箱的账号这样做）
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{
		"email_unverified": true, "key_login": true, "totp_enabled": true, "totp_secret": "sealed-secret", "phone": phone, "public_key": "PUBKEY",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.IdentityInsert(e.ctx, e.a.Pool, &model.MerchantIdentity{MerchantID: m.ID, Provider: model.IdentityWechat, AppID: "wx-app", OpenID: "o-squatter"}); err != nil {
		t.Fatal(err)
	}
	before, _ := store.MerchantGet(e.ctx, e.a.Pool, m.ID)
	code := e.resetCode(email, "192.0.2.10")
	res, err := e.a.Account.ResetPasswordResult(e.ctx, account.ResetPasswordInput{Email: email, EmailCode: code, Password: "New-Passw0rd-1", IP: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Reclaimed || res.KeyLogin || len(res.Bindings) != 0 {
		t.Fatalf("应收回账号并清除其它登录方式：%+v", res)
	}
	got, _ := store.MerchantGet(e.ctx, e.a.Pool, m.ID)
	if got.EmailUnverified || got.KeyLogin || got.TOTPEnabled || got.Phone != nil || got.PublicKey != "" || got.APIKey == before.APIKey {
		t.Fatalf("收回后账号状态不正确：%+v", got)
	}
	if ids, _ := store.IdentitiesOfMerchant(e.ctx, e.a.Pool, m.ID); len(ids) != 0 {
		t.Fatalf("第三方绑定应全部解除：%+v", ids)
	}
	e.a.Account.Wait()
	if msg, ok := e.mail.LastTo(email); !ok || !strings.Contains(msg.Text, "从未验证过") || !strings.Contains(msg.Text, "重置接口密钥") {
		t.Fatalf("通知邮件应说明已收回账号：%+v", msg)
	}
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: email, Password: testPassword, IP: "203.0.113.5"}); err == nil {
		t.Fatal("旧密码不应再能登录")
	}
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: email, Password: "New-Passw0rd-1", IP: "192.0.2.10"}); err != nil {
		t.Fatalf("新密码应能直接登录（二次验证已清除）：%v", err)
	}

	// 第二次找回密码：邮箱已验证，不再清除任何东西，但结果里列出仍然有效的登录方式
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"key_login": true}); err != nil {
		t.Fatal(err)
	}
	if err := store.IdentityInsert(e.ctx, e.a.Pool, &model.MerchantIdentity{MerchantID: m.ID, Provider: model.IdentityAlipay, AppID: "ali-app", OpenID: "u-owner", Nickname: "店主"}); err != nil {
		t.Fatal(err)
	}
	e.mr.FastForward(61 * time.Second)
	key := got.APIKey
	res, err = e.a.Account.ResetPasswordResult(e.ctx, account.ResetPasswordInput{Email: email, EmailCode: e.resetCode(email, "192.0.2.10"), Password: "New-Passw0rd-2", IP: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Reclaimed || !res.KeyLogin || len(res.Bindings) != 1 || !strings.Contains(res.Bindings[0], "支付宝") {
		t.Fatalf("已验证邮箱的找回密码只列出、不清除：%+v", res)
	}
	if got, _ := store.MerchantGet(e.ctx, e.a.Pool, m.ID); got.APIKey != key || !got.KeyLogin {
		t.Fatal("已验证邮箱的找回密码不应更换接口密钥或关闭密钥登录")
	}
}

// 回归（安全审查 D3）：管理员从未设置过「注册需要邮箱验证码」时，配置了 SMTP 即默认开启；明确设置过的以设置为准。
func TestEmailVerifyDefaultFollowsSMTP(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1"})
	if e.a.Account.PublicConfig(e.ctx).EmailVerify {
		t.Fatal("没有配置 SMTP 且未设置时应为关闭")
	}
	e.conf(map[string]string{sysconf.KeySMTPHost: "smtp.example.com", sysconf.KeySMTPPort: "465", sysconf.KeySMTPUser: "noreply@example.com",
		sysconf.KeySMTPPass: "smtp-pass", sysconf.KeySMTPFrom: "noreply@example.com"})
	if !e.a.Account.PublicConfig(e.ctx).EmailVerify {
		t.Fatal("配置了 SMTP 且未设置时应默认开启")
	}
	_, err := e.a.Account.Register(e.ctx, account.RegisterInput{Email: "noverify@example.com", Password: testPassword, IP: "192.0.2.10"})
	wantBiz(t, err, 422, account.CodeBadCode)
	e.conf(map[string]string{sysconf.KeyRegEmailVerify: "0"})
	if e.a.Account.PublicConfig(e.ctx).EmailVerify {
		t.Fatal("管理员明确关闭后应为关闭")
	}
	e.conf(map[string]string{sysconf.KeyRegEmailVerify: "1"})
	if !e.a.Account.PublicConfig(e.ctx).EmailVerify {
		t.Fatal("管理员明确开启后应为开启")
	}
}
