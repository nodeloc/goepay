package paypage

import (
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
)

// mobileMarks 是手机 / 平板浏览器 UA 中的特征串（小写）。
var mobileMarks = []string{
	"android", "iphone", "ipod", "ipad", "harmonyos", "openharmony", "windows phone", "iemobile",
	"mobile", "blackberry", "symbian", "opera mini", "opera mobi", "ucweb", "webos", "kindle", "silk/",
}

// DetectDevice 按 User-Agent 判定买家的设备 / 浏览器环境，结果与商户接口的 device 取值一致。
//
// 判定顺序（先匹配先返回）：
//  1. 微信内置浏览器（MicroMessenger，含企业微信与桌面版微信）→ wechat
//  2. 支付宝客户端（AlipayClient）→ alipay
//  3. 手机 QQ 内置浏览器（带「 QQ/版本号」且是移动设备；QQ 浏览器只有 MQQBrowser，不算）→ qq
//  4. 其它手机 / 平板浏览器 → mobile
//  5. 其余（含空 UA、爬虫、桌面浏览器）→ pc
func DetectDevice(ua string) channel.Device {
	s := strings.ToLower(ua)
	switch {
	case strings.Contains(s, "micromessenger"):
		return channel.DeviceWechat
	case strings.Contains(s, "alipayclient"):
		return channel.DeviceAlipay
	}
	mobile := false
	for _, m := range mobileMarks {
		if strings.Contains(s, m) {
			mobile = true
			break
		}
	}
	switch {
	case mobile && hasQQToken(s):
		return channel.DeviceQQ
	case mobile:
		return channel.DeviceMobile
	}
	return channel.DevicePC
}

// hasQQToken 判断 UA 中是否有独立的「qq/数字」产品标识（前面是空白或位于开头）。
func hasQQToken(s string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], "qq/")
		if j < 0 {
			return false
		}
		p := i + j
		after := p + 3
		if (p == 0 || s[p-1] == ' ') && after < len(s) && s[after] >= '0' && s[after] <= '9' {
			return true
		}
		i = after
	}
}
