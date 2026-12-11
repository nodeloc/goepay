// Package money 提供金额（分）与费率（万分比）的定点运算，全程不使用浮点数。
package money

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Amount 是以「分」为单位的金额。
type Amount int64

// BP 是万分比费率：9850 表示 98.50%。
type BP int32

// FullBP 表示 100%。
const FullBP BP = 10000

var (
	ErrInvalidAmount = errors.New("金额格式不正确")
	ErrAmountRange   = errors.New("金额超出范围")
)

// MaxAmount 是系统允许的单笔最大金额（1 亿元），防止溢出与误操作。
const MaxAmount Amount = 100_000_000_00

// Parse 解析形如 "1"、"1.5"、"1.50" 的元金额字符串，最多 2 位小数，不接受负数、科学计数法、空白。
func Parse(s string) (Amount, error) {
	if s == "" || len(s) > 16 {
		return 0, ErrInvalidAmount
	}
	intPart, fracPart, hasDot := strings.Cut(s, ".")
	if intPart == "" || (hasDot && (fracPart == "" || len(fracPart) > 2)) {
		return 0, ErrInvalidAmount
	}
	for _, c := range intPart + fracPart {
		if c < '0' || c > '9' {
			return 0, ErrInvalidAmount
		}
	}
	yuan, err := strconv.ParseInt(intPart, 10, 64)
	if err != nil {
		return 0, ErrInvalidAmount
	}
	var cents int64
	switch len(fracPart) {
	case 1:
		cents = int64(fracPart[0]-'0') * 10
	case 2:
		cents = int64(fracPart[0]-'0')*10 + int64(fracPart[1]-'0')
	}
	if yuan > int64(MaxAmount)/100 {
		return 0, ErrAmountRange
	}
	a := Amount(yuan*100 + cents)
	if a > MaxAmount {
		return 0, ErrAmountRange
	}
	return a, nil
}

// String 输出两位小数的元金额，如 "12.30"。
func (a Amount) String() string {
	neg := a < 0
	if neg {
		a = -a
	}
	s := fmt.Sprintf("%d.%02d", int64(a)/100, int64(a)%100)
	if neg {
		return "-" + s
	}
	return s
}

// MarshalJSON 以字符串形式输出元金额，避免前端精度问题。
func (a Amount) MarshalJSON() ([]byte, error) {
	return []byte(`"` + a.String() + `"`), nil
}

// UnmarshalJSON 接受 "12.30" 或 12.3 两种写法。
func (a *Amount) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*a = 0
		return nil
	}
	v, err := Parse(s)
	if err != nil {
		return err
	}
	*a = v
	return nil
}

// MulBP 计算 a × bp / 10000，四舍五入到分。
func (a Amount) MulBP(bp BP) Amount {
	n := int64(a) * int64(bp)
	if n >= 0 {
		return Amount((n + 5000) / 10000)
	}
	return Amount((n - 5000) / 10000)
}

// DivBP 计算 a × 10000 / bp，四舍五入到分；用于「买家承担手续费」时反推实付金额。bp 必须 > 0。
func (a Amount) DivBP(bp BP) Amount {
	if bp <= 0 {
		return a
	}
	n := int64(a) * 10000
	return Amount((n + int64(bp)/2) / int64(bp))
}

// ParseBP 解析百分比字符串（如 "98.5"、"0.6"）为万分比，最多 2 位小数。
func ParseBP(s string) (BP, error) {
	a, err := Parse(s)
	if err != nil || a > 10000 {
		return 0, errors.New("费率格式不正确")
	}
	return BP(a), nil
}

// String 输出百分比，如 "98.50"。
func (b BP) String() string {
	return fmt.Sprintf("%d.%02d", int32(b)/100, int32(b)%100)
}

func (b BP) MarshalJSON() ([]byte, error) {
	return []byte(`"` + b.String() + `"`), nil
}

func (b *BP) UnmarshalJSON(data []byte) error {
	s := strings.Trim(string(data), `"`)
	if s == "" || s == "null" {
		*b = 0
		return nil
	}
	v, err := ParseBP(s)
	if err != nil {
		return err
	}
	*b = v
	return nil
}
