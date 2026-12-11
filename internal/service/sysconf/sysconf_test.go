package sysconf_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func newSvc(t *testing.T) (*sysconf.Service, sysconf.Deps, *testutil.Clock) {
	t.Helper()
	clock := testutil.NewClock(time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC))
	d := sysconf.Deps{Pool: testutil.NewDB(t), Cache: testutil.NewRedis(t), Secret: testutil.NewSecret(t), Now: clock.Now}
	return sysconf.New(d), d, clock
}

func TestRegistry(t *testing.T) {
	defs := sysconf.Defs()
	if len(defs) < 40 {
		t.Fatalf("注册表配置项过少：%d", len(defs))
	}
	seen := map[string]bool{}
	for _, d := range defs {
		if d.Key == "" || d.Title == "" || d.Group == "" || d.Type == "" {
			t.Errorf("定义不完整：%+v", d)
		}
		if seen[d.Key] {
			t.Errorf("重复：%s", d.Key)
		}
		seen[d.Key] = true
		if d.Type == sysconf.TypeSelect && len(d.Options) == 0 {
			t.Errorf("%s 是 select 但没有选项", d.Key)
		}
	}
	for _, k := range []string{"site_name", "site_url", "order_expire_minutes", "settle_open", "settle_min_amount", "settle_rate_bp",
		"settle_fee_min", "settle_fee_max", "settle_types", "refund_fee_type", "transfer_rate_bp", "reg_open", "reg_invite_required",
		"blocked_keywords", "blocked_alert", "domain_check", "notify_max_attempts", "smtp_host", "smtp_pass", "cleanup_unpaid_days",
		"test_pay_merchant_id", "platform_private_key", "platform_public_key"} {
		if !seen[k] {
			t.Errorf("缺少配置项 %s", k)
		}
	}
	if d, _ := sysconf.Lookup(sysconf.KeySMTPPass); !d.Secret {
		t.Error("smtp_pass 必须是密文项")
	}
	if d, _ := sysconf.Lookup(sysconf.KeyPlatformPrivateKey); !d.Secret || !d.Hidden {
		t.Error("平台私钥必须是隐藏的密文项")
	}
	// 安全默认值
	for k, want := range map[string]string{sysconf.KeyRegOpen: "0", sysconf.KeySettleOpen: "0", sysconf.KeyTransferOpen: "0", sysconf.KeyTestPayOpen: "0", sysconf.KeyKeyLoginOpen: "0"} {
		if d, _ := sysconf.Lookup(k); d.Default != want {
			t.Errorf("%s 默认值应为 %s，实际 %q", k, want, d.Default)
		}
	}

	// 可追加；重复或默认值非法会 panic
	if _, ok := sysconf.Lookup("zz_test_extra"); !ok { // 注册表是进程级的：-count 重复运行时只追加一次
		sysconf.Register(sysconf.Def{Key: "zz_test_extra", Group: "测试", Title: "追加项", Type: sysconf.TypeInt, Default: "7"})
	}
	if d, ok := sysconf.Lookup("zz_test_extra"); !ok || d.Default != "7" {
		t.Fatal("追加失败")
	}
	mustPanic(t, "重复注册", func() {
		sysconf.Register(sysconf.Def{Key: "zz_test_extra", Group: "测试", Title: "x", Type: sysconf.TypeInt})
	})
	mustPanic(t, "默认值非法", func() {
		sysconf.Register(sysconf.Def{Key: "zz_test_bad", Group: "测试", Title: "x", Type: sysconf.TypeInt, Default: "abc"})
	})
}

func mustPanic(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s 应 panic", name)
		}
	}()
	fn()
}

