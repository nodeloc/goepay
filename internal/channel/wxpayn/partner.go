package wxpayn

import (
	"net/url"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// 服务商模式（sp_mode=1）。
//
// 平台以服务商身份替特约商户（子商户）收款：请求用服务商的商户号与私钥签名，资金进子商户的账户。
// 与普通模式的差异只在「路径」与「身份字段」上，集中在本文件：
//
//	下单     POST /v3/pay/partner/transactions/{native,jsapi,h5,app}   sp_appid、sp_mchid、sub_mchid、可选 sub_appid
//	         JSAPI 的 payer 用 sp_openid（openid 属于 sp_appid）或 sub_openid（属于 sub_appid）
//	查单     GET  /v3/pay/partner/transactions/out-trade-no/{no}?sp_mchid=&sub_mchid=
//	关单     POST /v3/pay/partner/transactions/out-trade-no/{no}/close  {sp_mchid, sub_mchid}
//	回调     解密方式不变；交易对象里是 sp_mchid / sub_mchid / sp_appid / sub_appid / payer.sp_openid / payer.sub_openid
//	退款     POST /v3/refund/domestic/refunds 请求体带 sub_mchid；查询 GET …/refunds/{no}?sub_mchid=
//	分账     /v3/profitsharing/… 请求体（查询为查询串）带 sub_mchid；解冻给分账方自己的那一行是子商户号
//	投诉     始终以服务商商户号签名；列表不限定被诉商户（或限定为子商户号），回复 / 完结时 complainted_mchid 取子商户号
//	转账     商家转账没有 partner 版本，始终从服务商商户号出款
//
// 普通模式下这里的每个函数都返回与原先一致的路径与字段（没有子商户键时请求逐字节不变）。

// loadPartner 读取服务商模式参数。只填了子商户键却没有开启服务商模式时拒绝：
// 静默忽略会让本该进子商户账户的钱进了服务商自己的账户。
func (c *config) loadPartner(ch *channel.Channel) error {
	c.spMode = chutil.Cfg(ch, "sp_mode") == "1"
	sub, subApp := chutil.Cfg(ch, "sub_mchid"), chutil.Cfg(ch, "sub_appid")
	if !c.spMode {
		if sub != "" || subApp != "" {
			return channel.NewError("", "填写了子商户号或子商户AppID，但通道未开启服务商模式")
		}
		return nil
	}
	if sub != "" && !digits(sub, 32) {
		return channel.NewError("", "子商户号应为不超过 32 位的数字")
	}
	if sub != "" && sub == c.mchID {
		return channel.NewError("", "子商户号不能与服务商商户号相同")
	}
	c.subMchID, c.subAppID = sub, subApp
	return nil
}

// digits 判断 s 是否为 1~max 位数字。
func digits(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// loadTradeConfig 解析支付类操作（下单、查单、关单、回调、退款、分账）的通道参数：
// 服务商模式下必须有子商户号，否则请求不发出。
func loadTradeConfig(ch *channel.Channel) (*config, error) {
	c, err := loadConfig(ch)
	if err != nil {
		return nil, err
	}
	if c.spMode && c.subMchID == "" {
		return nil, channel.NewError("", "服务商模式下子商户号不能为空：请为商户添加子通道并填写子商户号")
	}
	return c, nil
}

// payeeMchID 返回收款方（资金所在）的商户号：服务商模式为子商户号，否则为通道商户号。
func (c *config) payeeMchID() string {
	if c.spMode {
		return c.subMchID
	}
	return c.mchID
}

// txPath 返回交易类接口的路径（suffix 不以 / 开头）。
func (c *config) txPath(suffix string) string {
	if c.spMode {
		return "/v3/pay/partner/transactions/" + suffix
	}
	return "/v3/pay/transactions/" + suffix
}

// txQuery 返回查单接口的查询串。
func (c *config) txQuery() url.Values {
	if c.spMode {
		return url.Values{"sp_mchid": {c.mchID}, "sub_mchid": {c.subMchID}}
	}
	return url.Values{"mchid": {c.mchID}}
}

// txIdentity 返回关单接口的请求体。
func (c *config) txIdentity() map[string]string {
	if c.spMode {
		return map[string]string{"sp_mchid": c.mchID, "sub_mchid": c.subMchID}
	}
	return map[string]string{"mchid": c.mchID}
}

// orderIdentity 写入下单请求的身份字段。appID 是买家 openid / APP 所属的 AppID，为空表示通道 AppID。
// 服务商模式下 appID 不是服务商 AppID 时，它就是 sub_appid。
func (c *config) orderIdentity(body map[string]any, appID string) {
	if !c.spMode {
		body["appid"] = chutil.FirstNonEmpty(appID, c.appID)
		body["mchid"] = c.mchID
		return
	}
	body["sp_appid"] = c.appID
	body["sp_mchid"] = c.mchID
	body["sub_mchid"] = c.subMchID
	if sub := c.subAppFor(appID); sub != "" {
		body["sub_appid"] = sub
	}
}

// subAppFor 返回服务商模式下与 appID 配套的 sub_appid（appID 为空或等于服务商 AppID 时取通道配置的子商户AppID）。
func (c *config) subAppFor(appID string) string {
	if appID != "" && appID != c.appID {
		return appID
	}
	return c.subAppID
}

// payer 返回 JSAPI 下单的 payer：服务商模式下 openid 属于服务商 AppID 时用 sp_openid，否则用 sub_openid。
func (c *config) payer(appID, openID string) map[string]any {
	switch {
	case !c.spMode:
		return map[string]any{"openid": openID}
	case appID == "" || appID == c.appID:
		return map[string]any{"sp_openid": openID}
	default:
		return map[string]any{"sub_openid": openID}
	}
}

// defaultAppID 是没有其它线索时 JSAPI / APP 使用的 AppID：服务商模式下优先子商户AppID。
func (c *config) defaultAppID() string {
	if c.spMode && c.subAppID != "" {
		return c.subAppID
	}
	return c.appID
}

// partnerID 返回 APP 调起参数的 partnerId：与 appid 配套——服务商 AppID 配服务商商户号，子商户 AppID 配子商户号。
func (c *config) partnerID(appID string) string {
	if c.spMode && appID != c.appID {
		return c.subMchID
	}
	return c.mchID
}

// owns 判断交易对象（查单应答、回调解密后的内容）是否属于本通道（及子商户）。
func (c *config) owns(t *transaction) bool {
	if c.spMode {
		return t.SpMchID == c.mchID && t.SubMchID == c.subMchID
	}
	return t.MchID == c.mchID
}

// withSub 在服务商模式下给请求体加上 sub_mchid（退款、分账）。
func (c *config) withSub(body map[string]any) map[string]any {
	if c.spMode {
		body["sub_mchid"] = c.subMchID
	}
	return body
}

// subQuery 在服务商模式下给查询串加上 sub_mchid（退款查询、分账查询）；q 可为 nil。
func (c *config) subQuery(q url.Values) url.Values {
	if !c.spMode {
		return q
	}
	if q == nil {
		q = url.Values{}
	}
	q.Set("sub_mchid", c.subMchID)
	return q
}
