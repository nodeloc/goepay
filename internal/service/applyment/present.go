package applyment

import (
	"context"
	"encoding/json"
	"time"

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

// 上游信息里的链接：打开它的人就能完成签约 / 授权，只在等待这一步时输出。
const (
	extSignURL  = "sign_url"             // 待签约
	extLegalURL = "legal_validation_url" // 待账户验证
)

// liveExt 返回可以输出的上游信息：去掉当前状态用不上的、已过期的链接。
func (s *Service) liveExt(a *model.ApplyMerchant) map[string]any {
	ext := extOf(a)
	if a.Status != model.ApplyToConfirm {
		delete(ext, extLegalURL)
	}
	live := a.Status == model.ApplyToSign
	if exp, _ := ext[ap.ExtSignURLExpires].(string); exp != "" {
		if t, err := time.Parse(time.RFC3339, exp); err != nil || !s.d.Now().Before(t) {
			live = false
		}
	}
	if !live {
		delete(ext, extSignURL)
		delete(ext, ap.ExtSignURLExpires)
	}
	return ext
}

// HideLinks 去掉签约 / 授权链接，用于没有操作权限的查看者。
func (it *Item) HideLinks() {
	it.SignURL = ""
	row := *it.ApplyMerchant
	ext := extOf(&row)
	delete(ext, extSignURL)
	delete(ext, extLegalURL)
	if raw, err := json.Marshal(ext); err == nil {
		row.Ext = raw
	} else {
		row.Ext = json.RawMessage("{}")
	}
	it.ApplyMerchant = &row
}

// HideLinks 去掉详情里的签约 / 授权链接与全部操作按钮。
func (v *DetailView) HideLinks() {
	v.Applyment.HideLinks()
	v.Operations = []ap.Operation{}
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
		ext := s.liveExt(&row)
		it.SignURL, _ = ext[extSignURL].(string)
		if raw, err := json.Marshal(ext); err == nil {
			row.Ext = raw
		} else {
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
