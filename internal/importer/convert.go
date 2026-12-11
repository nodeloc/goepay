package importer

import (
	"encoding/base32"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// 本文件是不依赖数据库的纯转换函数：金额、费率、时间、枚举、重复单号处理。全部有表驱动单测。

// splitCSV 按逗号切分并去掉空项与首尾空白。
func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseDecimal 把十进制小数文本换算成「乘以 10^scale 后的整数」，多出的小数位四舍五入。
// 允许前导正负号；不接受科学计数法、千分位。空串返回 ok=false。
func parseDecimal(s string, scale int) (v int64, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	neg := false
	switch s[0] {
	case '-':
		neg, s = true, s[1:]
	case '+':
		s = s[1:]
	}
	intPart, frac, _ := strings.Cut(s, ".")
	if intPart == "" && frac == "" {
		return 0, false
	}
	if len(intPart) > 15 {
		return 0, false
	}
	for _, c := range intPart + frac {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	var n int64
	for _, c := range intPart {
		n = n*10 + int64(c-'0')
	}
	for i := 0; i < scale; i++ {
		n *= 10
		if i < len(frac) {
			n += int64(frac[i] - '0')
		}
	}
	if len(frac) > scale && frac[scale] >= '5' {
		n++
	}
	if neg {
		n = -n
	}
	return n, true
}

// yuanToFen 把源库的元金额（decimal 或文本，如 "12.5"、"-3.20"）换算成分。空串或非法文本返回 ok=false。
func yuanToFen(s string) (money.Amount, bool) {
	v, ok := parseDecimal(s, 2)
	return money.Amount(v), ok
}

// optionalFen 用于「可空的限额」：空串、非法值、0 或负数都表示不限（nil）。
func optionalFen(s string) *money.Amount {
	a, ok := yuanToFen(s)
	if !ok || a <= 0 {
		return nil
	}
	return &a
}

// percentToBP 把源库的百分比（如 "98.5"、"0.6"）换算成万分比。超出 0~100% 或非法文本返回 ok=false。
func percentToBP(s string) (money.BP, bool) {
	v, ok := parseDecimal(s, 2)
	if !ok || v < 0 || v > int64(money.FullBP) {
		return 0, false
	}
	return money.BP(v), true
}

// sourceTimeLayouts 是源库时间文本可能的格式。
var sourceTimeLayouts = []string{"2006-01-02 15:04:05", "2006-01-02 15:04:05.999999", "2006-01-02T15:04:05Z07:00", "2006-01-02"}

// parseSourceTime 解析源库的 DATETIME 文本。易支付按 PHP 进程的时区（Asia/Shanghai）写入本地时间，
// 这里按业务时区解释并得到绝对时刻。空串、零日期（0000-00-00）与非法文本返回 ok=false。
func parseSourceTime(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "0000-00-00") {
		return time.Time{}, false
	}
	for _, layout := range sourceTimeLayouts {
		if t, err := time.ParseInLocation(layout, s, model.Location); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// optionalTime 解析可空时间：无法解析时返回 nil。
func optionalTime(s string) *time.Time {
	if t, ok := parseSourceTime(s); ok {
		return &t
	}
	return nil
}

// parseSourceDate 解析源库的 DATE 文本。
func parseSourceDate(s string) (model.Date, bool) {
	s = strings.TrimSpace(s)
	if len(s) >= 10 {
		s = s[:10]
	}
	if s == "" || s == "0000-00-00" {
		return model.Date{}, false
	}
	d, err := model.ParseDate(s)
	return d, err == nil
}

// bizTypeFromTid 把易支付订单的 tid 映射为 orders.biz_type。
// 0 API 订单、2 余额充值、3 收款码一一对应；1（付费注册）、4（购买用户组）、5（充值保证金）在 GoePay 里
// 由扩展功能各自记账、没有对应的订单业务类型，按普通订单保留并在 ext 里记下原值（mapped=false，由调用方写进报告）。
func bizTypeFromTid(tid int64) (biz int16, mapped bool) {
	switch tid {
	case 0:
		return model.BizAPI, true
	case 2:
		return model.BizRecharge, true
	case 3:
		return model.BizQRCode, true
	}
	return model.BizAPI, false
}

// recordBizTypes 是易支付资金流水的中文类型 → balance_records.biz_type。
var recordBizTypes = map[string]string{
	"订单收入":    model.BalOrderIncome,
	"在线收款":    model.BalOrderIncome,
	"订单服务费":   model.BalOrderFee,
	"在线收款服务费": model.BalOrderFee,
	"订单退款":    model.BalRefund,
	"服务费退款":   model.BalRefundFeeReturn,
	"自动结算":    model.BalSettle,
	"手动结算":    model.BalSettle,
	"手动提现":    model.BalSettle,
	"结算失败退回":  model.BalSettleReturn,
	"代付":      model.BalTransfer,
	"代付退回":    model.BalTransferReturn,
	"余额充值":    model.BalRecharge,
	"后台加款":    model.BalAdjust,
	"后台扣款":    model.BalAdjust,
}

// recordBizType 返回流水的业务类型与备注。未知类型一律归为调账并把原文放进备注，known=false。
// 「后台加款 / 后台扣款」虽然已知，也把原文留在备注里，方便区分方向之外的来源。
func recordBizType(typ string) (biz, remark string, known bool) {
	typ = strings.TrimSpace(typ)
	if b, ok := recordBizTypes[typ]; ok {
		if b == model.BalAdjust {
			return b, typ, true
		}
		return b, "", true
	}
	if typ == "" {
		return model.BalAdjust, "", false
	}
	return model.BalAdjust, typ, false
}

// deriveRateBP 推算订单的分成费率（orders.rate_bp）。
//
// 优先采用通道费率：当它能精确还原出源订单的商户应得金额时，说明下单时用的就是它；
// 否则用「商户应得 ÷ 买家实付」反推（小额订单会有舍入误差，只能得到近似值）。都不可用时为 100%。
func deriveRateBP(payAmount, merchantAmount money.Amount, channelRate money.BP, hasChannel bool) money.BP {
	if payAmount <= 0 || merchantAmount < 0 {
		if hasChannel {
			return channelRate
		}
		return money.FullBP
	}
	if hasChannel && payAmount.MulBP(channelRate) == merchantAmount {
		return channelRate
	}
	bp := (int64(merchantAmount)*int64(money.FullBP) + int64(payAmount)/2) / int64(payAmount)
	if bp < 0 {
		bp = 0
	}
	if bp > int64(money.FullBP) {
		bp = int64(money.FullBP)
	}
	return money.BP(bp)
}

// parseRollInfo 解析易支付轮询组的 info：「通道ID:权重,通道ID:权重」；权重缺省或非正时取 1。
func parseRollInfo(info string) []model.RollItem {
	items := []model.RollItem{}
	for _, part := range splitCSV(info) {
		idStr, wStr, _ := strings.Cut(part, ":")
		id, err := strconv.ParseInt(strings.TrimSpace(idStr), 10, 64)
		if err != nil || id <= 0 {
			continue
		}
		w, _ := strconv.Atoi(strings.TrimSpace(wStr))
		if w <= 0 {
			w = 1
		}
		items = append(items, model.RollItem{ChannelID: id, Weight: w})
	}
	return items
}

// hourOrNil 把时段小时数规整到 0~23；NULL、空串或越界返回 nil。
func hourOrNil(r Row, col string) *int16 {
	if r.IsNull(col) || r.Trim(col) == "" {
		return nil
	}
	n, err := strconv.Atoi(r.Trim(col))
	if err != nil || n < 0 || n > 23 {
		return nil
	}
	h := int16(n)
	return &h
}

// normalizeTOTPSecret 判断易支付里的两步验证密钥能否直接沿用：它以明文 base32 保存（RFC 6238，SHA1 / 6 位 / 30 秒），
// 规整成大写、无填充后可被标准验证器算法接受。解不出至少 10 字节的密钥时返回 ok=false。
func normalizeTOTPSecret(s string) (string, bool) {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.TrimRight(strings.ReplaceAll(s, " ", ""), "=")
	if s == "" {
		return "", false
	}
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(s)
	if err != nil || len(raw) < 10 {
		return "", false
	}
	return s, true
}

// legacyPasswordHash 把易支付商户的 32 位 MD5 口令哈希转成 GoePay 的落库格式（校验时的盐是商户 ID）。
// 空串返回空串（该商户未设置口令）；格式不对返回 error。
func legacyPasswordHash(prefix, pwd string) (string, error) {
	pwd = strings.ToLower(strings.TrimSpace(pwd))
	if pwd == "" {
		return "", nil
	}
	if len(pwd) != 32 {
		return "", errors.New("不是 32 位 MD5")
	}
	for _, c := range pwd {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return "", errors.New("不是 32 位 MD5")
		}
	}
	return prefix + pwd, nil
}

// ---------------------------------------------------------------- 重复商户订单号

// orderBrief 是判定重复单号所需的最少信息。
type orderBrief struct {
	TradeNo string
	Paid    bool   // 状态不是「未支付」（已支付 / 已退款 / 已冻结）
	AddTime string // 源库时间文本，格式固定，可直接按字典序比较
}

// dupAction 是对一张订单的处理决定。
type dupAction struct {
	Skip          bool   // 不导入
	NewOutTradeNo string // 非空：改写后的商户订单号
	Reason        string
}

// resolveDuplicates 处理同一商户下 out_trade_no 相同的一组订单（GoePay 要求商户订单号唯一）：
//
//   - 组内有已支付（含已退款、已冻结）的：全部保留，未支付的丢弃；
//   - 全是未支付的：只保留最新的一张；
//   - 仍然冲突（多张已支付）：最早的一张保持原单号，其余依次加 #dup1、#dup2… 后缀。
//
// 返回需要特殊处理的订单（trade_no → 决定）；不在返回值里的订单照常导入。
func resolveDuplicates(outTradeNo string, group []orderBrief) map[string]dupAction {
	out := map[string]dupAction{}
	if len(group) < 2 {
		return out
	}
	g := append([]orderBrief(nil), group...)
	sort.Slice(g, func(i, j int) bool {
		if g[i].AddTime != g[j].AddTime {
			return g[i].AddTime < g[j].AddTime
		}
		return g[i].TradeNo < g[j].TradeNo
	})
	var paid []orderBrief
	for _, o := range g {
		if o.Paid {
			paid = append(paid, o)
		}
	}
	if len(paid) == 0 {
		for _, o := range g[:len(g)-1] {
			out[o.TradeNo] = dupAction{Skip: true, Reason: "同一商户订单号存在更新的未支付订单"}
		}
		return out
	}
	for _, o := range g {
		if !o.Paid {
			out[o.TradeNo] = dupAction{Skip: true, Reason: "同一商户订单号已有已支付订单"}
		}
	}
	for i, o := range paid[1:] {
		out[o.TradeNo] = dupAction{
			NewOutTradeNo: outTradeNo + "#dup" + strconv.Itoa(i+1),
			Reason:        "同一商户订单号有多张已支付订单",
		}
	}
	return out
}

// uniqueSuffix 为重复的业务单号（退款单号、代付单号）生成不冲突的新值，并登记到 seen。
func uniqueSuffix(seen map[string]int, key, value string) (string, bool) {
	n := seen[key]
	seen[key] = n + 1
	if n == 0 {
		return value, false
	}
	return value + "#dup" + strconv.Itoa(n), true
}
