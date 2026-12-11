package profitshare

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/store"
)

// 分账接收方的维护。
//
//   - 接收方挂在「通道 + 子通道」（即上游的收款主体）下：0 号子通道表示用平台通道自身参数收款的订单；
//   - 适用商户为 0 表示该通道下全部商户（仅平台配置）；商户自行配置的接收方只对该商户自己的订单生效，
//     其分账金额恒由商户承担；
//   - 账号类型、账号、姓名、通道、子通道、适用商户创建后不可修改（订单快照凭 ID 读取），要改请删除后重建；
//   - 新增时先向上游登记接收方（AddReceiver），上游拒绝则不保存；
//   - 同一订单可能同时命中「全部商户」与「指定商户」的接收方：保存前按最坏情况校验比例合计不超过上限。

// ReceiverInput 是新增 / 修改接收方的入参；指针字段为 nil 表示不修改（新增时取默认值）。
type ReceiverInput struct {
	// 以下仅新增时使用
	ChannelID    int64
	SubChannelID int64
	MerchantID   int64
	AccountType  string
	Account      string
	Name         string

	Bearer    *int16 // 仅平台配置的接收方可选；商户配置的恒为商户承担
	Relation  *string
	RateBP    *money.BP
	MinAmount *money.Amount
	Status    *int16
	Remark    *string
}

// accountTypes 返回插件支持的接收方账号类型。
func accountTypes(plugin string) []string {
	switch plugin {
	case "wxpay", "wxpayn":
		return []string{channel.PSMerchant, channel.PSPersonalOpenID}
	case "alipay":
		return []string{channel.PSAlipayUserID, channel.PSAlipayLoginName}
	}
	return []string{channel.PSMerchant, channel.PSPersonalOpenID, channel.PSAlipayUserID, channel.PSAlipayLoginName}
}

// AccountTypes 返回某通道插件支持的接收方账号类型（供表单渲染）。
func AccountTypes(plugin string) []string { return accountTypes(plugin) }

// AccountTypeName 返回接收方账号类型的中文名。
func AccountTypeName(t string) string {
	switch t {
	case channel.PSMerchant:
		return "微信商户号"
	case channel.PSPersonalOpenID:
		return "微信个人(openid)"
	case channel.PSAlipayUserID:
		return "支付宝用户号"
	case channel.PSAlipayLoginName:
		return "支付宝登录账号"
	}
	return t
}

func maskAccount(s string) string {
	if utf8.RuneCountInString(s) > 8 {
		return secret.Mask(s, 3)
	}
	return secret.Mask(s, 1)
}

func validText(s string) bool {
	return !strings.ContainsAny(s, "\r\n\t\x00<>")
}

// profitChannel 读取通道并确认其插件支持分账。
func (s *Service) profitChannel(ctx context.Context, channelID int64) (*model.Channel, channel.ProfitSharer, error) {
	c, err := store.ChannelGet(ctx, s.d.Pool, channelID)
	if err != nil {
		return nil, nil, errNotFound(err, "通道不存在")
	}
	p, ok := channel.Get(c.Plugin)
	if !ok {
		return nil, nil, model.Rejected("该通道的插件未启用")
	}
	sh, ok := p.(channel.ProfitSharer)
	if !ok {
		return nil, nil, model.Rejected("该通道的插件不支持分账")
	}
	return c, sh, nil
}

// GetReceiver 读取接收方（不含已删除的）。merchantID 非 0 时必须是该商户自行配置的，否则按不存在处理。
func (s *Service) GetReceiver(ctx context.Context, id, merchantID int64) (*model.PSReceiver, error) {
	r, err := store.PSReceiverGet(ctx, s.d.Pool, id)
	if err != nil {
		return nil, errNotFound(err, "分账接收方不存在")
	}
	if r.DeletedAt != nil || (merchantID != 0 && (r.Owner != model.PSOwnerMerchant || r.MerchantID != merchantID)) {
		return nil, model.NotFound("分账接收方不存在")
	}
	return r, nil
}

// RevealReceiver 解密接收方的完整账号与姓名（后台「查看完整账号」，调用方负责权限与审计）。
func (s *Service) RevealReceiver(ctx context.Context, id int64) (account, name string, err error) {
	r, err := s.GetReceiver(ctx, id, 0)
	if err != nil {
		return "", "", err
	}
	if account, err = s.d.Secret.Open(r.Account); err != nil {
		return "", "", err
	}
	if r.Name != "" {
		if name, err = s.d.Secret.Open(r.Name); err != nil {
			return "", "", err
		}
	}
	return account, name, nil
}

