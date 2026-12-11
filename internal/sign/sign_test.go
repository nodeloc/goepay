package sign

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
)

// phpVectors 是由 PHP 8.2 按易支付协议签名规则生成的对照向量（虚构数据），用来保证与 PHP 端逐字节一致。
type phpVectors struct {
	Sign map[string]struct {
		Params  map[string]string `json:"params"`
		Content string            `json:"content"`
		MD5     string            `json:"md5"`
	} `json:"sign"`
	RSA struct {
		PrivateKey string `json:"private_key"`
		PublicKey  string `json:"public_key"`
		PrivatePEM string `json:"private_pem"`
		PublicPEM  string `json:"public_pem"`
		Content    string `json:"content"`
		Sign       string `json:"sign"`
	} `json:"rsa"`
}

const phpMD5Key = "Abc123KEYxyz0987654321qwertyuiop"

func loadVectors(t testing.TB) *phpVectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/php_vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v phpVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Sign) < 5 || v.RSA.Sign == "" {
		t.Fatal("测试向量不完整")
	}
	return &v
}

func TestContentMatchesPHP(t *testing.T) {
	v := loadVectors(t)
	for name, c := range v.Sign {
		if got := Content(c.Params); got != c.Content {
			t.Errorf("%s: 待签名串不一致\n got: %q\nwant: %q", name, got, c.Content)
		}
		if got := MD5(c.Params, phpMD5Key); got != c.MD5 {
			t.Errorf("%s: MD5 不一致 got=%s want=%s", name, got, c.MD5)
		}
		if !VerifyMD5(c.Params, phpMD5Key, c.MD5) {
			t.Errorf("%s: VerifyMD5 应通过", name)
		}
	}
}

