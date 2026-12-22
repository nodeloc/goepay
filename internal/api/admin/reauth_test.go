package admin_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// needReauth 断言响应是「需要二次验证」（403 + 业务码 1006），并返回 data 里的提示。
func (r *resp) needReauth() *resp {
	r.t.Helper()
	r.fail(http.StatusForbidden, model.CodeReauthRequired)
	if !r.boolean("reauth") {
		r.t.Fatalf("「需要二次验证」的响应应带 data.reauth=true：%s", r.Raw)
	}
	return r
}

type route struct{ method, path string }

// reauthRoutes 是宽限期模式二次验证保护的全部路由（动钱、改收款去向、改通道密钥、改系统配置、看完整收款身份）。
// 新增这类接口时请挂上 h.reauth 并加到这里。
var reauthRoutes = []route{
	// 退款、解冻
	{"POST", "/orders/2026010112000000001/refund"},
	{"POST", "/orders/2026010112000000001/unfreeze"},
	{"POST", "/orders/2026010112000000001/settle-foreign"},
	{"POST", "/refunds/R2026010112000000001/resolve"},
	// 调账
	{"POST", "/merchants/1/balance"},
	// 通道、子通道、微信账号、进件渠道（密钥与收款主体）
	{"POST", "/channels"},
	{"PUT", "/channels/1"},
	{"POST", "/channels/1/status"},
	{"POST", "/channels/1/copy"},
	{"DELETE", "/channels/1"},
	{"POST", "/channels/1/test"},
	{"PUT", "/channels/1/features"},
	{"POST", "/sub-channels"},
	{"PUT", "/sub-channels/1"},
	{"POST", "/sub-channels/1/status"},
	{"POST", "/sub-channels/1/review"},
	{"DELETE", "/sub-channels/1"},
	{"POST", "/wx-accounts"},
	{"PUT", "/wx-accounts/1"},
	{"DELETE", "/wx-accounts/1"},
	{"POST", "/apply-channels"},
	{"PUT", "/apply-channels/1"},
	{"POST", "/apply-channels/1/status"},
	{"DELETE", "/apply-channels/1"},
	// 结算与代付
	{"POST", "/settlements"},
	{"POST", "/settlements/auto-run"},
	{"POST", "/settlements/1/complete"},
	{"POST", "/settlements/1/pay"},
	{"POST", "/settle-batches/B20260101/complete"},
	{"POST", "/transfers"},
	{"POST", "/transfers/T2026010112000000001/fail"},
	// 分账
	{"POST", "/profit-share/receivers"},
	{"PUT", "/profit-share/receivers/1"},
	{"POST", "/profit-share/receivers/1/reveal"},
	{"POST", "/profit-share/orders/PS2026010112000000001/submit"},
	{"POST", "/profit-share/orders/PS2026010112000000001/return"},
	{"POST", "/profit-share/orders/PS2026010112000000001/resolve-owed"},
	// 保证金、邀请人（实名证件号的查看由处理函数自己每次校验密码，见 realnameReveal）
	{"PUT", "/deposits/1/required"},
	{"POST", "/deposits/1/refund"},
	{"POST", "/deposits/1/offset"},
	{"POST", "/deposits/1/penalty"},
	{"PUT", "/merchants/1/inviter"},
	// 商户进件：决定货款进谁的账户的操作
	{"POST", "/applyments/999999/submit"},
	{"POST", "/applyments/999999/op"},
	{"POST", "/applyments/999999/pay-status"},
	{"PUT", "/applyments/999999/merchant"},
	{"PUT", "/applyments/999999/status"},
	// 系统设置、定时任务
	{"PUT", "/settings"},
	{"DELETE", "/settings/site_name"},
	{"PUT", "/jobs/cleanup"},
	{"POST", "/jobs/cleanup/run"},
	{"POST", "/jobs/messaging_clean/run"},
}

// adminManageRoutes 是每次都要密码（及操作者动态码）的管理员账号管理路由。
var adminManageRoutes = []route{
	{"POST", "/admins"},
	{"PUT", "/admins/999999"},
	{"DELETE", "/admins/999999"},
	{"POST", "/admins/999999/reset-password"},
	{"POST", "/admins/999999/reset-totp"},
}

