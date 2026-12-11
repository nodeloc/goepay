package wxpaysp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/wxpayn"
)

const pathApplyment = "/v3/applyment4sub/applyment/"

// Submit 提交（或驳回后以同一业务申请编号重新提交）特约商户进件申请单。
//
// 三态：组装报文、上传图片、加密字段等准备阶段的任何失败都发生在申请单发出之前，统一返回 *channel.Error；
// 提交接口上游明确拒绝同样返回 *channel.Error；网络错误、5xx、应答验签失败等返回其它错误（结果未知）。
func (p *Plugin) Submit(ctx context.Context, req *applyment.SubmitRequest) (*applyment.Result, error) {
	if req == nil || req.App == nil {
		return nil, channel.NewError("", "进件申请不完整")
	}
	api, err := p.api(req.Env)
	if err != nil {
		return nil, err
	}
	b := &builder{ctx: ctx, api: api, enc: api.Encrypter(ctx), files: req.Files, app: req.App, env: req.Env, media: map[string]string{}}
	body, err := b.build()
	if err != nil {
		var ce *channel.Error
		if errors.As(err, &ce) {
			return nil, ce
		}
		// 准备阶段（如上传图片）的网络错误：申请单还没有发出，可以安全地让用户重试
		return nil, channel.NewError("", "准备进件资料失败："+err.Error())
	}
	var out struct {
		ApplymentID json.Number `json:"applyment_id"`
	}
	if err := api.Call(ctx, http.MethodPost, pathApplyment, nil, body, b.enc.Serial(), &out); err != nil {
		if code, msg, ok := wxpayn.IsDefinite(err); ok {
			return nil, channel.NewError(code, "微信支付拒绝受理："+msg)
		}
		return nil, err
	}
	return &applyment.Result{Status: 1, ThirdID: out.ApplymentID.String()}, nil
}

// builder 把表单数据组装成上游报文。
type builder struct {
	ctx   context.Context
	api   *wxpayn.API
	enc   *wxpayn.Encrypter
	files applyment.Files
	app   *applyment.Application
	env   *applyment.Env
	media map[string]string // 文件 ID → media_id（同一次提交内复用）
}

func (b *builder) s(key string) string { return b.app.Str(key) }

// secret 加密一个敏感字段。
func (b *builder) secret(key string) (string, error) { return b.enc.Encrypt(b.s(key)) }

// image 上传一张图片并返回 media_id；fileID 为空时返回空串。
func (b *builder) image(fileID string) (string, error) {
	if fileID == "" {
		return "", nil
	}
	if id, ok := b.media[fileID]; ok {
		return id, nil
	}
	if b.files == nil {
		return "", channel.NewError("", "无法读取进件材料")
	}
	f, err := b.files.Get(b.ctx, fileID)
	if err != nil {
		return "", channel.NewError("", "进件材料不存在或已失效，请重新上传")
	}
	switch f.Mime {
	case "image/jpeg", "image/png", "image/bmp":
	default:
		return "", channel.NewError("", "「"+f.Name+"」不是图片，微信支付只接受 jpg / png / bmp")
	}
	name := f.Name
	if name == "" || !strings.Contains(name, ".") {
		name = "image" + map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/bmp": ".bmp"}[f.Mime]
	}
	id, err := b.api.UploadImage(b.ctx, name, f.Mime, f.Data)
	if err != nil {
		if code, msg, ok := wxpayn.IsDefinite(err); ok {
			return "", channel.NewError(code, "上传图片失败："+msg)
		}
		return "", err
	}
	b.media[fileID] = id
	_ = b.files.SetUpstream(b.ctx, fileID, id)
	return id, nil
}

func (b *builder) imageOf(key string) (string, error) { return b.image(b.s(key)) }