// CreateReceiver 新增接收方。merchantID 非 0 表示商户自行配置（校验系统开关、只能挂在自己名下、由商户承担）。
func (s *Service) CreateReceiver(ctx context.Context, in ReceiverInput, merchantID int64) (*model.PSReceiver, error) {
	c, sharer, err := s.profitChannel(ctx, in.ChannelID)
	if err != nil {
		return nil, err
	}
	r := &model.PSReceiver{
		ChannelID: c.ID, SubChannelID: in.SubChannelID, MerchantID: in.MerchantID, Owner: model.PSOwnerPlatform,
		Bearer: model.PSBearerPlatform, AccountType: strings.TrimSpace(in.AccountType), Status: model.StatusOn,
	}
	if merchantID != 0 {
		if !s.MerchantReceiversOpen(ctx) {
			return nil, model.Rejected("平台未开放自行配置分账接收方")
		}
		if !c.ProfitSharing || c.Status != model.StatusOn {
			return nil, model.Rejected("该通道未开启分账")
		}
		r.MerchantID, r.Owner, r.Bearer = merchantID, model.PSOwnerMerchant, model.PSBearerMerchant
	} else if in.Bearer != nil {
		if *in.Bearer != model.PSBearerPlatform && *in.Bearer != model.PSBearerMerchant {
			return nil, model.BadRequest("承担方取值不正确")
		}
		r.Bearer = *in.Bearer
	}
	if r.SubChannelID < 0 || r.MerchantID < 0 {
		return nil, model.BadRequest("参数不正确")
	}
	if r.SubChannelID > 0 {
		sc, err := store.SubChannelGet(ctx, s.d.Pool, r.SubChannelID)
		if err != nil || sc.ChannelID != c.ID {
			return nil, model.BadRequest("子通道不存在或不属于该通道")
		}
		if r.MerchantID == 0 {
			r.MerchantID = sc.MerchantID
		}
		if sc.MerchantID != r.MerchantID {
			return nil, model.BadRequest("子通道不属于该商户")
		}
	}
	if r.MerchantID > 0 && merchantID == 0 {
		if _, err := store.MerchantGet(ctx, s.d.Pool, r.MerchantID); err != nil {
			return nil, model.BadRequest("商户不存在")
		}
	}
	if r.Bearer == model.PSBearerMerchant && r.MerchantID == 0 {
		return nil, model.BadRequest("适用于全部商户的接收方只能由平台承担")
	}
	if !slices.Contains(accountTypes(c.Plugin), r.AccountType) {
		return nil, model.BadRequest("该通道不支持此类接收方账号")
	}
	account, name := strings.TrimSpace(in.Account), strings.TrimSpace(in.Name)
	switch {
	case account == "" || len(account) > 64 || !validText(account):
		return nil, model.BadRequest("请正确填写接收方账号")
	case utf8.RuneCountInString(name) > 64 || !validText(name):
		return nil, model.BadRequest("接收方姓名 / 名称过长或包含非法字符")
	case (r.AccountType == channel.PSMerchant || r.AccountType == channel.PSAlipayLoginName) && name == "":
		return nil, model.BadRequest("该类接收方需要填写姓名 / 商户全称（上游会校验）")
	}
	if err := s.applyMutable(r, in); err != nil {
		return nil, err
	}
	if r.RateBP <= 0 {
		return nil, model.BadRequest("请填写分账比例")
	}
	if err := s.checkCap(ctx, c, r); err != nil {
		return nil, err
	}
	if r.Account, err = s.d.Secret.Seal(account); err != nil {
		return nil, err
	}
	if name != "" {
		if r.Name, err = s.d.Secret.Seal(name); err != nil {
			return nil, err
		}
	}
	r.AccountMask = maskAccount(account)

	// 先向上游登记，上游不接受就不保存
	if err := s.registerUpstream(ctx, sharer, c.ID, r.SubChannelID, channel.PSReceiver{
		Type: r.AccountType, Account: account, Name: name, Relation: r.Relation,
	}); err != nil {
		return nil, err
	}
	if err := store.PSReceiverInsert(ctx, s.d.Pool, r); err != nil {
		return nil, err
	}
	s.invalidateReceivers(ctx)
	return r, nil
}

