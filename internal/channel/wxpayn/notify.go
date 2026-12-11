package wxpayn

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// maxNotifySize 是接受的回调报文上限。真实回调只有 1~2KB。
const maxNotifySize = 64 << 10

// jsonAck 生成应答。微信以 HTTP 状态码判断是否送达：2xx 视为成功，其余会按策略重试。
func jsonAck(status int, msg string) channel.Ack {
	code := "SUCCESS"
	if status < 200 || status > 299 {
		code = "FAIL"
	}
	body, _ := json.Marshal(map[string]string{"code": code, "message": msg})
	return channel.Ack{Status: status, ContentType: "application/json; charset=utf-8", Body: body}
}

// notifyEnvelope 是回调的外层报文，业务数据在 resource 里加密传输。
type notifyEnvelope struct {
	ID           string `json:"id"`
	EventType    string `json:"event_type"`
	ResourceType string `json:"resource_type"`
	Resource     struct {
		Algorithm      string `json:"algorithm"`
		Ciphertext     string `json:"ciphertext"`
		Nonce          string `json:"nonce"`
		AssociatedData string `json:"associated_data"`
		OriginalType   string `json:"original_type"`
	} `json:"resource"`
}

// Notify 验签并解析微信支付结果通知。
//
// 校验顺序：报文大小 → 签名头（时间戳偏差 ≤ 5 分钟、按 Wechatpay-Serial 选公钥、RSA 验签，签名覆盖原始报文）
// → 用 APIv3 密钥对 resource 做 AES-256-GCM 解密（带认证，篡改即失败）→ 商户号 → 业务结果。
// appid 不做严格相等校验，理由与 APIv2 通道相同：商户可用自带的公众号 / 小程序下单。
func (p *Plugin) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	fail := func(status int, msg string) (*channel.NotifyResult, error) {
		return &channel.NotifyResult{Ack: jsonAck(status, msg)}, errors.New("wxpayn: " + msg)
	}
	if req == nil || req.Channel == nil {
		return fail(http.StatusBadRequest, "通知请求不完整")
	}
	c, err := loadTradeConfig(req.Channel)
	if err != nil {
		return &channel.NotifyResult{Ack: jsonAck(http.StatusInternalServerError, "配置错误")}, err
	}
	if len(req.Body) == 0 || len(req.Body) > maxNotifySize {
		return fail(http.StatusBadRequest, "报文为空或过大")
	}
	if err := p.verify(ctx, c, req.Header, req.Body); err != nil {
		// 具体原因（证书下载失败、拨号错误等）只进返回的 error 供调用方记日志，不放进给调用方的应答
		return &channel.NotifyResult{Ack: jsonAck(http.StatusUnauthorized, "验签失败")}, errors.New("wxpayn: 验签失败：" + err.Error())
	}
	var env notifyEnvelope
	if err := json.Unmarshal(req.Body, &env); err != nil {
		return fail(http.StatusBadRequest, "报文格式错误")
	}
	if env.Resource.Algorithm != "AEAD_AES_256_GCM" {
		return fail(http.StatusBadRequest, "不支持的加密算法")
	}
	plain, err := aesGCMDecrypt(c.apiKey, env.Resource.Nonce, env.Resource.AssociatedData, env.Resource.Ciphertext)
	if err != nil {
		return fail(http.StatusBadRequest, "通知内容解密失败，请检查商户APIv3密钥")
	}
	ok := jsonAck(http.StatusOK, "成功")
	if env.Resource.OriginalType != "" && env.Resource.OriginalType != "transaction" {
		// 退款、转账等其它类型的通知不在这里处理：验签通过即应答，避免微信反复重试。
		return &channel.NotifyResult{Ack: ok}, nil
	}
	var t transaction
	if err := json.Unmarshal(plain, &t); err != nil {
		return fail(http.StatusBadRequest, "通知内容格式错误")
	}
	if !c.owns(&t) {
		return fail(http.StatusBadRequest, "商户号与通道配置不一致")
	}
	if t.OutTradeNo == "" {
		return fail(http.StatusBadRequest, "缺少商户订单号")
	}
	if appID := chutil.FirstNonEmpty(t.SubAppID, t.AppID, t.SpAppID); !knownAppID(c, req.Channel, appID) {
		p.deps.Logger.InfoContext(ctx, "wxpayn: 通知的 appid 不是通道配置或绑定的 appid，按商户自带 appid 处理",
			"trade_no", t.OutTradeNo, "appid", appID)
	}
	res := &channel.NotifyResult{TradeNo: t.OutTradeNo, Ack: ok}
	if t.TradeState != "SUCCESS" {
		// 验签通过但交易未成功（已关闭、已撤销等）：只需应答。
		return res, nil
	}
	if t.Amount == nil {
		return fail(http.StatusBadRequest, "缺少订单金额")
	}
	paid, err := t.paid()
	if err != nil {
		return fail(http.StatusBadRequest, "通知内容不完整或金额不正确")
	}
	res.Paid = paid
	return res, nil
}

func knownAppID(c *config, ch *channel.Channel, appID string) bool {
	if appID == c.appID || (c.subAppID != "" && appID == c.subAppID) {
		return true
	}
	if ch.WxMP != nil && ch.WxMP.AppID == appID {
		return true
	}
	return ch.WxMini != nil && ch.WxMini.AppID == appID
}
