package wxpaysp

import (
	"github.com/nodeloc/goepay/internal/applyment"
)

// 表单字段 key（info 里的键）。与上游字段同名的直接对应；其余见 submit.go 的组装逻辑。
const (
	kLicenseCopy    = "license_copy"
	kLicenseNumber  = "license_number"
	kMerchantName   = "merchant_name"
	kLegalPerson    = "legal_person"
	kLicenseAddress = "license_address"
	kLicensePeriod  = "license_period"

	kIDCardCopy     = "id_card_copy"
	kIDCardNational = "id_card_national"
	kIDCardName     = "id_card_name"
	kIDCardNumber   = "id_card_number"
	kIDCardAddress  = "id_card_address"
	kIDCardPeriod   = "id_card_period"

	kShortName    = "merchant_shortname"
	kServicePhone = "service_phone"
	kScenes       = "sales_scenes_type"
	kStoreName    = "biz_store_name"
	kStoreRegion  = "biz_store_region"
	kStoreAddress = "biz_store_address"
	kStoreEntry   = "store_entrance_pic"
	kStoreIndoor  = "indoor_pic"
	kMPAppID      = "mp_sub_appid"
	kMPPics       = "mp_pics"
	kMiniAppID    = "mini_program_sub_appid"
	kMiniPics     = "mini_program_pics"
	kAppAppID     = "app_sub_appid"
	kAppPics      = "app_pics"
	kWebDomain    = "domain"
	kWebAuth      = "web_authorisation"

	kAccountType   = "bank_account_type"
	kAccountName   = "account_name"
	kAccountBank   = "account_bank"
	kBankRegion    = "bank_region"
	kBankBranch    = "bank_branch"
	kAccountNumber = "account_number"

	kContactType     = "contact_type"
	kContactName     = "contact_name"
	kContactIDNumber = "contact_id_number"
	kContactIDCopy   = "contact_id_doc_copy"
	kContactIDBack   = "contact_id_doc_copy_back"
	kContactPeriod   = "contact_period"
	kAuthLetter      = "business_authorization_letter"
	kMobile          = "mobile_phone"
	kEmail           = "contact_email"

	kAdditionMsg  = "business_addition_msg"
	kAdditionPics = "business_addition_pics"
)

// 经营场景（sales_scenes_type）。
const (
	sceneStore = "SALES_SCENES_STORE"
	sceneMP    = "SALES_SCENES_MP"
	sceneMini  = "SALES_SCENES_MINI_PROGRAM"
	sceneWeb   = "SALES_SCENES_WEB"
	sceneApp   = "SALES_SCENES_APP"
)

const (
	contactLegal = "LEGAL"
	contactSuper = "SUPER"
)

const (
	patIDCard   = `^\d{17}[\dXx]$`
	patMobile   = `^1\d{10}$`
	patEmail    = `^[^@\s]+@[^@\s]+\.[^@\s]+$`
	patPhone    = `^[0-9-]{5,20}$`
	patLicense  = `^[0-9A-Za-z]{15}$|^[0-9A-Za-z]{18}$`
	patAccount  = `^\d{8,30}$`
	patAppID    = `^wx[0-9a-f]{16}$`
	msgIDCard   = "请填写 18 位居民身份证号码"
	msgMobile   = "请填写 11 位手机号码"
	msgLicense  = "请填写 15 位注册号或 18 位统一社会信用代码"
	msgAccount  = "银行账号应为 8 到 30 位数字"
	msgAppID    = "AppID 应以 wx 开头，共 18 位"
	imageNote   = "jpg / png / bmp 格式，不超过 5MB"
	periodLabel = "有效期"
)

func when(field string, values ...string) *applyment.Cond {
	return &applyment.Cond{Field: field, Values: values}
}