// applyMutable 把可修改的字段应用到 r 上并校验。
func (s *Service) applyMutable(r *model.PSReceiver, in ReceiverInput) error {
	if in.Relation != nil {
		v := strings.ToUpper(strings.TrimSpace(*in.Relation))
		if len(v) > 32 || strings.Trim(v, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_") != "" {
			return model.BadRequest("与分账方的关系取值不正确（上游枚举值，如 PARTNER、SUPPLIER）")
		}
		r.Relation = v
	}
	if in.RateBP != nil {
		if *in.RateBP <= 0 || *in.RateBP > money.FullBP {
			return model.BadRequest("分账比例应在 0.01% 到 100% 之间")
		}
		r.RateBP = *in.RateBP
	}
	if in.MinAmount != nil {
		if *in.MinAmount < 0 || *in.MinAmount > money.MaxAmount {
			return model.BadRequest("最低订单金额不正确")
		}
		r.MinAmount = *in.MinAmount
	}
	if in.Status != nil {
		if *in.Status != model.StatusOff && *in.Status != model.StatusOn {
			return model.BadRequest("状态取值不正确")
		}
		r.Status = *in.Status
	}
	if in.Remark != nil {
		v := strings.TrimSpace(*in.Remark)
		if utf8.RuneCountInString(v) > 200 {
			return model.BadRequest("备注过长（最多 200 个字）")
		}
		r.Remark = v
	}
	return nil
}

// checkCap 校验 r 生效后，任何一笔订单可能同时命中的接收方比例合计都不超过上限。
// 停用的 r 不参与（启用时再校验）；已停用的其它接收方也不计入。商户自行配置的一律计入（不论系统开关）。
func (s *Service) checkCap(ctx context.Context, c *model.Channel, r *model.PSReceiver) error {
	if r.Status != model.StatusOn {
		return nil
	}
	limit := s.MaxRate(ctx, c.Plugin)
	if r.RateBP > limit {
		return model.BadRequest("分账比例不能超过 %s%%", limit.String())
	}
	all, err := store.PSReceiversOfChannel(ctx, s.d.Pool, c.ID)
	if err != nil {
		return err
	}
	var global money.BP
	perMerchant := map[int64]money.BP{}
	add := func(x *model.PSReceiver) {
		if x.SubChannelID != r.SubChannelID || x.Status != model.StatusOn {
			return
		}
		if x.MerchantID == 0 {
			global += x.RateBP
		} else {
			perMerchant[x.MerchantID] += x.RateBP
		}
	}
	for i := range all {
		if all[i].ID != r.ID {
			add(&all[i])
		}
	}
	add(r)
	worst := global
	for _, v := range perMerchant {
		worst = max(worst, global+v)
	}
	if worst > limit {
		return model.Rejected("同一笔订单命中的分账比例合计将达到 %s%%，超过上限 %s%%", worst.String(), limit.String())
	}
	return nil
}

// registerUpstream 向上游登记接收方（使用该通道 / 子通道的参数）。
func (s *Service) registerUpstream(ctx context.Context, sharer channel.ProfitSharer, channelID, subID int64, pr channel.PSReceiver) error {
	_, _, ch, err := s.d.Trade.ChannelWithSub(ctx, channelID, subID)
	if err != nil {
		if be, ok := model.AsBizError(err); ok {
			return be
		}
		s.d.Logger.ErrorContext(ctx, "profitshare: 读取通道参数失败", "channel_id", channelID, "sub_channel_id", subID, "err", err)
		return model.Rejected("通道参数无法读取，请检查通道配置")
	}
	uctx, cancel := detach(ctx)
	defer cancel()
	if err := sharer.AddReceiver(uctx, ch, pr); err != nil {
		if isDefinite(err) {
			return model.Rejected("上游登记分账接收方失败：%s", errText(err))
		}
		s.d.Logger.WarnContext(ctx, "profitshare: 登记分账接收方结果未知", "channel_id", channelID, "err", err)
		return model.Rejected("上游登记分账接收方无响应，请稍后重试")
	}
	return nil
}

