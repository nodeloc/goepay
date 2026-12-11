package importer

import (
	"reflect"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

func TestYuanToFen(t *testing.T) {
	cases := []struct {
		in   string
		want money.Amount
		ok   bool
	}{
		{"0", 0, true},
		{"0.00", 0, true},
		{"1", 100, true},
		{"1.5", 150, true},
		{"12.30", 1230, true},
		{"0.01", 1, true},
		{"22799.00", 2279900, true},
		{" 30 ", 3000, true},
		{"-3.20", -320, true},
		{"+2.5", 250, true},
		{".5", 50, true},
		{"1.005", 101, true}, // 多出的小数位四舍五入
		{"1.004", 100, true},
		{"99999999.99", 9999999999, true},
		{"", 0, false},
		{".", 0, false},
		{"abc", 0, false},
		{"1e3", 0, false},
		{"1,000.00", 0, false},
		{"1.2.3", 0, false},
		{"1234567890123456", 0, false}, // 整数部分过长
	}
	for _, c := range cases {
		got, ok := yuanToFen(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("yuanToFen(%q) = %d, %v；期望 %d, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestOptionalFen(t *testing.T) {
	for _, in := range []string{"", "0", "0.00", "-1", "x"} {
		if got := optionalFen(in); got != nil {
			t.Errorf("optionalFen(%q) 应为 nil（不限），得到 %d", in, *got)
		}
	}
	if got := optionalFen("0.1"); got == nil || *got != 10 {
		t.Errorf("optionalFen(0.1) = %v，期望 10 分", got)
	}
}

func TestPercentToBP(t *testing.T) {
	cases := []struct {
		in   string
		want money.BP
		ok   bool
	}{
		{"100.00", 10000, true},
		{"100", 10000, true},
		{"98.5", 9850, true},
		{"0.6", 60, true},
		{"0.38", 38, true},
		{"0.385", 39, true},
		{"0", 0, true},
		{"", 0, false},
		{"100.01", 0, false},
		{"-1", 0, false},
		{"abc", 0, false},
	}
	for _, c := range cases {
		got, ok := percentToBP(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("percentToBP(%q) = %d, %v；期望 %d, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestParseSourceTime(t *testing.T) {
	// 源库是 Asia/Shanghai 的本地时间：2026-01-01 00:30:00 +08 = 2025-12-31 16:30:00 UTC
	got, ok := parseSourceTime("2026-01-01 00:30:00")
	if !ok {
		t.Fatal("应能解析标准的 DATETIME 文本")
	}
	if want := time.Date(2025, 12, 31, 16, 30, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("解析结果 %s，期望 %s", got.UTC(), want)
	}
	if d := model.DateOf(got); d.String() != "2026-01-01" {
		t.Errorf("业务日应为 2026-01-01，得到 %s", d)
	}
	for _, in := range []string{"", "0000-00-00 00:00:00", "0000-00-00", "not a time", "2026-13-01 00:00:00"} {
		if _, ok := parseSourceTime(in); ok {
			t.Errorf("parseSourceTime(%q) 不应成功", in)
		}
	}
	if _, ok := parseSourceTime("2026-03-04 05:06:07.123456"); !ok {
		t.Error("应兼容带小数秒的时间")
	}
	if optionalTime("") != nil {
		t.Error("空串应得到 nil")
	}
}

func TestParseSourceDate(t *testing.T) {
	d, ok := parseSourceDate("2026-02-28")
	if !ok || d.String() != "2026-02-28" {
		t.Errorf("得到 %v, %v", d, ok)
	}
	if d, ok := parseSourceDate("2026-02-28 10:00:00"); !ok || d.String() != "2026-02-28" {
		t.Errorf("应兼容带时间的写法，得到 %v, %v", d, ok)
	}
	for _, in := range []string{"", "0000-00-00", "2026-02-30", "abc"} {
		if _, ok := parseSourceDate(in); ok {
			t.Errorf("parseSourceDate(%q) 不应成功", in)
		}
	}
}

func TestBizTypeFromTid(t *testing.T) {
	cases := []struct {
		tid    int64
		want   int16
		mapped bool
	}{
		{0, model.BizAPI, true},
		{2, model.BizRecharge, true},
		{3, model.BizQRCode, true},
		{1, model.BizAPI, false},
		{4, model.BizAPI, false},
		{5, model.BizAPI, false},
		{99, model.BizAPI, false},
	}
	for _, c := range cases {
		got, mapped := bizTypeFromTid(c.tid)
		if got != c.want || mapped != c.mapped {
			t.Errorf("bizTypeFromTid(%d) = %d, %v；期望 %d, %v", c.tid, got, mapped, c.want, c.mapped)
		}
	}
}

func TestRecordBizType(t *testing.T) {
	cases := []struct {
		typ, biz, remark string
		known            bool
	}{
		{"订单收入", model.BalOrderIncome, "", true},
		{"在线收款", model.BalOrderIncome, "", true},
		{"订单服务费", model.BalOrderFee, "", true},
		{"在线收款服务费", model.BalOrderFee, "", true},
		{"订单退款", model.BalRefund, "", true},
		{"服务费退款", model.BalRefundFeeReturn, "", true},
		{"自动结算", model.BalSettle, "", true},
		{"手动提现", model.BalSettle, "", true},
		{"结算失败退回", model.BalSettleReturn, "", true},
		{"代付", model.BalTransfer, "", true},
		{"代付退回", model.BalTransferReturn, "", true},
		{"余额充值", model.BalRecharge, "", true},
		{"后台加款", model.BalAdjust, "后台加款", true},
		{"后台扣款", model.BalAdjust, "后台扣款", true},
		{" 订单收入 ", model.BalOrderIncome, "", true},
		{"邀请返现", model.BalAdjust, "邀请返现", false},
		{"", model.BalAdjust, "", false},
	}
	for _, c := range cases {
		biz, remark, known := recordBizType(c.typ)
		if biz != c.biz || remark != c.remark || known != c.known {
			t.Errorf("recordBizType(%q) = %q, %q, %v；期望 %q, %q, %v", c.typ, biz, remark, known, c.biz, c.remark, c.known)
		}
	}
}

func TestDeriveRateBP(t *testing.T) {
	cases := []struct {
		name       string
		pay, get   money.Amount
		chRate     money.BP
		hasChannel bool
		want       money.BP
	}{
		{"通道费率能还原应得金额", 10000, 9900, 9900, true, 9900},
		{"小额订单：反推会失真，仍取通道费率", 1, 1, 9940, true, 9940},
		{"组费率与通道费率不同：按金额反推", 10000, 9800, 9900, true, 9800},
		{"没有通道信息：按金额反推", 20000, 19900, 0, false, 9950},
		{"未支付且没有通道：100%", 0, 0, 0, false, 10000},
		{"实付为 0 但有通道：取通道费率", 0, 0, 9700, true, 9700},
		{"应得大于实付：封顶 100%", 100, 120, 0, false, 10000},
	}
	for _, c := range cases {
		if got := deriveRateBP(c.pay, c.get, c.chRate, c.hasChannel); got != c.want {
			t.Errorf("%s：得到 %d，期望 %d", c.name, got, c.want)
		}
	}
}

func TestParseRollInfo(t *testing.T) {
	cases := []struct {
		in   string
		want []model.RollItem
	}{
		{"", []model.RollItem{}},
		{"1:2,3:1", []model.RollItem{{ChannelID: 1, Weight: 2}, {ChannelID: 3, Weight: 1}}},
		{"5", []model.RollItem{{ChannelID: 5, Weight: 1}}},
		{"5:0, 6:-1 ,,x:3,0:1", []model.RollItem{{ChannelID: 5, Weight: 1}, {ChannelID: 6, Weight: 1}}},
	}
	for _, c := range cases {
		if got := parseRollInfo(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("parseRollInfo(%q) = %+v，期望 %+v", c.in, got, c.want)
		}
	}
}

func TestNormalizeTOTPSecret(t *testing.T) {
	if got, ok := normalizeTOTPSecret("jbswy3dpehpk3pxpjbswy3dpehpk3pxp"); !ok || got != "JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP" {
		t.Errorf("小写 base32 应被接受并转成大写，得到 %q, %v", got, ok)
	}
	if got, ok := normalizeTOTPSecret("JBSWY3DPEHPK3PXP===="); !ok || got != "JBSWY3DPEHPK3PXP" {
		t.Errorf("应去掉填充，得到 %q, %v", got, ok)
	}
	for _, in := range []string{"", "not-base32!", "JBSW", "0189"} {
		if _, ok := normalizeTOTPSecret(in); ok {
			t.Errorf("normalizeTOTPSecret(%q) 不应被接受", in)
		}
	}
}

func TestLegacyPasswordHash(t *testing.T) {
	if got, err := legacyPasswordHash("epaymd5$", "0123456789ABCDEF0123456789abcdef"); err != nil || got != "epaymd5$0123456789abcdef0123456789abcdef" {
		t.Errorf("得到 %q, %v", got, err)
	}
	if got, err := legacyPasswordHash("epaymd5$", ""); err != nil || got != "" {
		t.Errorf("空口令应得到空串，得到 %q, %v", got, err)
	}
	for _, in := range []string{"123", "zz23456789abcdef0123456789abcdef", "$2y$10$abcdefghijklmnopqrstuv"} {
		if _, err := legacyPasswordHash("epaymd5$", in); err == nil {
			t.Errorf("legacyPasswordHash(%q) 应报错", in)
		}
	}
}

func TestResolveDuplicates(t *testing.T) {
	const out = "M-1001"
	cases := []struct {
		name  string
		group []orderBrief
		want  map[string]dupAction
	}{
		{"单张订单不处理", []orderBrief{{"A", true, "2026-01-01 10:00:00"}}, map[string]dupAction{}},
		{
			"已支付 + 未支付：保留已支付的，丢弃未支付的",
			[]orderBrief{{"A", false, "2026-01-01 10:00:00"}, {"B", true, "2026-01-01 10:00:00"}},
			map[string]dupAction{"A": {Skip: true}},
		},
		{
			"全是未支付：保留最新的",
			[]orderBrief{{"A", false, "2026-01-01 10:00:00"}, {"C", false, "2026-01-03 10:00:00"}, {"B", false, "2026-01-02 10:00:00"}},
			map[string]dupAction{"A": {Skip: true}, "B": {Skip: true}},
		},
		{
			"全是未支付且同一秒：按订单号取最大的",
			[]orderBrief{{"B", false, "2026-01-01 10:00:00"}, {"A", false, "2026-01-01 10:00:00"}},
			map[string]dupAction{"A": {Skip: true}},
		},
		{
			"多张已支付：最早的保持原单号，其余加后缀",
			[]orderBrief{{"C", true, "2026-01-03 10:00:00"}, {"A", true, "2026-01-01 10:00:00"}, {"B", true, "2026-01-02 10:00:00"}, {"D", false, "2026-01-04 10:00:00"}},
			map[string]dupAction{"B": {NewOutTradeNo: out + "#dup1"}, "C": {NewOutTradeNo: out + "#dup2"}, "D": {Skip: true}},
		},
	}
	for _, c := range cases {
		got := resolveDuplicates(out, c.group)
		if len(got) != len(c.want) {
			t.Errorf("%s：得到 %d 个决定，期望 %d 个（%+v）", c.name, len(got), len(c.want), got)
			continue
		}
		for tradeNo, w := range c.want {
			g, ok := got[tradeNo]
			if !ok || g.Skip != w.Skip || g.NewOutTradeNo != w.NewOutTradeNo {
				t.Errorf("%s：订单 %s 的决定是 %+v，期望 %+v", c.name, tradeNo, g, w)
			}
			if ok && g.Reason == "" {
				t.Errorf("%s：订单 %s 的决定缺少原因", c.name, tradeNo)
			}
		}
	}
}

func TestUniqueSuffix(t *testing.T) {
	seen := map[string]int{}
	for i, want := range []string{"R1", "R1#dup1", "R1#dup2"} {
		got, changed := uniqueSuffix(seen, "1000\x00R1", "R1")
		if got != want || changed != (i > 0) {
			t.Errorf("第 %d 次：得到 %q, %v，期望 %q", i+1, got, changed, want)
		}
	}
	if got, changed := uniqueSuffix(seen, "1001\x00R1", "R1"); got != "R1" || changed {
		t.Errorf("不同商户不应互相影响，得到 %q, %v", got, changed)
	}
}

func TestRowHelpers(t *testing.T) {
	r := RowOf("a", " 12 ", "b", nil, "c", "x", "d", 7)
	if !r.Has("b") || r.Has("zz") {
		t.Error("Has 应区分列存在与否")
	}
	if !r.IsNull("b") || !r.IsNull("zz") || r.IsNull("a") {
		t.Error("IsNull 判断不对")
	}
	if r.Int("a") != 12 || r.Int("b") != 0 || r.Int("c") != 0 || r.Int("d") != 7 {
		t.Error("Int 解析不对")
	}
	if r.IntOr("b", 5) != 5 || r.IntOr("zz", 5) != 5 || r.IntOr("c", 5) != 5 || r.IntOr("a", 5) != 12 {
		t.Error("IntOr 解析不对")
	}
	if r.Str("a") != " 12 " || r.Trim("a") != "12" || r.Str("zz") != "" {
		t.Error("Str / Trim 不对")
	}
}
