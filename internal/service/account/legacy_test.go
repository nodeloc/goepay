package account_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/store"
)

// 回归（安全审查 L-6）：早期导入器保存的 epaymd5$ 旧哈希（无慢哈希）可以用 goepay admin rehash-legacy 一次性包装为 argon2id；
// 商户口令不变，包装后照常登录，登录后升级为标准 argon2id。修复前没有这条升级路径，旧 MD5 会一直留在库里直到商户登录。
func TestRehashLegacyPasswords(t *testing.T) {
	e := setup(t)
	const pw = "legacy-pass-1"
	legacy := e.merchantWithPassword()
	md := auth.LegacyMD5Prefix + auth.LegacyMD5Hash(pw, strconv.FormatInt(legacy.ID, 10))
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE merchants SET password_hash = $1 WHERE id = $2`, md, legacy.ID); err != nil {
		t.Fatal(err)
	}
	modern := e.merchantWithPassword()

	n, err := e.a.Account.RehashLegacyPasswords(e.ctx, nil)
	if err != nil || n != 1 {
		t.Fatalf("应包装 1 条：%d %v", n, err)
	}
	got, _ := store.MerchantGet(e.ctx, e.a.Pool, legacy.ID)
	if !strings.HasPrefix(got.PasswordHash, auth.LegacyWrappedPrefix) || strings.Contains(got.PasswordHash, md[len(auth.LegacyMD5Prefix):]) {
		t.Fatalf("包装后的哈希不对：%s", got.PasswordHash)
	}
	if other, _ := store.MerchantGet(e.ctx, e.a.Pool, modern.ID); other.PasswordHash != modern.PasswordHash {
		t.Fatal("标准 argon2id 哈希不应被改动")
	}
	// 可重复执行
	if n, err := e.a.Account.RehashLegacyPasswords(e.ctx, nil); err != nil || n != 0 {
		t.Fatalf("重复执行不应再处理：%d %v", n, err)
	}
	// 原口令照常登录，登录后升级为标准 argon2id
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *legacy.Email, Password: pw, IP: "192.0.2.40"}); err != nil {
		t.Fatalf("包装后原口令应能登录：%v", err)
	}
	got, _ = store.MerchantGet(e.ctx, e.a.Pool, legacy.ID)
	if !strings.HasPrefix(got.PasswordHash, "argon2id$") && !strings.HasPrefix(got.PasswordHash, "$argon2id$") {
		t.Fatalf("登录后应升级为标准 argon2id：%s", got.PasswordHash)
	}
}

// 回归（安全审查 M-3 / D1）：分布式爆破同一商户账号（每个来源只试 2 次），累计 20 次后账号进入「受攻击」状态：
// 在这个账号上失败过的来源即使换成正确口令也被拒绝（提示与其它锁定相同）；而账号主人常用的来源（此前登录成功过）
// 不受影响——陌生人不能把账号主人锁在门外。管理员解锁后恢复。
func TestMerchantAccountHardLock(t *testing.T) {
	e := setup(t)
	m := e.merchantWithPassword()
	const owner = "192.0.2.31"
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: testPassword, IP: owner}); err != nil {
		t.Fatal(err)
	}
	// 前两次走完整的登录流程；其余直接登记失败（完整流程在第 10 次之后有渐进延迟，测试太慢）
	for i := 0; i < 20; i++ {
		ip := "203.0.113." + strconv.Itoa(20+i/2)
		if i < 2 {
			_, _ = e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: "wrong-password", IP: ip})
			continue
		}
		_, _ = e.a.Auth.Failed(e.ctx, auth.LoginSubject(auth.KindMerchant, *m.Email), ip)
	}
	_, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: testPassword, IP: "203.0.113.20"})
	if be, ok := model.AsBizError(err); !ok || be.Code != model.CodeLoginLocked || !strings.Contains(be.Msg, "登录失败次数过多") {
		t.Fatalf("账号受攻击期间，失败过的来源即使口令正确也应被拒：%v", err)
	}
	start := time.Now()
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: testPassword, IP: owner}); err != nil {
		t.Fatalf("账号主人从常用来源应能登录：%v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("常用来源不应被渐进延迟拖慢：%s", d)
	}
	// 管理员解锁后恢复
	if err := e.a.Auth.Unlock(e.ctx, auth.KindMerchant, *m.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: testPassword, IP: "203.0.113.20"}); err != nil {
		t.Fatalf("解锁后应能登录：%v", err)
	}
}

// 回归（安全审查 D1）：登录接口的「账号」是任意字符串。修复前登录与二次验证共用一个计数命名空间，
// 陌生人用 reauth:<商户号> / pid:<商户号> / wechat:<商户号> 当账号反复登录失败，就能把该商户的二次验证、密钥登录、
// 快捷登录锁住。修复后这类登录名只按来源计数，各用途的计数互不相干。
func TestLoginAccountCannotLockOtherScopes(t *testing.T) {
	e := setup(t)
	m := e.merchantWithPassword()
	id := strconv.FormatInt(m.ID, 10)
	for i := 0; i < 12; i++ {
		ip := "203.0.113." + strconv.Itoa(60+i) // 每个来源一次，避免来源自身被锁后请求到不了计数逻辑
		for _, acct := range []string{"reauth:" + id, "pid:" + id, "wechat:" + id, "alipay:" + id} {
			if _, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: acct, Password: "wrong-password", IP: ip}); err == nil {
				t.Fatalf("登录名 %q 不应登录成功", acct)
			}
		}
	}
	// 二次验证、密钥登录、快捷登录各自的计数没有被动过
	for _, sub := range []auth.Subject{
		auth.ReauthSubject(auth.KindMerchant, m.ID), auth.KeySubject(auth.KindMerchant, m.ID),
		auth.OAuthSubject(auth.KindMerchant, "wechat", m.ID),
	} {
		if err := e.a.Auth.Check(e.ctx, sub, "192.0.2.50"); err != nil {
			t.Fatalf("%+v 不应被陌生人的登录失败锁住：%v", sub, err)
		}
	}
	if err := e.a.Account.Reauth(e.ctx, m.ID, testPassword, "192.0.2.50"); err != nil {
		t.Fatalf("二次验证不应被陌生人锁住：%v", err)
	}
}