func TestTypedGettersAndDefaults(t *testing.T) {
	s, d, _ := newSvc(t)
	ctx := testutil.Ctx(t)

	// 全部未设置：默认值
	if s.GetString(ctx, sysconf.KeySiteName) != "GoePay" || s.GetInt(ctx, sysconf.KeyOrderExpireMinutes) != 30 {
		t.Fatal("默认值不符")
	}
	if s.GetBool(ctx, sysconf.KeyRegOpen) || s.GetAmount(ctx, sysconf.KeySettleMinAmount) != 1000 || s.GetBP(ctx, sysconf.KeySettleRateBP) != 0 {
		t.Fatal("默认值不符")
	}
	if got := s.GetList(ctx, sysconf.KeySettleTypes); strings.Join(got, "/") != "1/2/4" {
		t.Fatalf("GetList=%v", got)
	}
	if s.GetString(ctx, "no_such_key") != "" || s.GetInt(ctx, "no_such_key") != 0 {
		t.Fatal("未注册的 key 应返回零值")
	}

	err := s.SetMany(ctx, map[string]string{
		sysconf.KeySiteName:           "  演示支付  ",
		sysconf.KeyOrderExpireMinutes: "15",
		sysconf.KeyRegOpen:            "true",
		sysconf.KeySettleMinAmount:    "25.5",
		sysconf.KeySettleRateBP:       "0.6",
		sysconf.KeySettleOpen:         "3",
		sysconf.KeyBlockedKeywords:    "刷单\n 代充 |外挂，,",
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.GetString(ctx, sysconf.KeySiteName) != "演示支付" || s.GetInt(ctx, sysconf.KeyOrderExpireMinutes) != 15 || !s.GetBool(ctx, sysconf.KeyRegOpen) {
		t.Fatal("保存后读取不符")
	}
	if s.GetAmount(ctx, sysconf.KeySettleMinAmount) != 2550 || s.GetBP(ctx, sysconf.KeySettleRateBP) != 60 || s.GetInt(ctx, sysconf.KeySettleOpen) != 3 {
		t.Fatalf("金额/费率：%v %v", s.GetAmount(ctx, sysconf.KeySettleMinAmount), s.GetBP(ctx, sysconf.KeySettleRateBP))
	}
	if got := s.GetList(ctx, sysconf.KeyBlockedKeywords); strings.Join(got, "/") != "刷单/代充/外挂" {
		t.Fatalf("违禁词拆分：%v", got)
	}
	// 落库值已规整
	if c, err := store.SysConfigGet(ctx, d.Pool, sysconf.KeySettleMinAmount); err != nil || c.V != "25.50" {
		t.Fatalf("金额应规整为两位小数：%+v %v", c, err)
	}

	// 清空 → 回落默认
	if err := s.Set(ctx, sysconf.KeySiteName, ""); err != nil {
		t.Fatal(err)
	}
	if s.GetString(ctx, sysconf.KeySiteName) != "GoePay" {
		t.Fatal("空值应回落默认")
	}
	if err := s.Clear(ctx, sysconf.KeyOrderExpireMinutes); err != nil || s.GetInt(ctx, sysconf.KeyOrderExpireMinutes) != 30 {
		t.Fatalf("Clear：%v", err)
	}
}

func TestValidation(t *testing.T) {
	s, _, _ := newSvc(t)
	ctx := testutil.Ctx(t)
	bad := map[string]string{
		sysconf.KeyOrderExpireMinutes: "abc",
		sysconf.KeySettleOpen:         "9",
		sysconf.KeyRegOpen:            "maybe",
		sysconf.KeySettleMinAmount:    "1.234",
		sysconf.KeySettleRateBP:       "101",
		sysconf.KeySMTPPort:           "70000",
		sysconf.KeySiteName:           "a\nb",
		"no_such_key":                 "1",
	}
	for k, v := range bad {
		err := s.Set(ctx, k, v)
		be, ok := model.AsBizError(err)
		if !ok || be.HTTPStatus != 400 {
			t.Errorf("%s=%q 应返回 400 业务错误，实际 %v", k, v, err)
		}
	}
	// 一项非法则整批不保存
	err := s.SetMany(ctx, map[string]string{sysconf.KeySiteName: "新名字", sysconf.KeySMTPPort: "x"})
	if err == nil || s.GetString(ctx, sysconf.KeySiteName) != "GoePay" {
		t.Fatalf("整批应失败且不落库：%v", err)
	}
	if err := s.Clear(ctx, "no_such_key"); err == nil {
		t.Fatal("未知项不能 Clear")
	}
}

// 上游订单号前缀：字母开头、最多 8 位字母或数字；只有超级管理员可改；可以清空。
func TestUpstreamTradeNoPrefix(t *testing.T) {
	s, d, _ := newSvc(t)
	ctx := testutil.Ctx(t)
	def, ok := sysconf.Lookup(sysconf.KeyUpstreamTradeNoPrefix)
	if !ok || !def.SuperOnly || def.Default != "" || def.Secret {
		t.Fatalf("定义不符：%+v", def)
	}
	if p, ok := s.UpstreamTradeNoPrefix(ctx); p != "" || !ok {
		t.Fatalf("默认应为空：%q %v", p, ok)
	}
	for _, bad := range []string{"1GP", "G-P", "G P", "gp_", "ABCDEFGHI", "前缀", "GP\nX"} {
		err := s.Set(ctx, sysconf.KeyUpstreamTradeNoPrefix, bad)
		if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != 400 {
			t.Errorf("%q 应返回 400 业务错误，实际 %v", bad, err)
		}
	}
	if p, _ := s.UpstreamTradeNoPrefix(ctx); p != "" {
		t.Fatalf("非法值不应落库：%q", p)
	}
	for _, good := range []string{"G", "GP", "gp2", "ABCDEFGH"} {
		if err := s.Set(ctx, sysconf.KeyUpstreamTradeNoPrefix, good); err != nil {
			t.Fatalf("%q 应可保存：%v", good, err)
		}
		if p, ok := s.UpstreamTradeNoPrefix(ctx); p != good || !ok {
			t.Fatalf("读到 %q %v，want %q", p, ok, good)
		}
	}
	// 清空
	if err := s.Set(ctx, sysconf.KeyUpstreamTradeNoPrefix, ""); err != nil {
		t.Fatal(err)
	}
	if p, ok := s.UpstreamTradeNoPrefix(ctx); p != "" || !ok {
		t.Fatalf("清空后应为空：%q %v", p, ok)
	}
	// 绕过设置页直接改库的非法值：不当作「没有前缀」
	if err := store.SysConfigSet(ctx, d.Pool, sysconf.KeyUpstreamTradeNoPrefix, "bad prefix!", false); err != nil {
		t.Fatal(err)
	}
	s.Invalidate(ctx)
	if p, ok := s.UpstreamTradeNoPrefix(ctx); ok || p != "" {
		t.Fatalf("库里的非法值应报告为不可用：%q %v", p, ok)
	}
}

func TestSecretItems(t *testing.T) {
	s, d, _ := newSvc(t)
	ctx := testutil.Ctx(t)
	if err := s.Set(ctx, sysconf.KeySMTPPass, "p@ss-word"); err != nil {
		t.Fatal(err)
	}
	row, err := store.SysConfigGet(ctx, d.Pool, sysconf.KeySMTPPass)
	if err != nil || !row.IsSecret || !secret.IsSealed(row.V) || strings.Contains(row.V, "p@ss") {
		t.Fatalf("密文项必须加密落库：%+v %v", row, err)
	}
	if s.GetString(ctx, sysconf.KeySMTPPass) != "p@ss-word" {
		t.Fatal("读取应自动解密")
	}
	// 设置页不回显；隐藏项不出现
	var found bool
	for _, it := range s.Items(ctx) {
		if it.Key == sysconf.KeyPlatformPrivateKey || it.Key == sysconf.KeyPlatformPublicKey {
			t.Errorf("隐藏项不应出现在设置页：%s", it.Key)
		}
		if it.Key == sysconf.KeySMTPPass {
			found = true
			if it.Value != "" || !it.IsSet {
				t.Errorf("密文项不应回显：%+v", it)
			}
		}
		if it.Key == sysconf.KeySMTPPort && (it.Value != "465" || it.IsSet) {
			t.Errorf("未设置项应展示默认值：%+v", it)
		}
	}
	if !found {
		t.Fatal("设置页缺少 smtp_pass")
	}
	// 原样提交空串 = 保持不变
	if err := s.SetMany(ctx, map[string]string{sysconf.KeySMTPPass: "", sysconf.KeySMTPHost: "smtp.example.com"}); err != nil {
		t.Fatal(err)
	}
	if s.GetString(ctx, sysconf.KeySMTPPass) != "p@ss-word" || s.GetString(ctx, sysconf.KeySMTPHost) != "smtp.example.com" {
		t.Fatal("空串不应清空密文项")
	}
	if err := s.Clear(ctx, sysconf.KeySMTPPass); err != nil || s.GetString(ctx, sysconf.KeySMTPPass) != "" {
		t.Fatalf("Clear 应清空密文项：%v", err)
	}
	// 换了主密钥：解密失败的项被忽略，不影响其它配置，也不 panic
	_ = s.Set(ctx, sysconf.KeySMTPPass, "again")
	otherBox, _ := secret.New([]byte("another-master-key-32-bytes-long"))
	s2 := sysconf.New(sysconf.Deps{Pool: d.Pool, Secret: otherBox})
	if s2.GetString(ctx, sysconf.KeySMTPPass) != "" || s2.GetString(ctx, sysconf.KeySMTPHost) != "smtp.example.com" {
		t.Fatal("主密钥不符时应忽略该密文项")
	}
}

func TestCacheTTLAndInvalidation(t *testing.T) {
	s, d, clock := newSvc(t)
	ctx := testutil.Ctx(t)
	if s.GetString(ctx, sysconf.KeySiteName) != "GoePay" {
		t.Fatal("初始值")
	}
	// 绕过服务直接改库：TTL 内读到旧值
	_ = store.SysConfigSet(ctx, d.Pool, sysconf.KeySiteName, "直接改库", false)
	if s.GetString(ctx, sysconf.KeySiteName) != "GoePay" {
		t.Fatal("TTL 内应命中缓存")
	}
	// TTL 过后：读取立即返回旧值（不在调用方路径上访问数据库），后台刷新完成后读到新值
	clock.Advance(sysconf.CacheTTL + time.Second)
	if v := s.GetString(ctx, sysconf.KeySiteName); v != "GoePay" && v != "直接改库" {
		t.Fatalf("TTL 过后应返回旧值或新值：%q", v)
	}
	waitFor(t, func() bool { return s.GetString(ctx, sysconf.KeySiteName) == "直接改库" }, "TTL 过后应在后台重新加载")

	// 另一个进程（共享 Redis 与库）修改后，经 Pub/Sub 立即失效
	other := sysconf.New(sysconf.Deps{Pool: d.Pool, Cache: d.Cache, Secret: d.Secret, Now: clock.Now})
	stop := s.Start(ctx)
	defer stop()
	if err := other.Set(ctx, sysconf.KeySiteName, "广播更新"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return s.GetString(ctx, sysconf.KeySiteName) == "广播更新" }, "未收到失效广播")

	// 数据库不可用：继续用旧快照；全新进程则回落默认值
	clock.Advance(sysconf.CacheTTL + time.Second)
	d.Pool.Close()
	if s.GetString(ctx, sysconf.KeySiteName) != "广播更新" {
		t.Fatal("数据库不可用时应使用旧快照")
	}
	fresh := sysconf.New(sysconf.Deps{Pool: d.Pool, Secret: d.Secret})
	if fresh.GetString(ctx, sysconf.KeySiteName) != "GoePay" || fresh.GetInt(ctx, sysconf.KeyOrderExpireMinutes) != 30 {
		t.Fatal("无快照时应回落默认值")
	}
}

func TestPlatformKeys(t *testing.T) {
	s, d, _ := newSvc(t)
	ctx := testutil.Ctx(t)

	if _, err := s.PlatformPrivateKey(ctx); err == nil {
		t.Fatal("尚未生成时应报错")
	}
	// 多进程同时首次启动：只生成一对
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc := sysconf.New(sysconf.Deps{Pool: d.Pool, Secret: d.Secret})
			if err := svc.EnsurePlatformKeys(context.Background()); err != nil {
				t.Errorf("EnsurePlatformKeys: %v", err)
			}
		}()
	}
	wg.Wait()
	s.Invalidate(ctx)

	priv, err := s.PlatformPrivateKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pubStr := s.PlatformPublicKey(ctx)
	pub, err := sign.ParsePublicKey(pubStr)
	if err != nil || !priv.PublicKey.Equal(pub) {
		t.Fatalf("公私钥必须配对：%v", err)
	}
	row, _ := store.SysConfigGet(ctx, d.Pool, sysconf.KeyPlatformPrivateKey)
	if !row.IsSecret || !secret.IsSealed(row.V) {
		t.Fatal("平台私钥必须加密落库")
	}
	// 再次调用不会更换
	if err := s.EnsurePlatformKeys(ctx); err != nil {
		t.Fatal(err)
	}
	s.Invalidate(ctx)
	if s.PlatformPublicKey(ctx) != pubStr {
		t.Fatal("已存在时不应重新生成")
	}
	if again, _ := s.PlatformPrivateKey(ctx); again != priv {
		t.Fatal("解析结果应被缓存")
	}

	// 覆盖：必须配对
	p1, pub1, _ := sign.GenerateKeyPair(2048)
	_, pub2, _ := sign.GenerateKeyPair(2048)
	if err := s.SetPlatformKeys(ctx, p1, pub2); err == nil {
		t.Fatal("不配对的密钥应被拒绝")
	}
	if err := s.SetPlatformKeys(ctx, "garbage", pub1); err == nil {
		t.Fatal("非法私钥应被拒绝")
	}
	pem1, _ := sign.ToPEM(pub1, "PUBLIC KEY")
	if err := s.SetPlatformKeys(ctx, p1, pem1); err != nil {
		t.Fatal(err)
	}
	if s.PlatformPublicKey(ctx) != pub1 {
		t.Fatal("公钥应规整为 base64 DER 后保存")
	}
	newPriv, err := s.PlatformPrivateKey(ctx)
	if err != nil || newPriv == priv {
		t.Fatalf("覆盖后应返回新私钥：%v", err)
	}
	sig, _ := sign.RSASign("a=1", newPriv)
	newPub, _ := sign.ParsePublicKey(pub1)
	if sign.RSAVerify("a=1", sig, newPub) != nil {
		t.Fatal("新密钥对签名验签失败")
	}
}

