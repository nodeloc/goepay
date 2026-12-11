package account_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

func (e *env) withSMS() *account.MemorySMS {
	e.t.Helper()
	m := account.NewMemorySMS()
	e.a.Account.SetSMS(m)
	return m
}

// smsCode 发送短信验证码并取回明文（内存发送器里）。
func (e *env) smsCode(sms *account.MemorySMS, phone, scene string, merchantID int64) string {
	e.t.Helper()
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: phone, Scene: scene, IP: "192.0.2.20", MerchantID: merchantID}); err != nil {
		e.t.Fatalf("发送短信验证码失败：%v", err)
	}
	e.a.Account.Wait()
	msg, ok := sms.LastTo(phone)
	if !ok || msg.Scene != scene {
		e.t.Fatalf("没有收到 %s 场景的短信：%+v", scene, msg)
	}
	return msg.Code
}

func wantBiz(t *testing.T, err error, status, code int) {
	t.Helper()
	be, ok := model.AsBizError(err)
	if !ok || be.HTTPStatus != status || (code != 0 && be.Code != code) {
		t.Fatalf("期望业务错误 %d/%d，得到 %v", status, code, err)
	}
}

// 手机号注册 → 手机号已验证 → 短信登录；验证码一次性。
func TestPhoneRegisterAndSMSLogin(t *testing.T) {
	e := setup(t)
	sms := e.withSMS()
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyRegMode: sysconf.RegModeBoth, sysconf.KeySMSLoginOpen: "1"})
	const phone = "13800000001"

	cfg := e.a.Account.PublicConfig(e.ctx)
	if cfg.RegMode != "both" || !cfg.SMSReady || !cfg.SMSLoginOpen {
		t.Fatalf("公开配置不符：%+v", cfg)
	}

	// 手机号注册必须带短信验证码
	_, err := e.a.Account.Register(e.ctx, account.RegisterInput{Phone: phone, Password: testPassword, IP: "192.0.2.20"})
	wantBiz(t, err, 422, account.CodeBadCode)

	code := e.smsCode(sms, phone, account.SceneRegister, 0)
	m, err := e.a.Account.Register(e.ctx, account.RegisterInput{Phone: phone, SMSCode: code, Password: testPassword, IP: "192.0.2.20"})
	if err != nil {
		t.Fatalf("手机号注册失败：%v", err)
	}
	if m.Phone == nil || *m.Phone != phone || m.Email != nil {
		t.Fatalf("新商户的账号字段不符：%+v", m)
	}
	if !e.a.Account.PhoneVerified(e.ctx, m) {
		t.Fatal("手机号注册后应当是已验证状态")
	}
	// 同一个验证码不能再用；同一手机号不能重复注册
	e.mr.FastForward(61 * time.Second)
	code2 := e.smsCode(sms, phone, account.SceneRegister, 0)
	_, err = e.a.Account.Register(e.ctx, account.RegisterInput{Phone: phone, SMSCode: code, Password: testPassword})
	if code != code2 {
		wantBiz(t, err, 422, account.CodeBadCode)
	}
	_, err = e.a.Account.Register(e.ctx, account.RegisterInput{Phone: phone, SMSCode: code2, Password: testPassword})
	if code != code2 {
		wantBiz(t, err, 409, 0)
	}

	// 密码登录仍可用（手机号作为账号）
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: phone, Password: testPassword, IP: "192.0.2.20"}); err != nil {
		t.Fatalf("手机号 + 密码登录失败：%v", err)
	}

	// 短信登录
	lc := e.smsCode(sms, phone, account.SceneLogin, 0)
	_, err = e.a.Account.Login(e.ctx, account.LoginInput{Phone: phone, SMSCode: "000000", IP: "192.0.2.20"})
	if lc != "000000" {
		wantBiz(t, err, 422, account.CodeBadCode)
	}
	res, err := e.a.Account.Login(e.ctx, account.LoginInput{Phone: phone, SMSCode: lc, IP: "192.0.2.20", UA: "test"})
	if err != nil || res.Token == "" || res.Merchant.ID != m.ID {
		t.Fatalf("短信登录失败：%v", err)
	}
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Phone: phone, SMSCode: lc, IP: "192.0.2.20"}); err == nil {
		t.Fatal("短信验证码被重复使用")
	}
	at := int16(model.ActorMerchant)
	logs, _, err := store.AuditList(e.ctx, e.a.Pool, store.AuditFilter{ActorType: &at, ActorID: m.ID, Action: auth.ActionLogin}, store.Page{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, l := range logs {
		if strings.Contains(string(l.Detail), `"sms"`) {
			found = true
		}
	}
	if !found {
		t.Fatalf("登录日志里没有记录 sms 方式：%+v", logs)
	}
}

// 未注册 / 未验证的手机号：登录与找回密码的验证码请求表现一致（成功、消耗配额），但不发短信。
func TestSMSCodeNoEnumeration(t *testing.T) {
	e := setup(t)
	sms := e.withSMS()
	e.conf(map[string]string{sysconf.KeySMSLoginOpen: "1"})

	// 未经短信验证写入的手机号（导入的旧数据、管理员在后台填写）：未验证
	m := e.merchantWithPassword()
	unverified := "13800000002"
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"phone": unverified}); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct{ phone, scene string }{
		{"13800000003", account.SceneLogin}, {"13800000003", account.SceneReset},
		{unverified, account.SceneLogin}, {unverified, account.SceneReset},
	} {
		ttl, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: tc.phone, Scene: tc.scene, IP: "192.0.2.21"})
		if err != nil || ttl != 300 {
			t.Fatalf("用例 %d：期望照常返回成功，得到 %d %v", i, ttl, err)
		}
	}
	e.a.Account.Wait()
	if sms.Count() != 0 {
		t.Fatalf("不应向未注册 / 未验证的号码发短信，实际发了 %d 条", sms.Count())
	}
	if sms.Reserved() != 4 {
		t.Fatalf("配额应照常消耗 4 次，实际 %d", sms.Reserved())
	}
	// 这些号码无法用短信登录 / 找回
	_, err := e.a.Account.Login(e.ctx, account.LoginInput{Phone: unverified, SMSCode: "123456", IP: "192.0.2.21"})
	wantBiz(t, err, 422, account.CodeBadCode)
	err = e.a.Account.ResetPassword(e.ctx, account.ResetPasswordInput{Phone: unverified, SMSCode: "123456", Password: "New-" + testPassword})
	wantBiz(t, err, 422, account.CodeBadCode)

	// 未开放短信登录时直接拒绝
	e.conf(map[string]string{sysconf.KeySMSLoginOpen: "0"})
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: "13800000004", Scene: account.SceneLogin, IP: "192.0.2.22"})
	wantBiz(t, err, 422, 0)
	_, err = e.a.Account.Login(e.ctx, account.LoginInput{Phone: unverified, SMSCode: "123456"})
	wantBiz(t, err, 403, 0)
}