// 回归（安全审查 C2 / C3 / C4 / C5）：动钱、改通道、改系统配置、管理管理员账号的接口只凭登录会话不够，
// 不在宽限期内且没带本人密码时一律 403 + 1006，处理函数不会被执行。修复前这些请求直接进入处理函数。
func TestSensitiveRoutesRequireReauth(t *testing.T) {
	e := setup(t)
	c, admin := e.super()

	// 刚登录的会话在宽限期内：请求能进到处理函数（这里的对象都不存在，得到的是 4xx 而不是 1006）
	if r := c.post("/merchants/999999/balance", map[string]any{"direction": 1, "amount": "1.00", "remark": "x"}); r.Code == model.CodeReauthRequired {
		t.Fatalf("登录后的宽限期内不应要求二次验证：%s", r.Raw)
	}

	e.dropGrace()
	for _, rt := range reauthRoutes {
		r := c.do(rt.method, rt.path, nil)
		if r.Status != http.StatusForbidden || r.Code != model.CodeReauthRequired {
			t.Errorf("%s %s 不在宽限期内应返回 403 + %d，实际 HTTP %d code=%d：%s", rt.method, rt.path, model.CodeReauthRequired, r.Status, r.Code, r.Raw)
			continue
		}
		if !r.boolean("reauth") || r.boolean("every_time") || r.boolean("totp_required") || r.num("grace_seconds") != 300 {
			t.Errorf("%s %s 的提示不符：%s", rt.method, rt.path, r.Raw)
		}
	}
	// 带上本人密码就能进到处理函数；密码字段不会漏给处理函数（处理函数不认识未知字段）
	for _, rt := range reauthRoutes {
		e.dropGrace()
		if r := c.sudo().do(rt.method, rt.path, nil); r.Code == model.CodeReauthRequired || r.Code == model.CodeReauthFailed || strings.Contains(r.Msg, "admin_password") {
			t.Errorf("%s %s 带上本人密码后不应再要求二次验证：HTTP %d code=%d %s", rt.method, rt.path, r.Status, r.Code, r.Msg)
		}
	}

	// 管理员账号管理：即使刚验证过密码（宽限期内）也每次都要
	c.sudo().put("/settings", map[string]any{"values": map[string]any{sysconf.KeySiteName: "示例支付"}}).ok()
	for _, rt := range adminManageRoutes {
		r := c.do(rt.method, rt.path, nil)
		if r.Status != http.StatusForbidden || r.Code != model.CodeReauthRequired || !r.boolean("every_time") || r.num("grace_seconds") != 0 {
			t.Errorf("%s %s 应每次都要求二次验证：HTTP %d code=%d %s", rt.method, rt.path, r.Status, r.Code, r.Raw)
		}
	}
	if n, err := store.AdminCount(e.ctx, e.a.Pool, false); err != nil || n != 1 {
		t.Fatalf("被拦下的请求不应新增管理员：%d %v", n, err)
	}

	// 不涉及资金与密钥的写操作不受影响：不在宽限期内也照常执行
	e.dropGrace()
	if err := store.JobEnsure(e.ctx, e.a.Pool, "test_job", "测试任务", 60); err != nil {
		t.Fatal(err)
	}
	c.post("/jobs/test_job/run", nil).ok()
	c.post("/announcements", map[string]any{"content": "测试公告"}).ok()
	c.post("/admins/999999/kick", nil).fail(http.StatusNotFound, 0)
	_ = admin
}

