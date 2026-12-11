// Package mock 是测试用的进件插件：不访问任何上游，按约定的输入走完整的状态机，便于端到端测试与演示。
//
// 只在开启了测试通道（GOEPAY_ENABLE_MOCK_CHANNEL=true，生产环境禁止）时注册；关联的支付通道必须是 mock 通道。
//
// 约定（按「商户名称」里的关键字触发）：
//   - 含「拒绝」：提交时上游明确拒绝受理（*channel.Error）；
//   - 含「未知」：提交结果未知（返回普通错误）；其后查询时若名称还含「丢失」则上游查无此单（NotFound），否则视为已受理；
//   - 含「驳回」：审核中 → 已驳回（带驳回明细）；
//   - 含「验证」：审核中 → 待账户验证 → 待签约；
//   - 其它：审核中 → 待签约；待签约时执行操作「模拟签约」或渠道参数 auto_sign=1 时再次查询 → 已完成。
//
// 已完成时分配一个模拟的子商户号，并以 sub_mchid 覆盖 mock 通道参数创建子通道。
package mock

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/channel"
)

// MchTypes。
const (
	TypePersonal   = "personal"
	TypeEnterprise = "enterprise"
)

// Plugin 是测试进件插件。
type Plugin struct{}

// New 创建插件。
func New() *Plugin { return &Plugin{} }

var (
	_ applyment.Plugin          = (*Plugin)(nil)
	_ applyment.Directory       = (*Plugin)(nil)
	_ applyment.Operator        = (*Plugin)(nil)
	_ applyment.Notifier        = (*Plugin)(nil)
	_ applyment.ChannelActioner = (*Plugin)(nil)
	_ applyment.PayStatusSetter = (*Plugin)(nil)
)

// Info 返回插件描述。
func (p *Plugin) Info() applyment.Info {
	return applyment.Info{
		Name:           "mock",
		Title:          "测试进件（模拟）",
		ChannelPlugins: []string{"mock"},
		Inputs: []channel.Input{
			{Key: "auto_sign", Label: "自动签约", Type: channel.InputRadio, Default: "0",
				Options: []channel.Option{{Value: "0", Label: "关闭"}, {Value: "1", Label: "开启"}},
				Note:    "开启后待签约的申请在下一次查询时直接完成"},
			{Key: "notify_token", Label: "回调令牌", Type: channel.InputText, Secret: true,
				Note: "模拟管控通知回调时请求头 X-Mock-Token 必须等于该值；留空则拒绝全部回调"},
		},
		MchTypes: []channel.Option{{Value: TypePersonal, Label: "个人"}, {Value: TypeEnterprise, Label: "企业"}},
		Note:     "测试通道专用，不会访问任何上游。商户名称含「拒绝」「未知」「驳回」「验证」可模拟对应的上游结果。",
	}
}

// Form 返回测试表单：覆盖全部字段类型。
func (p *Plugin) Form(_ context.Context, _ *applyment.Env, mchType string) (*applyment.Form, error) {
	if mchType != TypePersonal && mchType != TypeEnterprise {
		return nil, channel.NewError("", "不支持的主体类型")
	}
	subject := []applyment.Field{
		{Key: "mch_name", Label: "商户名称", Type: applyment.FieldText, Required: true, MaxLen: 64},
		{Key: "id_card_name", Label: "证件姓名", Type: applyment.FieldText, Required: true, Sensitive: true, MaxLen: 32},
		{Key: "id_card_number", Label: "身份证号码", Type: applyment.FieldText, Required: true, Sensitive: true,
			Pattern: `^\d{17}[\dXx]$`, PatternMsg: "请填写 18 位身份证号码"},
		{Key: "id_card_period", Label: "身份证有效期", Type: applyment.FieldIDPeriod, Required: true},
		{Key: "id_card_copy", Label: "身份证人像面", Type: applyment.FieldImage, Required: true},
	}
	if mchType == TypeEnterprise {
		subject = append(subject,
			applyment.Field{Key: "license_number", Label: "统一社会信用代码", Type: applyment.FieldText, Required: true,
				Pattern: `^[0-9A-Za-z]{18}$`, PatternMsg: "请填写 18 位统一社会信用代码"},
			applyment.Field{Key: "license_copy", Label: "营业执照", Type: applyment.FieldFile, Required: true, Note: "图片或 PDF"},
		)
	}
	return &applyment.Form{Steps: []applyment.Step{
		{Title: "主体信息", Fields: subject},
		{Title: "经营信息", Fields: []applyment.Field{
			{Key: "scenes", Label: "经营场景", Type: applyment.FieldCheckbox, Required: true,
				Options: []applyment.Option{{Value: "store", Label: "线下门店"}, {Value: "web", Label: "网站"}}},
			{Key: "store_pics", Label: "门店照片", Type: applyment.FieldImages, MaxCount: 3, ShowIf: &applyment.Cond{Field: "scenes", Values: []string{"store"}}},
			{Key: "web_domain", Label: "网站域名", Type: applyment.FieldText, ShowIf: &applyment.Cond{Field: "scenes", Values: []string{"web"}}},
			{Key: "start_date", Label: "开业日期", Type: applyment.FieldDate},
			{Key: "category", Label: "经营类目", Type: applyment.FieldSelect, Required: true,
				Options: []applyment.Option{{Value: "retail", Label: "零售"}, {Value: "food", Label: "餐饮"}, {Value: "service", Label: "生活服务"}}},
			{Key: "remark", Label: "补充说明", Type: applyment.FieldTextarea, MaxLen: 200},
		}},
		{Title: "结算账户", Fields: []applyment.Field{
			{Key: "account_type", Label: "账户类型", Type: applyment.FieldRadio, Required: true, Default: "personal",
				Options: []applyment.Option{{Value: "personal", Label: "对私"}, {Value: "corporate", Label: "对公"}}},
			{Key: "account_bank", Label: "开户银行", Type: applyment.FieldBank, Required: true, AccountTypeField: "account_type"},
			{Key: "bank_region", Label: "开户省市", Type: applyment.FieldRegion, Levels: 2, Required: true},
			{Key: "bank_branch", Label: "开户支行", Type: applyment.FieldBranch, BankField: "account_bank", RegionField: "bank_region"},
			{Key: "account_number", Label: "银行账号", Type: applyment.FieldText, Required: true, Sensitive: true,
				Pattern: `^\d{8,30}$`, PatternMsg: "银行账号应为 8 到 30 位数字"},
		}},
	}}, nil
}