func buildForm(mchType string) *applyment.Form {
	enterprise := mchType == SubjectEnterprise
	accountOpts := []applyment.Option{{Value: AccountCorporate, Label: "对公银行账户"}}
	if !enterprise {
		accountOpts = append(accountOpts, applyment.Option{Value: AccountPersonal, Label: "经营者个人银行卡"})
	}
	accountDefault := AccountCorporate
	if !enterprise {
		accountDefault = AccountPersonal
	}

	return &applyment.Form{Steps: []applyment.Step{
		{Title: "营业执照", Fields: []applyment.Field{
			{Key: kLicenseCopy, Label: "营业执照照片", Type: applyment.FieldImage, Required: true, Note: "彩色原件或加盖公章的复印件；" + imageNote},
			{Key: kLicenseNumber, Label: "统一社会信用代码", Type: applyment.FieldText, Required: true, Pattern: patLicense, PatternMsg: msgLicense},
			{Key: kMerchantName, Label: "商户名称", Type: applyment.FieldText, Required: true, MaxLen: 128,
				Note: "与营业执照一致；个体户执照名称为空或「无」时填写「个体户+经营者姓名」"},
			{Key: kLegalPerson, Label: "经营者/法定代表人姓名", Type: applyment.FieldText, Required: true, MaxLen: 64},
			{Key: kLicenseAddress, Label: "注册地址", Type: applyment.FieldText, Required: enterprise, MaxLen: 128},
			{Key: kLicensePeriod, Label: "营业期限", Type: applyment.FieldIDPeriod, Required: true, Note: "无固定期限请选择「长期」"},
		}},
		{Title: "经营者/法人身份证", Fields: []applyment.Field{
			{Key: kIDCardCopy, Label: "身份证人像面", Type: applyment.FieldImage, Required: true, Note: imageNote},
			{Key: kIDCardNational, Label: "身份证国徽面", Type: applyment.FieldImage, Required: true, Note: imageNote},
			{Key: kIDCardName, Label: "身份证姓名", Type: applyment.FieldText, Required: true, MaxLen: 64, Sensitive: true},
			{Key: kIDCardNumber, Label: "身份证号码", Type: applyment.FieldText, Required: true, Sensitive: true,
				Pattern: patIDCard, PatternMsg: msgIDCard},
			{Key: kIDCardAddress, Label: "身份证居住地址", Type: applyment.FieldText, Required: enterprise, MaxLen: 128, Sensitive: true,
				Note: "企业主体必填"},
			{Key: kIDCardPeriod, Label: "身份证" + periodLabel, Type: applyment.FieldIDPeriod, Required: true},
		}},
		{Title: "经营信息", Fields: []applyment.Field{
			{Key: kShortName, Label: "商户简称", Type: applyment.FieldText, Required: true, MaxLen: 20,
				Note: "展示在支付完成页与账单中，须与经营内容相关"},
			{Key: kServicePhone, Label: "客服电话", Type: applyment.FieldText, Required: true, Pattern: patPhone, PatternMsg: "请填写正确的客服电话"},
			{Key: kScenes, Label: "经营场景", Type: applyment.FieldCheckbox, Required: true, Options: []applyment.Option{
				{Value: sceneStore, Label: "线下门店"}, {Value: sceneMP, Label: "公众号"}, {Value: sceneMini, Label: "小程序"},
				{Value: sceneWeb, Label: "互联网网站"}, {Value: sceneApp, Label: "APP"},
			}},
			{Key: "_store_title", Label: "线下门店", Type: applyment.FieldTitle, ShowIf: when(kScenes, sceneStore)},
			{Key: kStoreName, Label: "门店名称", Type: applyment.FieldText, Required: true, MaxLen: 64, ShowIf: when(kScenes, sceneStore)},
			{Key: kStoreRegion, Label: "门店省市", Type: applyment.FieldRegion, Levels: 2, Required: true, ShowIf: when(kScenes, sceneStore)},
			{Key: kStoreAddress, Label: "门店详细地址", Type: applyment.FieldText, Required: true, MaxLen: 128, ShowIf: when(kScenes, sceneStore)},
			{Key: kStoreEntry, Label: "门店门头照片", Type: applyment.FieldImages, MaxCount: 3, Required: true, ShowIf: when(kScenes, sceneStore)},
			{Key: kStoreIndoor, Label: "店内环境照片", Type: applyment.FieldImages, MaxCount: 3, Required: true, ShowIf: when(kScenes, sceneStore)},
			{Key: "_mp_title", Label: "公众号", Type: applyment.FieldTitle, ShowIf: when(kScenes, sceneMP)},
			{Key: kMPAppID, Label: "商家公众号AppID", Type: applyment.FieldText, Pattern: patAppID, PatternMsg: msgAppID, ShowIf: when(kScenes, sceneMP),
				Note: "商家自己的公众号（需与主体一致）；不填则使用服务商公众号"},
			{Key: kMPPics, Label: "公众号页面截图", Type: applyment.FieldImages, MaxCount: 5, Required: true, ShowIf: when(kScenes, sceneMP)},
			{Key: "_mini_title", Label: "小程序", Type: applyment.FieldTitle, ShowIf: when(kScenes, sceneMini)},
			{Key: kMiniAppID, Label: "商家小程序AppID", Type: applyment.FieldText, Required: true, Pattern: patAppID, PatternMsg: msgAppID, ShowIf: when(kScenes, sceneMini)},
			{Key: kMiniPics, Label: "小程序页面截图", Type: applyment.FieldImages, MaxCount: 5, ShowIf: when(kScenes, sceneMini)},
			{Key: "_web_title", Label: "互联网网站", Type: applyment.FieldTitle, ShowIf: when(kScenes, sceneWeb)},
			{Key: kWebDomain, Label: "网站域名", Type: applyment.FieldText, Required: true, MaxLen: 128, ShowIf: when(kScenes, sceneWeb),
				Pattern: `^[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`, PatternMsg: "请填写域名，如 shop.example.com（不带 http://）"},
			{Key: kWebAuth, Label: "网站授权函", Type: applyment.FieldImage, ShowIf: when(kScenes, sceneWeb),
				Note: "网站域名的 ICP 备案主体与商户主体不一致时上传"},
			{Key: "_app_title", Label: "APP", Type: applyment.FieldTitle, ShowIf: when(kScenes, sceneApp)},
			{Key: kAppAppID, Label: "商家APP AppID", Type: applyment.FieldText, Pattern: patAppID, PatternMsg: msgAppID, ShowIf: when(kScenes, sceneApp),
				Note: "商家在微信开放平台的移动应用；不填则使用服务商应用"},
			{Key: kAppPics, Label: "APP截图", Type: applyment.FieldImages, MaxCount: 4, Required: true, ShowIf: when(kScenes, sceneApp)},
		}},
		{Title: "结算账户", Fields: []applyment.Field{
			{Key: kAccountType, Label: "账户类型", Type: applyment.FieldRadio, Required: true, Options: accountOpts, Default: accountDefault,
				Note: "对公账户户名须与营业执照名称一致；个人银行卡户名须与经营者身份证姓名一致"},
			{Key: kAccountName, Label: "开户名称", Type: applyment.FieldText, Required: true, MaxLen: 128, Sensitive: true},
			{Key: kAccountBank, Label: "开户银行", Type: applyment.FieldBank, Required: true, AccountTypeField: kAccountType,
				Note: "可输入卡号自动识别银行"},
			{Key: kBankRegion, Label: "开户银行省市", Type: applyment.FieldRegion, Levels: 2, Required: true},
			{Key: kBankBranch, Label: "开户支行", Type: applyment.FieldBranch, BankField: kAccountBank, RegionField: kBankRegion,
				Note: "部分银行必须选择支行（选择银行后系统会提示）"},
			{Key: kAccountNumber, Label: "银行账号", Type: applyment.FieldText, Required: true, Sensitive: true,
				Pattern: patAccount, PatternMsg: msgAccount},
		}},
		{Title: "超级管理员", Note: "超级管理员负责签约与日常管理，签约时需本人微信扫码", Fields: []applyment.Field{
			{Key: kContactType, Label: "超级管理员类型", Type: applyment.FieldRadio, Required: true, Default: contactLegal,
				Options: []applyment.Option{{Value: contactLegal, Label: "经营者/法定代表人"}, {Value: contactSuper, Label: "经办人"}}},
			{Key: kContactName, Label: "经办人姓名", Type: applyment.FieldText, Required: true, MaxLen: 64, Sensitive: true, ShowIf: when(kContactType, contactSuper)},
			{Key: kContactIDNumber, Label: "经办人身份证号码", Type: applyment.FieldText, Required: true, Sensitive: true,
				Pattern: patIDCard, PatternMsg: msgIDCard, ShowIf: when(kContactType, contactSuper)},
			{Key: kContactIDCopy, Label: "经办人身份证人像面", Type: applyment.FieldImage, Required: true, ShowIf: when(kContactType, contactSuper)},
			{Key: kContactIDBack, Label: "经办人身份证国徽面", Type: applyment.FieldImage, Required: true, ShowIf: when(kContactType, contactSuper)},
			{Key: kContactPeriod, Label: "经办人身份证" + periodLabel, Type: applyment.FieldIDPeriod, Required: true, ShowIf: when(kContactType, contactSuper)},
			{Key: kAuthLetter, Label: "业务办理授权函", Type: applyment.FieldImage, Required: true, ShowIf: when(kContactType, contactSuper),
				Note: "按微信支付提供的模板填写并加盖公章"},
			{Key: kMobile, Label: "联系手机", Type: applyment.FieldText, Required: true, Sensitive: true, Pattern: patMobile, PatternMsg: msgMobile},
			{Key: kEmail, Label: "联系邮箱", Type: applyment.FieldText, Required: true, Sensitive: true, MaxLen: 128,
				Pattern: patEmail, PatternMsg: "请填写正确的邮箱"},
		}},
		{Title: "补充材料", Fields: []applyment.Field{
			{Key: kAdditionMsg, Label: "补充说明", Type: applyment.FieldTextarea, MaxLen: 512},
			{Key: kAdditionPics, Label: "补充材料", Type: applyment.FieldImages, MaxCount: 5, Note: "如特殊行业资质等；" + imageNote},
		}},
	}}
}
