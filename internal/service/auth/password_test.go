package auth

import (
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestHashAndVerifyArgon2(t *testing.T) {
	h, err := HashPassword("correct horse 电池")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("应为标准 PHC 格式：%s", h)
	}
	h2, _ := HashPassword("correct horse 电池")
	if h == h2 {
		t.Fatal("同一口令两次哈希应不同（随机盐）")
	}
	if ok, rehash := VerifyPassword(h, "correct horse 电池", ""); !ok || rehash {
		t.Fatalf("ok=%v rehash=%v", ok, rehash)
	}
	for _, wrong := range []string{"", "correct horse", "correct horse 电池 ", "Correct horse 电池"} {
		if ok, _ := VerifyPassword(h, wrong, ""); ok {
			t.Errorf("%q 不应通过", wrong)
		}
	}
}

func TestVerifyArgon2NeedsRehashWhenParamsDiffer(t *testing.T) {
	// 用较弱参数生成的哈希（模拟调参前的旧哈希）：仍可校验，但提示升级
	h := makeArgon2(t, "pw123456", 4096, 1, 1)
	if ok, rehash := VerifyPassword(h, "pw123456", ""); !ok || !rehash {
		t.Fatalf("旧参数哈希：ok=%v rehash=%v", ok, rehash)
	}
	// 不带前导 $ 的写法也接受，并提示升级为标准格式
	cur, _ := HashPassword("pw123456")
	if ok, rehash := VerifyPassword(strings.TrimPrefix(cur, "$"), "pw123456", ""); !ok || !rehash {
		t.Fatalf("无前导 $：ok=%v rehash=%v", ok, rehash)
	}
}

func TestVerifyRejectsMalformedAndHostileHashes(t *testing.T) {
	bad := []string{
		"", "plain-text-password", "$argon2id$", "$argon2id$v=19$m=19456,t=2,p=1$onlysalt",
		"$argon2id$v=18$m=19456,t=2,p=1$c29tZXNhbHQxMjM0NTY$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2id$v=19$m=4294967295,t=2,p=1$c29tZXNhbHQxMjM0NTY$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",  // 内存炸弹
		"$argon2id$v=19$m=19456,t=4000000,p=1$c29tZXNhbHQxMjM0NTY$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", // CPU 炸弹
		"$argon2id$v=19$m=19456,t=2,p=0$c29tZXNhbHQxMjM0NTY$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$argon2i$v=19$m=19456,t=2,p=1$c29tZXNhbHQxMjM0NTY$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		"$1$md5crypt$abcdefg", "epaymd5$", "epaymd5$tooshort", "!",
	}
	for _, h := range bad {
		if ok, _ := VerifyPassword(h, "anything", "1000"); ok {
			t.Errorf("%q 不应通过校验", h)
		}
		if ok, _ := VerifyPassword(h, "", "1000"); ok {
			t.Errorf("%q 对空口令不应通过校验", h)
		}
	}
}

func TestVerifyBcrypt(t *testing.T) {
	// 由 PHP password_hash('admin888', PASSWORD_DEFAULT) 生成的 $2y$ 哈希（虚构口令）
	const phpHash = "$2y$10$kgZaiWdWcyVDuTZzLUTtJOa9R5.jHamoXDzov8PdviOMPKRUzVyTe"
	if ok, rehash := VerifyPassword(phpHash, "admin888", ""); !ok || !rehash {
		t.Fatalf("PHP bcrypt：ok=%v rehash=%v", ok, rehash)
	}
	if ok, _ := VerifyPassword(phpHash, "admin889", ""); ok {
		t.Fatal("错误口令不应通过")
	}
	goHash, _ := bcrypt.GenerateFromPassword([]byte("s3cret-pw"), bcrypt.MinCost)
	if ok, rehash := VerifyPassword(string(goHash), "s3cret-pw", ""); !ok || !rehash {
		t.Fatalf("$2a$：ok=%v rehash=%v", ok, rehash)
	}
}

