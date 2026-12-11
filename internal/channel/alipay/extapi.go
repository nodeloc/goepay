package alipay

import (
	"context"
	"encoding/json"
	"errors"
	"maps"

	"github.com/nodeloc/goepay/internal/channel"
)

// 本文件把本通道的 OpenAPI 基础设施（公共参数、RSA2 加签、证书模式序列号、同步应答验签）以导出方法的形式
// 提供给支付以外的模块复用，例如第三方应用授权（internal/applyment/alipayauth）。不改变通道插件自身的任何行为。
//
// 返回约定：*channel.Error 表示请求未发出；IsDefinite(err) 为 true 表示支付宝明确返回了业务失败；
// 其它错误（网络、验签失败、系统异常）表示结果未知。

// API 以某个应用的身份调用支付宝 OpenAPI。由 (*Plugin).API 创建，只在一次业务操作内使用，不要缓存。
type API struct {
	p *Plugin
	c *config
}

// API 解析通道参数并返回调用器。调用始终以应用自身的身份发起：通道参数里即使带有商户授权令牌也会被忽略
// （第三方应用的授权类接口必须由应用自己调用）。
func (p *Plugin) API(ch *channel.Channel) (*API, error) {
	if ch != nil {
		own := *ch
		own.Config = maps.Clone(ch.Config)
		delete(own.Config, "app_auth_token")
		ch = &own
	}
	c, err := loadConfig(ch, true)
	if err != nil {
		return nil, err
	}
	return &API{p: p, c: c}, nil
}

// AppID 返回应用 APPID。
func (a *API) AppID() string { return a.c.appID }

// Execute 调用同步接口并返回验签后的业务节点（xxx_response 的各字段原始 JSON）。
func (a *API) Execute(ctx context.Context, method string, biz map[string]any) (map[string]json.RawMessage, error) {
	node, err := a.p.execute(ctx, a.c, method, biz, nil)
	if err != nil {
		return nil, err
	}
	return node, nil
}

// IsDefinite 判断 err 是否为支付宝明确返回的业务失败（排除系统异常等结果未知的情形），并返回错误码与描述。
func IsDefinite(err error) (code, msg string, ok bool) {
	var ae *apiError
	if errors.As(err, &ae) && !ae.unknownOutcome() {
		return ae.code(), ae.text(), true
	}
	return "", "", false
}