// 回归（安全审查 C2）：宽限期按会话保存在服务端——验证一次后 5 分钟内同一会话免输；另一个会话、过期后、
// 密码错误都不算。
func TestReauthGraceWindow(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	admin := e.newAdmin(model.PermMerchantView, model.PermMerchantBalance)
	a, b := e.as(admin), e.as(admin) // 同一个管理员的两个会话（两台设备）
	path := "/merchants/" + id(m.ID) + "/balance"
	body := func(remark string) map[string]any {
		return map[string]any{"direction": model.DirIncome, "amount": "10.00", "remark": remark}
	}
	balance := func() string { return e.merchant(m.ID).Balance.String() }

	// 登录本身算一次验证
	a.post(path, body("登录后的宽限期内")).ok()
	e.dropGrace()

	// 不带密码：被拦下，余额不变
	a.post(path, body("没有密码")).needReauth()
	// 密码错误：422 + 1007，写审计，宽限期不会因此开启
	bad := body("密码错误")
	bad["admin_password"] = "wrong-password"
	a.post(path, bad).fail(http.StatusUnprocessableEntity, model.CodeReauthFailed)
	a.post(path, body("密码错误之后")).needReauth()
	if logs := e.audits(admin.ID, "admin.reauth.fail"); len(logs) != 1 || !strings.Contains(string(logs[0].Detail), path) {
		t.Fatalf("二次验证失败应写审计并记下接口路径：%+v", logs)
	}
	if balance() != "10.00" {
		t.Fatalf("被拦下的调账不应生效：%s", balance())
	}

	// 带上密码：执行，并开启本会话的宽限期
	a.sudo().post(path, body("带密码")).ok()
	a.post(path, body("宽限期内免输")).ok()
	if balance() != "30.00" {
		t.Fatalf("验证通过后的调账应生效：%s", balance())
	}
	// 宽限期只属于通过验证的那个会话
	b.post(path, body("另一个会话")).needReauth()

	// 5 分钟后过期
	e.mr.FastForward(4*time.Minute + 50*time.Second)
	a.post(path, body("快到期")).ok()
	e.mr.FastForward(20 * time.Second)
	a.post(path, body("已过期")).needReauth()

	// 其它需要密码的操作（如个人资料里改密码以外的二次验证）通过后同样开启宽限期；退出登录即清除
	a.sudo().post(path, body("再次验证")).ok()
	keys := func() int {
		n := 0
		for _, k := range e.mr.Keys() {
			if strings.Contains(k, "admin:reauth:") {
				n++
			}
		}
		return n
	}
	if keys() != 1 {
		t.Fatalf("应只有一个会话处于宽限期：%d", keys())
	}
	a.post("/auth/logout", nil).ok()
	if keys() != 0 {
		t.Fatal("退出登录应清除宽限期")
	}
	if balance() != "50.00" {
		t.Fatalf("余额不符：%s", balance())
	}
	e.verify(m.ID)
}

// 回归（安全审查 C2）：几条最要紧的资金路由，逐个确认「没密码不执行、带密码执行」。
func TestMoneyRoutesReauth(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyTransferOpen: "1"})
	ch := e.mockChannel(nil)
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 500_00)
	c, admin := e.super()
	e.dropGrace()

	// 平台出资的代付（merchant_id 为 0，没有任何限额）
	transfer := map[string]any{"pay_type": "alipay", "channel_id": ch.ID, "account": "payee@example.com", "name": "测试收款人", "amount": "10.00"}
	c.post("/transfers", transfer).needReauth()
	if l := c.get("/transfers").ok(); l.num("total") != 0 {
		t.Fatalf("被拦下的代付不应创建：%s", l.Raw)
	}
	r := c.sudo().post("/transfers", transfer).ok()
	if int16(r.num("transfer.status")) != model.TransferSuccess {
		t.Fatalf("带密码的代付应执行：%s", r.Raw)
	}
	if len(e.audits(admin.ID, "transfer.create")) != 1 {
		t.Fatal("代付应写审计")
	}

	// 手动结算
	e.dropGrace()
	settle := map[string]any{"merchant_id": m.ID, "amount": "100.00"}
	c.post("/settlements", settle).needReauth()
	if e.merchant(m.ID).Balance != 500_00 {
		t.Fatal("被拦下的结算不应扣款")
	}
	s := c.sudo().post("/settlements", settle).ok()
	sid := int64(s.num("settlement.id"))
	if sid == 0 {
		sid = int64(s.num("id"))
	}
	if e.merchant(m.ID).Balance >= 500_00 {
		t.Fatalf("带密码的结算应扣款：%s", s.Raw)
	}
	// 标记打款完成
	e.dropGrace()
	c.post("/settlements/"+id(sid)+"/complete", nil).needReauth()
	c.sudo().post("/settlements/"+id(sid)+"/complete", nil).ok()

	// 通道：改名这样的小改动也要（同一个接口能改密钥与接口地址）
	e.dropGrace()
	c.put("/channels/"+id(ch.ID), map[string]any{"name": "改名"}).needReauth()
	c.post("/channels/"+id(ch.ID)+"/status", map[string]any{"status": 0}).needReauth()
	c.sudo().put("/channels/"+id(ch.ID), map[string]any{"name": "改名"}).ok()
	c.del("/channels/"+id(ch.ID)).fail(http.StatusUnprocessableEntity, 0) // 宽限期内；已有代付记录不能删
}

