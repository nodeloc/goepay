package account_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

const testPassword = "Passw0rd-for-test"

type env struct {
	t    *testing.T
	a    *app.App
	mr   *miniredis.Miniredis
	mail *account.MemoryMailer
	ctx  context.Context
}

func setup(t *testing.T) *env {
	t.Helper()
	a, mr := apptest.NewWithRedis(t)
	mail := account.NewMemoryMailer()
	a.Account.SetMailer(mail)
	t.Cleanup(a.Account.Wait)
	return &env{t: t, a: a, mr: mr, mail: mail, ctx: testutil.Ctx(t)}
}

func (e *env) conf(kv map[string]string) {
	e.t.Helper()
	if err := e.a.Conf.SetMany(e.ctx, kv); err != nil {
		e.t.Fatalf("保存配置失败：%v", err)
	}
}

func (e *env) merchantWithPassword() *model.Merchant {
	e.t.Helper()
	h, err := auth.HashPassword(testPassword)
	if err != nil {
		e.t.Fatal(err)
	}
	return testutil.NewMerchant(e.t, e.a.Pool, func(m *model.Merchant) { m.PasswordHash = h })
}

// 并发使用同一个邀请码注册：恰好一个成功，其余被拒绝且不留下商户。
func TestRegisterInviteConcurrent(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyRegInviteRequired: "1"})
	if _, err := store.InviteInsert(e.ctx, e.a.Pool, "ONCE-ONLY"); err != nil {
		t.Fatal(err)
	}
	const n = 6
	var ok, rejected atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := e.a.Account.Register(e.ctx, account.RegisterInput{
				Email: fmt.Sprintf("race%d@example.com", i), Password: testPassword, InviteCode: "ONCE-ONLY", IP: "192.0.2.10",
			})
			switch be, isBiz := model.AsBizError(err); {
			case err == nil:
				ok.Add(1)
			case isBiz && be.HTTPStatus == 422:
				rejected.Add(1)
			default:
				t.Errorf("意外的错误：%v", err)
			}
		}(i)
	}
	wg.Wait()
	if ok.Load() != 1 || rejected.Load() != n-1 {
		t.Fatalf("应恰好 1 个成功、%d 个被拒绝，实际成功 %d、拒绝 %d", n-1, ok.Load(), rejected.Load())
	}
	var cnt int
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT count(*) FROM merchants WHERE email LIKE 'race%@example.com'`).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("应只创建 1 个商户，实际 %d（err=%v）", cnt, err)
	}
}

// 同一个邮箱验证码被并发提交：只能核销一次。
func TestEmailCodeSingleUseConcurrent(t *testing.T) {
	e := setup(t)
	m := e.merchantWithPassword()
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: *m.Email, Scene: account.SceneReset, IP: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	e.a.Account.Wait()
	code := e.mail.LastCode(*m.Email)
	if code == "" {
		t.Fatalf("未收到验证码邮件")
	}
	const n = 5
	var ok, bad atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			err := e.a.Account.ResetPassword(e.ctx, account.ResetPasswordInput{
				Email: *m.Email, EmailCode: code, Password: fmt.Sprintf("New-Passw0rd-%d", i), IP: "192.0.2.10",
			})
			switch be, isBiz := model.AsBizError(err); {
			case err == nil:
				ok.Add(1)
			case isBiz && be.Code == account.CodeBadCode:
				bad.Add(1)
			default:
				t.Errorf("意外的错误：%v", err)
			}
		}(i)
	}
	wg.Wait()
	if ok.Load() != 1 || bad.Load() != n-1 {
		t.Fatalf("验证码应只被核销一次：成功 %d、失败 %d", ok.Load(), bad.Load())
	}
}

// 验证码与场景、邮箱绑定：换场景或换邮箱都不能通过。
func TestEmailCodeBoundToSceneAndEmail(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyRegEmailVerify: "1"})
	m := e.merchantWithPassword()
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: *m.Email, Scene: account.SceneRegister, IP: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	code := e.mail.LastCode(*m.Email)
	// 注册场景的验证码不能拿去重置密码
	err := e.a.Account.ResetPassword(e.ctx, account.ResetPasswordInput{Email: *m.Email, EmailCode: code, Password: "New-Passw0rd-1"})
	if be, ok := model.AsBizError(err); !ok || be.Code != account.CodeBadCode {
		t.Fatalf("跨场景使用验证码应失败：%v", err)
	}
	// 也不能用于另一个邮箱的注册
	_, err = e.a.Account.Register(e.ctx, account.RegisterInput{Email: "someone-else@example.com", EmailCode: code, Password: testPassword})
	if be, ok := model.AsBizError(err); !ok || be.Code != account.CodeBadCode {
		t.Fatalf("换邮箱使用验证码应失败：%v", err)
	}
	// Redis 里不保存验证码明文
	for _, k := range e.mr.Keys() {
		if v, err := e.mr.Get(k); err == nil && strings.Contains(v, code) {
			t.Fatalf("Redis 键 %s 中出现了验证码明文", k)
		}
	}
}

// 邮件模板对站点名做 HTML 转义；验证码只出现在邮件里。
func TestMailTemplates(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeySiteName: `<script>alert(1)</script>店`})
	if _, err := e.a.Account.SendCode(e.ctx, account.SendCodeInput{Email: "tpl@example.com", Scene: account.SceneRegister, IP: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	msg, ok := e.mail.LastTo("tpl@example.com")
	if !ok {
		t.Fatalf("未收到验证码邮件")
	}
	code := e.mail.LastCode("tpl@example.com")
	if len(code) != 6 || !strings.Contains(msg.HTML, code) || !strings.Contains(msg.Text, code) {
		t.Fatalf("邮件正文应包含验证码")
	}
	if strings.Contains(msg.HTML, "<script>") || !strings.Contains(msg.HTML, "&lt;script&gt;") {
		t.Fatalf("HTML 邮件应转义站点名")
	}
	if strings.Contains(msg.Subject, code) {
		t.Fatalf("验证码不应出现在邮件主题里")
	}

	// 注册成功邮件：包含商户号，不包含密码与密钥
	m, err := e.a.Account.Register(e.ctx, account.RegisterInput{Email: "tpl@example.com", Password: testPassword, IP: "192.0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	e.a.Account.Wait()
	welcome, _ := e.mail.LastTo("tpl@example.com")
	key, _ := e.a.Secret.Open(m.APIKey)
	if !strings.Contains(welcome.Text, fmt.Sprint(m.ID)) || strings.Contains(welcome.HTML+welcome.Text, testPassword) ||
		strings.Contains(welcome.HTML+welcome.Text, key) {
		t.Fatalf("注册成功邮件内容不符合预期")
	}
}

// 二次验证：成功清零失败计数；连续失败后锁定；重置密码解除锁定。
func TestReauth(t *testing.T) {
	e := setup(t)
	m := e.merchantWithPassword()
	const ip = "192.0.2.20"
	code := func(err error) int {
		if be, ok := model.AsBizError(err); ok {
			return be.Code
		}
		return -1
	}
	if err := e.a.Account.Reauth(e.ctx, m.ID, testPassword, ip); err != nil {
		t.Fatalf("正确的密码应通过：%v", err)
	}
	for i := 0; i < 3; i++ {
		if err := e.a.Account.Reauth(e.ctx, m.ID, "wrong-password", ip); code(err) != account.CodeBadPassword {
			t.Fatalf("第 %d 次错误应返回 CodeBadPassword：%v", i+1, err)
		}
	}
	// 成功一次后失败计数清零，可以再错 4 次而不锁定
	if err := e.a.Account.Reauth(e.ctx, m.ID, testPassword, ip); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if err := e.a.Account.Reauth(e.ctx, m.ID, "wrong-password", ip); code(err) != account.CodeBadPassword {
			t.Fatalf("清零后第 %d 次错误不应锁定：%v", i+1, err)
		}
	}
	if err := e.a.Account.Reauth(e.ctx, m.ID, "wrong-password", ip); code(err) != model.CodeLoginLocked {
		t.Fatalf("第 5 次连续错误应锁定：%v", err)
	}
	if err := e.a.Account.Reauth(e.ctx, m.ID, testPassword, ip); code(err) != model.CodeLoginLocked {
		t.Fatalf("锁定期间正确的密码也应被拒绝：%v", err)
	}
	// 二次验证的锁定不连带锁住登录
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: testPassword, IP: ip}); err != nil {
		t.Fatalf("二次验证被锁不应影响登录：%v", err)
	}
	e.mr.FastForward(61 * time.Second)
	if err := e.a.Account.Reauth(e.ctx, m.ID, testPassword, ip); err != nil {
		t.Fatalf("锁定到期后应恢复：%v", err)
	}

	// 没有设置密码的账号
	np := testutil.NewMerchant(t, e.a.Pool)
	if err := e.a.Account.Reauth(e.ctx, np.ID, "anything-here", ip); code(err) != account.CodeNoPassword {
		t.Fatalf("未设置密码应返回 CodeNoPassword：%v", err)
	}
}

func TestOverview(t *testing.T) {
	e := setup(t)
	m := e.merchantWithPassword()
	other := testutil.NewMerchant(t, e.a.Pool)
	today := model.DateOf(e.a.Now())
	yesterday := model.DateOf(e.a.Now().AddDate(0, 0, -1))
	add := func(day model.Date, mid int64, payType int, paid, merch int64) {
		t.Helper()
		if err := store.StatsAddPaid(e.ctx, e.a.Pool, day, mid, 1, payType, money.Amount(paid), money.Amount(merch), 0); err != nil {
			t.Fatal(err)
		}
	}
	add(yesterday, m.ID, testutil.PayTypeAlipay, 3000, 2900)
	add(yesterday, m.ID, testutil.PayTypeAlipay, 1000, 980)
	add(today, m.ID, testutil.PayTypeAlipay, 500, 490)
	add(today, other.ID, testutil.PayTypeAlipay, 99900, 99000) // 其它商户的数据不应计入
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID)
	testutil.NewOrder(t, e.a.Pool, m.ID)
	testutil.NewPaidOrder(t, e.a.Pool, other.ID)

	ov, err := e.a.Account.Overview(e.ctx, m.ID, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(ov.Trend) != 7 || ov.Trend[6].Day != today || ov.Trend[5].Day != yesterday {
		t.Fatalf("趋势应为按日期升序的 7 天：%+v", ov.Trend)
	}
	if ov.Yesterday.PaidCount != 2 || ov.Yesterday.PaidAmount != 4000 || ov.Yesterday.MerchantAmount != 3880 {
		t.Fatalf("昨日汇总不正确：%+v", ov.Yesterday)
	}
	if ov.Today.PaidAmount != 500 || ov.Today.OrderCount != 2 {
		t.Fatalf("今日汇总不正确（成交额来自统计表，订单数实时统计）：%+v", ov.Today)
	}
	if ov.Last7Days.PaidAmount != 4500 || ov.Last7Days.PaidCount != 3 {
		t.Fatalf("近 7 天汇总不正确：%+v", ov.Last7Days)
	}
	if len(ov.PayTypes) != 1 || ov.PayTypes[0].PaidAmount != 4500 || ov.PayTypes[0].Percent != "100.00" {
		t.Fatalf("支付方式占比不正确：%+v", ov.PayTypes)
	}
	if len(ov.RecentOrders) != 2 {
		t.Fatalf("最近订单应只含本商户的 2 笔：%d", len(ov.RecentOrders))
	}
	for _, ro := range ov.RecentOrders {
		if ro.MerchantID != m.ID {
			t.Fatalf("最近订单里出现了其它商户的订单")
		}
	}

	// 30 秒内走缓存：新增数据不立即体现；缓存里的订单字段经过序列化往返后仍然完整
	add(today, m.ID, testutil.PayTypeAlipay, 700, 690)
	cached, err := e.a.Account.Overview(e.ctx, m.ID, 7)
	if err != nil {
		t.Fatal(err)
	}
	if cached.Today.PaidAmount != 500 || !cached.GeneratedAt.Equal(ov.GeneratedAt) {
		t.Fatalf("30 秒内应返回缓存：%+v", cached.Today)
	}
	var found bool
	for _, ro := range cached.RecentOrders {
		if ro.TradeNo == o.TradeNo {
			found = true
			if ro.Amount != o.Amount || ro.Status != model.OrderPaid || ro.PaidAt == nil || ro.MerchantID != m.ID || ro.Name != o.Name {
				t.Fatalf("缓存往返后订单字段丢失：%+v", ro)
			}
		}
	}
	if !found {
		t.Fatalf("缓存里应包含最近订单")
	}
	// 不同商户、不同天数的缓存互不串用
	if oo, err := e.a.Account.Overview(e.ctx, other.ID, 7); err != nil || oo.Today.PaidAmount != 99900 || len(oo.RecentOrders) != 1 {
		t.Fatalf("其它商户的概览不正确：%+v err=%v", oo, err)
	}
	if o30, err := e.a.Account.Overview(e.ctx, m.ID, 30); err != nil || len(o30.Trend) != 30 {
		t.Fatalf("30 天趋势不正确：err=%v", err)
	}
	// 缓存过期后刷新
	e.mr.FastForward(31 * time.Second)
	fresh, err := e.a.Account.Overview(e.ctx, m.ID, 7)
	if err != nil || fresh.Today.PaidAmount != 1200 {
		t.Fatalf("缓存过期后应读到最新数据：%+v err=%v", fresh, err)
	}
}

// 归属校验函数：不属于自己的资源与不存在的资源返回同一个 404。
func TestOwnershipHelpers(t *testing.T) {
	e := setup(t)
	a := testutil.NewMerchant(t, e.a.Pool)
	b := testutil.NewMerchant(t, e.a.Pool)
	o := testutil.NewPaidOrder(t, e.a.Pool, b.ID)
	rf := testutil.NewRefund(t, e.a.Pool, o, 100)
	st := testutil.NewSettlement(t, e.a.Pool, b.ID, 500)
	tr := testutil.NewTransfer(t, e.a.Pool, b.ID, 1, 300)
	cp := &model.Complaint{ChannelID: 1, MerchantID: b.ID, TradeNo: o.TradeNo, ThirdID: "C-OWN-1", Title: "t", Content: "c"}
	if _, err := store.ComplaintUpsert(e.ctx, e.a.Pool, cp); err != nil {
		t.Fatal(err)
	}
	acc := e.a.Account
	is404 := func(err error) bool {
		be, ok := model.AsBizError(err)
		return ok && be.HTTPStatus == 404
	}
	checks := []struct {
		name          string
		own, foreign  error
		missing, zero error
	}{
		{"订单", second(acc.OrderOf(e.ctx, b.ID, o.TradeNo)), second(acc.OrderOf(e.ctx, a.ID, o.TradeNo)),
			second(acc.OrderOf(e.ctx, a.ID, "2099010100000000009")), second(acc.OrderOf(e.ctx, 0, o.TradeNo))},
		{"退款", second(acc.RefundOf(e.ctx, b.ID, rf.RefundNo)), second(acc.RefundOf(e.ctx, a.ID, rf.RefundNo)),
			second(acc.RefundOf(e.ctx, a.ID, "2099010100000000009")), second(acc.RefundOf(e.ctx, 0, rf.RefundNo))},
		{"结算单", second(acc.SettlementOf(e.ctx, b.ID, st.ID)), second(acc.SettlementOf(e.ctx, a.ID, st.ID)),
			second(acc.SettlementOf(e.ctx, a.ID, 987654321)), second(acc.SettlementOf(e.ctx, 0, st.ID))},
		{"代付单", second(acc.TransferOf(e.ctx, b.ID, tr.BizNo)), second(acc.TransferOf(e.ctx, a.ID, tr.BizNo)),
			second(acc.TransferOf(e.ctx, a.ID, "2099010100000000009")), second(acc.TransferOf(e.ctx, 0, tr.BizNo))},
		{"投诉", second(acc.ComplaintOf(e.ctx, b.ID, cp.ID)), second(acc.ComplaintOf(e.ctx, a.ID, cp.ID)),
			second(acc.ComplaintOf(e.ctx, a.ID, 987654321)), second(acc.ComplaintOf(e.ctx, 0, cp.ID))},
	}
	for _, c := range checks {
		if c.own != nil {
			t.Errorf("%s：本人访问应成功：%v", c.name, c.own)
		}
		if !is404(c.foreign) || !is404(c.missing) || !is404(c.zero) {
			t.Errorf("%s：越权 / 不存在 / 商户 ID 为 0 都应为 404：%v / %v / %v", c.name, c.foreign, c.missing, c.zero)
			continue
		}
		if c.foreign.Error() != c.missing.Error() {
			t.Errorf("%s：越权与不存在的错误信息应一致：%q / %q", c.name, c.foreign, c.missing)
		}
	}
}

func second[T any](_ T, err error) error { return err }

// 回归（安全审查 M2）：攻击者从另一个 IP 连续输错口令，只锁住攻击者的来源，真正的用户仍能登录。
func TestLoginLockoutDoesNotBlockOwner(t *testing.T) {
	e := setup(t)
	m := e.merchantWithPassword()
	const attacker, owner = "203.0.113.99", "192.0.2.30"
	var lastErr error
	for i := 0; i < 8; i++ {
		_, lastErr = e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: "wrong-password", IP: attacker})
	}
	if be, ok := model.AsBizError(lastErr); !ok || be.Code != model.CodeLoginLocked {
		t.Fatalf("攻击者的来源应被锁定：%v", lastErr)
	}
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: testPassword, IP: owner}); err != nil {
		t.Fatalf("真正的用户从自己的 IP 应能登录：%v", err)
	}
	// 攻击者的来源仍被锁定（即使口令正确）
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: testPassword, IP: attacker}); err == nil {
		t.Fatal("锁定中的来源不应放行")
	}
}
