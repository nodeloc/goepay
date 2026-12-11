package admin

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// channelFeatures 是新增 / 复制通道时随通道一起写入的分账与子通道开关（见 PUT /channels/{id}/features）。
type channelFeatures struct {
	ProfitSharing  *bool `json:"profit_sharing"`
	SubRequired    *bool `json:"sub_required"`
	SubSelfService *bool `json:"sub_self_service"`
}

func isTrue(b *bool) bool { return b != nil && *b }

// any 报告是否有需要写入的开关（只有开启才需要写：新通道的三个开关默认都是关闭）。
func (f channelFeatures) any() bool {
	return isTrue(f.ProfitSharing) || isTrue(f.SubRequired) || isTrue(f.SubSelfService)
}

// check 按 PUT /channels/{id}/features 的规则校验要开启的开关（c 为即将写入的通道）。
func (f channelFeatures) check(c *model.Channel) error {
	if !f.any() {
		return nil
	}
	p, ok := channel.Get(c.Plugin)
	if !ok {
		return model.Rejected("该通道的插件未启用")
	}
	if isTrue(f.ProfitSharing) {
		if _, can := p.(channel.ProfitSharer); !can {
			return model.Rejected("该通道的插件不支持分账")
		}
	}
	if isTrue(f.SubRequired) || isTrue(f.SubSelfService) {
		if len(p.Info().SubInputs()) == 0 {
			return model.Rejected("该通道的插件不支持子通道")
		}
	}
	if isTrue(f.SubSelfService) && c.Mode != model.ChannelModeDirect {
		return model.Rejected("只有商户直清通道才能允许商户自助添加子通道（平台代收通道的款项必须进入平台账户）")
	}
	return nil
}

// insertChannelWith 在同一事务里插入通道并写入开关；c 被回填为插入后的最新行。
func (h *handler) insertChannelWith(ctx context.Context, c *model.Channel, f channelFeatures) error {
	if !f.any() {
		return store.ChannelInsert(ctx, h.a.Pool, c)
	}
	return db.InTx(ctx, h.a.Pool, func(tx pgx.Tx) error {
		if err := store.ChannelInsert(ctx, tx, c); err != nil {
			return err
		}
		on := func(b *bool) *bool {
			if isTrue(b) {
				return b
			}
			return nil
		}
		if _, err := store.ChannelSetFeatures(ctx, tx, c.ID, on(f.ProfitSharing), on(f.SubRequired), on(f.SubSelfService)); err != nil {
			return err
		}
		got, err := store.ChannelGet(ctx, tx, c.ID)
		if err != nil {
			return err
		}
		*c = *got
		return nil
	})
}

// featuresOf 返回通道当前的开关（复制通道时照抄）。
func featuresOf(c *model.Channel) channelFeatures {
	ps, sr, ss := c.ProfitSharing, c.SubRequired, c.SubSelfService
	return channelFeatures{ProfitSharing: &ps, SubRequired: &sr, SubSelfService: &ss}
}

// featuresAudit 是写进审计详情的开关（只记开启了哪些）。
func featuresAudit(f channelFeatures) map[string]bool {
	return map[string]bool{"profit_sharing": isTrue(f.ProfitSharing), "sub_required": isTrue(f.SubRequired), "sub_self_service": isTrue(f.SubSelfService)}
}
