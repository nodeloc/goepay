package mock

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

const defaultBalance = "10000.00"

// cfg 读取通道参数，为空时取默认值。
func cfg(ch *channel.Channel, key, def string) string {
	return chutil.FirstNonEmpty(chutil.Cfg(ch, key), def)
}

// status 把配置里的 success / processing / fail 转成统一状态；无法识别时按成功。
func status(s string) channel.RefundStatus {
	switch s {
	case "fail", "failed":
		return channel.StatusFailed
	case "processing", "pending":
		return channel.StatusProcessing
	case "abnormal":
		return channel.StatusAbnormal
	case "notfound":
		return channel.StatusFailed
	}
	return channel.StatusSuccess
}

// notifyMAC 计算通知签名：对四个业务字段做规范化编码（按键排序并转义，字段之间不会产生歧义）后取 HMAC-SHA256。
func notifyMAC(secret, tradeNo, amount, apiTradeNo, buyer string) []byte {
	v := url.Values{}
	v.Set("trade_no", tradeNo)
	v.Set("amount", amount)
	v.Set("api_trade_no", apiTradeNo)
	v.Set("buyer", buyer)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(v.Encode()))
	return m.Sum(nil)
}

// SignNotify 生成一份模拟的支付成功通知参数（含 sign），由 mock 买家页 POST 到订单的 NotifyURL。
//
//	trade_no      平台订单号
//	amount        实付金额（元）
//	api_trade_no  模拟的上游订单号
//	buyer         模拟的买家标识
//	sign          HMAC-SHA256(secret, 规范化参数) 的十六进制
func SignNotify(secret, tradeNo string, amount money.Amount, apiTradeNo, buyer string) url.Values {
	v := url.Values{}
	v.Set("trade_no", tradeNo)
	v.Set("amount", amount.String())
	v.Set("api_trade_no", apiTradeNo)
	v.Set("buyer", buyer)
	v.Set("sign", hex.EncodeToString(notifyMAC(secret, tradeNo, amount.String(), apiTradeNo, buyer)))
	return v
}

// verifyNotify 以常数时间校验通知签名。
func verifyNotify(secret string, v url.Values) bool {
	got, err := hex.DecodeString(strings.TrimSpace(v.Get("sign")))
	if err != nil || len(got) == 0 {
		return false
	}
	want := notifyMAC(secret, v.Get("trade_no"), v.Get("amount"), v.Get("api_trade_no"), v.Get("buyer"))
	return hmac.Equal(got, want)
}

// PayURL 返回 mock 买家页地址：{SiteURL}pay/mock/{trade_no}。
func PayURL(siteURL, tradeNo string) string {
	if siteURL != "" && !strings.HasSuffix(siteURL, "/") {
		siteURL += "/"
	}
	return siteURL + "pay/mock/" + url.PathEscape(tradeNo)
}
