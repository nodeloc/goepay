package wxpay

import "testing"

// 微信支付 V2 官方签名示例。
//
// 出处：微信支付「安全规范 / 签名算法」https://pay.weixin.qq.com/wiki/doc/api/jsapi.php?chapter=4_3
//
//	stringA="appid=wxd930ea5d5a258f4f&body=test&device_info=1000&mch_id=10000100&nonce_str=ibuaiVcKdpRxkhJA";
//	stringSignTemp=stringA+"&key=192006250b4c09247ec02edce69f6a2d"
//	sign=MD5(stringSignTemp).toUpperCase()="9A0A8659F005D6984697E2CA0A9CF3B7"
//	sign=hash_hmac("sha256",stringSignTemp,key).toUpperCase()="6A9AE1657590FD6257D693A078E1C3E4BB6BA4DC30B23E0EE2496E54170DACD6"
//
// 示例中的 key 是文档公开的示例密钥。
func TestOfficialSignExample(t *testing.T) {
	const key = "192006250b4c09247ec02edce69f6a2d"
	params := map[string]string{
		"appid":       "wxd930ea5d5a258f4f",
		"mch_id":      "10000100",
		"device_info": "1000",
		"body":        "test",
		"nonce_str":   "ibuaiVcKdpRxkhJA",
	}
	const wantTemp = "appid=wxd930ea5d5a258f4f&body=test&device_info=1000&mch_id=10000100&nonce_str=ibuaiVcKdpRxkhJA&key=192006250b4c09247ec02edce69f6a2d"
	if got := signString(params, key); got != wantTemp {
		t.Errorf("stringSignTemp = %s\nwant %s", got, wantTemp)
	}
	if got, want := sign(params, key, "MD5"), "9A0A8659F005D6984697E2CA0A9CF3B7"; got != want {
		t.Errorf("MD5 sign = %s, want %s", got, want)
	}
	if got, want := sign(params, key, "HMAC-SHA256"), "6A9AE1657590FD6257D693A078E1C3E4BB6BA4DC30B23E0EE2496E54170DACD6"; got != want {
		t.Errorf("HMAC-SHA256 sign = %s, want %s", got, want)
	}

	// 验签：报文带上官方期望的签名应通过（sign_type 缺省为 MD5）；空值参数不参与签名（文档「参数的值为空不参与签名」）。
	signed := map[string]string{"sign": "9A0A8659F005D6984697E2CA0A9CF3B7", "attach": ""}
	for k, v := range params {
		signed[k] = v
	}
	if !verifySign(signed, key) {
		t.Error("官方示例签名应验签通过")
	}
	// 官方示例的参数里没有 sign_type（它本身也参与签名），因此按指定算法校验 HMAC 值。
	signed["sign"] = "6A9AE1657590FD6257D693A078E1C3E4BB6BA4DC30B23E0EE2496E54170DACD6"
	if !verifySignAs(signed, key, "HMAC-SHA256") {
		t.Error("官方 HMAC-SHA256 示例签名应验签通过")
	}
}
