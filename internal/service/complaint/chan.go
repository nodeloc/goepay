package complaint

import (
	"context"
	"errors"
	"fmt"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// complainerOf 返回插件的投诉处理能力。
func complainerOf(plugin string) (channel.Complainer, bool) {
	p, ok := channel.Get(plugin)
	if !ok {
		return nil, false
	}
	c, ok := p.(channel.Complainer)
	return c, ok
}

// handler 是一次上游调用所需的通道上下文。
type handler struct {
	Model *model.Channel
	Impl  channel.Complainer
	Chan  *channel.Channel
}

// handlerOf 读取通道并装配投诉处理上下文。通道不存在 / 已停用 / 插件不支持时返回业务错误。
func (s *Service) handlerOf(ctx context.Context, channelID int64) (*handler, error) {
	mc, err := store.ChannelGet(ctx, s.d.Pool, channelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.Rejected("投诉所属的支付通道已被删除，无法在线处理")
		}
		return nil, err
	}
	if mc.Status != model.StatusOn {
		return nil, model.Rejected("投诉所属的支付通道已停用，无法在线处理")
	}
	impl, ok := complainerOf(mc.Plugin)
	if !ok {
		return nil, model.Rejected("该通道不支持在线处理投诉，请到上游商户平台处理")
	}
	ch, err := s.buildChannel(ctx, mc)
	if err != nil {
		return nil, err
	}
	return &handler{Model: mc, Impl: impl, Chan: ch}, nil
}

// buildChannel 把落库的通道转成插件可用的实例（解密 config 与绑定的公众号 / 小程序密钥）。
func (s *Service) buildChannel(ctx context.Context, mc *model.Channel) (*channel.Channel, error) {
	raw := map[string]any{}
	if err := s.d.Secret.OpenJSON(mc.Config, &raw); err != nil {
		// 不输出密文与解密细节
		s.d.Logger.ErrorContext(ctx, "complaint: 通道参数解密失败", "channel_id", mc.ID)
		return nil, model.Internal("通道参数无法读取，请在后台重新保存该通道")
	}
	cfg := make(map[string]string, len(raw))
	for k, v := range raw {
		switch tv := v.(type) {
		case string:
			cfg[k] = tv
		case nil:
		default:
			cfg[k] = fmt.Sprint(tv)
		}
	}
	ch := &channel.Channel{ID: mc.ID, Plugin: mc.Plugin, AppTypes: mc.AppTypes, Config: cfg}
	if pt, err := store.PayTypeGet(ctx, s.d.Pool, mc.PayTypeID); err == nil {
		ch.PayType = pt.Name
	}
	for _, bind := range []struct {
		id  *int64
		dst **channel.WxAccount
	}{{mc.WxMPID, &ch.WxMP}, {mc.WxMiniID, &ch.WxMini}} {
		if bind.id == nil {
			continue
		}
		acc, err := store.WxAccountGet(ctx, s.d.Pool, *bind.id)
		if err != nil {
			continue
		}
		sec, err := s.d.Secret.Open(acc.AppSecret)
		if err != nil {
			s.d.Logger.ErrorContext(ctx, "complaint: 公众号密钥解密失败", "wx_account_id", acc.ID)
			continue
		}
		*bind.dst = &channel.WxAccount{AppID: acc.AppID, AppSecret: sec}
	}
	return ch, nil
}

// upstreamErr 把插件返回的错误转成可展示的业务错误：
// *channel.Error 是上游明确拒绝，原样展示其消息；其它错误（网络等）结果未知，只给出通用提示，细节写日志。
func (s *Service) upstreamErr(action string, channelID int64, err error) error {
	var ce *channel.Error
	if errors.As(err, &ce) {
		return model.Rejected("%s失败：%s", action, ce.Msg)
	}
	if errors.Is(err, channel.ErrNotSupported) {
		return model.Rejected("该通道不支持在线%s，请到上游商户平台处理", action)
	}
	s.d.Logger.Warn("complaint: 上游调用失败", "action", action, "channel_id", channelID, "err", err)
	return model.Rejected("%s失败：上游接口暂时不可用，请稍后重试", action)
}
