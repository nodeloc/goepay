package wxpaysp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/wxpayn"
)

// 银行、支行、城市字典。都是微信支付公开的参考数据，进程内缓存一段时间以减少上游调用。
const (
	dictTTL       = 12 * time.Hour
	pageLimit     = 200 // 上游单页上限
	outPage       = 50  // 返回给前端的单页条数
	maxDictPages  = 20  // 整表拉取时最多翻的页数
	pathCorporate = "/v3/capital/capitallhh/banks/corporate-banking"
	pathPersonal  = "/v3/capital/capitallhh/banks/personal-banking"
	pathSearch    = "/v3/capital/capitallhh/banks/search-banks-by-bank-account"
	pathProvinces = "/v3/capital/capitallhh/areas/provinces"
)

var reCardNo = regexp.MustCompile(`^\d{10,30}$`)

type bankInfo struct {
	BankAlias       string      `json:"bank_alias"`
	BankAliasCode   string      `json:"bank_alias_code"`
	AccountBank     string      `json:"account_bank"`
	AccountBankCode json.Number `json:"account_bank_code"`
	NeedBankBranch  bool        `json:"need_bank_branch"`
}

func (b bankInfo) option() applyment.Option {
	return applyment.Option{Value: b.BankAliasCode, Label: b.BankAlias, Extra: map[string]any{
		"account_bank": b.AccountBank, "need_bank_branch": strconv.FormatBool(b.NeedBankBranch),
	}}
}

type pageResp[T any] struct {
	TotalCount int `json:"total_count"`
	Count      int `json:"count"`
	Data       []T `json:"data"`
}

func dictErr(err error) error {
	if code, msg, ok := wxpayn.IsDefinite(err); ok {
		return channel.NewError(code, msg)
	}
	return err
}

// fetchAll 翻页拉取整张列表（有上限）。
func fetchAll[T any](ctx context.Context, api *wxpayn.API, path string, q url.Values) ([]T, error) {
	var all []T
	for page := 0; page < maxDictPages; page++ {
		qq := url.Values{}
		for k, v := range q {
			qq[k] = v
		}
		qq.Set("offset", strconv.Itoa(page*pageLimit))
		qq.Set("limit", strconv.Itoa(pageLimit))
		var out pageResp[T]
		if err := api.Call(ctx, http.MethodGet, path, qq, nil, "", &out); err != nil {
			return nil, dictErr(err)
		}
		all = append(all, out.Data...)
		if len(out.Data) == 0 || len(all) >= out.TotalCount {
			break
		}
	}
	return all, nil
}

func paginate(opts []applyment.Option, keyword string, page int) ([]applyment.Option, bool) {
	if keyword != "" {
		filtered := opts[:0:0]
		for _, o := range opts {
			if strings.Contains(o.Label, keyword) {
				filtered = append(filtered, o)
			}
		}
		opts = filtered
	}
	if page < 1 {
		page = 1
	}
	start := (page - 1) * outPage
	if start >= len(opts) {
		return []applyment.Option{}, false
	}
	end := min(start+outPage, len(opts))
	return opts[start:end], end < len(opts)
}

// Banks 返回对公 / 对私银行列表；keyword 为 10 位以上数字时按银行卡号识别开户银行。
func (p *Plugin) Banks(ctx context.Context, env *applyment.Env, accountType, keyword string, page int) ([]applyment.Option, bool, error) {
	api, err := p.api(env)
	if err != nil {
		return nil, false, err
	}
	keyword = strings.TrimSpace(keyword)
	if reCardNo.MatchString(keyword) {
		enc := api.Encrypter(ctx)
		ct, err := enc.Encrypt(keyword)
		if err != nil {
			return nil, false, err
		}
		var out pageResp[bankInfo]
		if err := api.Call(ctx, http.MethodGet, pathSearch, url.Values{"account_number": {ct}}, nil, enc.Serial(), &out); err != nil {
			return nil, false, dictErr(err)
		}
		opts := make([]applyment.Option, 0, len(out.Data))
		for _, b := range out.Data {
			opts = append(opts, b.option())
		}
		return opts, false, nil
	}
	path := pathPersonal
	if accountType == AccountCorporate {
		path = pathCorporate
	}
	v, err := p.cached("banks:"+api.MchID()+":"+path, dictTTL, func() (any, error) {
		list, err := fetchAll[bankInfo](ctx, api, path, nil)
		if err != nil {
			return nil, err
		}
		opts := make([]applyment.Option, 0, len(list))
		for _, b := range list {
			opts = append(opts, b.option())
		}
		return opts, nil
	})
	if err != nil {
		return nil, false, err
	}
	items, more := paginate(v.([]applyment.Option), keyword, page)
	return items, more, nil
}