// subMchID 由申请单号派生一个稳定的模拟子商户号。
func subMchID(applyNo string) string {
	h := sha256.Sum256([]byte(applyNo))
	return fmt.Sprintf("19%08d", binary.BigEndian.Uint32(h[:4])%100000000)
}

func has(app *applyment.Application, kw string) bool {
	return strings.Contains(app.MchName, kw) || strings.Contains(app.Str("mch_name"), kw)
}

// Submit 模拟提交。
func (p *Plugin) Submit(ctx context.Context, req *applyment.SubmitRequest) (*applyment.Result, error) {
	if req == nil || req.App == nil {
		return nil, channel.NewError("", "进件申请不完整")
	}
	app := req.App
	// 读一遍材料，确认引用的文件都存在（与真实插件一样，在「发出」之前失败）
	for _, k := range []string{"id_card_copy", "license_copy"} {
		if id := app.Str(k); id != "" {
			if req.Files == nil {
				return nil, channel.NewError("", "无法读取进件材料")
			}
			if _, err := req.Files.Get(ctx, id); err != nil {
				return nil, channel.NewError("", "进件材料不存在或已失效，请重新上传")
			}
		}
	}
	switch {
	case has(app, "拒绝"):
		return nil, channel.NewError("PARAM_ERROR", "模拟：上游拒绝受理")
	case has(app, "未知"):
		return nil, errors.New("mock: 模拟提交结果未知")
	}
	return &applyment.Result{Status: 1, ThirdID: "MK" + app.ApplyNo}, nil
}

// Query 模拟查询进度。
func (p *Plugin) Query(_ context.Context, req *applyment.QueryRequest) (*applyment.Result, error) {
	if req == nil || req.App == nil {
		return nil, channel.NewError("", "进件申请不完整")
	}
	app := req.App
	if app.ThirdID == "" && has(app, "丢失") {
		return &applyment.Result{NotFound: true}, nil
	}
	third := "MK" + app.ApplyNo
	switch app.Status {
	case 0, 1:
		switch {
		case has(app, "驳回"):
			return &applyment.Result{Status: 5, ThirdID: third, Reason: "身份证人像面：照片模糊（模拟）",
				Ext: map[string]any{"audit_detail": []map[string]string{{"field": "id_card_copy", "field_name": "身份证人像面", "reject_reason": "照片模糊（模拟）"}}}}, nil
		case has(app, "验证"):
			return &applyment.Result{Status: 2, ThirdID: third, Ext: map[string]any{
				"legal_validation_url": "https://sign.example.com/mock/validate?no=" + app.ApplyNo}}, nil
		}
		return p.toSign(app), nil
	case 2:
		return p.toSign(app), nil
	case 3:
		if req.Env.Cfg("auto_sign") == "1" || app.Ext["mock_signed"] == true {
			return finished(app), nil
		}
		return p.toSign(app), nil
	}
	return &applyment.Result{Status: app.Status}, nil
}

func (p *Plugin) toSign(app *applyment.Application) *applyment.Result {
	u := "https://sign.example.com/mock/sign?no=" + app.ApplyNo
	return &applyment.Result{Status: 3, ThirdID: "MK" + app.ApplyNo, SignURL: u, Ext: map[string]any{"sign_url": u}}
}

func finished(app *applyment.Application) *applyment.Result {
	sub := subMchID(app.ApplyNo)
	return &applyment.Result{Status: 4, ThirdID: "MK" + app.ApplyNo, SubMchID: sub,
		SubConfig: map[string]string{"sub_mchid": sub}, Ext: map[string]any{"mock_signed": true}}
}

