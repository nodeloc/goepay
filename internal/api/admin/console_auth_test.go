package admin_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	apmock "github.com/nodeloc/goepay/internal/applyment/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/testutil"
)

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// 回归（控制台审查 5）：改密接口的原密码与其它二次验证共用锁定与审计。修复前可以凭一个会话无限次猜原密码，且不留痕迹。
func TestChangePasswordLockoutAndTOTP(t *testing.T) {
	e := setup(t)
	c, a := e.super()
	const next = "Brand-New-Passw0rd"
	for i := 0; i < 4; i++ {
		c.post("/profile/password", map[string]any{"old_password": "wrong-password", "new_password": next}).fail(http.StatusUnprocessableEntity, model.CodeReauthFailed)
	}
	c.post("/profile/password", map[string]any{"old_password": "wrong-password", "new_password": next}).fail(http.StatusTooManyRequests, model.CodeLoginLocked)
	c.post("/profile/password", map[string]any{"old_password": testPassword, "new_password": next}).fail(http.StatusTooManyRequests, model.CodeLoginLocked)
	if n := len(e.audits(a.ID, "admin.reauth.fail")); n != 5 {
		t.Fatalf("每次输错都应写审计：%d", n)
	}

	// 开启了二次验证：还要动态码
	c, a = e.super()
	secret := c.post("/profile/totp/setup", map[string]any{"password": testPassword}).ok().str("secret")
	now := time.Now()
	code := func(offset time.Duration) string {
		v, err := auth.TOTPCode(secret, now.Add(offset))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	c.post("/profile/totp/enable", map[string]any{"code": code(-30 * time.Second)}).ok()
	r := c.post("/profile/password", map[string]any{"old_password": testPassword, "new_password": next})
	r.fail(http.StatusUnprocessableEntity, model.CodeReauthFailed)
	if !r.boolean("totp_required") {
		t.Fatalf("应提示需要动态码：%s", r.Raw)
	}
	bad := []byte(code(0))
	bad[0] = '0' + (bad[0]-'0'+1)%10
	c.post("/profile/password", map[string]any{"old_password": testPassword, "new_password": next, "totp_code": string(bad)}).fail(http.StatusUnprocessableEntity, model.CodeReauthFailed)
	if logs := e.audits(a.ID, "admin.reauth.fail"); len(logs) != 1 || !strings.Contains(string(logs[0].Detail), "bad_totp") {
		t.Fatalf("动态码错误应写审计：%+v", logs)
	}
	c.post("/profile/password", map[string]any{"old_password": testPassword, "new_password": next, "totp_code": code(0)}).ok()
}

// 回归（控制台审查 1、2、3）：保存并提交要二次验证；只读管理员看不到签约链接；已用于进件的通道不能改成平台代收。
func TestApplymentReauthLinksAndChannelMode(t *testing.T) {
	registerApplyMock()
	e := setup(t)
	c, _ := e.super()
	viewer := e.as(e.newAdmin(model.PermApplymentView))
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Mode = model.ChannelModeDirect })
	acID := int64(c.post("/apply-channels", map[string]any{"plugin": "mock", "channel_id": ch.ID, "name": "测试进件", "price": "0",
		"status": model.ApplyChannelOn, "config": map[string]string{"notify_token": applyToken}}).ok().num("apply_channel.id"))
	up := c.applyUpload(acID, m.ID, []byte{0xFF, 0xD8, 0xFF, 0xE0, 'a', 'd', 'm', 'i', 'n'}).ok()
	body := map[string]any{"apply_channel_id": acID, "merchant_id": m.ID, "mch_type": apmock.TypePersonal, "info": map[string]any{
		"mch_name": "示例小店", "id_card_name": "李四", "id_card_number": "110101199001011234",
		"id_card_period": map[string]any{"begin": "2019-01-01", "end": "长期"}, "id_card_copy": up.str("id"),
		"scenes": []string{"store"}, "category": "food", "account_type": "personal",
		"account_bank":   map[string]any{"value": "1001", "label": "示例银行"},
		"bank_region":    map[string]any{"codes": []string{"110000", "110000"}, "names": []string{"北京市", "北京市"}},
		"account_number": "6225880000000000",
	}}

	e.dropGrace()
	draft := c.post("/applyments", body).ok() // 只存草稿不需要密码
	aid := id(int64(draft.num("applyment.id")))
	body["submit"] = true
	if r := c.post("/applyments", body); r.Code != model.CodeReauthRequired || !r.boolean("reauth") {
		t.Fatalf("保存并提交应要求二次验证：%s", r.Raw)
	}
	if n := c.get("/applyments").ok().num("total"); n != 1 {
		t.Fatalf("没有通过二次验证时不应保存：%v", n)
	}
	put := map[string]any{"info": body["info"], "submit": true}
	if r := c.put("/applyments/"+aid, put); r.Code != model.CodeReauthRequired {
		t.Fatalf("修改并提交应要求二次验证：%s", r.Raw)
	}
	c.sudo().put("/applyments/"+aid, put).ok()

	if r := c.post("/applyments/"+aid+"/query", nil).ok(); r.str("applyment.sign_url") == "" || len(r.list("operations")) == 0 {
		t.Fatalf("有操作权限时应看到签约链接：%s", r.Raw)
	}
	for _, path := range []string{"/applyments/" + aid, "/applyments"} {
		viewer.get(path).ok().lacks("sign.example.com")
	}

	// 通道的资金模式
	if r := c.sudo().put("/channels/"+id(ch.ID), map[string]any{"mode": model.ChannelModePlatform}); r.Status != http.StatusUnprocessableEntity {
		t.Fatalf("已用于进件的通道不能改为平台代收：HTTP %d %s", r.Status, r.Raw)
	}
	free := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Mode = model.ChannelModeDirect })
	if r := c.sudo().put("/channels/"+id(free.ID), map[string]any{"mode": model.ChannelModePlatform}); r.Status != http.StatusOK {
		t.Fatalf("未用于进件的通道可以改：HTTP %d %s", r.Status, r.Raw)
	}
}
