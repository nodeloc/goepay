package chutil

import (
	"errors"
	"math/big"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/money"
)

// Rate 是定点汇率：1 单位外币 = Rate / 1e8 元人民币。零值表示不换汇（按 1:1 处理）。
//
// 境外通道（PayPal、Stripe 等）以外币收款时，平台订单金额仍是人民币，由插件在下单与退款时换算。
// 换算全程使用整数运算，不经过浮点数。
type Rate int64

const (
	rateScale    = 100_000_000 // 汇率保留 8 位小数，足以表达日元、越南盾等小面值货币
	rateMaxWhole = 1_000_000   // 汇率整数部分上限，防止误填
)

// ParseRate 解析后台填写的汇率：「1 单位外币可兑换多少元人民币」，如美元填 7.2、日元填 0.047。
// 空字符串返回 0（不换汇）；最多 8 位小数；必须大于 0。
func ParseRate(s string) (Rate, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	bad := errors.New("汇率格式不正确：应为大于 0 的数字，最多 8 位小数")
	whole, frac, hasDot := strings.Cut(s, ".")
	if whole == "" || len(whole) > 7 || (hasDot && (frac == "" || len(frac) > 8)) {
		return 0, bad
	}
	for _, c := range whole + frac {
		if c < '0' || c > '9' {
			return 0, bad
		}
	}
	w, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || w > rateMaxWhole {
		return 0, bad
	}
	f, _ := strconv.ParseInt(frac+strings.Repeat("0", 8-len(frac)), 10, 64)
	r := Rate(w*rateScale + f)
	if r <= 0 {
		return 0, bad
	}
	return r, nil
}

// ToForeign 把人民币金额换算为外币的「最小货币单位」数量。
//
//	外币金额 = 人民币金额 ÷ 汇率
//
// decimals 是该外币的小数位数：2（美元、欧元等，最小单位为分）或 0（日元、韩元等，最小单位即 1 元）。
// 舍入规则：对最小货币单位四舍五入（恰好一半时进位）。换算结果不足一个最小单位时返回错误，
// 避免生成金额为 0 的外币订单。
func (r Rate) ToForeign(a money.Amount, decimals int) (int64, error) {
	if a <= 0 {
		return 0, errors.New("金额必须大于 0")
	}
	if decimals != 0 && decimals != 2 {
		return 0, errors.New("不支持的货币小数位数")
	}
	if r == 0 {
		r = rateScale
	}
	// a 的单位是分：外币最小单位数 = a/100 ÷ (r/1e8) × 10^decimals。
	num := new(big.Int).Mul(big.NewInt(int64(a)), big.NewInt(rateScale))
	den := big.NewInt(int64(r))
	if decimals == 0 {
		den.Mul(den, big.NewInt(100))
	}
	// 四舍五入：floor((num + floor(den/2)) / den)。
	q := new(big.Int).Div(num.Add(num, new(big.Int).Rsh(den, 1)), den)
	if !q.IsInt64() || q.Int64() > int64(money.MaxAmount)*100 {
		return 0, errors.New("换算后的外币金额超出范围")
	}
	if q.Sign() == 0 {
		return 0, errors.New("换算后的外币金额不足一个最小货币单位")
	}
	return q.Int64(), nil
}

// ToCNY 在「不换汇」时把外币最小单位数量还原为人民币金额（数值相等），用于核对上游实付金额。
// 设置了汇率时换算不可逆（存在舍入），返回 ok=false，调用方不应回传金额。
func (r Rate) ToCNY(minor int64, decimals int) (amount money.Amount, ok bool) {
	if r != 0 || minor <= 0 {
		return 0, false
	}
	switch decimals {
	case 2:
	case 0:
		if minor > int64(money.MaxAmount)/100 {
			return 0, false
		}
		minor *= 100
	default:
		return 0, false
	}
	if minor > int64(money.MaxAmount) {
		return 0, false
	}
	return money.Amount(minor), true
}

// FormatMinor 把最小货币单位数量格式化为上游常用的十进制字符串：两位小数货币 1230 → "12.30"，零小数货币 1230 → "1230"。
func FormatMinor(minor int64, decimals int) string {
	if decimals == 0 {
		return strconv.FormatInt(minor, 10)
	}
	return money.Amount(minor).String()
}

// ParseMinor 解析上游返回的十进制金额字符串为最小货币单位数量，是 FormatMinor 的逆运算。
// 零小数货币允许带全 0 的小数部分（"1230.00"）。
func ParseMinor(s string, decimals int) (int64, error) {
	if decimals == 0 {
		whole, frac, _ := strings.Cut(s, ".")
		if strings.Trim(frac, "0") != "" {
			return 0, errors.New("金额格式不正确")
		}
		n, err := strconv.ParseInt(whole, 10, 64)
		if err != nil || n < 0 || n > int64(money.MaxAmount) {
			return 0, errors.New("金额格式不正确")
		}
		return n, nil
	}
	a, err := money.Parse(s)
	if err != nil {
		return 0, errors.New("金额格式不正确")
	}
	return int64(a), nil
}
