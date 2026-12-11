package profitshare

import (
	"context"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/store"
)

// ReceiverView 是接收方对外展示的形状：账号只给掩码，姓名只给掩码。
type ReceiverView struct {
	model.PSReceiver
	AccountTypeText string `json:"account_type_text"`
	NameMask        string `json:"name_mask"`
	OwnerText       string `json:"owner_text"`
	BearerText      string `json:"bearer_text"`
	StatusText      string `json:"status_text"`
}

// ViewReceiver 组装接收方的展示形状。
func (s *Service) ViewReceiver(r *model.PSReceiver) ReceiverView {
	v := ReceiverView{
		PSReceiver: *r, AccountTypeText: AccountTypeName(r.AccountType), OwnerText: model.PSOwnerName(r.Owner),
		BearerText: model.PSBearerName(r.Bearer), StatusText: onOff(r.Status),
	}
	v.NameMask = s.nameMask(r.Name)
	return v
}

func (s *Service) nameMask(sealed string) string {
	if sealed == "" {
		return ""
	}
	name, err := s.d.Secret.Open(sealed)
	if err != nil {
		return "****"
	}
	r := []rune(name)
	switch len(r) {
	case 1:
		return "*"
	case 2:
		return string(r[0]) + "*"
	}
	return secret.Mask(name, 1)
}

func onOff(v int16) string {
	if v == model.StatusOn {
		return "已启用"
	}
	return "已停用"
}

// ItemView 是分账明细的展示形状。
type ItemView struct {
	model.PSOrderItem
	AccountTypeText string `json:"account_type_text"`
	NameMask        string `json:"name_mask"`
	OwnerText       string `json:"owner_text"`
	BearerText      string `json:"bearer_text"`
	StatusText      string `json:"status_text"`
}

// ReturnView 是分账回退的展示形状。
type ReturnView struct {
	model.PSReturn
	StatusText string `json:"status_text"`
	SourceText string `json:"source_text"`
}

// OrderView 是分账单的展示形状。
type OrderView struct {
	model.PSOrder
	RequestNo        string       `json:"request_no"` // 当前这一次向上游发起所用的分账请求号
	StatusText       string       `json:"status_text"`
	FinishStatusText string       `json:"finish_status_text"`
	Items            []ItemView   `json:"items"`
	Returns          []ReturnView `json:"returns,omitempty"`
}

func returnSourceName(v int16) string {
	if v == model.PSReturnByAdmin {
		return "后台手动"
	}
	return "退款联动"
}

// ViewOrder 组装分账单的展示形状。items 为 nil 时不读明细；withReturns 为 true 时同时读出回退记录。
func (s *Service) ViewOrder(ctx context.Context, ps *model.PSOrder, items []model.PSOrderItem, withReturns bool) (OrderView, error) {
	v := OrderView{
		PSOrder: *ps, RequestNo: ps.RequestNo(), StatusText: model.PSStatusName(ps.Status),
		FinishStatusText: model.PSFinishStatusName(ps.FinishStatus), Items: []ItemView{},
	}
	for i := range items {
		it := &items[i]
		v.Items = append(v.Items, ItemView{
			PSOrderItem: *it, AccountTypeText: AccountTypeName(it.AccountType), NameMask: s.nameMask(it.Name),
			OwnerText: model.PSOwnerName(it.Owner), BearerText: model.PSBearerName(it.Bearer),
			StatusText: model.PSItemStatusName(it.Status),
		})
	}
	if withReturns {
		rets, err := store.PSReturnsByShareNo(ctx, s.d.Pool, ps.ShareNo)
		if err != nil {
			return v, err
		}
		v.Returns = make([]ReturnView, 0, len(rets))
		for _, r := range rets {
			v.Returns = append(v.Returns, ReturnView{PSReturn: r, StatusText: model.PSReturnStatusName(r.Status), SourceText: returnSourceName(r.Source)})
		}
	}
	return v, nil
}

// GetOrder 读取分账单详情（含明细与回退记录）。merchantID 非 0 时必须属于该商户，否则按不存在处理。
func (s *Service) GetOrder(ctx context.Context, shareNo string, merchantID int64) (OrderView, error) {
	ps, err := store.PSOrderGet(ctx, s.d.Pool, shareNo)
	if err != nil {
		return OrderView{}, errNotFound(err, "分账单不存在")
	}
	if merchantID != 0 && ps.MerchantID != merchantID {
		return OrderView{}, model.NotFound("分账单不存在")
	}
	items, err := store.PSOrderItems(ctx, s.d.Pool, shareNo)
	if err != nil {
		return OrderView{}, err
	}
	return s.ViewOrder(ctx, ps, items, true)
}

// ListOrders 分页查询分账单（带明细，不带回退记录）。
func (s *Service) ListOrders(ctx context.Context, f store.PSOrderFilter, p store.Page) ([]OrderView, int64, error) {
	list, total, err := store.PSOrderList(ctx, s.d.Pool, f, p)
	if err != nil {
		return nil, 0, err
	}
	nos := make([]string, 0, len(list))
	for _, ps := range list {
		nos = append(nos, ps.ShareNo)
	}
	all, err := store.PSOrderItemsOf(ctx, s.d.Pool, nos)
	if err != nil {
		return nil, 0, err
	}
	byNo := map[string][]model.PSOrderItem{}
	for _, it := range all {
		byNo[it.ShareNo] = append(byNo[it.ShareNo], it)
	}
	out := make([]OrderView, 0, len(list))
	for i := range list {
		v, err := s.ViewOrder(ctx, &list[i], byNo[list[i].ShareNo], false)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, v)
	}
	return out, total, nil
}

// Summary 返回符合条件的分账单汇总。
func (s *Service) Summary(ctx context.Context, f store.PSOrderFilter) (*store.PSOrderTotals, error) {
	return store.PSOrderSummary(ctx, s.d.Pool, f)
}
