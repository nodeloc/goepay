package payout

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// loaded 是一次上游调用所需的通道上下文。
type loaded struct {
	Model  *model.Channel
	Plugin channel.Plugin
	Chan   *channel.Channel
}

// loadChannel 读取通道、解密参数并找到插件。通道不存在或插件未注册返回业务错误。
func (s *Service) loadChannel(ctx context.Context, q db.Querier, id int64) (*loaded, error) {
	mc, err := store.ChannelGet(ctx, q, id)
	if err != nil {
		return nil, bizNotFound(err, "通道不存在")
	}
	p, ok := channel.Get(mc.Plugin)
	if !ok {
		return nil, model.Rejected("通道插件 %s 未启用", mc.Plugin)
	}
	ch, err := s.buildChannel(ctx, q, mc)
	if err != nil {
		return nil, err
	}
	return &loaded{Model: mc, Plugin: p, Chan: ch}, nil
}

// buildChannel 把落库的通道转成插件可用的实例（解密 config 与绑定的公众号 / 小程序密钥）。
func (s *Service) buildChannel(ctx context.Context, q db.Querier, mc *model.Channel) (*channel.Channel, error) {
	raw := map[string]any{}
	if err := s.d.Secret.OpenJSON(mc.Config, &raw); err != nil {
		// 不输出密文与解密细节
		s.d.Logger.ErrorContext(ctx, "payout: 通道参数解密失败", "channel_id", mc.ID)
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
	if pt, err := store.PayTypeGet(ctx, q, mc.PayTypeID); err == nil {
		ch.PayType = pt.Name
	}
	for _, bind := range []struct {
		id  *int64
		dst **channel.WxAccount
	}{{mc.WxMPID, &ch.WxMP}, {mc.WxMiniID, &ch.WxMini}} {
		if bind.id == nil {
			continue
		}
		acc, err := store.WxAccountGet(ctx, q, *bind.id)
		if err != nil {
			continue
		}
		sec, err := s.d.Secret.Open(acc.AppSecret)
		if err != nil {
			s.d.Logger.ErrorContext(ctx, "payout: 公众号密钥解密失败", "wx_account_id", acc.ID)
			continue
		}
		*bind.dst = &channel.WxAccount{AppID: acc.AppID, AppSecret: sec}
	}
	return ch, nil
}

// 代付方式（transfers.pay_type）。
const (
	TransferAlipay = "alipay"
	TransferWxpay  = "wxpay"
	TransferQQ     = "qqpay"
	TransferBank   = "bank"
)

// ValidTransferType 判断代付方式取值是否合法。
func ValidTransferType(t string) bool {
	return t == TransferAlipay || t == TransferWxpay || t == TransferQQ || t == TransferBank
}

// TransferTypeOfSettle 把结算收款方式（1 支付宝 2 微信 3 QQ 4 银行卡）映射为代付方式。
func TransferTypeOfSettle(settleType int16) string {
	switch settleType {
	case model.SettleAlipay:
		return TransferAlipay
	case model.SettleWxpay:
		return TransferWxpay
	case model.SettleQQ:
		return TransferQQ
	case model.SettleBank:
		return TransferBank
	}
	return ""
}

func supportsTransfer(p channel.Plugin, payType string) (channel.Transferer, bool) {
	tr, ok := p.(channel.Transferer)
	if !ok {
		return nil, false
	}
	return tr, slices.Contains(p.Info().TransTypes, payType)
}

// defaultChannelKey 返回「某代付方式默认通道」的配置项；没有对应配置项时返回空串。
func defaultChannelKey(payType string) string {
	switch payType {
	case TransferAlipay:
		return sysconf.KeyTransferChannelAlipay
	case TransferWxpay:
		return sysconf.KeyTransferChannelWxpay
	case TransferBank:
		return sysconf.KeyTransferChannelBank
	}
	return ""
}

// pickChannel 选择代付通道：显式指定 > 系统设置的默认通道 > 第一个支持该代付方式的已开启通道。
//
// 只能用平台代收通道：代付的钱从商户的平台余额（或平台自有资金）出，直清通道的上游账户是某个商户自己的，
// 用它付款等于拿这个商户的钱替别人付。
func (s *Service) pickChannel(ctx context.Context, payType string, channelID int64) (*loaded, channel.Transferer, error) {
	if channelID == 0 {
		if k := defaultChannelKey(payType); k != "" {
			channelID = s.d.Conf.GetInt(ctx, k)
		}
	}
	if channelID > 0 {
		l, err := s.loadChannel(ctx, s.d.Pool, channelID)
		if err != nil {
			return nil, nil, err
		}
		if l.Model.Status != model.StatusOn {
			return nil, nil, model.Rejected("代付通道 #%d 未开启", channelID)
		}
		if l.Model.Mode != model.ChannelModePlatform {
			return nil, nil, model.Rejected("通道 #%d 是商户直清通道，资金属于商户自己，不能用于代付；请选择平台代收通道", channelID)
		}
		tr, ok := supportsTransfer(l.Plugin, payType)
		if !ok {
			return nil, nil, model.Rejected("通道 #%d 不支持该代付方式", channelID)
		}
		return l, tr, nil
	}
	all, err := store.ChannelsAll(ctx, s.d.Pool)
	if err != nil {
		return nil, nil, err
	}
	for i := range all {
		mc := &all[i]
		if mc.Status != model.StatusOn || mc.Mode != model.ChannelModePlatform {
			continue
		}
		p, ok := channel.Get(mc.Plugin)
		if !ok {
			continue
		}
		tr, ok := supportsTransfer(p, payType)
		if !ok {
			continue
		}
		ch, err := s.buildChannel(ctx, s.d.Pool, mc)
		if err != nil {
			return nil, nil, err
		}
		return &loaded{Model: mc, Plugin: p, Chan: ch}, tr, nil
	}
	return nil, nil, model.Rejected("没有可用的代付通道")
}

// TransferChannel 是一个支持代付的通道（后台发起转账时的下拉项）。
type TransferChannel struct {
	ID         int64    `json:"id"`
	Name       string   `json:"name"`
	Plugin     string   `json:"plugin"`
	Status     int16    `json:"status"`
	TransTypes []string `json:"trans_types"`
}

// TransferChannels 列出插件支持代付的全部平台代收通道（含未开启的，由调用方按 status 展示）；直清通道不能用于代付，见 pickChannel。
func (s *Service) TransferChannels(ctx context.Context) ([]TransferChannel, error) {
	all, err := store.ChannelsAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	out := []TransferChannel{}
	for _, mc := range all {
		if mc.Mode != model.ChannelModePlatform {
			continue
		}
		p, ok := channel.Get(mc.Plugin)
		if !ok {
			continue
		}
		if _, ok := p.(channel.Transferer); !ok {
			continue
		}
		types := p.Info().TransTypes
		if len(types) == 0 {
			continue
		}
		out = append(out, TransferChannel{ID: mc.ID, Name: mc.Name, Plugin: mc.Plugin, Status: mc.Status, TransTypes: types})
	}
	return out, nil
}

// ChannelBalance 查询代付通道的账户可用余额；通道不支持时返回业务错误。
func (s *Service) ChannelBalance(ctx context.Context, channelID int64) (money.Amount, error) {
	l, err := s.loadChannel(ctx, s.d.Pool, channelID)
	if err != nil {
		return 0, err
	}
	tr, ok := l.Plugin.(channel.Transferer)
	if !ok {
		return 0, model.Rejected("该通道不支持余额查询")
	}
	amt, err := tr.Balance(ctx, l.Chan)
	if err != nil {
		var ce *channel.Error
		switch {
		case errors.Is(err, channel.ErrNotSupported):
			return 0, model.Rejected("该通道不支持余额查询")
		case errors.As(err, &ce):
			return 0, model.Rejected("查询通道余额失败：%s", ce.Msg)
		}
		s.d.Logger.WarnContext(ctx, "payout: 查询通道余额失败", "channel_id", channelID, "err", err)
		return 0, model.Rejected("查询通道余额失败，请稍后再试")
	}
	return amt, nil
}
