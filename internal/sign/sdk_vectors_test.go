package sign

import (
	"bytes"
	"crypto/rsa"
	"encoding/json"
	"net/url"
	"os"
	"strings"
	"testing"
)

// sdkVectorsPath 是四种商户 SDK 共用的签名测试向量（sdk/testdata/generate.mjs 用独立实现生成，仅供测试）。
// 服务端直接拿它做对照，保证平台生成 / 校验的签名与 SDK 逐字节一致：任何一边改了规则，这里或 SDK 的测试就会失败。
const sdkVectorsPath = "../../sdk/testdata/vectors.json"

type sdkVectors struct {
	MD5Key string `json:"md5_key"`
	RSA    struct {
		Merchant struct {
			PrivateKey string `json:"private_key"`
			PublicKey  string `json:"public_key"`
		} `json:"merchant"`
		Platform struct {
			PrivateKey string `json:"private_key"`
			PublicKey  string `json:"public_key"`
		} `json:"platform"`
		MerchantPrivatePEM   string `json:"merchant_private_pem"`
		PlatformPublicPEM    string `json:"platform_public_pem"`
		MerchantPrivatePKCS1 string `json:"merchant_private_pkcs1"`
		PlatformPublicPKCS1  string `json:"platform_public_pkcs1"`
	} `json:"rsa"`
	SignCases []struct {
		Name    string            `json:"name"`
		Params  map[string]string `json:"params"`
		Content string            `json:"content"`
		MD5     string            `json:"md5"`
		RSA     string            `json:"rsa"`
		MD5Key  string            `json:"md5_key"`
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

type sdkKeys struct {
	merchantPriv *rsa.PrivateKey
	merchantPub  *rsa.PublicKey
	platformPriv *rsa.PrivateKey
	platformPub  *rsa.PublicKey
}

func loadSDKVectors(t *testing.T) (*sdkVectors, *sdkKeys) {
	t.Helper()
	raw, err := os.ReadFile(sdkVectorsPath)
	if err != nil {
		t.Fatalf("读取 SDK 测试向量失败：%v", err)
	}
	var v sdkVectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if v.MD5Key == "" || len(v.SignCases) < 10 || len(v.NotifyCases) < 5 || len(v.ResponseCases) < 3 {
		t.Fatal("SDK 测试向量不完整")
	}
	var k sdkKeys
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	k.merchantPriv, err = ParsePrivateKey(v.RSA.Merchant.PrivateKey)
	must(err)
	k.merchantPub, err = ParsePublicKey(v.RSA.Merchant.PublicKey)
	must(err)
	k.platformPriv, err = ParsePrivateKey(v.RSA.Platform.PrivateKey)
	must(err)
	k.platformPub, err = ParsePublicKey(v.RSA.Platform.PublicKey)
	must(err)
	return &v, &k
}

// 同一把密钥的 PEM、PKCS#1 写法都要解析成同一把密钥（商户在后台可能粘贴任何一种）。
func TestSDKVectorsKeyFormats(t *testing.T) {
	v, k := loadSDKVectors(t)
	for name, s := range map[string]string{"PEM": v.RSA.MerchantPrivatePEM, "PKCS#1": v.RSA.MerchantPrivatePKCS1} {
		priv, err := ParsePrivateKey(s)
		if err != nil {
			t.Fatalf("商户私钥（%s）解析失败：%v", name, err)
		}
		if !priv.Equal(k.merchantPriv) {
			t.Errorf("商户私钥（%s）与 PKCS#8 写法不是同一把密钥", name)
		}
	}
	for name, s := range map[string]string{"PEM": v.RSA.PlatformPublicPEM, "PKCS#1": v.RSA.PlatformPublicPKCS1} {
		pub, err := ParsePublicKey(s)
		if err != nil {
			t.Fatalf("平台公钥（%s）解析失败：%v", name, err)
		}
		if !pub.Equal(k.platformPub) {
			t.Errorf("平台公钥（%s）与 X.509 写法不是同一把密钥", name)
		}
		norm, err := NormalizePublicKey(s)
		if err != nil || norm != v.RSA.Platform.PublicKey {
			t.Errorf("平台公钥（%s）规整后应等于 X.509 base64：err=%v", name, err)
		}
	}
}

// 待签名串、MD5、RSA（商户私钥，PKCS#1 v1.5 是确定性的）都要与 SDK 向量逐字节一致；服务端用商户公钥能验过 SDK 的签名。
func TestSDKVectorsSignCases(t *testing.T) {
	v, k := loadSDKVectors(t)
	for _, c := range v.SignCases {
		t.Run(c.Name, func(t *testing.T) {
			if got := Content(c.Params); got != c.Content {
				t.Errorf("待签名串不一致\n got: %q\nwant: %q", got, c.Content)
			}
			key := v.MD5Key
			if c.MD5Key != "" {
				key = c.MD5Key
			}
			if got := MD5(c.Params, key); got != c.MD5 {
				t.Errorf("MD5 不一致 got=%s want=%s", got, c.MD5)
			}
			if !VerifyMD5(c.Params, key, c.MD5) {
				t.Error("服务端应接受 SDK 的 MD5 签名")
			}
			got, err := RSA(c.Params, k.merchantPriv)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.RSA {
				t.Errorf("RSA 签名不一致\n got: %s\nwant: %s", got, c.RSA)
			}
			if !VerifyRSA(c.Params, k.merchantPub, c.RSA) {
				t.Error("服务端应能用商户公钥验过 SDK 的 RSA 签名")
			}
			if VerifyRSA(c.Params, k.platformPub, c.RSA) {
				t.Error("换一把公钥不应验过")
			}
		})
	}
}

// verifyNotify 按 SDK 的规则校验平台发出的异步通知：sign_type=MD5 用接口密钥，RSA 用平台公钥，其它一律拒绝。
func verifyNotify(p map[string]string, md5Key string, platformPub *rsa.PublicKey) bool {
	switch p["sign_type"] {
	case TypeMD5:
		return VerifyMD5(p, md5Key, p["sign"])
	case TypeRSA:
		return VerifyRSA(p, platformPub, p["sign"])
	}
	return false
}

// 平台发出的通知（service/trade 用 sign.MD5 / sign.RSA 生成）必须能被 SDK 验过；篡改、大写签名、错用密钥都要被拒绝。
func TestSDKVectorsNotifyCases(t *testing.T) {
	v, k := loadSDKVectors(t)
	for _, c := range v.NotifyCases {
		t.Run(c.Name, func(t *testing.T) {
			q, err := url.ParseQuery(c.Query)
			if err != nil {
				t.Fatal(err)
			}
			p := FromValues(q)
			if got := verifyNotify(p, v.MD5Key, k.platformPub); got != c.Valid {
				t.Fatalf("校验结果 got=%v want=%v", got, c.Valid)
			}
			if !c.Valid {
				return
			}
			// 有效的通知：服务端用同样的参数重新签名，结果必须与向量里的签名完全相同
			var want string
			switch p["sign_type"] {
			case TypeMD5:
				want = MD5(p, v.MD5Key)
			case TypeRSA:
				if want, err = RSA(p, k.platformPriv); err != nil {
					t.Fatal(err)
				}
			}
			// 「sign 里的 + 未编码」一例，查询串解析后 + 变成了空格，比较前还原
			if got := strings.ReplaceAll(p["sign"], " ", "+"); got != want {
				t.Errorf("服务端生成的通知签名与向量不一致\n got: %s\nwant: %s", want, got)
			}
		})
	}
}

// responseSignMap 按 V2 响应的签名规则把 JSON 响应体转成参数表：字符串与数字参与（数字按原样），
// null、空串、布尔、数组、对象不参与，sign / sign_type 由 Content 剔除。与 api/gateway 的 obj.signMap 口径一致。
func responseSignMap(t *testing.T, body string) map[string]string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader([]byte(body)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(m))
	for key, val := range m {
		switch x := val.(type) {
		case string:
			out[key] = x
		case json.Number:
			out[key] = x.String()
		}
	}
	return out
}

// V2 接口响应由平台私钥签名：服务端对同一响应生成的待签名串与签名必须与 SDK 向量一致，篡改后 SDK 侧验签失败。
func TestSDKVectorsResponseCases(t *testing.T) {
	v, k := loadSDKVectors(t)
	for _, c := range v.ResponseCases {
		t.Run(c.Name, func(t *testing.T) {
			p := responseSignMap(t, c.Body)
			if got := Content(p); got != c.Content {
				t.Errorf("待签名串不一致\n got: %q\nwant: %q", got, c.Content)
			}
			sig := p["sign"]
			got := sig != "" && p["sign_type"] == TypeRSA && RSAVerify(c.Content, sig, k.platformPub) == nil
			if got != c.Valid {
				t.Fatalf("验签结果 got=%v want=%v", got, c.Valid)
			}
			if c.Valid {
				want, err := RSASign(c.Content, k.platformPriv)
				if err != nil {
					t.Fatal(err)
				}
				if want != sig {
					t.Errorf("服务端生成的响应签名与向量不一致\n got: %s\nwant: %s", want, sig)
				}
			}
		})
	}
}
