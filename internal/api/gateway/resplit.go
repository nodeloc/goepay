package gateway

import (
	"strings"
)

// 待签名串的歧义（参数拼接 / 重新切分）。
//
// 易支付协议的待签名串是把参数按名排序后以 k=v 用 & 连接，值不做任何转义。于是「一个值里带着 &name=」与
// 「多出一个名为 name 的参数」得到的是同一个串、同一个签名。买家只要能控制下单请求里某一个参与签名的值
// （商品名、param，或者能在浏览器里看到并改写的 /submit.php 地址），就可以在不知道密钥的情况下把参数重新切分：
//
//	商户签名的请求：name = "X&out_trade_no=A&param=Z"，out_trade_no = B，param = P
//	待签名串：     ...&name=X&out_trade_no=A&param=Z&out_trade_no=B&param=P&...
//	买家改写的请求：name = "X"，out_trade_no = A，param = "Z&out_trade_no=B&param=P"      （同一个串，签名照样通过）
//
// 同一个签名还能被拿到别的接口上用（签名不包含接口路径）：把下单请求切分成退款请求，或者原样转发给商户信息 / 订单列表接口。
//
// 结果是用一笔订单的金额给另一个商户订单号付了款。平台发给商户的 V1 通知用同样的规则签名，同一个手法
// 也能把一条真实通知改写成另一笔订单的通知。
//
// 这是协议本身的性质，签名算法不能改（改了就不兼容）。这里做的是保守的拒绝：所有验签的接口里，
//   - 参数名含有 & 或 = 的请求一律拒绝（被吞掉的参数也可以藏在参数名里）；
//   - 任何参数的值里出现「&<协议参数名>=」的请求一律拒绝。
//
// 能挡住什么：要让某个协议参数 P 取到「串里另一处」的值，原来那一处 &P=… 就必须落在改写后某个参数的名字或值里，
// 上面两条恰好覆盖——所以订单号、金额、回调地址等不能被换成攻击者选的值。被拒绝的值也进不了订单，
// 平台之后发出的通知里（name、param 原样带回）同样不会带着 &<通知字段名>=，一条真实通知不能被改写成另一笔订单的通知。
//
// 挡不住什么（协议不转义，网关只看得到改写后的请求）：值只能在原位置上被「截短」或「加长」——
//   - 截短：商户签名的值里本来带着 &k=…，且 k 不是协议参数、排序上恰好落在该参数与下一个参数之间
//     （如 notify_url=…?a=1&o=2 可以被改成 notify_url=…?a=1 外加一个没人读取的参数 o=2）；
//   - 加长：把紧随其后的非协议参数并进前一个值里。
//
// 两者都只是在相邻字段之间挪动商户自己签过的文本，换不出新的订单号、金额或地址；要彻底消除只能拒绝一切未知参数，
// 那会破坏与易支付商户代码的兼容（它们常带着平台不读取的扩展参数）。
//
// 下单以外的接口另外拒绝带 notify_url / return_url 的请求（见 foreignOrderParams）：下单请求必有 notify_url，而按上面两条
// 它不可能被藏进别的参数里，所以买家在浏览器里拿到的下单签名用不到查询、退款、关单、代付接口上。
//
// 普通的带查询串的回调地址（?a=b&c=d）不受影响，只有查询参数恰好与接口参数同名（如 &type=、&name=）时才会被拒绝。
// sign、sign_type 不参与签名，无法被利用，不在名单内（回调地址里自带 &sign= 的写法因此不受影响）。

// resplitNames 是下单请求与支付结果通知里参与签名的协议参数名。
var resplitNames = []string{
	// 下单请求
	"pid", "type", "out_trade_no", "notify_url", "return_url", "name", "money", "param", "clientip", "device",
	"timestamp", "method", "auth_code", "sub_openid", "sub_appid", "is_applet", "fee_mode",
	// 支付结果通知（name、param 会原样出现在通知的待签名串里）
	"trade_no", "trade_status", "api_trade_no", "buyer", "addtime", "endtime",
	// 退款、代付的单号：下单请求里的值不能被切分出一个退款 / 代付单号
	"out_refund_no", "refund_no", "out_biz_no", "biz_no",
}

var resplitSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(resplitNames))
	for _, n := range resplitNames {
		m[n] = struct{}{}
	}
	return m
}()

// resplitRisk 检查下单参数是否存在待签名串歧义，返回可展示的拒绝原因；没有问题返回空串。
// sign、sign_type 本身不检查（不参与签名；RSA 签名的 base64 里也可能出现 =）。
func resplitRisk(p map[string]string) string {
	for k, v := range p {
		if strings.ContainsAny(k, "&=") {
			return "参数名不能包含 & 或 ="
		}
		if k == "sign" || k == "sign_type" {
			continue
		}
		if name := embeddedParam(v); name != "" {
			return "参数(" + k + ")的值中含有「&" + name + "=」，与接口参数同名会造成签名歧义，请去掉或更换该字段名"
		}
	}
	return ""
}

// foreignOrderParams 判断一个非下单接口的请求是不是带着下单参数（即拿下单请求的签名来调用别的接口）。
func foreignOrderParams(p map[string]string) bool {
	return p["notify_url"] != "" || p["return_url"] != ""
}

// signableResponse 判断响应字段能否用平台私钥签名：任何值里都不能带「&trade_status=」。
//
// 平台的响应与支付通知用同一把私钥、同一种不转义的待签名串。响应会带回商户提供的内容（退款单号、结算账号、备注……），
// 如果其中能出现「&trade_status=TRADE_SUCCESS」，这份响应重新切分后就是一条签名有效的支付成功通知，可以拿去骗别的商户发货。
// 支付通知必有 trade_status，而平台响应没有这个字段，所以只看它就够了；pay_info 里的支付链接可以正常带 &out_trade_no= 等参数。
func signableResponse(m map[string]string) bool {
	for k, v := range m {
		if k == "trade_status" || strings.Contains("&"+v, "&trade_status=") {
			return false
		}
	}
	return true
}

// embeddedParam 在 v 中查找「&<协议参数名>=」，返回找到的参数名；没有返回空串。
func embeddedParam(v string) string {
	for i := strings.IndexByte(v, '&'); i >= 0 && i < len(v)-1; {
		rest := v[i+1:]
		if eq := strings.IndexByte(rest, '='); eq > 0 {
			// 名字里不会有 &：遇到下一个 & 说明这一段不是 k=v 的形状
			if amp := strings.IndexByte(rest[:eq], '&'); amp < 0 {
				if _, ok := resplitSet[rest[:eq]]; ok {
					return rest[:eq]
				}
			}
		}
		next := strings.IndexByte(rest, '&')
		if next < 0 {
			break
		}
		i += 1 + next
	}
	return ""
}
