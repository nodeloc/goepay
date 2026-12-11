package auth_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// freshSource 返回第 i 个互不相干的来源（各在不同的 /48 里，文档用地址段）。
func freshSource(i int) string { return fmt.Sprintf("2001:db8:%x::1", i+1) }

// 回归（安全审查 D1）：匿名登录提交什么账号串，都碰不到二次验证 / 密钥登录 / 第三方登录的计数。
// 修复前登录与二次验证共用一个命名空间，对登录名 "reauth:<ID>" 连续输错就能锁住任何人的二次验证。
func TestThrottleScopesAreIsolated(t *testing.T) {
	e := newEnv(t, false)
	e.a.SetLoginDelayForTest(func(context.Context, time.Duration) {})
	const victimIP = "198.51.100.20"
	for _, name := range []string{"reauth:7", "pid:7", "wechat:7", "alipay:7", "7"} {
		for i := 0; i < 40; i++ {
			// 攻击者每次换一个来源；连受害者自己的来源也冒用几次
			ip := freshSource(i)
			if i%10 == 0 {
				ip = victimIP
			}
			if _, err := e.a.Failed(e.ctx, auth.LoginSubject(auth.KindAdmin, name), ip); err != nil {
				t.Fatal(err)
			}
			if _, err := e.a.Failed(e.ctx, auth.LoginSubject(auth.KindMerchant, name), ip); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, kind := range []auth.Kind{auth.KindAdmin, auth.KindMerchant} {
		// 二次验证：新接口与旧接口（"reauth:<ID>"）都不受影响，即使来源本身已被登录失败锁住
		if err := e.a.Check(e.ctx, auth.ReauthSubject(kind, 7), victimIP); err != nil {
			t.Fatalf("%s 二次验证不应被匿名登录失败锁住：%v", kind, err)
		}
		if err := e.a.CheckLogin(e.ctx, kind, "reauth:7", victimIP); err != nil {
			t.Fatalf("%s 二次验证（旧接口）不应被匿名登录失败锁住：%v", kind, err)
		}
		res, err := e.a.LoginFailed(e.ctx, kind, "reauth:7", victimIP)
		if err != nil || res.Fails != 1 || res.LockedFor != 0 {
			t.Fatalf("%s 二次验证的计数应从 1 开始：%+v %v", kind, res, err)
		}
	}
	// 密钥登录、第三方登录的账号计数同样是干净的（换一个没被锁的来源看账号维度）
	const clean = "192.0.2.77"
	for _, sub := range []auth.Subject{
		auth.KeySubject(auth.KindMerchant, 7), auth.OAuthSubject(auth.KindMerchant, "wechat", 7), auth.OAuthSubject(auth.KindMerchant, "alipay", 7),
	} {
		if err := e.a.Check(e.ctx, sub, clean); err != nil {
			t.Fatalf("%+v 不应被锁：%v", sub, err)
		}
		if res, _ := e.a.Failed(e.ctx, sub, clean); res.Fails != 1 || res.AccountFail != 1 {
			t.Fatalf("%+v 的计数应从 1 开始：%+v", sub, res)
		}
	}
	// 反过来：二次验证的失败也不会计到登录名 "7" / "reauth:7" 上（它们的计数只来自上面的 40 次）
	res, _ := e.a.Failed(e.ctx, auth.LoginSubject(auth.KindMerchant, "reauth:7"), "192.0.2.78")
	if res.AccountFail != 41 {
		t.Fatalf("登录用途的计数不应混入其它用途：%+v", res)
	}
}

// 回归（安全审查 D1）：二次验证只按主体计数——自己输错照样阶梯锁定（换来源也绕不过），
// 输对清零；别人的登录失败、来源锁定都影响不到它。
func TestReauthThrottlePerSubject(t *testing.T) {
	e := newEnv(t, false)
	sub := auth.ReauthSubject(auth.KindMerchant, 1001)
	for i := int64(1); i <= 4; i++ {
		res, err := e.a.Failed(e.ctx, sub, freshSource(int(i)))
		if err != nil || res.Fails != i || res.LockedFor != 0 || res.Remaining != 5-i {
			t.Fatalf("第 %d 次：%+v %v", i, res, err)
		}
	}
	res, _ := e.a.Failed(e.ctx, sub, freshSource(9))
	if res.LockedFor != time.Minute {
		t.Fatalf("第 5 次应锁 1 分钟：%+v", res)
	}
	// 换来源也在锁定中；别的主体、同 ID 的管理员不受影响
	if err := e.a.Check(e.ctx, sub, "192.0.2.1"); !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("二次验证锁定应不分来源：%v", err)
	}
	if err := e.a.Check(e.ctx, auth.ReauthSubject(auth.KindMerchant, 1002), freshSource(9)); err != nil {
		t.Fatalf("其它商户不受影响：%v", err)
	}
	if err := e.a.Check(e.ctx, auth.ReauthSubject(auth.KindAdmin, 1001), freshSource(9)); err != nil {
		t.Fatalf("同 ID 的管理员不受影响：%v", err)
	}
	// 二次验证的失败不计入来源维度：同一来源上的登录不受牵连
	for i := 0; i < 30; i++ {
		_, _ = e.a.Failed(e.ctx, auth.ReauthSubject(auth.KindMerchant, int64(2000+i)), "192.0.2.50")
	}
	if err := e.a.Check(e.ctx, auth.LoginSubject(auth.KindMerchant, "someone@example.com"), "192.0.2.50"); err != nil {
		t.Fatalf("二次验证失败不应锁住来源上的登录：%v", err)
	}
	e.advance(61 * time.Second)
	if err := e.a.Check(e.ctx, sub, "192.0.2.1"); err != nil {
		t.Fatalf("锁定到期应放行：%v", err)
	}
	if err := e.a.Succeeded(e.ctx, sub, "192.0.2.1"); err != nil {
		t.Fatal(err)
	}
	if res, _ := e.a.Failed(e.ctx, sub, "192.0.2.1"); res.Fails != 1 {
		t.Fatalf("输对后计数应清零：%+v", res)
	}
	// 继续输错到 20 次：锁 24 小时；管理员解锁（旧接口的账号串）后恢复
	for i := 0; i < 19; i++ {
		res, _ = e.a.Failed(e.ctx, sub, "192.0.2.1")
	}
	if res.Fails != 20 || res.LockedFor != 24*time.Hour {
		t.Fatalf("第 20 次应锁 24 小时：%+v", res)
	}
	if err := e.a.Unlock(e.ctx, auth.KindMerchant, "reauth:1001"); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Check(e.ctx, sub, "192.0.2.1"); err != nil {
		t.Fatalf("解锁后应放行：%v", err)
	}
}

// 回归（安全审查 D1）：陌生人知道管理员的用户名，从别处反复输错密码——
// 管理员在自己常用的来源（成功登录过）上始终可以登录，不受账号维度的限制，也没有延迟；
// 但熟悉来源自己输错太多次，照样被自己的阶梯锁住。
func TestKnownSourceNotLockedByStrangers(t *testing.T) {
	e := newEnv(t, false)
	var delays []time.Duration
	e.a.SetLoginDelayForTest(func(_ context.Context, d time.Duration) { delays = append(delays, d) })
	sub := auth.LoginSubject(auth.KindAdmin, "root")
	const home = "198.51.100.20"
	if err := e.a.Succeeded(e.ctx, sub, home); err != nil { // 管理员以前在这里登录过
		t.Fatal(err)
	}
	// 陌生人：700 个不同来源各失败一次，远超所有账号维度的阈值
	for i := 0; i < 700; i++ {
		if _, err := e.a.Failed(e.ctx, sub, freshSource(i)); err != nil {
			t.Fatal(err)
		}
	}
	// 陌生来源此时要排队：第一个放行，第二个被拒
	if err := e.a.Check(e.ctx, sub, freshSource(9001)); err != nil {
		t.Fatalf("排队的第一个陌生来源应放行：%v", err)
	}
	if err := e.a.Check(e.ctx, sub, freshSource(9002)); !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("名额已用掉，其它陌生来源应被拒：%v", err)
	}
	// 管理员自己的来源：直接放行，没有延迟，也不占名额
	delays = nil
	for i := 0; i < 3; i++ {
		if err := e.a.Check(e.ctx, sub, home); err != nil {
			t.Fatalf("熟悉来源不应被别人锁住：%v", err)
		}
	}
	if len(delays) != 0 {
		t.Fatalf("熟悉来源不应被延迟：%v", delays)
	}
	// 同一 /64 的另一个地址算同一个来源；别的账号不享受这个标记
	if err := e.a.Succeeded(e.ctx, sub, "2001:db8:ffff:1::5"); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Check(e.ctx, sub, "2001:db8:ffff:1::99"); err != nil {
		t.Fatalf("同一 /64 应视为熟悉来源：%v", err)
	}
	// 管理员在自己的来源上输错：只按自己的阶梯算（前 4 次不锁，第 5 次锁 1 分钟）
	for i := int64(1); i <= 4; i++ {
		res, _ := e.a.Failed(e.ctx, sub, home)
		if res.Fails != i || res.LockedFor != 0 || res.Remaining != 5-i {
			t.Fatalf("熟悉来源第 %d 次输错不应被账号维度锁住：%+v", i, res)
		}
		if err := e.a.Check(e.ctx, sub, home); err != nil {
			t.Fatalf("熟悉来源第 %d 次输错后仍应可试：%v", i, err)
		}
	}
	if res, _ := e.a.Failed(e.ctx, sub, home); res.LockedFor != time.Minute {
		t.Fatalf("熟悉来源第 5 次输错应锁 1 分钟：%+v", res)
	}
	if err := e.a.Check(e.ctx, sub, home); !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("熟悉来源自己爆破照样被锁：%v", err)
	}
	// 输对之后恢复；受攻击期间的成功登录不清账号计数（不给分布式爆破续命）
	e.advance(61 * time.Second)
	if err := e.a.Succeeded(e.ctx, sub, home); err != nil {
		t.Fatal(err)
	}
	if res, _ := e.a.Failed(e.ctx, sub, freshSource(9003)); res.AccountFail < 700 {
		t.Fatalf("受攻击期间成功登录不应清掉账号计数：%+v", res)
	}
}

