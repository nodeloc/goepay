package money

import (
	"encoding/json"
	"testing"
)

func TestParse(t *testing.T) {
	ok := map[string]Amount{"0": 0, "1": 100, "1.5": 150, "1.50": 150, "0.01": 1, "12.3": 1230, "100000000": 10000000000}
	for in, want := range ok {
		got, err := Parse(in)
		if err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v；期望 %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", " 1", "1 ", "-1", "1.001", "1e2", "abc", "1.", ".5", "1,00", "+1", "0x10", "100000000.01", "99999999999999999999"} {
		if got, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) 应失败，得到 %d", in, got)
		}
	}
}

func TestStringRoundTrip(t *testing.T) {
	for _, a := range []Amount{0, 1, 10, 99, 100, 1230, 123456789} {
		back, err := Parse(a.String())
		if err != nil || back != a {
			t.Errorf("%d → %q → %d (%v)", a, a.String(), back, err)
		}
	}
	if Amount(5).String() != "0.05" || Amount(1230).String() != "12.30" {
		t.Fatalf("格式不对：%s %s", Amount(5), Amount(1230))
	}
}

func TestJSON(t *testing.T) {
	b, _ := json.Marshal(struct{ A Amount }{1230})
	if string(b) != `{"A":"12.30"}` {
		t.Fatalf("Marshal = %s", b)
	}
	var v struct{ A Amount }
	for in, want := range map[string]Amount{`{"A":"12.30"}`: 1230, `{"A":12.3}`: 1230, `{"A":"0.01"}`: 1} {
		if err := json.Unmarshal([]byte(in), &v); err != nil || v.A != want {
			t.Errorf("Unmarshal(%s) = %d, %v", in, v.A, err)
		}
	}
	for _, in := range []string{`{"A":"-1"}`, `{"A":"1.001"}`, `{"A":true}`} {
		if err := json.Unmarshal([]byte(in), &v); err == nil {
			t.Errorf("Unmarshal(%s) 应失败", in)
		}
	}
}

func TestMulBPAndDivBP(t *testing.T) {
	cases := []struct {
		a    Amount
		bp   BP
		want Amount
	}{
		{10000, 9850, 9850}, // 100.00 × 98.50% = 98.50
		{1, 9850, 1},        // 0.01 × 98.50% = 0.00985 → 四舍五入 0.01
		{3, 5000, 2},        // 0.015 → 0.02
		{0, 9850, 0},
		{12345, FullBP, 12345},
	}
	for _, c := range cases {
		if got := c.a.MulBP(c.bp); got != c.want {
			t.Errorf("%d.MulBP(%d) = %d，期望 %d", c.a, c.bp, got, c.want)
		}
	}
	// 买家承担手续费：实付 = 金额 ÷ 费率，再乘回费率应得到原金额（允许 1 分舍入误差）
	for _, a := range []Amount{1, 99, 100, 9999, 123456} {
		for _, bp := range []BP{9850, 9940, 9000, 5000} {
			pay := a.DivBP(bp)
			back := pay.MulBP(bp)
			if back < a-1 || back > a+1 {
				t.Errorf("%d.DivBP(%d)=%d，乘回得 %d", a, bp, pay, back)
			}
		}
	}
}

func TestParseBP(t *testing.T) {
	for in, want := range map[string]BP{"98.5": 9850, "0.6": 60, "100": 10000, "0": 0, "98.50": 9850} {
		got, err := ParseBP(in)
		if err != nil || got != want {
			t.Errorf("ParseBP(%q) = %d, %v；期望 %d", in, got, err, want)
		}
		if back, _ := ParseBP(got.String()); back != got {
			t.Errorf("BP 往返失败：%d → %q", got, got.String())
		}
	}
	for _, in := range []string{"", "-1", "98.555", "abc"} {
		if _, err := ParseBP(in); err == nil {
			t.Errorf("ParseBP(%q) 应失败", in)
		}
	}
}