// 绑定手机号（密码 + 短信验证码）→ 短信找回密码；开启 TOTP 的账号短信登录后仍需动态码（登录票据）。
func TestChangePhoneResetAndTOTPTicket(t *testing.T) {
	e := setup(t)
	sms := e.withSMS()
	e.conf(map[string]string{sysconf.KeySMSLoginOpen: "1"})
	m := e.merchantWithPassword()
	const phone = "13800000005"

	code := e.smsCode(sms, phone, account.SceneBind, m.ID)
	err := e.a.Account.ChangePhone(e.ctx, m.ID, account.ChangePhoneInput{Phone: phone, SMSCode: code, Password: "wrong-password", IP: "192.0.2.23"})
	wantBiz(t, err, 422, account.CodeBadPassword)
	if err := e.a.Account.ChangePhone(e.ctx, m.ID, account.ChangePhoneInput{Phone: phone, SMSCode: code, Password: testPassword, IP: "192.0.2.23"}); err != nil {
		t.Fatalf("绑定手机号失败：%v", err)
	}
	got, _ := e.a.Account.Merchant(e.ctx, m.ID)
	if got.Phone == nil || *got.Phone != phone || !e.a.Account.PhoneVerified(e.ctx, got) {
		t.Fatalf("手机号未写入或未验证：%+v", got.Phone)
	}
	// 已验证的同一号码不再发验证码
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: phone, Scene: account.SceneBind, MerchantID: m.ID})
	wantBiz(t, err, 400, 0)
	// 另一个商户不能再绑定这个号码
	other := e.merchantWithPassword()
	e.mr.FastForward(61 * time.Second)
	oc := e.smsCode(sms, phone, account.SceneBind, other.ID)
	err = e.a.Account.ChangePhone(e.ctx, other.ID, account.ChangePhoneInput{Phone: phone, SMSCode: oc, Password: testPassword})
	wantBiz(t, err, 409, 0)

	// 短信找回密码
	rc := e.smsCode(sms, phone, account.SceneReset, 0)
	newPw := "New-" + testPassword
	if err := e.a.Account.ResetPassword(e.ctx, account.ResetPasswordInput{Phone: phone, SMSCode: rc, Password: newPw, IP: "192.0.2.23"}); err != nil {
		t.Fatalf("短信找回密码失败：%v", err)
	}
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: phone, Password: newPw, IP: "192.0.2.23"}); err != nil {
		t.Fatalf("新密码登录失败：%v", err)
	}

	// 开启 TOTP
	secretB32, _, err := auth.TOTPGenerate("GoePay", "t")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := e.a.Secret.Seal(secretB32)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"totp_secret": sealed, "totp_enabled": true}); err != nil {
		t.Fatal(err)
	}
	lc := e.smsCode(sms, phone, account.SceneLogin, 0)
	_, err = e.a.Account.Login(e.ctx, account.LoginInput{Phone: phone, SMSCode: lc, IP: "192.0.2.23"})
	wantBiz(t, err, 401, model.CodeNeedTOTP)
	ticket := account.LoginTicketOf(err)
	if len(ticket) != 64 {
		t.Fatalf("应当签发登录票据，得到 %q（%v）", ticket, err)
	}
	// 只带票据不带动态码：继续提示；错误动态码：票据仍可用
	_, err = e.a.Account.Login(e.ctx, account.LoginInput{LoginTicket: ticket, IP: "192.0.2.23"})
	wantBiz(t, err, 401, model.CodeNeedTOTP)
	good, _ := auth.TOTPCode(secretB32, time.Now())
	bad := "000000"
	if good == bad {
		bad = "000001"
	}
	_, err = e.a.Account.Login(e.ctx, account.LoginInput{LoginTicket: ticket, TOTPCode: bad, IP: "192.0.2.23"})
	wantBiz(t, err, 401, model.CodeNeedTOTP)
	if account.LoginTicketOf(err) != ticket {
		t.Fatal("动态码错误后应当继续返回同一张票据")
	}
	res, err := e.a.Account.Login(e.ctx, account.LoginInput{LoginTicket: ticket, TOTPCode: good, IP: "192.0.2.23"})
	if err != nil || res.Merchant.ID != m.ID {
		t.Fatalf("票据 + 动态码登录失败：%v", err)
	}
	// 票据一次性
	_, err = e.a.Account.Login(e.ctx, account.LoginInput{LoginTicket: ticket, TOTPCode: good, IP: "192.0.2.23"})
	wantBiz(t, err, 401, 0)
	if account.LoginTicketOf(err) != "" {
		t.Fatal("已使用的票据不应再被认可")
	}
	// 伪造票据
	_, err = e.a.Account.Login(e.ctx, account.LoginInput{LoginTicket: "deadbeef", TOTPCode: good})
	wantBiz(t, err, 401, 0)
}

