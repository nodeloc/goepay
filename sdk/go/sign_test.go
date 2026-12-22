package goepay

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// vectors 是四种语言的 SDK 共用的签名测试向量（sdk/testdata/vectors.json，其中的密钥仅供测试）。
type vectors struct {
	MD5Key string `json:"md5_key"`
	RSA    struct {
		Merchant             keyPair `json:"merchant"`
		Platform             keyPair `json:"platform"`
		MerchantPrivatePEM   string  `json:"merchant_private_pem"`
		PlatformPublicPEM    string  `json:"platform_public_pem"`
		MerchantPrivatePKCS1 string  `json:"merchant_private_pkcs1"`
		PlatformPublicPKCS1  string  `json:"platform_public_pkcs1"`
	} `json:"rsa"`
	SignCases []struct {
		Name    string `json:"name"`
		Params  Params `json:"params"`
		Content string `json:"content"`
		MD5     string `json:"md5"`
		MD5Key  string `json:"md5_key"`
		RSA     string `json:"rsa"`
	} `json:"sign_cases"`
	NotifyCases []struct {
		Name  string `json:"name"`
		Query string `json:"query"`
		Valid bool   `json:"valid"`
	} `json:"notify_cases"`
	ResponseCases []struct {
		Name    string `json:"name"`
		Body    string `json:"body"`
		Content string `json:"content"`
		Valid   bool   `json:"valid"`
	} `json:"response_cases"`
}

type keyPair struct {
	PrivateKey string `json:"private_key"`
	PublicKey  string `json:"public_key"`
}

func loadVectors(t testing.TB) *vectors {
	t.Helper()
	raw, err := os.ReadFile("../testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var v vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.SignCases) < 10 || len(v.NotifyCases) < 10 || len(v.ResponseCases) < 5 {
		t.Fatal("测试向量不完整")
	}
	return &v
}