// Operations 返回操作按钮。
func (p *Plugin) Operations(app *applyment.Application) []applyment.Operation {
	if app == nil || app.Status != 3 {
		return nil
	}
	ops := []applyment.Operation{}
	if u, _ := app.Ext["sign_url"].(string); u != "" {
		ops = append(ops, applyment.Operation{Key: "sign_link", Label: "去签约", Type: "link", URL: u})
	}
	return append(ops, applyment.Operation{Key: "sign", Label: "模拟签约", Type: "action", Confirm: "模拟商户完成签约？"})
}

// Operate 执行模拟操作。
func (p *Plugin) Operate(_ context.Context, req *applyment.QueryRequest, op string) (*applyment.Result, string, error) {
	if op != "sign" {
		return nil, "", channel.NewError("", "不支持的操作")
	}
	if req.App.Status != 3 {
		return nil, "", channel.NewError("", "当前状态不能签约")
	}
	return finished(req.App), "已模拟签约完成", nil
}

// SetPayStatus 模拟通知上游开关支付（无操作）。
func (p *Plugin) SetPayStatus(context.Context, *applyment.QueryRequest, bool) error { return nil }

// ---------------------------------------------------------------- 字典

var mockBanks = []applyment.Option{
	{Value: "1001", Label: "示例银行", Extra: map[string]any{"account_bank": "示例银行", "need_bank_branch": "false"}},
	{Value: "1002", Label: "模拟商业银行", Extra: map[string]any{"account_bank": "其他银行", "need_bank_branch": "true"}},
	{Value: "1003", Label: "测试农村信用社", Extra: map[string]any{"account_bank": "其他银行", "need_bank_branch": "true"}},
}

// Banks 返回模拟银行列表。
func (p *Plugin) Banks(_ context.Context, _ *applyment.Env, _, keyword string, _ int) ([]applyment.Option, bool, error) {
	out := []applyment.Option{}
	for _, b := range mockBanks {
		if keyword == "" || strings.Contains(b.Label, keyword) {
			out = append(out, b)
		}
	}
	return out, false, nil
}

// Branches 返回模拟支行。
func (p *Plugin) Branches(_ context.Context, _ *applyment.Env, bank, city, _ string, _ int) ([]applyment.Option, bool, error) {
	if bank == "" || city == "" {
		return []applyment.Option{}, false, nil
	}
	name := applyment.CNRegionName(city)
	return []applyment.Option{
		{Value: bank + city + "01", Label: name + "营业部（模拟）"},
		{Value: bank + city + "02", Label: name + "第二支行（模拟）"},
	}, false, nil
}

// Regions 返回省市（GB/T 2260）。
func (p *Plugin) Regions(_ context.Context, _ *applyment.Env, parent string) ([]applyment.Option, error) {
	return applyment.CNRegions(parent), nil
}

// ---------------------------------------------------------------- 回调与渠道操作

// Notify 接收模拟的管控通知：POST JSON {record_id, sub_mchid, mch_name, risk_type, risk_desc, punish_type, punish_desc}，
// 请求头 X-Mock-Token 必须等于渠道参数 notify_token。
func (p *Plugin) Notify(_ context.Context, env *applyment.Env, req *channel.NotifyRequest) (*applyment.NotifyResult, error) {
	ack := func(status int, msg string) channel.Ack {
		return channel.Ack{Status: status, ContentType: "text/plain; charset=utf-8", Body: []byte(msg)}
	}
	token := env.Cfg("notify_token")
	if token == "" || req.Header.Get("X-Mock-Token") != token {
		return &applyment.NotifyResult{Ack: ack(http.StatusUnauthorized, "fail")}, errors.New("mock: 回调令牌不正确")
	}
	var v struct {
		RecordID   string `json:"record_id"`
		SubMchID   string `json:"sub_mchid"`
		MchName    string `json:"mch_name"`
		RiskType   string `json:"risk_type"`
		RiskDesc   string `json:"risk_desc"`
		PunishType string `json:"punish_type"`
		PunishDesc string `json:"punish_desc"`
	}
	if err := json.Unmarshal(req.Body, &v); err != nil || v.RecordID == "" {
		return &applyment.NotifyResult{Ack: ack(http.StatusBadRequest, "fail")}, errors.New("mock: 回调内容不正确")
	}
	return &applyment.NotifyResult{Ack: ack(http.StatusOK, "success"), Risks: []applyment.Risk{{
		ThirdID: v.RecordID, SubMchID: v.SubMchID, MchName: v.MchName, RiskType: v.RiskType, RiskDesc: v.RiskDesc,
		PunishType: v.PunishType, PunishDesc: v.PunishDesc, Raw: req.Body,
	}}}, nil
}

// ChannelActions 返回渠道级操作。
func (p *Plugin) ChannelActions() []applyment.ChannelAction {
	return []applyment.ChannelAction{{Key: "ping", Label: "测试连通"}}
}

// RunChannelAction 执行渠道级操作。
func (p *Plugin) RunChannelAction(_ context.Context, env *applyment.Env, key string) (string, error) {
	if key != "ping" {
		return "", channel.NewError("", "不支持的操作")
	}
	return "模拟上游连通正常，回调地址：" + env.NotifyURL, nil
}
