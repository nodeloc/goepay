package admin

import (
	"net/http"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/payout"
	"github.com/nodeloc/goepay/internal/store"
)

// enumItem 是字典里的一个取值。
type enumItem struct {
	Value any    `json:"value"`
	Label string `json:"label"`
}

// enumOf 按给定顺序生成一个整数枚举的字典。
func enumOf(name func(int16) string, values ...int16) []enumItem {
	out := make([]enumItem, 0, len(values))
	for _, v := range values {
		out = append(out, enumItem{Value: v, Label: name(v)})
	}
	return out
}

// enums 返回全部状态 / 类型枚举（取值与中文名），前端下拉框与状态标签统一从这里取。
func enums() map[string][]enumItem {
	balBiz := []string{
		model.BalOrderIncome, model.BalOrderFee, model.BalRefund, model.BalRefundFeeReturn, model.BalSettle,
		model.BalSettleReturn, model.BalTransfer, model.BalTransferReturn, model.BalRecharge, model.BalAdjust,
		model.BalOrderFreeze, model.BalOrderUnfreeze,
	}
	biz := make([]enumItem, 0, len(balBiz))
	for _, b := range balBiz {
		biz = append(biz, enumItem{Value: b, Label: model.BalanceBizName(b)})
	}
	transferTypes := make([]enumItem, 0, 3)
	for _, t := range []struct{ v, l string }{{"alipay", "支付宝"}, {"wxpay", "微信"}, {"bank", "银行卡"}} {
		if payout.ValidTransferType(t.v) {
			transferTypes = append(transferTypes, enumItem{Value: t.v, Label: t.l})
		}
	}
	return map[string][]enumItem{
		"order_status":     enumOf(model.OrderStatusName, model.OrderUnpaid, model.OrderPaid, model.OrderRefunded, model.OrderFrozen),
		"biz_type":         enumOf(model.BizTypeName, model.BizAPI, model.BizRecharge, model.BizQRCode, model.BizTest),
		"refund_status":    enumOf(model.RefundStatusName, model.RefundProcessing, model.RefundSuccess, model.RefundFailed, model.RefundAbnormal),
		"refund_source":    enumOf(model.RefundSourceName, model.RefundSourceAPI, model.RefundSourceMerchant, model.RefundSourceAdmin, model.RefundSourceSystem),
		"notify_status":    enumOf(model.NotifyStatusName, model.NotifyPending, model.NotifySuccess, model.NotifyAbandoned),
		"merchant_status":  enumOf(model.MerchantStatusName, model.MerchantNormal, model.MerchantPending, model.MerchantBanned),
		"settle_type":      enumOf(model.SettleTypeName, model.SettleAlipay, model.SettleWxpay, model.SettleQQ, model.SettleBank),
		"settle_status":    enumOf(model.SettleStatusName, model.SettlePending, model.SettleProcessing, model.SettleDone, model.SettleRejected),
		"transfer_status":  enumOf(model.TransferStatusName, model.TransferProcessing, model.TransferSuccess, model.TransferFailed),
		"transfer_source":  enumOf(model.TransferSourceName, model.TransferSourceAPI, model.TransferSourceMerchant, model.TransferSourceAdmin, model.TransferSourceSettle),
		"transfer_type":    transferTypes,
		"complaint_status": enumOf(model.ComplaintStatusName, model.ComplaintPending, model.ComplaintProcessing, model.ComplaintDone),
		"domain_status":    enumOf(model.DomainStatusName, model.DomainPending, model.DomainApproved, model.DomainRejected),
		"channel_mode":     enumOf(model.ChannelModeName, model.ChannelModePlatform, model.ChannelModeDirect),
		"rule_mode":        enumOf(model.RuleModeName, model.RuleOff, model.RuleAuto, model.RuleChannel, model.RuleRoll),
		"roll_kind":        enumOf(model.RollKindName, model.RollSequential, model.RollWeighted),
		"fee_mode":         enumOf(model.FeeModeName, model.FeeModeMerchant, model.FeeModeBuyer),
		"direction":        enumOf(model.DirectionName, model.DirIncome, model.DirExpense),
		"black_kind":       enumOf(model.BlackKindName, model.BlackBuyer, model.BlackIP),
		"job_status":       enumOf(model.JobStatusName, model.JobNeverRun, model.JobSuccess, model.JobFailed),
		"actor_type":       enumOf(model.ActorTypeName, model.ActorSystem, model.ActorAdmin, model.ActorMerchant),
		"balance_biz":      biz,
		"status": {
			{Value: model.StatusOn, Label: "启用"}, {Value: model.StatusOff, Label: "停用"},
		},
		"invite_status": {
			{Value: model.InviteUnused, Label: "未使用"}, {Value: model.InviteUsed, Label: "已使用"},
		},
		"pay_device": {
			{Value: model.PayDeviceAll, Label: "全部设备"}, {Value: model.PayDevicePC, Label: "仅电脑"}, {Value: model.PayDeviceMobile, Label: "仅手机"},
		},
		"wx_kind": {
			{Value: model.WxKindMP, Label: "公众号"}, {Value: model.WxKindMini, Label: "小程序"},
		},
		"key_type": {
			{Value: model.KeyTypeAny, Label: "MD5 与 RSA"}, {Value: model.KeyTypeRSAOnly, Label: "仅 RSA"},
		},
		"sign_version": {
			{Value: model.SignV1, Label: "MD5"}, {Value: model.SignV2, Label: "RSA"},
		},
		"author_type": {
			{Value: model.AuthorSystem, Label: "系统"}, {Value: model.AuthorAdmin, Label: "平台"},
			{Value: model.AuthorMerchant, Label: "商户"}, {Value: model.AuthorUser, Label: "用户"},
		},
		"risk_kind": riskKinds,
		"batch_status": {
			{Value: model.BatchOpen, Label: "待处理"}, {Value: model.BatchDone, Label: "已完成"},
		},
	}
}