func with(p Params, kv ...string) Params {
	out := make(Params, len(p)+len(kv)/2)
	for k, v := range p {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func TestSignVectors(t *testing.T) {
	v := loadVectors(t)
	priv, err := ParsePrivateKey(v.RSA.Merchant.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ParsePublicKey(v.RSA.Merchant.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range v.SignCases {
		key := c.MD5Key
		if key == "" {
			key = v.MD5Key
		}
		if got := SignContent(c.Params); got != c.Content {
			t.Errorf("%s：待签名串\n got %q\nwant %q", c.Name, got, c.Content)
		}
		if got := MD5Sign(c.Params, key); got != c.MD5 {
			t.Errorf("%s：MD5 got %s want %s", c.Name, got, c.MD5)
		}
		if !MD5Verify(with(c.Params, "sign", c.MD5), key) {
			t.Errorf("%s：MD5Verify 应通过", c.Name)
		}
		got, err := RSASign(c.Params, priv)
		if err != nil || got != c.RSA {
			t.Errorf("%s：RSA 签名不一致（err=%v）", c.Name, err)
		}
		if !RSAVerify(with(c.Params, "sign", c.RSA), pub) {
			t.Errorf("%s：RSAVerify 应通过", c.Name)
		}
	}
}

func TestKeyFormats(t *testing.T) {
	v := loadVectors(t)
	priv, err := ParsePrivateKey(v.RSA.MerchantPrivatePEM)
	if err != nil {
		t.Fatal(err)
	}
	c := v.SignCases[0]
	if got, _ := RSASign(c.Params, priv); got != c.RSA {
		t.Error("PEM 私钥的签名应与 Base64(DER) 一致")
	}
	if _, err := ParsePublicKey(v.RSA.PlatformPublicPEM); err != nil {
		t.Error(err)
	}
	// PKCS#1（OpenSSL 3 的 openssl pkey -outform DER 输出的格式）
	p1, err := ParsePrivateKey(v.RSA.MerchantPrivatePKCS1)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := RSASign(c.Params, p1); got != c.RSA {
		t.Error("PKCS#1 私钥的签名应与 PKCS#8 一致")
	}
	if _, err := ParsePublicKey(v.RSA.PlatformPublicPKCS1); err != nil {
		t.Error(err)
	}
	// 带换行、空白的 Base64 也能识别
	b64 := v.RSA.Platform.PublicKey
	if _, err := ParsePublicKey(" " + b64[:64] + "\n" + b64[64:] + "\r\n"); err != nil {
		t.Error(err)
	}
	const bad = "AAAASECRETSECRETSECRET"
	for _, s := range []string{"", bad, "-----BEGIN PRIVATE KEY-----\n" + bad + "\n-----END PRIVATE KEY-----"} {
		if _, err := ParsePrivateKey(s); err == nil || strings.Contains(err.Error(), bad) {
			t.Errorf("私钥 %q 应解析失败且错误信息不含密钥：%v", s, err)
		}
		if _, err := ParsePublicKey(s); err == nil || strings.Contains(err.Error(), bad) {
			t.Errorf("公钥 %q 应解析失败且错误信息不含密钥：%v", s, err)
		}
	}
	// 公钥、私钥不能互换
	if _, err := ParsePrivateKey(v.RSA.Merchant.PublicKey); err == nil {
		t.Error("公钥不应被当作私钥")
	}
	if _, err := ParsePublicKey(v.RSA.Merchant.PrivateKey); err == nil {
		t.Error("私钥不应被当作公钥")
	}
}

func TestVerifyRejectsTampering(t *testing.T) {
	v := loadVectors(t)
	c := v.SignCases[1]
	pub, _ := ParsePublicKey(v.RSA.Merchant.PublicKey)
	other, _ := ParsePublicKey(v.RSA.Platform.PublicKey)
	bad := []struct {
		name string
		ok   bool
	}{
		{"MD5 篡改金额", MD5Verify(with(c.Params, "sign", c.MD5, "money", "0.01"), v.MD5Key)},
		{"MD5 错误密钥", MD5Verify(with(c.Params, "sign", c.MD5), v.MD5Key+"x")},
		{"MD5 空密钥", MD5Verify(with(c.Params, "sign", c.MD5), "")},
		{"MD5 截断", MD5Verify(with(c.Params, "sign", c.MD5[:31]), v.MD5Key)},
		{"MD5 缺少签名", MD5Verify(c.Params, v.MD5Key)},
		{"MD5 大写", MD5Verify(with(c.Params, "sign", strings.ToUpper(c.MD5)), v.MD5Key)},
		{"RSA 篡改金额", RSAVerify(with(c.Params, "sign", c.RSA, "money", "0.01"), pub)},
		{"RSA 非 Base64", RSAVerify(with(c.Params, "sign", "not base64!"), pub)},
		{"RSA 错误公钥", RSAVerify(with(c.Params, "sign", c.RSA), other)},
		{"RSA 缺少签名", RSAVerify(c.Params, pub)},
		{"RSA 空公钥", RSAVerify(with(c.Params, "sign", c.RSA), nil)},
	}
	for _, b := range bad {
		if b.ok {
			t.Errorf("%s：不应通过", b.name)
		}
	}
}

func TestNotifyVectors(t *testing.T) {
	v := loadVectors(t)
	base := Config{BaseURL: "https://pay.example.com", PID: "1000"}
	both, rsaOnly, md5Only := base, base, base
	both.Key, both.PlatformPublicKey = v.MD5Key, v.RSA.Platform.PublicKey
	rsaOnly.PlatformPublicKey = v.RSA.Platform.PublicKey
	md5Only.Key = v.MD5Key
	cBoth, cRSA, cMD5 := mustClient(t, both), mustClient(t, rsaOnly), mustClient(t, md5Only)
	for _, c := range v.NotifyCases {
		p, err := ParamsFromQuery(c.Query)
		if err != nil {
			t.Fatal(err)
		}
		if got := cBoth.VerifyNotify(p); got != c.Valid {
			t.Errorf("%s：got %v want %v", c.Name, got, c.Valid)
		}
		// 没有配置对应密钥时一律不通过
		if got := cRSA.VerifyNotify(p); got != (c.Valid && p["sign_type"] == "RSA") {
			t.Errorf("%s（仅 RSA 配置）：got %v", c.Name, got)
		}
		if got := cMD5.VerifyNotify(p); got != (c.Valid && p["sign_type"] == "MD5") {
			t.Errorf("%s（仅 MD5 配置）：got %v", c.Name, got)
		}
	}
	// 平台密钥由所有商户共用：发给别的商户的真实通知不能通过
	other := base
	other.PID, other.Key, other.PlatformPublicKey = "1001", v.MD5Key, v.RSA.Platform.PublicKey
	cOther := mustClient(t, other)
	for _, c := range v.NotifyCases {
		if p, _ := ParamsFromQuery(c.Query); cOther.VerifyNotify(p) {
			t.Errorf("%s：发给商户 1000 的通知不应被商户 1001 接受", c.Name)
		}
	}
	if cBoth.VerifyNotify(nil) || cBoth.VerifyNotify(Params{}) {
		t.Error("空参数不应通过")
	}
}

func TestResponseVectors(t *testing.T) {
	v := loadVectors(t)
	pub, _ := ParsePublicKey(v.RSA.Platform.PublicKey)
	for _, c := range v.ResponseCases {
		_, p, err := ParseResponse([]byte(c.Body))
		if err != nil {
			t.Fatal(err)
		}
		if got := SignContent(p); got != c.Content {
			t.Errorf("%s：待签名串\n got %q\nwant %q", c.Name, got, c.Content)
		}
		if got := VerifyResponse([]byte(c.Body), pub); got != c.Valid {
			t.Errorf("%s：got %v want %v", c.Name, got, c.Valid)
		}
	}
	for _, body := range []string{"not json", "[]", "null", ""} {
		if VerifyResponse([]byte(body), pub) {
			t.Errorf("%q 不应通过", body)
		}
	}
}

func mustClient(t testing.TB, cfg Config) *Client {
	t.Helper()
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func BenchmarkMD5Sign(b *testing.B) {
	v := loadVectors(b)
	p := v.SignCases[10].Params
	for i := 0; i < b.N; i++ {
		MD5Sign(p, v.MD5Key)
	}
}