// Regions 返回省市（GB/T 2260 代码，进件报文的省市编码使用它）。
func (p *Plugin) Regions(_ context.Context, _ *applyment.Env, parent string) ([]applyment.Option, error) {
	return applyment.CNRegions(parent), nil
}

type province struct {
	Name string      `json:"province_name"`
	Code json.Number `json:"province_code"`
}

type city struct {
	Name string      `json:"city_name"`
	Code json.Number `json:"city_code"`
}

// capitalCity 把 GB/T 2260 的市级代码换成微信支付资金接口的城市编码（两套编码不同，按名称对应）。
func (p *Plugin) capitalCity(ctx context.Context, api *wxpayn.API, gbCity string) (string, error) {
	cityName := applyment.CNRegionName(gbCity)
	provName := applyment.CNRegionName(gbCity[:min(2, len(gbCity))] + "0000")
	if cityName == "" || provName == "" {
		return "", channel.NewError("", "请重新选择开户银行省市")
	}
	v, err := p.cached("provinces:"+api.MchID(), dictTTL, func() (any, error) {
		return fetchAll[province](ctx, api, pathProvinces, nil)
	})
	if err != nil {
		return "", err
	}
	var provCode string
	for _, pr := range v.([]province) {
		if sameRegion(pr.Name, provName) {
			provCode = pr.Code.String()
			break
		}
	}
	if provCode == "" {
		return "", channel.NewError("", "微信支付暂不支持该省份的支行查询")
	}
	cp := pathProvinces + "/" + url.PathEscape(provCode) + "/cities"
	cv, err := p.cached("cities:"+api.MchID()+":"+provCode, dictTTL, func() (any, error) {
		return fetchAll[city](ctx, api, cp, nil)
	})
	if err != nil {
		return "", err
	}
	cities := cv.([]city)
	for _, c := range cities {
		if sameRegion(c.Name, cityName) {
			return c.Code.String(), nil
		}
	}
	if gbCity[2:] == "0000" && len(cities) == 1 { // 直辖市：以省级代码作为「市」
		return cities[0].Code.String(), nil
	}
	return "", channel.NewError("", "微信支付暂不支持该城市的支行查询")
}

// sameRegion 比较两个行政区名称（容忍「市」「地区」「盟」等后缀的差异）。
func sameRegion(a, b string) bool {
	if a == b {
		return true
	}
	trim := func(s string) string {
		for _, suf := range []string{"特别行政区", "自治区", "地区", "省", "市", "盟"} {
			s = strings.TrimSuffix(s, suf)
		}
		return s
	}
	return trim(a) != "" && trim(a) == trim(b)
}

type branch struct {
	Name string `json:"bank_branch_name"`
	ID   string `json:"bank_branch_id"`
}

// Branches 返回某银行在某城市的支行；city 为 GB/T 2260 市级代码。
func (p *Plugin) Branches(ctx context.Context, env *applyment.Env, bank, gbCity, keyword string, page int) ([]applyment.Option, bool, error) {
	if bank == "" || gbCity == "" {
		return []applyment.Option{}, false, nil
	}
	api, err := p.api(env)
	if err != nil {
		return nil, false, err
	}
	cityCode, err := p.capitalCity(ctx, api, gbCity)
	if err != nil {
		return nil, false, err
	}
	path := "/v3/capital/capitallhh/banks/" + url.PathEscape(bank) + "/branches"
	v, err := p.cached("branches:"+api.MchID()+":"+bank+":"+cityCode, time.Hour, func() (any, error) {
		list, err := fetchAll[branch](ctx, api, path, url.Values{"city_code": {cityCode}})
		if err != nil {
			return nil, err
		}
		opts := make([]applyment.Option, 0, len(list))
		for _, b := range list {
			opts = append(opts, applyment.Option{Value: b.ID, Label: b.Name})
		}
		return opts, nil
	})
	if err != nil {
		return nil, false, err
	}
	items, more := paginate(v.([]applyment.Option), strings.TrimSpace(keyword), page)
	return items, more, nil
}