// 回归（安全审查 D1）：分布式爆破（每次换一个全新的来源）仍然被压住——
// 前 100 次之后，整个账号每分钟只放行一次陌生来源；失败过的来源不能再试。
func TestDistributedBruteForceSlowed(t *testing.T) {
	e := newEnv(t, false)
	e.a.SetLoginDelayForTest(func(context.Context, time.Duration) {})
	sub := auth.LoginSubject(auth.KindMerchant, "victim@example.com")
	src := 0
	attempt := func() bool { // 用一个全新的来源猜一次密码
		ip := freshSource(src)
		src++
		if err := e.a.Check(e.ctx, sub, ip); err != nil {
			if !errors.Is(err, model.ErrLoginLocked) {
				t.Fatal(err)
			}
			return false
		}
		if _, err := e.a.Failed(e.ctx, sub, ip); err != nil {
			t.Fatal(err)
		}
		return true
	}
	passed := 0
	for i := 0; i < 1000; i++ {
		if attempt() {
			passed++
		}
	}
	// 100 次把计数推到排队阈值，此后只有第一个抢到名额
	if passed != 101 {
		t.Fatalf("不推进时间时应只放行 101 次，实际 %d", passed)
	}
	// 用过的来源不能再试（每个来源只有一次机会）
	if err := e.a.Check(e.ctx, sub, freshSource(3)); !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("失败过的来源应被拒：%v", err)
	}
	// 之后一小时：每分钟最多一次
	passed = 0
	for m := 0; m < 60; m++ {
		e.advance(61 * time.Second)
		for i := 0; i < 20; i++ {
			if attempt() {
				passed++
			}
		}
	}
	if passed != 60 {
		t.Fatalf("排队期间一小时应放行 60 次，实际 %d", passed)
	}
	// 累计失败再多，间隔拉长到 5 分钟、15 分钟
	for i := 0; i < 200; i++ {
		_, _ = e.a.Failed(e.ctx, sub, freshSource(100000+i))
	}
	passed = 0
	for m := 0; m < 30; m++ {
		e.advance(61 * time.Second)
		if attempt() {
			passed++
		}
	}
	if passed < 5 || passed > 7 {
		t.Fatalf("累计 300+ 次后半小时应只放行约 6 次，实际 %d", passed)
	}
}