func waitFor(t *testing.T, ok func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal(msg)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 回归（安全审查 C4）：站点地址按 URL 校验并规整；操作日志保留期有 90 天下限，存量的过小值读取时按下限执行。
// 修复前 site_url 是不校验的字符串，cleanup_log_days 可以设成 1。
func TestSiteURLAndRetentionFloor(t *testing.T) {
	s, d, _ := newSvc(t)
	ctx := testutil.Ctx(t)

	for _, bad := range []string{
		"pay.example.com", "//pay.example.com", "javascript:alert(1)", "mailto:a@example.com", "ftp://pay.example.com", "https://",
		"https://user:pw@pay.example.com", "https://pay.example.com?x=1", "https://pay.example.com/#frag", "https://pay.example.com/?",
		"https://pay.example.com//evil.example.net", "https://pay.example .com", "https://pay.example.com\\@evil.example.net",
	} {
		if be, ok := model.AsBizError(s.Set(ctx, sysconf.KeySiteURL, bad)); !ok || be.HTTPStatus != 400 {
			t.Errorf("site_url=%q 应返回 400", bad)
		}
	}
	for in, want := range map[string]string{
		"https://pay.example.com":          "https://pay.example.com",
		" https://pay.example.com/ ":       "https://pay.example.com",
		"http://127.0.0.1:8080/":           "http://127.0.0.1:8080",
		"https://pay.example.com/gateway/": "https://pay.example.com/gateway",
		"":                                 "",
	} {
		if err := s.Set(ctx, sysconf.KeySiteURL, in); err != nil {
			t.Errorf("site_url=%q 应通过：%v", in, err)
			continue
		}
		if got := s.GetString(ctx, sysconf.KeySiteURL); got != want {
			t.Errorf("site_url=%q 规整后应为 %q，实际 %q", in, want, got)
		}
	}

	if be, ok := model.AsBizError(s.Set(ctx, sysconf.KeyCleanupLogDays, "89")); !ok || be.HTTPStatus != 400 {
		t.Fatal("操作日志保留期不能小于 90 天")
	}
	if err := s.Set(ctx, sysconf.KeyCleanupLogDays, "90"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set(ctx, sysconf.KeyCleanupNotifyDays, "1"); err != nil {
		t.Fatalf("其它清理项的下限不变：%v", err)
	}
	// 存量值（升级前保存的、导入的、直接改库的）低于下限：读取与展示都按下限
	if err := store.SysConfigSet(ctx, d.Pool, sysconf.KeyCleanupLogDays, "3", false); err != nil {
		t.Fatal(err)
	}
	s.Invalidate(ctx)
	if got := s.GetInt(ctx, sysconf.KeyCleanupLogDays); got != 90 {
		t.Fatalf("低于下限的存量值应按 90 执行：%d", got)
	}
	for _, it := range s.Items(ctx) {
		if it.Key == sysconf.KeyCleanupLogDays && it.Value != "90" {
			t.Fatalf("设置页应展示实际生效的值：%q", it.Value)
		}
	}
}
