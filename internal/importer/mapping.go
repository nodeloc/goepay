package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/geoip"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/sign"
)

// 本文件是「源表一行 → 目标模型」的映射函数。它们不访问数据库，便于用虚构数据做表驱动测试；
// 需要加密的字段通过 sealFunc 完成，调用方（importer）负责写库与报告。

// sealFunc 加密一个敏感值（secret.Box.Seal）。
type sealFunc func(plain string) (string, error)

// errSkip 表示这一行不能导入；错误文本会写进报告。
type errSkip struct{ msg string }

func (e errSkip) Error() string { return e.msg }

func skipf(format string, args ...any) error { return errSkip{fmt.Sprintf(format, args...)} }

// ---------------------------------------------------------------- 管理员

// adminPermKeywords 把易支付后台的菜单 / 权限标识按关键词归到 GoePay 的只读权限点。
// 易支付的权限粒度与 GoePay 不同，这里一律只给「查看」类权限，操作类权限需要超级管理员重新授予。
var adminPermKeywords = []struct {
	kw   string
	perm string
}{
	{"dashboard", model.PermDashboardView},
	{"stat", model.PermDashboardView},
	{"order", model.PermOrderView},
	{"refund", model.PermOrderView},
	{"transfer", model.PermTransferView},
	{"settle", model.PermSettleView},
	{"merchant", model.PermMerchantView},
	{"user", model.PermMerchantView},
	{"group", model.PermMerchantView},
	{"domain", model.PermMerchantView},
	{"invite", model.PermMerchantView},
	{"channel", model.PermChannelView},
	{"paytype", model.PermChannelView},
	{"payroll", model.PermChannelView},
	{"weixin", model.PermChannelView},
	{"complain", model.PermComplaintView},
	{"log", model.PermSystemLog},
}