func TestContentRules(t *testing.T) {
	cases := []struct {
		name   string
		params map[string]string
		want   string
	}{
		{"空表", map[string]string{}, ""},
		{"nil", nil, ""},
		{"剔除 sign 与 sign_type", map[string]string{"a": "1", "sign": "s", "sign_type": "MD5"}, "a=1"},
		{"空值剔除", map[string]string{"a": "", "b": "2"}, "b=2"},
		{"数值 0 不是空值", map[string]string{"n": "0", "m": "0.00"}, "m=0.00&n=0"},
		{"空格不是空值", map[string]string{"s": " "}, "s= "},
		{"值不做 URL 编码", map[string]string{"u": "http://shop.example.com/?x=1&y=2", "n": "中文 +%"}, "n=中文 +%&u=http://shop.example.com/?x=1&y=2"},
		{"大写在小写前、下划线在两者之间", map[string]string{"b": "1", "B": "2", "_": "3", "a": "4"}, "B=2&_=3&a=4&b=1"},
		{"前缀短者在前", map[string]string{"ab": "1", "a": "2", "abc": "3"}, "a=2&ab=1&abc=3"},
		{"数组型 key 剔除", map[string]string{"a[]": "1", "b[k]": "2", "c": "3"}, "c=3"},
		{"Sign 大小写敏感", map[string]string{"Sign": "x", "SIGN_TYPE": "y"}, "SIGN_TYPE=y&Sign=x"},
	}
	for _, tc := range cases {
		if got := Content(tc.params); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestFromValuesFollowsPHP(t *testing.T) {
	v := url.Values{
		"a":     {"first", "last"},
		"arr[]": {"1", "2"},
		"m[k]":  {"x"},
		"e":     {""},
		"none":  {},
		"b":     {"2"},
	}
	m := FromValues(v)
	if m["a"] != "last" {
		t.Errorf("同名参数应取最后一个：%q", m["a"])
	}
	if _, ok := m["arr[]"]; ok {
		t.Error("数组参数应丢弃")
	}
	if _, ok := m["none"]; ok {
		t.Error("无值参数应丢弃")
	}
	if got := ContentValues(v); got != "a=last&b=2" {
		t.Errorf("got %q", got)
	}
}

func TestVerifyMD5(t *testing.T) {
	p := map[string]string{"pid": "1001", "money": "1.00", "name": "测试"}
	key := "k3yk3yk3yk3yk3yk3yk3yk3yk3yk3yk3"
	sig := MD5(p, key)
	if len(sig) != 32 || sig != strings.ToLower(sig) {
		t.Fatalf("签名应为 32 位小写 hex：%q", sig)
	}
	if !VerifyMD5(p, key, sig) {
		t.Fatal("正确签名应通过")
	}
	p2 := map[string]string{"pid": "1001", "money": "1.00", "name": "测试", "sign": sig, "sign_type": "MD5"}
	if !VerifyMD5(p2, key, sig) {
		t.Fatal("参数表里带 sign/sign_type 不影响结果")
	}
	bad := []struct {
		name string
		p    map[string]string
		key  string
		sig  string
	}{
		{"大写签名", p, key, strings.ToUpper(sig)},
		{"错误 key", p, key + "x", sig},
		{"空 key", p, "", md5Hex(Content(p))},
		{"空签名", p, key, ""},
		{"截断", p, key, sig[:31]},
		{"篡改金额", map[string]string{"pid": "1001", "money": "100.00", "name": "测试"}, key, sig},
		{"多出参数", map[string]string{"pid": "1001", "money": "1.00", "name": "测试", "x": "1"}, key, sig},
	}
	for _, tc := range bad {
		if VerifyMD5(tc.p, tc.key, tc.sig) {
			t.Errorf("%s: 不应通过", tc.name)
		}
	}
}

func TestRSAMatchesPHP(t *testing.T) {
	v := loadVectors(t)
	priv, err := ParsePrivateKey(v.RSA.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublicKey(v.RSA.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	// PHP 签的 Go 能验
	if err := RSAVerify(v.RSA.Content, v.RSA.Sign, pub); err != nil {
		t.Fatalf("PHP 签名验签失败：%v", err)
	}
	// PKCS#1 v1.5 是确定性签名：Go 的输出必须与 PHP 逐字节一致
	got, err := RSASign(v.RSA.Content, priv)
	if err != nil {
		t.Fatal(err)
	}
	if got != v.RSA.Sign {
		t.Fatalf("Go 签名与 PHP 不一致\n got: %s\nwant: %s", got, v.RSA.Sign)
	}
	// 参数表接口
	params := v.Sign["special"].Params
	s2, err := RSA(params, priv)
	if err != nil || s2 != v.RSA.Sign {
		t.Fatalf("RSA(params) 不一致：%v", err)
	}
	if !VerifyRSA(params, pub, v.RSA.Sign) {
		t.Fatal("VerifyRSA 应通过")
	}
	// URL 传输把 + 变成空格后仍可验
	if strings.Contains(v.RSA.Sign, "+") {
		if err := RSAVerify(v.RSA.Content, strings.ReplaceAll(v.RSA.Sign, "+", " "), pub); err != nil {
			t.Errorf("+ 被还原成空格的签名应可验：%v", err)
		}
	}
	// 带 PEM 头的写法同样可解析，且与 base64 DER 是同一把钥匙
	priv2, err := ParsePrivateKey(v.RSA.PrivatePEM)
	if err != nil || !priv2.Equal(priv) {
		t.Fatalf("PEM 私钥解析：%v", err)
	}
	pub2, err := ParsePublicKey(v.RSA.PublicPEM)
	if err != nil || !pub2.Equal(pub) {
		t.Fatalf("PEM 公钥解析：%v", err)
	}
}

func TestRSAVerifyRejects(t *testing.T) {
	v := loadVectors(t)
	pub, _ := ParsePublicKey(v.RSA.PublicKey)
	_, otherPubB64, err := GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	otherPub, _ := ParsePublicKey(otherPubB64)

	raw, _ := base64.StdEncoding.DecodeString(v.RSA.Sign)
	raw[10] ^= 0x01
	cases := map[string]error{
		"内容被改":     RSAVerify(v.RSA.Content+"x", v.RSA.Sign, pub),
		"签名被改":     RSAVerify(v.RSA.Content, base64.StdEncoding.EncodeToString(raw), pub),
		"别人的公钥":    RSAVerify(v.RSA.Content, v.RSA.Sign, otherPub),
		"非 base64": RSAVerify(v.RSA.Content, "***", pub),
		"空签名":      RSAVerify(v.RSA.Content, "", pub),
	}
	for name, err := range cases {
		if !errors.Is(err, ErrVerify) {
			t.Errorf("%s: 应返回 ErrVerify，实际 %v", name, err)
		}
	}
	if VerifyRSA(map[string]string{"a": "1"}, pub, "") || VerifyRSA(map[string]string{"a": "1"}, nil, v.RSA.Sign) {
		t.Error("空签名 / 空公钥不应通过")
	}
}

func TestKeyFormats(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, _ := x509.MarshalPKCS8PrivateKey(key)
	pkcs1 := x509.MarshalPKCS1PrivateKey(key)
	pkix, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	pubPKCS1 := x509.MarshalPKCS1PublicKey(&key.PublicKey)
	b64 := base64.StdEncoding.EncodeToString
	wrap := func(s string) string { // 模拟商户粘贴时带换行与空白
		var b strings.Builder
		for i := 0; i < len(s); i += 64 {
			end := min(i+64, len(s))
			b.WriteString(s[i:end] + "\r\n ")
		}
		return b.String()
	}

	privInputs := map[string]string{
		"PKCS8 base64":     b64(pkcs8),
		"PKCS8 base64 带换行": wrap(b64(pkcs8)),
		"PKCS1 base64":     b64(pkcs1),
		"PKCS8 PEM":        string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})),
		"PKCS1 PEM":        string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: pkcs1})),
		"无填充 base64":       strings.TrimRight(b64(pkcs8), "="),
	}
	for name, in := range privInputs {
		got, err := ParsePrivateKey(in)
		if err != nil || !got.Equal(key) {
			t.Errorf("私钥 %s 解析失败：%v", name, err)
		}
	}
	pubInputs := map[string]string{
		"PKIX base64":     b64(pkix),
		"PKIX base64 带换行": wrap(b64(pkix)),
		"PKCS1 base64":    b64(pubPKCS1),
		"PKIX PEM":        string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pkix})),
		"PKCS1 PEM":       string(pem.EncodeToMemory(&pem.Block{Type: "RSA PUBLIC KEY", Bytes: pubPKCS1})),
	}
	for name, in := range pubInputs {
		got, err := ParsePublicKey(in)
		if err != nil || !got.Equal(&key.PublicKey) {
			t.Errorf("公钥 %s 解析失败：%v", name, err)
		}
		norm, err := NormalizePublicKey(in)
		if err != nil || norm != b64(pkix) {
			t.Errorf("公钥 %s 规整结果不是 PKIX base64：%v", name, err)
		}
	}

	for _, bad := range []string{"", "   ", "not-base64!!", b64([]byte("garbage")), "-----BEGIN PUBLIC KEY-----\nxx\n-----END PUBLIC KEY-----"} {
		if _, err := ParsePrivateKey(bad); !errors.Is(err, ErrInvalidPrivateKey) {
			t.Errorf("私钥 %q 应返回 ErrInvalidPrivateKey，实际 %v", bad, err)
		}
		if _, err := ParsePublicKey(bad); !errors.Is(err, ErrInvalidPublicKey) {
			t.Errorf("公钥 %q 应返回 ErrInvalidPublicKey，实际 %v", bad, err)
		}
	}
	// 把公钥当私钥用、把私钥当公钥用
	if _, err := ParsePrivateKey(b64(pkix)); !errors.Is(err, ErrInvalidPrivateKey) {
		t.Errorf("公钥不能当私钥：%v", err)
	}
	if _, err := ParsePublicKey(b64(pkcs8)); !errors.Is(err, ErrInvalidPublicKey) {
		t.Errorf("私钥不能当公钥：%v", err)
	}
	// 弱密钥拒绝
	weak, _ := rsa.GenerateKey(rand.Reader, 1024)
	weakPub, _ := x509.MarshalPKIXPublicKey(&weak.PublicKey)
	if _, err := ParsePublicKey(b64(weakPub)); !errors.Is(err, ErrWeakKey) {
		t.Errorf("1024 位公钥应被拒绝：%v", err)
	}
	if _, err := ParsePrivateKey(b64(x509.MarshalPKCS1PrivateKey(weak))); !errors.Is(err, ErrWeakKey) {
		t.Errorf("1024 位私钥应被拒绝：%v", err)
	}
}

