package applyment

import (
	"context"
	"encoding/json"

	ap "github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// Item 是进件申请在列表 / 详情里的对外形状。表单数据（info）不在其中，详情另行给出脱敏后的值。
type Item struct {
	*model.ApplyMerchant
	ApplyChannelName string `json:"apply_channel_name"`
	Plugin           string `json:"plugin"`
	MerchantName     string `json:"merchant_name,omitempty"`
	MchTypeText      string `json:"mch_type_text"`
	StatusText       string `json:"status_text"`
	Price            string `json:"price"`
	SignURL          string `json:"sign_url"`
	PayEnabled       *bool  `json:"pay_enabled"`
}

// Items 把申请转换成对外形状。forMerchant 为 true 时去掉仅后台可见的字段（备注）。
func (s *Service) Items(ctx context.Context, rows []model.ApplyMerchant, forMerchant bool) ([]Item, error) {
	chs, err := store.ApplyChannelsAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*model.ApplyChannel, len(chs))
	for i := range chs {
		byID[chs[i].ID] = &chs[i]
	}
	out := make([]Item, 0, len(rows))
	for i := range rows {
		row := rows[i]
		if forMerchant {
			row.Remark = ""
		}
		it := Item{ApplyMerchant: &row, StatusText: model.ApplyStatusName(row.Status), PayEnabled: s.PayEnabled(ctx, &row)}
		if c, ok := byID[row.ApplyChannelID]; ok {
			it.ApplyChannelName, it.Plugin, it.Price = c.Name, c.Plugin, c.Price.String()
		}
		it.MchTypeText = MchTypeLabel(it.Plugin, row.MchType)
		if v, ok := extOf(&row)["sign_url"].(string); ok {
			it.SignURL = v
		}
		if len(row.Ext) == 0 {
			row.Ext = json.RawMessage("{}")
		}
		out = append(out, it)
	}
	return out, nil
}

// DetailView 是详情接口的输出。
type DetailView struct {
	Applyment  Item           `json:"applyment"`
	Form       *ap.Form       `json:"form"`
	Info       map[string]any `json:"info"`
	Operations []ap.Operation `json:"operations"`
	FormError  string         `json:"form_error,omitempty"`
}

// View 组装详情输出。
func (s *Service) View(ctx context.Context, a *model.ApplyMerchant, forMerchant bool) (*DetailView, error) {
	d, err := s.Detail(ctx, a)
	if err != nil {
		return nil, err
	}
	items, err := s.Items(ctx, []model.ApplyMerchant{*a}, forMerchant)
	if err != nil {
		return nil, err
	}
	return &DetailView{Applyment: items[0], Form: d.Form, Info: d.Info, Operations: d.Operations, FormError: d.FormError}, nil
}
