package chutil

import (
	"testing"

	"github.com/nodeloc/goepay/internal/money"
)

func TestParseRate(t *testing.T) {
	ok := map[string]Rate{
		"":           0,
		"  ":         0,
		"1":          100_000_000,
		"7.2":        720_000_000,
		"7.23456789": 723_456_789,
		"0.047":      4_700_000,
		"0.00000001": 1,
		" 7.2 ":      720_000_000,
		"1000000":    100_000_000_000_000,
	}
	for in, want := range ok {
		got, err := ParseRate(in)
		if err != nil || got != want {
			t.Errorf("ParseRate(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, bad := range []string{"0", "0.0", "-1", "abc", "1e3", "7.", ".5", "7.123456789", "1000001", "7,2", "1 2", "+7"} {
		if _, err := ParseRate(bad); err == nil {
			t.Errorf("ParseRate(%q) 应失败", bad)
		}
	}
}

func TestRateToForeign(t *testing.T) {
	cases := []struct {
		name     string
		rate     string
		amount   money.Amount
		decimals int
		want     int64
	}{
		// 期望值按「人民币 ÷ 汇率」手工计算后四舍五入。
		{"不换汇 两位小数", "", 1230, 2, 1230},
		{"不换汇 零小数 舍", "", 1230, 0, 12},
		{"不换汇 零小数 入", "", 1250, 0, 13},
		{"美元 100÷7.2=13.888…→13.89", "7.2", 10000, 2, 1389},
		{"美元 12.30÷7.2=1.7083…→1.71", "7.2", 1230, 2, 171},
		{"恰好一半进位 0.05÷2=0.025→0.03", "2", 5, 2, 3},
		{"略低于一半舍去 1.00÷7=0.1428…→0.14", "7", 100, 2, 14},
		{"日元 100÷0.047=2127.65…→2128", "0.047", 10000, 0, 2128},
		{"日元 恰好一半 0.05÷0.1=0.5→1", "0.1", 5, 0, 1},
		{"汇率小于 1 放大", "0.5", 1230, 2, 2460},
		{"最大金额不溢出", "0.00000001", 1, 2, 100_000_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, err := ParseRate(tc.rate)
			if err != nil {
				t.Fatal(err)
			}
			got, err := r.ToForeign(tc.amount, tc.decimals)
			if err != nil || got != tc.want {
				t.Fatalf("ToForeign = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
	r, _ := ParseRate("7.2")
	for _, tc := range []struct {
		amount   money.Amount
		decimals int
	}{{0, 2}, {-1, 2}, {1, 0}, {3, 2}, {100, 3}} {
		// 0.03÷7.2 不足 1 分；0.01 元不足 1 日元；不支持三位小数货币。
		if got, err := r.ToForeign(tc.amount, tc.decimals); err == nil {
			t.Errorf("ToForeign(%d, %d) = %d，应失败", tc.amount, tc.decimals, got)
		}
	}
	tiny, _ := ParseRate("0.00000001")
	if _, err := tiny.ToForeign(money.MaxAmount, 2); err == nil {
		t.Error("超出范围的换算结果应失败")
	}
}

func TestRateToCNY(t *testing.T) {
	var none Rate
	if a, ok := none.ToCNY(1230, 2); !ok || a != 1230 {
		t.Errorf("两位小数 = %d, %v", a, ok)
	}
	if a, ok := none.ToCNY(12, 0); !ok || a != 1200 {
		t.Errorf("零小数 = %d, %v", a, ok)
	}
	r, _ := ParseRate("7.2")
	if _, ok := r.ToCNY(1230, 2); ok {
		t.Error("设置汇率后不应回传金额")
	}
	for _, tc := range []struct {
		minor    int64
		decimals int
	}{{0, 2}, {-5, 2}, {1, 3}, {int64(money.MaxAmount) + 1, 2}, {int64(money.MaxAmount), 0}} {
		if _, ok := none.ToCNY(tc.minor, tc.decimals); ok {
			t.Errorf("ToCNY(%d, %d) 应返回 ok=false", tc.minor, tc.decimals)
		}
	}
}

func TestFormatAndParseMinor(t *testing.T) {
	if got := FormatMinor(1230, 2); got != "12.30" {
		t.Errorf("FormatMinor 两位小数 = %s", got)
	}
	if got := FormatMinor(5, 2); got != "0.05" {
		t.Errorf("FormatMinor 两位小数 = %s", got)
	}
	if got := FormatMinor(1230, 0); got != "1230" {
		t.Errorf("FormatMinor 零小数 = %s", got)
	}
	ok := []struct {
		in       string
		decimals int
		want     int64
	}{{"12.30", 2, 1230}, {"12.3", 2, 1230}, {"12", 2, 1200}, {"1230", 0, 1230}, {"1230.00", 0, 1230}, {"0", 0, 0}}
	for _, tc := range ok {
		if got, err := ParseMinor(tc.in, tc.decimals); err != nil || got != tc.want {
			t.Errorf("ParseMinor(%q, %d) = %d, %v", tc.in, tc.decimals, got, err)
		}
	}
	bad := []struct {
		in       string
		decimals int
	}{{"", 2}, {"12.345", 2}, {"-1", 2}, {"1e3", 2}, {"12.5", 0}, {"-3", 0}, {"abc", 0}, {"", 0}}
	for _, tc := range bad {
		if _, err := ParseMinor(tc.in, tc.decimals); err == nil {
			t.Errorf("ParseMinor(%q, %d) 应失败", tc.in, tc.decimals)
		}
	}
}