// 频控与失败处理：冷却、注册方式限制、日上限、发送失败后可立即重试。
func TestPhoneCodeLimits(t *testing.T) {
	e := setup(t)
	sms := e.withSMS()
	e.conf(map[string]string{sysconf.KeyRegOpen: "1"})
	const phone = "13800000006"

	// 默认仅邮箱注册
	_, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: phone, Scene: account.SceneRegister, IP: "192.0.2.24"})
	wantBiz(t, err, 422, 0)
	_, err = e.a.Account.Register(e.ctx, account.RegisterInput{Phone: phone, SMSCode: "123456", Password: testPassword})
	wantBiz(t, err, 422, 0)

	e.conf(map[string]string{sysconf.KeyRegMode: sysconf.RegModePhone})
	// 仅手机号注册时邮箱注册被拒绝
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: "a@example.com", Scene: account.SceneRegister, IP: "192.0.2.24"})
	wantBiz(t, err, 422, 0)
	_, err = e.a.Account.Register(e.ctx, account.RegisterInput{Email: "a@example.com", Password: testPassword})
	wantBiz(t, err, 422, 0)

	// 格式不对 / 同时填写邮箱与手机号
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: "12345", Scene: account.SceneRegister})
	wantBiz(t, err, 400, 0)
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: phone, Email: "a@example.com", Scene: account.SceneRegister})
	wantBiz(t, err, 400, 0)

	// 发送失败：返回 502，冷却解除，可以立即重试
	sms.FailWith(errors.New("upstream down"))
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: phone, Scene: account.SceneRegister, IP: "192.0.2.24"})
	wantBiz(t, err, 502, 0)
	sms.FailWith(nil)
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: phone, Scene: account.SceneRegister, IP: "192.0.2.24"}); err != nil {
		t.Fatalf("发送失败后应可立即重试：%v", err)
	}
	// 冷却
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: phone, Scene: account.SceneRegister, IP: "192.0.2.24"})
	wantBiz(t, err, 429, 0)
	// 日上限（由短信服务判定）
	e.mr.FastForward(61 * time.Second)
	sms.LimitWith(model.TooMany("该手机号今日获取验证码次数已达上限，请明天再试"))
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: phone, Scene: account.SceneRegister, IP: "192.0.2.24"})
	wantBiz(t, err, 429, 0)
	sms.LimitWith(nil)

	// 每小时上限：同一号码 5 次（此前已计 4 次：失败 1、成功 1、冷却拒绝 1、日上限拒绝 1）
	e.mr.FastForward(61 * time.Second)
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: phone, Scene: account.SceneRegister, IP: "192.0.2.24"}); err != nil {
		t.Fatalf("第 5 次应当成功：%v", err)
	}
	e.mr.FastForward(61 * time.Second)
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: phone, Scene: account.SceneRegister, IP: "192.0.2.24"})
	wantBiz(t, err, 429, 0)

	// 未注入短信服务：503
	e.a.Account.SetSMS(nil)
	_, err = e.a.Account.SendCode(e.ctx, account.SendCodeInput{Phone: "13800000007", Scene: account.SceneRegister, IP: "192.0.2.25"})
	wantBiz(t, err, 503, 0)
}
