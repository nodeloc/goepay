package importer

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// confMapping 是 pay_config → sys_config 的映射结果。
type confMapping struct {
	Values map[string]string // 目标 key → 已按类型规整的明文值（密文项由写入方加密）
	Used   map[string]bool   // 已被处理（映射或有意忽略）的源 key
	Notes  []string          // 需要写进报告的说明（不含任何配置值）
}

// confOptions 调整映射行为。
type confOptions struct {
	SkipSiteURL bool // 不带入站点地址（并行验证阶段，新站用自己的地址）
	GroupScope  bool // 源数据是用户组的覆盖配置：只取结算 / 代付相关项，且部分项的 0 表示「跟随全局」
}

// 用户组覆盖配置里，这些项取 "0" 表示跟随全局设置。
var groupInheritOnZero = map[string]bool{"settle_open": true, "settle_type": true, "settle_transfer": true, "user_transfer": true}

// 平台 RSA 密钥对在源配置中的 key；单独处理（校验配对、私钥加密），不走普通映射。
const (
	srcPrivateKey = "private_key"
	srcPublicKey  = "public_key"
)

// normalizeConfValue 按配置项类型规整一个值，规则与系统设置页保存时一致；源值使用易支付的写法（金额为元、费率为百分比）。
func normalizeConfValue(d sysconf.Def, v string) (string, error) {
	if d.Type != sysconf.TypeText {
		v = strings.TrimSpace(v)
	}
	if v == "" {
		return "", nil
	}
	switch d.Type {
	case sysconf.TypeInt:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return "", fmt.Errorf("不是整数")
		}
		if d.Min != nil && n < *d.Min {
			return "", fmt.Errorf("小于下限 %d", *d.Min)
		}
		if d.Max != nil && n > *d.Max {
			return "", fmt.Errorf("大于上限 %d", *d.Max)
		}
		return strconv.FormatInt(n, 10), nil
	case sysconf.TypeBool:
		switch strings.ToLower(v) {
		case "1", "true", "on", "yes":
			return "1", nil
		case "0", "false", "off", "no":
			return "0", nil
		}
		return "", fmt.Errorf("不是开关值")
	case sysconf.TypeAmount:
		a, ok := yuanToFen(v)
		if !ok || a < 0 || a > money.MaxAmount {
			return "", fmt.Errorf("金额格式不正确")
		}
		return a.String(), nil
	case sysconf.TypeBP:
		bp, ok := percentToBP(v)
		if !ok {
			return "", fmt.Errorf("费率格式不正确")
		}
		return bp.String(), nil
	case sysconf.TypeSelect:
		for _, o := range d.Options {
			if o.Value == v {
				return v, nil
			}
		}
		return "", fmt.Errorf("取值不在可选范围内")
	case sysconf.TypeString:
		v = strings.NewReplacer("\r", " ", "\n", " ").Replace(v)
		if len(v) > 2000 {
			return "", fmt.Errorf("内容过长")
		}
		return v, nil
	case sysconf.TypeText:
		if len(v) > 100_000 {
			return "", fmt.Errorf("内容过长")
		}
		return v, nil
	}
	return "", fmt.Errorf("未知的配置类型")
}