// 从一个来源爆破单个账号：阶梯锁定不变（5 次 1 分钟 … 20 次 24 小时），24 小时内最多 20 次。
func TestSingleSourceBruteForceStopped(t *testing.T) {
	e := newEnv(t, false)
	e.a.SetLoginDelayForTest(func(context.Context, time.Duration) {})
	sub := auth.LoginSubject(auth.KindAdmin, "root")
	const ip = "203.0.113.9"
	guesses := 0
	for step := 0; step < 24*60; step++ { // 每分钟试一次，持续 24 小时
		if err := e.a.Check(e.ctx, sub, ip); err == nil {
			if _, err := e.a.Failed(e.ctx, sub, ip); err != nil {
				t.Fatal(err)
			}
			guesses++
		}
		e.advance(time.Minute)
	}
	if guesses > 20 {
		t.Fatalf("单一来源 24 小时内最多应猜 20 次，实际 %d", guesses)
	}
}

// 回归（安全审查 D1）：管理员登录接口提交 "reauth:<ID>" 之类不可能是用户名的串，只按来源计数，
// 不产生任何账号维度的计数；正常用户名照常按账号计数。
func TestAdminLoginNameCannotCollide(t *testing.T) {
	e := newEnv(t, true)
	e.a.SetLoginDelayForTest(func(context.Context, time.Duration) {})
	hash, err := auth.HashPassword("Correct-Horse-9")
	if err != nil {
		t.Fatal(err)
	}
	admin := testutil.NewAdmin(t, e.pool, func(a *model.AdminUser) { a.Username = "root"; a.PasswordHash = hash })
	reauth := auth.ReauthSubject(auth.KindAdmin, admin.ID)
	name := fmt.Sprintf("reauth:%d", admin.ID)
	for i := 0; i < 30; i++ {
		_, _, err := e.a.AdminLogin(e.ctx, auth.AdminLoginInput{Username: name, Password: "guess-guess", IP: freshSource(i)})
		if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != 401 {
			t.Fatalf("第 %d 次应为 401：%v", i, err)
		}
	}
	if err := e.a.Check(e.ctx, reauth, "198.51.100.20"); err != nil {
		t.Fatalf("管理员的二次验证不应被锁：%v", err)
	}
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, name, "198.51.100.20"); err != nil {
		t.Fatalf("管理员的二次验证（旧接口）不应被锁：%v", err)
	}
	// 同一个来源反复提交：来源阶梯照常生效（20 次锁 5 分钟）
	var last error
	for i := 0; i < 21; i++ {
		_, _, last = e.a.AdminLogin(e.ctx, auth.AdminLoginInput{Username: name, Password: "guess-guess", IP: "203.0.113.5"})
	}
	if !errors.Is(last, model.ErrLoginLocked) {
		t.Fatalf("同一来源反复提交应被来源维度锁住：%v", last)
	}
	// 真正的管理员照常登录
	if _, _, err := e.a.AdminLogin(e.ctx, auth.AdminLoginInput{Username: "root", Password: "Correct-Horse-9", IP: "198.51.100.20"}); err != nil {
		t.Fatalf("管理员应能登录：%v", err)
	}
	if _, err := store.AdminGet(e.ctx, e.pool, admin.ID); err != nil {
		t.Fatal(err)
	}
}

// 口令计算排队时响应请求取消：ctx 已取消则不做计算，返回 ctx 的错误而不是「口令错误」。
func TestVerifyPasswordContextCancel(t *testing.T) {
	hash, err := auth.HashPassword("Correct-Horse-9")
	if err != nil {
		t.Fatal(err)
	}
	release := auth.FillArgonSlotsForTest()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	ok, _, verr := auth.VerifyPasswordContext(ctx, hash, "Correct-Horse-9", "")
	if ok || !errors.Is(verr, context.DeadlineExceeded) {
		t.Fatalf("名额占满且 ctx 超时应返回 ctx 错误：ok=%v err=%v", ok, verr)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("不应一直排队")
	}
	if _, herr := auth.HashPasswordContext(ctx, "Another-Passw0rd"); !errors.Is(herr, context.DeadlineExceeded) {
		t.Fatalf("HashPasswordContext 应返回 ctx 错误：%v", herr)
	}
	release()
	if ok, _, verr := auth.VerifyPasswordContext(context.Background(), hash, "Correct-Horse-9", ""); !ok || verr != nil {
		t.Fatalf("名额释放后应正常校验：ok=%v err=%v", ok, verr)
	}
}