var permTokenRe = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_\-]*`)

// mapAdminPerms 把易支付普通管理员的 permission 字段映射为权限点。
// 返回授予的权限点（去重、按定义顺序稳定排序）与无法识别的原始标识；一个都认不出时只给仪表盘查看权限。
func mapAdminPerms(permission string) (perms, unknown []string) {
	seen := map[string]bool{}
	for _, tok := range permTokenRe.FindAllString(permission, -1) {
		low := strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(tok))
		matched := false
		for _, m := range adminPermKeywords {
			if strings.Contains(low, m.kw) {
				matched = true
				if !seen[m.perm] && model.ValidPerm(m.perm) {
					seen[m.perm] = true
					perms = append(perms, m.perm)
				}
			}
		}
		if !matched {
			unknown = append(unknown, tok)
		}
	}
	if len(perms) == 0 {
		perms = []string{model.PermDashboardView}
	}
	sort.Strings(perms)
	return perms, unknown
}

// mapAdmin 映射 adminuser 的一行。bcrypt 哈希原样保留（登录校验已兼容，成功登录后自动升级）。
func mapAdmin(r Row, seal sealFunc) (*model.AdminUser, []string, error) {
	var notes []string
	a := &model.AdminUser{Username: r.Trim("username"), Status: model.StatusOff}
	if a.Username == "" {
		return nil, nil, skipf("用户名为空")
	}
	hash := r.Trim("password")
	if !(strings.HasPrefix(hash, "$2y$") || strings.HasPrefix(hash, "$2a$") || strings.HasPrefix(hash, "$2b$")) {
		return nil, nil, skipf("口令哈希不是 bcrypt 格式，无法沿用；请用 goepay admin create 重新创建该管理员")
	}
	a.PasswordHash = hash
	if r.Int("status") == 1 {
		a.Status = model.StatusOn
	}
	a.IsSuper = r.IntOr("super", 0) == 1
	a.Permissions = []string{}
	if !a.IsSuper {
		perms, unknown := mapAdminPerms(r.Str("permission"))
		a.Permissions = perms
		notes = append(notes, "普通管理员只按原权限授予了查看类权限（"+strings.Join(perms, ", ")+"），操作类权限请由超级管理员重新授予")
		if len(unknown) > 0 {
			notes = append(notes, fmt.Sprintf("有 %d 个原权限标识无法对应到 GoePay 的权限点", len(unknown)))
		}
	}
	if r.Int("totp") == 1 {
		if sec, ok := normalizeTOTPSecret(r.Str("totp_secret")); ok {
			sealed, err := seal(sec)
			if err != nil {
				return nil, nil, err
			}
			a.TOTPSecret, a.TOTPEnabled = &sealed, true
		} else {
			// 不能静默关闭两步验证（那等于降低了该账号的安全级别）：导入为停用状态，由超级管理员核实后启用，
			// 本人登录后再重新绑定
			a.Status = model.StatusOff
			notes = append(notes, "两步验证密钥无法识别：该管理员已导入为「停用」状态且未开启两步验证，"+
				"请超级管理员核实身份后在后台启用，并要求其登录后立即重新绑定两步验证")
		}
	}
	if t, ok := parseSourceTime(r.Str("addtime")); ok {
		a.CreatedAt = t
	}
	a.LastLoginAt = optionalTime(r.Str("lasttime"))
	return a, notes, nil
}

// ---------------------------------------------------------------- 商户

// merchantContext 是映射商户时需要的上下文。
type merchantContext struct {
	Groups     map[int64]bool   // 已存在的用户组
	SeenEmails map[string]int64 // lower(email) → 首个使用它的商户
	SeenPhones map[string]int64
}

// mapMerchant 映射 user 的一行。uid 原样作为商户 ID（即对外的 pid）；余额换算成分后直接带入。
func mapMerchant(r Row, mc *merchantContext, seal sealFunc) (*model.Merchant, []string, error) {
	var notes []string
	id := r.Int("uid")
	if id <= 0 {
		return nil, nil, skipf("商户 ID 无效")
	}
	m := &model.Merchant{
		ID:              id,
		GroupID:         r.Int("gid"),
		ParentID:        r.Int("upid"),
		QQ:              r.Trim("qq"),
		SiteURL:         r.Trim("url"),
		SettleAccount:   r.Trim("account"),
		SettleName:      r.Trim("username"),
		Status:          model.MerchantNormal,
		PayStatus:       1,
		SettleStatus:    0,
		RefundEnabled:   r.IntOr("refund", 1) == 1,
		TransferEnabled: r.IntOr("transfer", 0) == 1,
		KeyLogin:        r.IntOr("keylogin", 0) == 1,
		FeeMode:         model.FeeModeMerchant,
		Settings:        json.RawMessage(`{}`),
	}
	if m.GroupID != 0 && !mc.Groups[m.GroupID] {
		notes = append(notes, fmt.Sprintf("所属用户组 %d 不存在，已归入默认用户组", m.GroupID))
		m.GroupID = 0
	}
	if m.ParentID < 0 {
		m.ParentID = 0
	}

	// 签名密钥
	key := r.Str("key")
	if strings.TrimSpace(key) == "" {
		return nil, nil, skipf("商户密钥为空")
	}
	sealed, err := seal(key)
	if err != nil {
		return nil, nil, err
	}
	m.APIKey = sealed
	if r.IntOr("keytype", 0) == 1 {
		m.KeyType = model.KeyTypeRSAOnly
	}
	if pk := r.Trim("publickey"); pk != "" {
		if norm, err := sign.NormalizePublicKey(pk); err == nil {
			m.PublicKey = norm
		} else {
			notes = append(notes, "RSA 公钥无法解析，未带入；该商户需要重新配置公钥后才能使用 V2 接口")
			if m.KeyType == model.KeyTypeRSAOnly {
				notes = append(notes, "该商户原为「仅 RSA」签名且公钥无效，迁移后无法验签")
			}
		}
	}

	// 登录口令：md5(md5(口令) + md5(固定串 + 商户ID))。不原样保存 MD5（库泄露时可直接撞库），
	// 而是再包一层 argon2id（epaywrap$...）；校验时以商户 ID 为盐先算出 MD5 再校验，登录成功后升级为标准 argon2id
	hash, err := legacyPasswordHash(auth.LegacyMD5Prefix, r.Str("pwd"))
	if err != nil {
		notes = append(notes, "登录口令哈希格式无法识别，未带入；该商户需要通过找回密码或后台重置口令")
	} else if hash != "" {
		if hash, err = auth.WrapLegacyMD5(hash); err != nil {
			return nil, nil, err
		}
	}
	m.PasswordHash = hash

	// 邮箱 / 手机：目标表有唯一索引，空串按 NULL 处理，重复的只保留给最早的商户
	if email := r.Trim("email"); email != "" {
		low := strings.ToLower(email)
		if first, dup := mc.SeenEmails[low]; dup {
			notes = append(notes, fmt.Sprintf("邮箱与商户 %d 重复，未带入（该商户无法用邮箱登录，需改用手机号或商户 ID）", first))
		} else {
			mc.SeenEmails[low] = id
			m.Email = &email
		}
	}
	if phone := r.Trim("phone"); phone != "" {
		if first, dup := mc.SeenPhones[phone]; dup {
			notes = append(notes, fmt.Sprintf("手机号与商户 %d 重复，未带入", first))
		} else {
			mc.SeenPhones[phone] = id
			m.Phone = &phone
		}
	}

	// 余额
	if bal, ok := yuanToFen(r.Str("money")); ok {
		m.Balance = bal
	} else if !r.IsNull("money") && r.Trim("money") != "" {
		return nil, nil, skipf("余额不是合法金额")
	}

	// 结算信息
	m.SettleType = int16(r.IntOr("settle_id", model.SettleAlipay))
	if !model.ValidSettleType(m.SettleType) {
		notes = append(notes, fmt.Sprintf("结算方式 %d 不在支持范围内，已改为支付宝", m.SettleType))
		m.SettleType = model.SettleAlipay
	}

	// 状态：status 0 封禁；pay 0 关闭收款 / 2 待审核；settle 1 允许结算
	pay := r.IntOr("pay", 1)
	switch {
	case r.IntOr("status", 1) == 0:
		m.Status = model.MerchantBanned
	case r.IntOr("status", 1) == 2 || pay == 2:
		m.Status = model.MerchantPending
	}
	if pay == 0 {
		m.PayStatus = 0
	}
	if r.IntOr("settle", 1) == 1 {
		m.SettleStatus = 1
	}
	// mode：0 余额扣费（商户承担手续费） 1 订单加费（买家承担）
	if r.IntOr("mode", 0) == 1 {
		m.FeeMode = model.FeeModeBuyer
	}
	m.PayMin = optionalFen(r.Str("pay_minmoney"))
	m.PayMax = optionalFen(r.Str("pay_maxmoney"))

	// 两步验证
	if r.IntOr("totp", 0) == 1 {
		if sec, ok := normalizeTOTPSecret(r.Str("totp_secret")); ok {
			s, err := seal(sec)
			if err != nil {
				return nil, nil, err
			}
			m.TOTPSecret, m.TOTPEnabled = &s, true
		} else {
			notes = append(notes, "两步验证密钥无法识别，已关闭两步验证，请商户登录后重新绑定")
		}
	}

	if t, ok := parseSourceTime(r.Str("addtime")); ok {
		m.CreatedAt = t
	}
	m.LastLoginAt = optionalTime(r.Str("lasttime"))

	// 没有对应字段的资金 / 资质信息：只提示，不迁移
	if dep, ok := yuanToFen(r.Str("deposit")); ok && dep != 0 {
		notes = append(notes, "该商户有保证金 "+dep.String()+" 元：导入器暂不转换保证金，请导入后在后台「保证金」中按实际情况核对处理")
	}
	if r.IntOr("cert", 0) > 0 {
		notes = append(notes, "实名认证信息未迁移：如需保留，请导入后在后台为该商户「免实名」或让商户重新提交")
	}
	return m, notes, nil
}

// ---------------------------------------------------------------- 用户组

// groupRuleSource 是易支付用户组 info 里一个支付方式的配置。
type groupRuleSource struct {
	Type    string `json:"type"`
	Channel any    `json:"channel"`
	Rate    any    `json:"rate"`
}

func anyToString(v any) string {
	switch tv := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(tv)
	case float64:
		return strconv.FormatFloat(tv, 'f', -1, 64)
	case bool:
		if tv {
			return "1"
		}
		return "0"
	}
	return fmt.Sprint(v)
}

// ruleContext 提供规则引用对象是否存在的信息。
type ruleContext struct {
	PayTypes map[int]bool
	Channels map[int64]bool
	Rolls    map[int64]bool
}

// mapGroupRules 解析用户组的支付方式规则：{"支付方式ID":{"type":"","channel":"-1","rate":""}}。
//
// channel：0 关闭；负数（-1 等）自动选择；正数为指定通道，type 为 roll 时是轮询组 ID。rate 为空表示使用通道费率。
// 引用的支付方式不存在时丢弃该条；引用的通道 / 轮询组不存在时退回「自动」。
func mapGroupRules(groupID int64, info string, rc ruleContext) ([]model.GroupPayRule, []string, error) {
	info = strings.TrimSpace(info)
	if info == "" || info == "null" || info == "[]" {
		return nil, nil, nil
	}
	var raw map[string]groupRuleSource
	if err := json.Unmarshal([]byte(info), &raw); err != nil {
		return nil, nil, errors.New("支付方式规则不是合法的 JSON 对象")
	}
	ids := make([]int, 0, len(raw))
	for k := range raw {
		id, err := strconv.Atoi(strings.TrimSpace(k))
		if err != nil {
			continue
		}
		ids = append(ids, id)
	}
	sort.Ints(ids)
	var (
		rules []model.GroupPayRule
		notes []string
	)
	for _, typeID := range ids {
		src := raw[strconv.Itoa(typeID)]
		if !rc.PayTypes[typeID] {
			notes = append(notes, fmt.Sprintf("支付方式 %d 不存在，已丢弃对应规则", typeID))
			continue
		}
		rule := model.GroupPayRule{GroupID: groupID, PayTypeID: typeID, Mode: model.RuleAuto}
		ch, err := strconv.ParseInt(anyToString(src.Channel), 10, 64)
		switch {
		case err != nil || ch < 0:
			if err == nil && ch != -1 {
				notes = append(notes, fmt.Sprintf("支付方式 %d 使用了子通道相关的选路模式（%d），已按「自动」处理", typeID, ch))
			}
		case ch == 0:
			rule.Mode = model.RuleOff
		case strings.EqualFold(strings.TrimSpace(src.Type), "roll"):
			if rc.Rolls[ch] {
				rule.Mode, rule.RollID = model.RuleRoll, &ch
			} else {
				notes = append(notes, fmt.Sprintf("支付方式 %d 指定的轮询组 %d 不存在，已改为「自动」", typeID, ch))
			}
		default:
			if rc.Channels[ch] {
				rule.Mode, rule.ChannelID = model.RuleChannel, &ch
			} else {
				notes = append(notes, fmt.Sprintf("支付方式 %d 指定的通道 %d 不存在，已改为「自动」", typeID, ch))
			}
		}
		if rate := anyToString(src.Rate); rate != "" {
			if bp, ok := percentToBP(rate); ok {
				rule.RateBP = &bp
			} else {
				notes = append(notes, fmt.Sprintf("支付方式 %d 的组费率不是合法的百分比，已改为使用通道费率", typeID))
			}
		}
		rules = append(rules, rule)
	}
	return rules, notes, nil
}

// ---------------------------------------------------------------- 订单

// channelState 是订单 / 规则映射需要的通道信息。
type channelState struct {
	RateBP money.BP
	Mode   int16
}

// orderContext 是映射订单时需要的上下文。
type orderContext struct {
	Channels map[int64]channelState
	Now      time.Time
	Expire   time.Duration // 订单有效期：早于 Now-Expire 的未支付订单直接记为已关闭
}

// mappedOrder 是订单映射结果。
type mappedOrder struct {
	Order  *model.Order
	Notify *model.NotifyTask // 已支付的 API 订单的回调记录；不需要时为 nil
	Notes  []string
}

// notifyAbandonNote 是历史回调未成功的订单在回调任务里的说明。
const notifyAbandonNote = "导入的历史订单：原系统回调未成功，导入后不会自动重发（可在后台手动重发）"

// mapProvince 把易支付 pay_order.province（GB/T 2260 省级两位代码的文本，可为 NULL）映射为订单省份；
// 空值、非数字或不认识的代码记为 0（未知）。
func mapProvince(s string) int16 {
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 99 || !geoip.ValidProvince(int16(n)) {
		return geoip.Unknown
	}
	return int16(n)
}

// mapOrder 映射 order 的一行。金额元 → 分；时间按 Asia/Shanghai 解释；状态原样（0 未支付 1 已支付 2 已退款 3 已冻结）。
func mapOrder(r Row, oc orderContext) (*mappedOrder, error) {
	res := &mappedOrder{}
	o := &model.Order{
		TradeNo:    r.Trim("trade_no"),
		OutTradeNo: r.Str("out_trade_no"),
		APITradeNo: r.Trim("api_trade_no"),
		MerchantID: r.Int("uid"),
		PayTypeID:  int(r.Int("type")),
		ChannelID:  r.Int("channel"),
		Name:       r.Str("name"),
		NotifyURL:  r.Trim("notify_url"),
		ReturnURL:  r.Trim("return_url"),
		Param:      r.Str("param"),
		ClientIP:   r.Trim("ip"),
		Domain:     r.Trim("domain"),
		Buyer:      r.Trim("buyer"),
		Province:   mapProvince(r.Trim("province")),
	}
	res.Order = o
	if o.TradeNo == "" {
		return nil, skipf("订单号为空")
	}
	if o.OutTradeNo == "" {
		// 商户订单号在目标表里参与唯一约束，空值用平台订单号占位
		o.OutTradeNo = o.TradeNo
		res.Notes = append(res.Notes, "商户订单号为空，已用平台订单号代替")
	}
	status := r.Int("status")
	if status < model.OrderUnpaid || status > model.OrderFrozen {
		return nil, skipf("订单状态 %d 不在支持范围内（0 未支付 / 1 已支付 / 2 已退款 / 3 已冻结）", status)
	}
	o.Status = int16(status)

	amount, ok := yuanToFen(r.Str("money"))
	if !ok || amount <= 0 {
		return nil, skipf("订单金额不是正数")
	}
	o.Amount = amount
	if v, ok := yuanToFen(r.Str("realmoney")); ok && v >= 0 {
		o.PayAmount = v
	}
	if v, ok := yuanToFen(r.Str("getmoney")); ok && v >= 0 {
		o.MerchantAmount = v
	}
	if v, ok := yuanToFen(r.Str("profitmoney")); ok {
		o.Profit = v
	}
	paid := o.Status != model.OrderUnpaid
	if paid && o.PayAmount == 0 {
		// 很早期的数据没有 realmoney：买家实付即订单金额
		o.PayAmount = o.Amount
	}
	if v, ok := yuanToFen(r.Str("refundmoney")); ok && v > 0 {
		o.Refunded = v
	} else if o.Status == model.OrderRefunded {
		// 已退款但没有记录退款金额：易支付把它视为全额退款
		o.Refunded = o.PayAmount
	}
	if o.Refunded > o.PayAmount {
		res.Notes = append(res.Notes, "累计退款金额大于买家实付金额，已按源数据原样导入")
	}

	ch, hasCh := oc.Channels[o.ChannelID]
	o.RateBP = deriveRateBP(o.PayAmount, o.MerchantAmount, ch.RateBP, hasCh)
	if hasCh {
		o.ChannelMode = ch.Mode
	}

	tid := r.Int("tid")
	biz, mapped := bizTypeFromTid(tid)
	o.BizType = biz
	ext := map[string]any{"import": "epay"}
	if !mapped {
		ext["epay_tid"] = tid
		res.Notes = append(res.Notes, fmt.Sprintf("业务类型 tid=%d 在 GoePay 中没有对应类型，已按普通订单导入（原值记录在 ext.epay_tid）", tid))
	}
	extJSON, _ := json.Marshal(ext)
	o.Ext = extJSON

	if r.Int("version") == 1 {
		o.SignVersion = model.SignV2
	}

	created, ok := parseSourceTime(r.Str("addtime"))
	if !ok {
		return nil, skipf("创建时间无法解析")
	}
	o.CreatedAt = created
	if d, ok := parseSourceDate(r.Str("date")); ok {
		o.TradeDate = d
	} else {
		o.TradeDate = model.DateOf(created)
	}
	if paid {
		if t, ok := parseSourceTime(r.Str("endtime")); ok {
			o.PaidAt = &t
		} else {
			o.PaidAt = &created
			res.Notes = append(res.Notes, "已支付订单缺少支付时间，已用创建时间代替")
		}
	} else if oc.Expire > 0 {
		// 易支付没有「关闭订单」的概念；早已过期的未支付订单直接记为已关闭，避免上线后的超时任务逐笔向上游关单
		expireAt := created.Add(oc.Expire)
		o.ExpireAt = &expireAt
		if !expireAt.After(oc.Now) {
			o.ClosedAt = &expireAt
		}
	}

	// 回调记录：只有 API 订单会回调商户
	if paid && mapped && biz == model.BizAPI && o.NotifyURL != "" {
		n := &model.NotifyTask{TradeNo: o.TradeNo, MerchantID: o.MerchantID, NextAt: *o.PaidAt, CreatedAt: *o.PaidAt}
		last := *o.PaidAt
		switch cnt := r.Int("notify"); {
		case cnt == 0:
			n.Status, n.Attempts = model.NotifySuccess, 1
		default:
			n.Status, n.LastError = model.NotifyAbandoned, notifyAbandonNote
			n.Attempts = 5
			if cnt > 0 && cnt < 5 {
				n.Attempts = int(cnt)
			}
			if t, ok := parseSourceTime(r.Str("notifytime")); ok && t.After(last) && !t.After(oc.Now) {
				last = t
			}
		}
		n.LastAt = &last
		res.Notify = n
	}
	return res, nil
}

// ---------------------------------------------------------------- 退款 / 结算 / 代付

// mapRefund 映射 refundorder 的一行。
func mapRefund(r Row) (*model.Refund, error) {
	rf := &model.Refund{
		RefundNo:    r.Trim("refund_no"),
		OutRefundNo: r.Str("out_refund_no"),
		TradeNo:     r.Trim("trade_no"),
		MerchantID:  r.Int("uid"),
		Source:      model.RefundSourceAPI,
	}
	if rf.RefundNo == "" || rf.TradeNo == "" {
		return nil, skipf("退款单号或订单号为空")
	}
	if rf.OutRefundNo == "" {
		rf.OutRefundNo = rf.RefundNo
	}
	amount, ok := yuanToFen(r.Str("money"))
	if !ok || amount <= 0 {
		return nil, skipf("退款金额不是正数")
	}
	rf.Amount = amount
	if v, ok := yuanToFen(r.Str("reducemoney")); ok && v > 0 {
		rf.DeductAmount = v
	}
	switch st := r.Int("status"); st {
	case model.RefundProcessing, model.RefundSuccess, model.RefundFailed:
		rf.Status = int16(st)
	default:
		return nil, skipf("退款状态 %d 不在支持范围内", st)
	}
	if t, ok := parseSourceTime(r.Str("addtime")); ok {
		rf.CreatedAt = t
	} else if t, ok := parseSourceTime(r.Str("endtime")); ok {
		rf.CreatedAt = t
	} else {
		return nil, skipf("退款时间无法解析")
	}
	if rf.Status != model.RefundProcessing {
		rf.FinishedAt = optionalTime(r.Str("endtime"))
		if rf.FinishedAt == nil {
			rf.FinishedAt = &rf.CreatedAt
		}
	}
	return rf, nil
}

// mapSettlement 映射 settle 的一行。
//
// 状态：0 待结算、1 已完成、2 处理中 原样对应；易支付的 3（结算失败）并没有把钱退回余额，
// 与 GoePay 的「已驳回（已退回余额）」含义不同，因此导入为「待结算」并在 result 里注明，由管理员重新处理或驳回。
func mapSettlement(r Row) (*model.Settlement, []string, error) {
	var notes []string
	s := &model.Settlement{
		MerchantID: r.Int("uid"),
		BatchNo:    r.Trim("batch"),
		Auto:       r.IntOr("auto", 1) == 1,
		SettleType: int16(r.IntOr("type", model.SettleAlipay)),
		Account:    r.Trim("account"),
		Name:       r.Trim("username"),
		TransferNo: r.Trim("transfer_no"),
		Result:     r.Trim("result"),
	}
	if !model.ValidSettleType(s.SettleType) {
		s.SettleType = model.SettleAlipay
		notes = append(notes, "结算方式不在支持范围内，已改为支付宝")
	}
	amount, ok := yuanToFen(r.Str("money"))
	if !ok || amount <= 0 {
		return nil, nil, skipf("结算金额不是正数")
	}
	s.Amount = amount
	s.RealAmount = amount
	if v, ok := yuanToFen(r.Str("realmoney")); ok && v >= 0 && v <= amount {
		s.RealAmount = v
	}
	s.Fee = s.Amount - s.RealAmount
	switch st := r.Int("status"); st {
	case model.SettlePending, model.SettleDone, model.SettleProcessing:
		s.Status = int16(st)
	case 3:
		s.Status = model.SettlePending
		s.Result = strings.TrimSpace("原系统标记为结算失败（未退回余额） " + s.Result)
		notes = append(notes, "原状态为「结算失败」（余额未退回），已导入为「待结算」，请重新打款或驳回")
	default:
		return nil, nil, skipf("结算状态 %d 不在支持范围内", st)
	}
	if t, ok := parseSourceTime(r.Str("addtime")); ok {
		s.CreatedAt = t
	}
	if s.Status == model.SettleDone {
		s.FinishedAt = optionalTime(r.Str("endtime"))
	}
	return s, notes, nil
}

// transferPayTypes 是 GoePay 支持的代付方式。
var transferPayTypes = map[string]bool{"alipay": true, "wxpay": true, "qqpay": true, "bank": true}

// mapTransfer 映射 transfer 的一行。
func mapTransfer(r Row) (*model.Transfer, error) {
	t := &model.Transfer{
		BizNo:      r.Trim("biz_no"),
		OutBizNo:   r.Trim("out_biz_no"),
		MerchantID: r.Int("uid"),
		PayType:    strings.ToLower(r.Trim("type")),
		ChannelID:  r.Int("channel"),
		Account:    r.Trim("account"),
		Name:       r.Trim("username"),
		APIOrderNo: r.Trim("pay_order_no"),
		Remark:     r.Trim("desc"),
		Result:     r.Trim("result"),
	}
	if t.BizNo == "" {
		return nil, skipf("代付单号为空")
	}
	if !transferPayTypes[t.PayType] {
		return nil, skipf("代付方式不在支持范围内")
	}
	amount, ok := yuanToFen(r.Str("money"))
	if !ok || amount <= 0 {
		return nil, skipf("代付金额不是正数")
	}
	t.Amount = amount
	if v, ok := yuanToFen(r.Str("costmoney")); ok && v > 0 {
		t.CostAmount = v
	}
	switch st := r.Int("status"); st {
	case model.TransferProcessing, model.TransferSuccess, model.TransferFailed:
		t.Status = int16(st)
	default:
		return nil, skipf("代付状态 %d 不在支持范围内", st)
	}
	switch {
	case r.IntOr("api", 0) == 1:
		t.Source = model.TransferSourceAPI
	case t.MerchantID > 0:
		t.Source = model.TransferSourceMerchant
	default:
		t.Source = model.TransferSourceAdmin
	}
	if ct, ok := parseSourceTime(r.Str("addtime")); ok {
		t.CreatedAt = ct
	}
	if t.Status == model.TransferSuccess {
		t.PaidAt = optionalTime(r.Str("paytime"))
	}
	return t, nil
}

// ---------------------------------------------------------------- 风控 / 日志

// riskKind 把易支付风控记录的 type 映射为 risk_events.kind。
func riskKind(typ int64) string {
	switch typ {
	case 0:
		return model.RiskKeyword
	case 1:
		return "success_rate"
	case 2:
		return model.RiskNotifyFail
	case 3:
		return "complaint_rate"
	}
	return "epay_" + strconv.FormatInt(typ, 10)
}

// mapLog 把易支付的登录日志映射为审计日志的（操作者类型，操作）。
// 「登录后台 / 登录失败」是管理员侧的记录，其余（普通登录、各种快捷登录）是商户侧的登录记录。
func mapLog(typ string, uid int64) (actorType int16, action string) {
	switch strings.TrimSpace(typ) {
	case "登录后台":
		return model.ActorAdmin, "login"
	case "登录失败":
		return model.ActorAdmin, "login_fail"
	}
	if uid > 0 {
		return model.ActorMerchant, "login"
	}
	return model.ActorSystem, "epay_log"
}