// mapSysConfig 把易支付的系统配置映射到 GoePay 的配置注册表。
//
// 只处理语义明确对应的项；单位在这里换算（元 → 元字符串规整、百分比 → 费率）。目标 key 若尚未在注册表中登记
// （功能未实现或已改名）则放弃该项并说明，不会硬塞进 sys_config。没有被处理的源 key 由调用方列入报告。
func mapSysConfig(src map[string]string, lookup func(string) (sysconf.Def, bool), opt confOptions) confMapping {
	m := confMapping{Values: map[string]string{}, Used: map[string]bool{}}
	has := func(k string) bool { _, ok := src[k]; return ok }
	get := func(k string) string { return strings.TrimSpace(src[k]) }

	// set 写入一个目标项；value 为空串时不写（保持目标默认值）。
	set := func(target, value string, from ...string) {
		d, ok := lookup(target)
		if !ok {
			m.Notes = append(m.Notes, fmt.Sprintf("源配置 %s 对应的目标配置项 %s 尚未注册，未迁移", strings.Join(from, "/"), target))
			return
		}
		norm, err := normalizeConfValue(d, value)
		if err != nil {
			m.Notes = append(m.Notes, fmt.Sprintf("源配置 %s 的值无法转换为 %s（%v），未迁移", strings.Join(from, "/"), target, err))
			for _, k := range from {
				m.Used[k] = true
			}
			return
		}
		for _, k := range from {
			m.Used[k] = true
		}
		if norm != "" {
			m.Values[target] = norm
		}
	}
	// copyKey 源 key 存在时原样带入。
	copyKey := func(from, target string) {
		if has(from) {
			if opt.GroupScope && groupInheritOnZero[from] && get(from) == "0" {
				m.Used[from] = true
				return
			}
			set(target, src[from], from)
		}
	}
	boolOf := func(on bool) string {
		if on {
			return "1"
		}
		return "0"
	}

	// ---- 结算
	copyKey("settle_open", sysconf.KeySettleOpen)
	copyKey("settle_money", sysconf.KeySettleMinAmount)
	copyKey("settle_rate", sysconf.KeySettleRateBP)
	copyKey("settle_fee_min", sysconf.KeySettleFeeMin)
	copyKey("settle_fee_max", sysconf.KeySettleFeeMax)
	settleSwitch := []struct{ key, typ string }{{"settle_alipay", "1"}, {"settle_wxpay", "2"}, {"settle_qqpay", "3"}, {"settle_bank", "4"}}
	var types, typeKeys []string
	for _, s := range settleSwitch {
		if has(s.key) {
			typeKeys = append(typeKeys, s.key)
			if get(s.key) != "" && get(s.key) != "0" {
				types = append(types, s.typ)
			}
		}
	}
	if len(typeKeys) > 0 {
		if len(types) > 0 {
			set(sysconf.KeySettleTypes, strings.Join(types, ","), typeKeys...)
		} else {
			for _, k := range typeKeys {
				m.Used[k] = true
			}
			if !opt.GroupScope {
				m.Notes = append(m.Notes, "源站关闭了全部结算收款方式，「允许的收款方式」保持目标默认值，请在系统设置中确认")
			}
		}
	}

	// ---- 代付
	copyKey("user_transfer", sysconf.KeyTransferOpen)
	copyKey("transfer_rate", sysconf.KeyTransferRateBP)
	copyKey("transfer_minmoney", sysconf.KeyTransferMinAmount)
	copyKey("transfer_maxmoney", sysconf.KeyTransferMaxAmount)

	if opt.GroupScope {
		return m
	}

	// ---- 站点
	copyKey("sitename", sysconf.KeySiteName)
	for _, k := range []string{"siteurl", "localurl"} {
		if !has(k) {
			continue
		}
		m.Used[k] = true
		if opt.SkipSiteURL || m.Values[sysconf.KeySiteURL] != "" {
			continue
		}
		if u := get(k); strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
			set(sysconf.KeySiteURL, u, k)
		}
	}

	// ---- 订单
	copyKey("refund_fee_type", sysconf.KeyRefundFeeType)
	for from, target := range map[string]string{"pay_minmoney": sysconf.KeyPayMinAmount, "pay_maxmoney": sysconf.KeyPayMaxAmount} {
		if has(from) {
			if a, ok := yuanToFen(get(from)); ok && a > 0 {
				set(target, get(from), from)
			} else {
				m.Used[from] = true // 空或 0 = 不限，保持目标默认值
			}
		}
	}

	// ---- 注册与登录
	if has("reg_open") {
		switch get("reg_open") {
		case "2": // 仅邀请注册
			set(sysconf.KeyRegOpen, "1", "reg_open")
			set(sysconf.KeyRegInviteRequired, "1", "reg_open")
		case "1":
			set(sysconf.KeyRegOpen, "1", "reg_open")
		default:
			set(sysconf.KeyRegOpen, "0", "reg_open")
		}
	}
	copyKey("user_review", sysconf.KeyRegNeedReview)
	// 易支付默认允许「商户 ID + 密钥」登录，仅当 close_keylogin=1 时关闭；商户自己的开关另行迁移
	if has("close_keylogin") && get("close_keylogin") == "1" {
		set(sysconf.KeyKeyLoginOpen, "0", "close_keylogin")
	} else {
		set(sysconf.KeyKeyLoginOpen, "1", "close_keylogin")
		m.Notes = append(m.Notes, "已按源站行为开启「商户 ID + 密钥登录」的全局开关；如不需要，请在系统设置中关闭")
	}

	// ---- 风控
	copyKey("blockname", sysconf.KeyBlockedKeywords)
	copyKey("blockalert", sysconf.KeyBlockedAlert)
	copyKey("pay_domain_open", sysconf.KeyDomainCheck)
	if has("black_payact") {
		set(sysconf.KeyBlacklistAutoRefund, boolOf(get("black_payact") == "2"), "black_payact")
	}

	// ---- 测试支付
	copyKey("test_open", sysconf.KeyTestPayOpen)
	copyKey("test_pay_uid", sysconf.KeyTestPayMerchantID)

	// ---- 邮件（仅 SMTP 发信模式）
	smtpReady := false
	mailKeys := []string{"mail_cloud", "mail_smtp", "mail_port", "mail_name", "mail_pwd", "mail_name2"}
	if has("mail_smtp") || has("mail_cloud") {
		if mode := get("mail_cloud"); mode != "" && mode != "0" {
			for _, k := range mailKeys {
				if has(k) {
					m.Used[k] = true
				}
			}
			m.Notes = append(m.Notes, "源站使用邮件 API 发信，GoePay 只支持 SMTP：邮件配置未迁移，请在系统设置中重新填写")
		} else if get("mail_smtp") != "" {
			m.Used["mail_cloud"] = true
			set(sysconf.KeySMTPHost, get("mail_smtp"), "mail_smtp")
			port, _ := strconv.Atoi(get("mail_port"))
			if port > 0 {
				set(sysconf.KeySMTPPort, strconv.Itoa(port), "mail_port")
				set(sysconf.KeySMTPSSL, boolOf(port >= 465), "mail_port")
			}
			copyKey("mail_name", sysconf.KeySMTPUser)
			copyKey("mail_pwd", sysconf.KeySMTPPass)
			copyKey("mail_name2", sysconf.KeySMTPFrom)
			smtpReady = m.Values[sysconf.KeySMTPHost] != "" && m.Values[sysconf.KeySMTPUser] != ""
		} else {
			for _, k := range mailKeys {
				if has(k) {
					m.Used[k] = true
				}
			}
		}
	}
	// 注册验证方式：0 邮箱 1 手机。短信属于扩展功能，这里只在邮件可用时带入邮箱验证
	if has("verifytype") {
		m.Used["verifytype"] = true
		switch {
		case get("verifytype") == "0" && smtpReady:
			set(sysconf.KeyRegEmailVerify, "1", "verifytype")
		case get("verifytype") == "0":
			m.Notes = append(m.Notes, "源站注册使用邮箱验证，但未迁移到可用的 SMTP 配置：「注册需要邮箱验证码」保持关闭")
		default:
			m.Notes = append(m.Notes, "源站注册使用手机短信验证：未迁移，请在配置短信服务后自行开启")
		}
	}

	// 平台密钥对由调用方单独处理
	for _, k := range []string{srcPrivateKey, srcPublicKey} {
		if has(k) {
			m.Used[k] = true
		}
	}
	return m
}

// unmappedKeys 返回没有被处理的源配置 key（升序）。只返回 key 名，不带值。
func unmappedKeys(src map[string]string, used map[string]bool) []string {
	var out []string
	for k := range src {
		if !used[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
