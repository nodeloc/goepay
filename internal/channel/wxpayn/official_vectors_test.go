package wxpayn

import (
	"testing"

	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// 微信支付 APIv3 官方示例向量。

// 签名串与签名值。
//
// 出处：微信支付 APIv3「签名生成」https://pay.weixin.qq.com/docs/merchant/development/interface-rules/signature-generation.html
// 文档示例的签名串为
//
//	GET\n/v3/refund/domestic/refunds/123123123123\n1554208460\n593BEC0C930BF1AFEB40B4A08C8FB242\n\n
//
// 文档用其公开的测试私钥（apiclient_test_key.pem）对它签名得到下面的 signature。
// 仓库里不放私钥：docWxTestPubKey 是从该文档测试私钥导出的公钥（openssl pkey -pubout），用来校验文档给出的签名，
// 从而确认本插件构造签名串（signMessage / verifyMessage：各部分以 \n 连接并以 \n 结尾，GET 请求体为空）与官方一致。
const docWxTestPubKey = `-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAptpm+qvIDCh/9wjU26SQ
CK26ogYkBhDrYxnAaw2JbbBsp1oDbHKk+1r381NeBUG2HEFAuU+Fr72u5ot3yKdz
oF/FajAzQNKnm569/D3upKoi8mYBaST15Uig8j8qoUW1U217LL0jEHlSnHV3lcaD
TXqDpTRR4Bfz9IqOgJgFZ8/oTfEomSrjrLYef81Eyxr7ZIMQXEKKEK7V4UXKS0+/
fDsiG/cXidhzt8UbTL9vqXqxM2+IDImyO+FAc/tkBG55LmzxPto1Nq0WbnZzRM/w
Tzrd0I/8NlevxtFbphg4evlHjFNI7+GrqR87ViEwuAJJ9Je5QQjct5YJfFRWiZ5C
MQIDAQAB
-----END PUBLIC KEY-----`

const docWxSignature = "Lc9VXxmeonkdV8Xk9tmigQFLhl0vRWTerdmoRu01aAnYwIrD/5nsSwE1WlmZGLRlAFTNQ3QsMa0+VRDlJp1Wp5p0nO8EK68b5sJBbjouxaFciIfq1zfDWWz+jqhcMoKXI1A6dPm1AW7D4d30WsMTNzp6g23OXakIsh9LO3lUmwvTuE0BY8ncf6tNGk4wKmvXwERd/ZpoQY3MAVKz+Nakwc+2XBmzT66KcUehU5kr4IvGa/lEU5RZb/q00zP9VLdBhC/jQSX3X1UcJLCtEc4gTmib4tnmAT+bHF/e17ZAuxDNcx6rqT8gNEXqaJGG+1OflMSTU2tpyG65G4dMKdFcoA=="

func TestOfficialSignatureExample(t *testing.T) {
	pub, err := chutil.ParseRSAPublicKey(docWxTestPubKey)
	if err != nil {
		t.Fatal(err)
	}
	// do() 的签名串顺序：HTTP 方法、URL（含查询串）、时间戳、随机串、请求体。
	if !verifyMessage(pub, docWxSignature, "GET", "/v3/refund/domestic/refunds/123123123123", "1554208460", "593BEC0C930BF1AFEB40B4A08C8FB242", "") {
		t.Fatal("官方示例签名应验签通过")
	}
	// 任一部分改动都应失败（例如时间戳）。
	if verifyMessage(pub, docWxSignature, "GET", "/v3/refund/domestic/refunds/123123123123", "1554208461", "593BEC0C930BF1AFEB40B4A08C8FB242", "") {
		t.Fatal("篡改后的签名串不应通过")
	}
}

// 回调 / 平台证书的 AEAD_AES_256_GCM 解密。
//
// 官方文档「证书和回调报文解密」只给出了算法与示例代码，没有可复现的固定向量；这里使用官方 SDK
// wechatpay-java 的单元测试向量（密钥为 32 字节，与 APIv3 密钥长度一致）：
// https://github.com/wechatpay-apiv3/wechatpay-java/blob/main/core/src/test/java/com/wechat/pay/java/core/cipher/AeadAesCipherTest.java
// 密钥取自同仓库 core/src/test/java/com/wechat/pay/java/core/model/TestConfig.java 的 API_V3_KEY。
func TestOfficialAESGCMVector(t *testing.T) {
	const (
		key        = "a7cde1ZJB1kG2e7VfTs3jQzaWizur8Gb"
		nonce      = "uluk4a9R25RW"
		associated = "associatedData"
		ciphertext = "ulwSiIajGClcvcOYvOQ7+l+0PAbzzwI="
	)
	plain, err := aesGCMDecrypt([]byte(key), nonce, associated, ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != "message" {
		t.Fatalf("plaintext = %q", plain)
	}
	// 附加数据不符（例如回调里被改动的 associated_data）必须解密失败。
	if _, err := aesGCMDecrypt([]byte(key), nonce, "certificate", ciphertext); err == nil {
		t.Fatal("associated_data 不符时应解密失败")
	}
}