func TestGenerateKeyPair(t *testing.T) {
	privB64, pubB64, err := GenerateKeyPair(0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(privB64+pubB64, "-\n ") {
		t.Fatal("应为无 PEM 头、无换行的 base64")
	}
	priv, err := ParsePrivateKey(privB64)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublicKey(pubB64)
	if err != nil {
		t.Fatal(err)
	}
	if priv.N.BitLen() != 2048 || !priv.PublicKey.Equal(pub) {
		t.Fatal("密钥对不匹配或位数不对")
	}
	// 私钥必须是 PKCS#8（与 PHP openssl 导出的 PRIVATE KEY 一致）
	der, _ := base64.StdEncoding.DecodeString(privB64)
	if _, err := x509.ParsePKCS8PrivateKey(der); err != nil {
		t.Fatalf("私钥应为 PKCS#8：%v", err)
	}
	params := map[string]string{"pid": "1001", "timestamp": "1721206072", "money": "1.00"}
	sig, err := RSA(params, priv)
	if err != nil || !VerifyRSA(params, pub, sig) {
		t.Fatalf("自签自验失败：%v", err)
	}
	pemText, err := ToPEM(pubB64, "PUBLIC KEY")
	if err != nil || !strings.HasPrefix(pemText, "-----BEGIN PUBLIC KEY-----\n") {
		t.Fatalf("ToPEM：%q %v", pemText, err)
	}
	if _, err := ToPEM("***", "PUBLIC KEY"); err == nil {
		t.Fatal("非法输入应报错")
	}
}

// ---------------------------------------------------------------- benchmark

var benchParams = map[string]string{
	"pid": "1001", "type": "alipay", "out_trade_no": "T202401020001",
	"notify_url": "https://shop.example.com/pay/notify", "return_url": "https://shop.example.com/pay/return",
	"name": "VIP会员", "money": "1.00", "param": "", "clientip": "203.0.113.7",
	"timestamp": "1721206072", "sign_type": "RSA",
}

func BenchmarkContent(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = Content(benchParams)
	}
}

func BenchmarkMD5Sign(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = MD5(benchParams, phpMD5Key)
	}
}

func BenchmarkMD5Verify(b *testing.B) {
	sig := MD5(benchParams, phpMD5Key)
	b.ReportAllocs()
	for b.Loop() {
		if !VerifyMD5(benchParams, phpMD5Key, sig) {
			b.Fatal("verify failed")
		}
	}
}

func BenchmarkRSASign(b *testing.B) {
	v := loadVectors(b)
	priv, _ := ParsePrivateKey(v.RSA.PrivateKey)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := RSA(benchParams, priv); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRSAVerify(b *testing.B) {
	v := loadVectors(b)
	priv, _ := ParsePrivateKey(v.RSA.PrivateKey)
	pub, _ := ParsePublicKey(v.RSA.PublicKey)
	sig, _ := RSA(benchParams, priv)
	b.ReportAllocs()
	for b.Loop() {
		if !VerifyRSA(benchParams, pub, sig) {
			b.Fatal("verify failed")
		}
	}
}

func BenchmarkParsePublicKey(b *testing.B) {
	v := loadVectors(b)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := ParsePublicKey(v.RSA.PublicKey); err != nil {
			b.Fatal(err)
		}
	}
}