// UpdateReceiver 修改接收方的可变字段（承担方、关系、比例、最低金额、状态、备注）。
// merchantID 非 0 表示商户本人修改：只能改自己配置的，不能改承担方。
func (s *Service) UpdateReceiver(ctx context.Context, id int64, in ReceiverInput, merchantID int64) (*model.PSReceiver, error) {
	r, err := s.GetReceiver(ctx, id, merchantID)
	if err != nil {
		return nil, err
	}
	c, sharer, err := s.profitChannel(ctx, r.ChannelID)
	if err != nil {
		return nil, err
	}
	if merchantID != 0 && !s.MerchantReceiversOpen(ctx) {
		return nil, model.Rejected("平台未开放自行配置分账接收方")
	}
	before := *r
	if in.Bearer != nil {
		if merchantID != 0 || r.Owner == model.PSOwnerMerchant {
			if *in.Bearer != model.PSBearerMerchant {
				return nil, model.BadRequest("商户配置的接收方只能由商户承担")
			}
		} else {
			if *in.Bearer != model.PSBearerPlatform && *in.Bearer != model.PSBearerMerchant {
				return nil, model.BadRequest("承担方取值不正确")
			}
			if *in.Bearer == model.PSBearerMerchant && r.MerchantID == 0 {
				return nil, model.BadRequest("适用于全部商户的接收方只能由平台承担")
			}
			r.Bearer = *in.Bearer
		}
	}
	if err := s.applyMutable(r, in); err != nil {
		return nil, err
	}
	if err := s.checkCap(ctx, c, r); err != nil {
		return nil, err
	}
	f := store.Fields{}
	if r.Bearer != before.Bearer {
		f["bearer"] = r.Bearer
	}
	if r.Relation != before.Relation {
		f["relation"] = r.Relation
	}
	if r.RateBP != before.RateBP {
		f["rate_bp"] = r.RateBP
	}
	if r.MinAmount != before.MinAmount {
		f["min_amount"] = r.MinAmount
	}
	if r.Status != before.Status {
		f["status"] = r.Status
	}
	if r.Remark != before.Remark {
		f["remark"] = r.Remark
	}
	if len(f) == 0 {
		return r, nil
	}
	if r.Relation != before.Relation {
		// 关系类型是上游登记的一部分：重新登记（上游幂等）
		account, name, err := s.RevealReceiver(ctx, id)
		if err != nil {
			return nil, err
		}
		if err := s.registerUpstream(ctx, sharer, c.ID, r.SubChannelID, channel.PSReceiver{
			Type: r.AccountType, Account: account, Name: name, Relation: r.Relation,
		}); err != nil {
			return nil, err
		}
	}
	if _, err := store.PSReceiverUpdate(ctx, s.d.Pool, id, f); err != nil {
		return nil, err
	}
	s.invalidateReceivers(ctx)
	return s.GetReceiver(ctx, id, 0)
}

// DeleteReceiver 删除接收方（软删除）：之后的新订单不再分给它，已下的订单仍按快照分账。
// 没有未完结的分账单引用它、且同一通道下没有其它接收方使用同一账号时，顺带向上游解除登记（失败只记日志）。
func (s *Service) DeleteReceiver(ctx context.Context, id, merchantID int64) (*model.PSReceiver, error) {
	r, err := s.GetReceiver(ctx, id, merchantID)
	if err != nil {
		return nil, err
	}
	if _, err := store.PSReceiverSoftDelete(ctx, s.d.Pool, id, s.now()); err != nil {
		return nil, err
	}
	s.invalidateReceivers(ctx)
	s.unregisterUpstream(ctx, r)
	return r, nil
}

func (s *Service) unregisterUpstream(ctx context.Context, r *model.PSReceiver) {
	open, err := store.PSReceiverOpenItems(ctx, s.d.Pool, r.ID)
	if err != nil || open > 0 {
		return
	}
	account, err := s.d.Secret.Open(r.Account)
	if err != nil {
		return
	}
	others, err := store.PSReceiversOfChannel(ctx, s.d.Pool, r.ChannelID)
	if err != nil {
		return
	}
	for i := range others {
		o := &others[i]
		if o.ID == r.ID || o.SubChannelID != r.SubChannelID || o.AccountType != r.AccountType {
			continue
		}
		if v, err := s.d.Secret.Open(o.Account); err != nil || v == account {
			return
		}
	}
	_, sharer, err := s.profitChannel(ctx, r.ChannelID)
	if err != nil {
		return
	}
	_, _, ch, err := s.d.Trade.ChannelWithSub(ctx, r.ChannelID, r.SubChannelID)
	if err != nil {
		return
	}
	uctx, cancel := detach(ctx)
	defer cancel()
	if err := sharer.DeleteReceiver(uctx, ch, channel.PSReceiver{Type: r.AccountType, Account: account}); err != nil {
		s.d.Logger.WarnContext(ctx, "profitshare: 向上游解除分账接收方失败（不影响删除）", "receiver_id", r.ID, "err", err)
	}
}

// ListReceivers 分页查询接收方。
func (s *Service) ListReceivers(ctx context.Context, f store.PSReceiverFilter, p store.Page) ([]model.PSReceiver, int64, error) {
	return store.PSReceiverList(ctx, s.d.Pool, f, p)
}
