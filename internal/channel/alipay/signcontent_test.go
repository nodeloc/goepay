package alipay

import (
	"net/url"
	"sort"
	"strings"
	"testing"
)

// 通知验签与空值参数。
//
// 官方 SDK 在这一点上不一致：
//   - Java（alipay-sdk-java-all, AlipaySignature.getSignCheckContentV1/V2）剔除空值（StringUtils.areNotEmpty，空白串也算空）：
//     https://github.com/alipay/alipay-sdk-java-all/blob/master/v2/src/main/java/com/alipay/api/internal/util/AlipaySignature.java
//   - PHP（alipay-sdk-php-all, AopClient::rsaCheckV1 → getSignContent）只剔除 sign / sign_type，空值以「k=」参与：
//     https://github.com/alipay/alipay-sdk-php-all/blob/master/v2/aop/AopClient.php
//   - Node（alipay-sdk-nodejs-all, AlipaySdk#notifyRSACheck）同样保留空值：
//     https://github.com/alipay/alipay-sdk-nodejs-all/blob/master/src/alipay.ts
//
// 因此验签先按 Java SDK 的规则（剔除空值），不通过且确有空值参数时再按 PHP / Node SDK 的规则（保留空值）重试；
// 请求加签不变：各 SDK 加签都剔除空值（Java getSignContent 的 areNotEmpty、PHP generateSign 的 array_filter）。

func notifyWithEmpty() url.Values {
	v := url.Values{}
	for k, val := range notifyFields() {
		v.Set(k, val)
	}
	v.Set("passback_params", "")
	v.Set("body", " ")
	return v
}

// includeEmptyContent 按 PHP SDK rsaCheckV1 → getSignContent 的方式独立拼接：ksort，只剔除 sign 与 sign_type，空值保留。
func includeEmptyContent(v url.Values) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		if k != "sign" && k != "sign_type" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + v.Get(k)
	}
	return strings.Join(parts, "&")
}

func TestVerifyParamsEmptyValues(t *testing.T) {
	testKeys(t)
	t.Run("按 Java SDK 剔除空值签名", func(t *testing.T) {
		v := notifyWithEmpty()
		v.Set("sign_type", "RSA2")
		sig, _ := rsa2Sign(alipayKey, signContent(v, "sign_type"))
		v.Set("sign", sig)
		if err := verifyParams(&alipayKey.PublicKey, v); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("按 PHP SDK 保留空值签名", func(t *testing.T) {
		v := notifyWithEmpty()
		v.Set("sign_type", "RSA2")
		content := includeEmptyContent(v)
		if want := "app_id=2021000000000001&body= &buyer_id="; content[:len(want)] != want {
			t.Fatalf("待验签串 = %s", content)
		}
		sig, _ := rsa2Sign(alipayKey, content)
		v.Set("sign", sig)
		if err := verifyParams(&alipayKey.PublicKey, v); err != nil {
			t.Fatal(err)
		}
		// 篡改仍然失败。
		v.Set("total_amount", "0.01")
		if err := verifyParams(&alipayKey.PublicKey, v); err == nil {
			t.Fatal("篡改后的通知不应通过")
		}
	})
	t.Run("请求加签仍剔除空值", func(t *testing.T) {
		v := url.Values{"a": {"1"}, "b": {""}, "c": {" "}, "sign": {"x"}}
		if got := signContent(v); got != "a=1" {
			t.Fatalf("signContent = %q", got)
		}
	})
}