type payTypeBrief struct {
	ID       int    `json:"id"`
	Name     string `json:"name"`
	ShowName string `json:"show_name"`
	Status   int16  `json:"status"`
}

type channelBrief struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Plugin    string `json:"plugin"`
	PayTypeID int    `json:"pay_type_id"`
	Mode      int16  `json:"mode"`
	Status    int16  `json:"status"`
}

type groupBrief struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

func (h *handler) payTypeBriefs(r *http.Request) ([]payTypeBrief, error) {
	list, err := store.PayTypeList(r.Context(), h.a.Pool, false)
	if err != nil {
		return nil, err
	}
	out := make([]payTypeBrief, 0, len(list))
	for _, p := range list {
		out = append(out, payTypeBrief{ID: p.ID, Name: p.Name, ShowName: p.ShowName, Status: p.Status})
	}
	return out, nil
}

func (h *handler) channelBriefs(r *http.Request) ([]channelBrief, error) {
	list, err := store.ChannelsAll(r.Context(), h.a.Pool)
	if err != nil {
		return nil, err
	}
	out := make([]channelBrief, 0, len(list))
	for _, c := range list {
		out = append(out, channelBrief{ID: c.ID, Name: c.Name, Plugin: c.Plugin, PayTypeID: c.PayTypeID, Mode: c.Mode, Status: c.Status})
	}
	return out, nil
}

func (h *handler) groupBriefs(r *http.Request) ([]groupBrief, error) {
	list, err := store.GroupList(r.Context(), h.a.Pool)
	if err != nil {
		return nil, err
	}
	out := make([]groupBrief, 0, len(list))
	for _, g := range list {
		out = append(out, groupBrief{ID: g.ID, Name: g.Name})
	}
	return out, nil
}

// GET /dict 一次取回全部字典：枚举、支付方式、通道简表、商户组简表。任何已登录管理员可用。
func (h *handler) dict(w http.ResponseWriter, r *http.Request) {
	pts, err := h.payTypeBriefs(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	chs, err := h.channelBriefs(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	gs, err := h.groupBriefs(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"enums": enums(), "pay_types": pts, "channels": chs, "groups": gs})
}

// GET /dict/enums
func (h *handler) dictEnums(w http.ResponseWriter, r *http.Request) {
	httpx.OK(w, enums())
}

// GET /dict/pay-types
func (h *handler) dictPayTypes(w http.ResponseWriter, r *http.Request) {
	items, err := h.payTypeBriefs(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": items})
}

// GET /dict/channels
func (h *handler) dictChannels(w http.ResponseWriter, r *http.Request) {
	items, err := h.channelBriefs(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": items})
}

// GET /dict/groups
func (h *handler) dictGroups(w http.ResponseWriter, r *http.Request) {
	items, err := h.groupBriefs(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": items})
}

// GET /dict/merchants?q= 商户选择框的搜索（按商户号精确或邮箱 / 手机等模糊匹配），最多返回 20 条。
func (h *handler) dictMerchants(w http.ResponseWriter, r *http.Request) {
	f := store.MerchantFilter{Keyword: httpx.QueryString(r, "q")}
	list, _, err := store.MerchantList(r.Context(), h.a.Pool, f, store.Page{Page: 1, Size: 20})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	type brief struct {
		ID     int64  `json:"id"`
		Name   string `json:"name"`
		Status int16  `json:"status"`
	}
	items := make([]brief, 0, len(list))
	rf := &refs{merchants: map[int64]model.Merchant{}}
	for i := range list {
		rf.merchants[list[i].ID] = list[i]
		items = append(items, brief{ID: list[i].ID, Name: rf.merchantName(list[i].ID), Status: list[i].Status})
	}
	httpx.OK(w, map[string]any{"items": items})
}