func (b *builder) images(key string) ([]string, error) {
	ids := applyment.Strs(b.app.Info, key)
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		m, err := b.image(id)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

// cityCode 读取 region 字段最后一级代码（省市编码，精确到市）。
func (b *builder) cityCode(key string) string {
	codes, _ := applyment.RegionCodes(b.app.Info, key)
	if len(codes) == 0 {
		return ""
	}
	return codes[len(codes)-1]
}

// period 拆出有效期的开始与结束（结束为「长期」原样传）。
func (b *builder) period(key string) (string, string) { return applyment.Period(b.app.Info, key) }

// firstErr 依次执行，返回第一个错误。
type step func() error

func run(steps ...step) error {
	for _, s := range steps {
		if err := s(); err != nil {
			return err
		}
	}
	return nil
}

func (b *builder) build() (map[string]any, error) {
	mchType := b.app.MchType
	if mchType != SubjectIndividual && mchType != SubjectEnterprise {
		return nil, channel.NewError("", "不支持的主体类型")
	}
	info := b.app.Info
	settlementID := b.env.Cfg("settlement_id_individual")
	if mchType == SubjectEnterprise {
		settlementID = b.env.Cfg("settlement_id_enterprise")
	}
	if settlementID == "" || b.env.Cfg("qualification_type") == "" {
		return nil, channel.NewError("", "进件渠道未配置结算规则ID或所属行业，请联系平台")
	}
	accountType := b.s(kAccountType)
	if mchType == SubjectEnterprise && accountType != AccountCorporate {
		return nil, channel.NewError("", "企业只能使用对公银行账户")
	}

	// ---------------- 主体信息
	license := map[string]any{"license_number": b.s(kLicenseNumber), "merchant_name": b.s(kMerchantName), "legal_person": b.s(kLegalPerson)}
	if v := b.s(kLicenseAddress); v != "" {
		license["license_address"] = v
	}
	if begin, end := b.period(kLicensePeriod); begin != "" {
		license["period_begin"], license["period_end"] = begin, end
	}
	idCard := map[string]any{}
	idBegin, idEnd := b.period(kIDCardPeriod)
	idCard["card_period_begin"], idCard["card_period_end"] = idBegin, idEnd

	// ---------------- 联系人
	contactType := chooseNonEmpty(b.s(kContactType), contactLegal)
	contact := map[string]any{"contact_type": contactType}

	// ---------------- 经营信息
	scenes := applyment.Strs(info, kScenes)
	if len(scenes) == 0 {
		return nil, channel.NewError("", "请选择经营场景")
	}
	sales := map[string]any{"sales_scenes_type": scenes}

	// ---------------- 结算账户
	bankValue, _ := applyment.OptValue(info, kAccountBank)
	accountBank := applyment.OptExtra(info, kAccountBank, "account_bank")
	if bankValue == "" || accountBank == "" {
		return nil, channel.NewError("", "请重新选择开户银行")
	}
	branchID, branchName := applyment.OptValue(info, kBankBranch)
	needBranch := applyment.OptExtra(info, kAccountBank, "need_bank_branch") == "true" || accountBank == "其他银行"
	if needBranch && branchID == "" {
		return nil, channel.NewError("", "该银行需要选择开户支行")
	}
	bank := map[string]any{"bank_account_type": accountType, "account_bank": accountBank, "bank_address_code": b.cityCode(kBankRegion)}
	if branchID != "" {
		bank["bank_branch_id"], bank["bank_name"] = branchID, branchName
	}

	var err error
	set := func(m map[string]any, k string, f func() (string, error)) step {
		return func() error {
			v, e := f()
			if e != nil {
				return e
			}
			if v != "" {
				m[k] = v
			}
			return nil
		}
	}
	setList := func(m map[string]any, k string, key string) step {
		return func() error {
			v, e := b.images(key)
			if e != nil {
				return e
			}
			if len(v) > 0 {
				m[k] = v
			}
			return nil
		}
	}
	img := func(key string) func() (string, error) { return func() (string, error) { return b.imageOf(key) } }
	enc := func(key string) func() (string, error) { return func() (string, error) { return b.secret(key) } }
	encVal := func(v string) func() (string, error) { return func() (string, error) { return b.enc.Encrypt(v) } }

	steps := []step{
		set(license, "license_copy", img(kLicenseCopy)),
		set(idCard, "id_card_copy", img(kIDCardCopy)),
		set(idCard, "id_card_national", img(kIDCardNational)),
		set(idCard, "id_card_name", enc(kIDCardName)),
		set(idCard, "id_card_number", enc(kIDCardNumber)),
		set(idCard, "id_card_address", enc(kIDCardAddress)),
		set(bank, "account_name", enc(kAccountName)),
		set(bank, "account_number", enc(kAccountNumber)),
		set(contact, "mobile_phone", enc(kMobile)),
		set(contact, "contact_email", enc(kEmail)),
	}
	if contactType == contactSuper {
		begin, end := b.period(kContactPeriod)
		contact["contact_id_doc_type"] = "IDENTIFICATION_TYPE_IDCARD"
		contact["contact_period_begin"], contact["contact_period_end"] = begin, end
		steps = append(steps,
			set(contact, "contact_name", enc(kContactName)),
			set(contact, "contact_id_number", enc(kContactIDNumber)),
			set(contact, "contact_id_doc_copy", img(kContactIDCopy)),
			set(contact, "contact_id_doc_copy_back", img(kContactIDBack)),
			set(contact, "business_authorization_letter", img(kAuthLetter)),
		)
	} else {
		// 超级管理员为经营者 / 法人：姓名与证件号与身份证一致
		steps = append(steps,
			set(contact, "contact_name", encVal(b.s(kIDCardName))),
			set(contact, "contact_id_number", encVal(b.s(kIDCardNumber))),
		)
	}
	if slices.Contains(scenes, sceneStore) {
		store := map[string]any{"biz_store_name": b.s(kStoreName), "biz_address_code": b.cityCode(kStoreRegion), "biz_store_address": b.s(kStoreAddress)}
		sales["biz_store_info"] = store
		steps = append(steps, setList(store, "store_entrance_pic", kStoreEntry), setList(store, "indoor_pic", kStoreIndoor))
	}
	if slices.Contains(scenes, sceneMP) {
		mp := map[string]any{}
		if v := b.s(kMPAppID); v != "" {
			mp["mp_sub_appid"] = v
		} else {
			mp["mp_appid"] = b.api.AppID()
		}
		sales["mp_info"] = mp
		steps = append(steps, setList(mp, "mp_pics", kMPPics))
	}
	if slices.Contains(scenes, sceneMini) {
		mini := map[string]any{"mini_program_sub_appid": b.s(kMiniAppID)}
		sales["mini_program_info"] = mini
		steps = append(steps, setList(mini, "mini_program_pics", kMiniPics))
	}
	if slices.Contains(scenes, sceneApp) {
		app := map[string]any{}
		if v := b.s(kAppAppID); v != "" {
			app["app_sub_appid"] = v
		} else {
			app["app_appid"] = b.api.AppID()
		}
		sales["app_info"] = app
		steps = append(steps, setList(app, "app_pics", kAppPics))
	}
	if slices.Contains(scenes, sceneWeb) {
		web := map[string]any{"domain": b.s(kWebDomain)}
		sales["web_info"] = web
		steps = append(steps, set(web, "web_authorisation", img(kWebAuth)))
	}
	addition := map[string]any{}
	if v := b.s(kAdditionMsg); v != "" {
		addition["business_addition_msg"] = v
	}
	steps = append(steps, setList(addition, "business_addition_pics", kAdditionPics))

	if err = run(steps...); err != nil {
		return nil, err
	}

	body := map[string]any{
		"business_code": b.app.ApplyNo,
		"contact_info":  contact,
		"subject_info": map[string]any{
			"subject_type":          mchType,
			"business_license_info": license,
			"identity_info": map[string]any{
				"id_doc_type":  "IDENTIFICATION_TYPE_IDCARD",
				"id_card_info": idCard,
			},
		},
		"business_info": map[string]any{
			"merchant_shortname": b.s(kShortName),
			"service_phone":      b.s(kServicePhone),
			"sales_info":         sales,
		},
		"settlement_info": map[string]any{
			"settlement_id":      settlementID,
			"qualification_type": b.env.Cfg("qualification_type"),
		},
		"bank_account_info": bank,
	}
	if len(addition) > 0 {
		body["addition_info"] = addition
	}
	return body, nil
}

func chooseNonEmpty(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