// 对照向量由 PHP 按易支付旧商户口令算法 md5(md5(pwd) . md5('1277180438' . uid)) 生成（虚构口令）。
func TestVerifyLegacyMD5(t *testing.T) {
	vectors := []struct{ pw, uid, hash string }{
		{"123456", "1000", "56fab21a152e0b5bc010b0d6e6e8c379"},
		{"P@ss 中文!", "1023", "1468bdabda734ba6c9d6072dcfc6d6d5"},
		{"", "1", "8bfd954f16b4f80bdba717a43f780c45"},
	}
	for _, v := range vectors {
		if got := LegacyMD5Hash(v.pw, v.uid); got != v.hash {
			t.Errorf("LegacyMD5Hash(%q,%q)=%s，期望 %s", v.pw, v.uid, got, v.hash)
		}
		ok, rehash := VerifyPassword(LegacyMD5Prefix+v.hash, v.pw, v.uid)
		if !ok || !rehash {
			t.Errorf("旧哈希应通过并提示升级：%+v ok=%v rehash=%v", v, ok, rehash)
		}
		// 大写 hex 同样接受
		if ok, _ := VerifyPassword(LegacyMD5Prefix+strings.ToUpper(v.hash), v.pw, v.uid); !ok {
			t.Errorf("大写 hex 应通过：%+v", v)
		}
	}
	h := LegacyMD5Prefix + vectors[0].hash
	if ok, _ := VerifyPassword(h, "123457", "1000"); ok {
		t.Error("错误口令不应通过")
	}
	if ok, _ := VerifyPassword(h, "123456", "1001"); ok {
		t.Error("盐（商户 ID）不同不应通过")
	}
	if ok, _ := VerifyPassword(h, "123456", ""); ok {
		t.Error("缺少盐不应通过")
	}
	// 不带前缀的裸 MD5 不被当作任何已知格式
	if ok, _ := VerifyPassword(vectors[0].hash, "123456", "1000"); ok {
		t.Error("裸 MD5 不应通过")
	}
}

func TestValidatePassword(t *testing.T) {
	for _, ok := range []string{"12345678", "密码密码密码密码", strings.Repeat("a", 128)} {
		if err := ValidatePassword(ok); err != nil {
			t.Errorf("%q 应合法：%v", ok, err)
		}
	}
	for _, bad := range []string{"", "1234567", "        ", strings.Repeat("a", 129)} {
		if err := ValidatePassword(bad); err == nil {
			t.Errorf("%q 应不合法", bad)
		}
	}
}

func TestDummyVerifyDoesNotPanic(t *testing.T) {
	DummyVerify("whatever")
	if ok, _ := VerifyPassword(dummyHash, "goepay-dummy-password", ""); !ok {
		t.Fatal("dummyHash 应是合法哈希")
	}
}

func BenchmarkHashPassword(b *testing.B) {
	for b.Loop() {
		if _, err := HashPassword("benchmark-password"); err != nil {
			b.Fatal(err)
		}
	}
}

// 回归（安全审查 L-6）：导入的易支付旧口令（无慢哈希的 MD5）在导入时包装为 argon2id，
// 数据库泄露时不能直接用 MD5 撞库；校验按「易支付 MD5 → argon2id」进行，通过后提示升级为标准 argon2id。
func TestWrapLegacyMD5(t *testing.T) {
	const pw, uid = "123456", "1000"
	md := LegacyMD5Hash(pw, uid)
	for _, in := range []string{LegacyMD5Prefix + md, md, LegacyMD5Prefix + strings.ToUpper(md)} {
		w, err := WrapLegacyMD5(in)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(w, LegacyWrappedPrefix+"argon2id$") || strings.Contains(w, md) {
			t.Fatalf("包装结果不对（不能含原 MD5）：%s", w)
		}
		if ok, rehash := VerifyPassword(w, pw, uid); !ok || !rehash {
			t.Fatalf("包装后的哈希应通过并提示升级：ok=%v rehash=%v", ok, rehash)
		}
		if ok, _ := VerifyPassword(w, "123457", uid); ok {
			t.Fatal("错误口令不应通过")
		}
		if ok, _ := VerifyPassword(w, pw, "1001"); ok {
			t.Fatal("盐（商户 ID）不同不应通过")
		}
		// 拿到包装后的哈希，用 MD5 值本身当口令也不能通过
		if ok, _ := VerifyPassword(w, md, uid); ok {
			t.Fatal("MD5 值不能当口令")
		}
	}
	for _, bad := range []string{"", "argon2id$x", LegacyMD5Prefix + "xyz", strings.Repeat("g", 32)} {
		if _, err := WrapLegacyMD5(bad); err == nil {
			t.Errorf("%q 不是旧哈希，应报错", bad)
		}
	}
}

// 回归（安全审查 M-3）：argon2id 计算受并发上限约束——名额占满时新的计算排队等待，而不是再占一份内存。
func TestArgonConcurrencyBounded(t *testing.T) {
	h, _ := HashPassword("s3cret-pw")
	if cap(argonSem) < 2 {
		t.Fatalf("并发上限至少为 2：%d", cap(argonSem))
	}
	for i := 0; i < cap(argonSem); i++ {
		argonSem <- struct{}{}
	}
	done := make(chan bool, 1)
	go func() {
		ok, _ := VerifyPassword(h, "s3cret-pw", "")
		done <- ok
	}()
	select {
	case <-done:
		t.Fatal("名额占满时 argon2id 计算应排队")
	case <-time.After(150 * time.Millisecond):
	}
	<-argonSem // 释放一个名额
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("口令应通过")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("释放名额后应完成计算")
	}
	for i := 1; i < cap(argonSem); i++ {
		<-argonSem
	}
}