// 回归（安全审查 C5）：管理员账号管理每次都要本人密码；操作者开启了二次验证时还要本人的动态码。
// 修复前拿到超管会话（不知道密码）就能新建超管、重置任何人的密码与二次验证。
func TestAdminManagementReauth(t *testing.T) {
	e := setup(t)
	c, me := e.super()
	target := e.newAdmin(model.PermOrderView)
	create := func(name string) map[string]any {
		return map[string]any{"username": name, "password": "Passw0rd-new-1", "is_super": true}
	}
	withPw := func(body map[string]any, pw string, totp ...string) map[string]any {
		out := map[string]any{"admin_password": pw}
		for k, v := range body {
			out[k] = v
		}
		if len(totp) > 0 {
			out["admin_totp"] = totp[0]
		}
		return out
	}
	count := func() int64 {
		n, err := store.AdminCount(e.ctx, e.a.Pool, false)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 宽限期内（刚登录）也不行；每一次都要
	c.post("/admins", create("evil_root")).needReauth()
	c.put("/admins/"+id(target.ID), map[string]any{"is_super": true}).needReauth()
	c.post("/admins/"+id(target.ID)+"/reset-password", map[string]any{"password": "Passw0rd-new-2"}).needReauth()
	c.post("/admins/"+id(target.ID)+"/reset-totp", nil).needReauth()
	c.del("/admins/" + id(target.ID)).needReauth()
	c.post("/admins", withPw(create("evil_root"), "wrong-password")).fail(http.StatusUnprocessableEntity, model.CodeReauthFailed)
	if count() != 2 {
		t.Fatalf("没有通过验证时不应新增管理员：%d", count())
	}
	if got, err := store.AdminGet(e.ctx, e.a.Pool, target.ID); err != nil || got.IsSuper || got.PasswordHash != target.PasswordHash {
		t.Fatalf("没有通过验证时不应改动目标管理员：%+v %v", got, err)
	}
	c.post("/admins", withPw(create("ops_root"), testPassword)).ok().lacks(testPassword)
	c.post("/admins", create("ops_root2")).needReauth() // 上一次的验证不延续
	if count() != 3 {
		t.Fatalf("应只新增一个管理员：%d", count())
	}
	// 新增超级管理员发出安全告警
	if ev := e.securityEvents(); len(ev) != 1 || !strings.Contains(ev[0], "超级管理员") {
		t.Fatalf("新增超级管理员应登记安全告警：%v", ev)
	}

	// 操作者开启二次验证之后：密码之外还要本人的动态码
	setup := c.post("/profile/totp/setup", map[string]any{"password": testPassword}).ok()
	secret := setup.str("secret")
	now := time.Now()
	code := func(offset time.Duration) string {
		v, err := auth.TOTPCode(secret, now.Add(offset))
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	c.post("/profile/totp/enable", map[string]any{"code": code(0)}).ok()

	r := c.post("/admins", create("ops_root2")).needReauth()
	if !r.boolean("totp_required") || !r.boolean("every_time") {
		t.Fatalf("开启二次验证后应提示需要动态码：%s", r.Raw)
	}
	// 只有密码：仍然被拦下，并说明还缺动态码
	r = c.post("/admins", withPw(create("ops_root2"), testPassword)).needReauth()
	if !r.boolean("totp_required") {
		t.Fatalf("缺动态码时应提示：%s", r.Raw)
	}
	c.post("/admins", withPw(create("ops_root2"), testPassword, "000000")).fail(http.StatusUnprocessableEntity, model.CodeReauthFailed)
	// 用过的动态码（开启时用的那个）不能重放
	c.post("/admins", withPw(create("ops_root2"), testPassword, code(0))).fail(http.StatusUnprocessableEntity, model.CodeReauthFailed)
	if count() != 3 {
		t.Fatalf("动态码不对时不应新增管理员：%d", count())
	}
	c.post("/admins", withPw(create("ops_root2"), testPassword, code(30*time.Second))).ok()
	if count() != 4 {
		t.Fatalf("密码 + 动态码都对应能新增：%d", count())
	}
	// 重置他人密码同样要动态码
	c.post("/admins/"+id(target.ID)+"/reset-password", withPw(map[string]any{"password": "Passw0rd-new-2"}, testPassword)).needReauth()
	c.post("/admins/"+id(target.ID)+"/reset-password", withPw(map[string]any{"password": "Passw0rd-new-2"}, testPassword, code(-30*time.Second))).ok()
	if got, err := store.AdminGet(e.ctx, e.a.Pool, target.ID); err != nil || got.PasswordHash == target.PasswordHash {
		t.Fatalf("重置密码应生效：%v", err)
	}
	if logs := e.audits(me.ID, "admin.reauth.fail"); len(logs) < 3 {
		t.Fatalf("密码 / 动态码错误都应写审计：%d", len(logs))
	}
	// 资金类接口（宽限期模式）不要求动态码：登录时已经验过
	c.sudo().put("/settings", map[string]any{"values": map[string]any{sysconf.KeySiteName: "示例支付"}}).ok()
}
