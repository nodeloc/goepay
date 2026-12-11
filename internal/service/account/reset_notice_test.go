package account_test

import (
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/store"
)

// 回归（安全审查 L9）：重置密码不会解除第三方登录绑定、也不会更换接口密钥，通知邮件里要列出来提醒本人核对。
func TestPasswordResetMailListsBindings(t *testing.T) {
	e := setup(t)
	m := e.merchantWithPassword()
	if err := store.IdentityInsert(e.ctx, e.a.Pool, &model.MerchantIdentity{MerchantID: m.ID, Provider: model.IdentityWechat,
		AppID: "wx-app", OpenID: "o-attacker", Nickname: "<b>某人</b>"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"key_login": true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: *m.Email, Scene: account.SceneReset, IP: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	e.a.Account.Wait()
	code := e.mail.LastCode(*m.Email)
	if err := e.a.Account.ResetPassword(e.ctx, account.ResetPasswordInput{Email: *m.Email, EmailCode: code, Password: "New-Passw0rd-9", IP: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	e.a.Account.Wait()
	msg, ok := e.mail.LastTo(*m.Email)
	if !ok || !strings.Contains(msg.Subject, "密码已重置") {
		t.Fatalf("未收到密码已重置通知：%+v", msg)
	}
	for _, body := range []string{msg.HTML, msg.Text} {
		if !strings.Contains(body, "微信") || !strings.Contains(body, "密钥登录") || !strings.Contains(body, "接口密钥") {
			t.Fatalf("通知应列出第三方绑定与接口密钥提醒：%s", body)
		}
	}
	if strings.Contains(msg.HTML, "<b>某人</b>") {
		t.Fatal("HTML 邮件应转义第三方昵称")
	}
}
