package applyment_test

import (
	"errors"
	"testing"

	"github.com/nodeloc/goepay/internal/applyment"
)

func testForm() *applyment.Form {
	return &applyment.Form{Steps: []applyment.Step{
		{Title: "一", Fields: []applyment.Field{
			{Key: "_title", Label: "标题", Type: applyment.FieldTitle},
			{Key: "name", Label: "名称", Type: applyment.FieldText, Required: true, MaxLen: 5},
			{Key: "id_no", Label: "证件号", Type: applyment.FieldText, Required: true, Sensitive: true, Pattern: `^\d{6}$`, PatternMsg: "6 位数字"},
			{Key: "kind", Label: "类型", Type: applyment.FieldRadio, Required: true, Default: "a",
				Options: []applyment.Option{{Value: "a", Label: "A"}, {Value: "b", Label: "B"}}},
			{Key: "b_only", Label: "仅 B", Type: applyment.FieldText, Required: true, ShowIf: &applyment.Cond{Field: "kind", Values: []string{"b"}}},
			{Key: "pics", Label: "照片", Type: applyment.FieldImages, MaxCount: 2},
			{Key: "photo", Label: "照片", Type: applyment.FieldImage},
			{Key: "period", Label: "有效期", Type: applyment.FieldIDPeriod},
			{Key: "region", Label: "省市", Type: applyment.FieldRegion, Levels: 2},
			{Key: "tags", Label: "标签", Type: applyment.FieldCheckbox, Options: []applyment.Option{{Value: "x"}, {Value: "y"}}},
		}},
	}}
}

func fieldOf(t *testing.T, err error) string {
	t.Helper()
	var fe *applyment.FieldError
	if !errors.As(err, &fe) {
		t.Fatalf("期望字段错误，得到 %v", err)
	}
	return fe.Field
}

func TestFormCleanAndValidate(t *testing.T) {
	f := testForm()
	info := f.Clean(map[string]any{"name": "  示例  ", "id_no": "123456", "kind": "a", "b_only": "隐藏时丢弃", "unknown": 1, "_secrets": "x"})
	if info["name"] != "示例" || info["b_only"] != nil || info["unknown"] != nil || info["_secrets"] != nil {
		t.Fatalf("Clean 结果不对：%v", info)
	}
	if err := f.Validate(info, true); err != nil {
		t.Fatal(err)
	}
	// show_if 生效后变为必填
	info = f.Clean(map[string]any{"name": "示例", "id_no": "123456", "kind": "b"})
	if got := fieldOf(t, f.Validate(info, true)); got != "b_only" {
		t.Fatalf("应提示 b_only，得到 %s", got)
	}
	// 草稿不检查必填，但检查格式
	if err := f.Validate(f.Clean(map[string]any{"name": "示例"}), false); err != nil {
		t.Fatalf("草稿不应检查必填：%v", err)
	}
	cases := map[string]map[string]any{
		"name":   {"name": "超过五个字的名称"},
		"id_no":  {"id_no": "12ab"},
		"kind":   {"kind": "c"},
		"pics":   {"pics": []any{"1", "2", "3"}},
		"photo":  {"photo": "../x"},
		"period": {"period": map[string]any{"begin": "2026-01-01", "end": "2025-01-01"}},
		"region": {"region": map[string]any{"codes": []any{"440000"}}},
		"tags":   {"tags": []any{"z"}},
	}
	for want, in := range cases {
		if got := fieldOf(t, f.Validate(f.Clean(in), false)); got != want {
			t.Fatalf("应提示 %s，得到 %s", want, got)
		}
	}
	if err := f.Validate(f.Clean(map[string]any{"period": map[string]any{"begin": "2026-01-01", "end": applyment.LongTerm}}), false); err != nil {
		t.Fatalf("「长期」应合法：%v", err)
	}
}

func TestFormMaskRestoreAndFiles(t *testing.T) {
	f := testForm()
	old := map[string]any{"name": "示例", "id_no": "123456", "photo": "7", "pics": []string{"8", "9"}, "_secrets": map[string]string{"t": "x"}}
	m := f.Mask(old)
	if m["id_no"] == "123456" || m["id_no"] == "" || m["name"] != "示例" || m["_secrets"] != nil {
		t.Fatalf("Mask 结果不对：%v", m)
	}
	in := map[string]any{"id_no": m["id_no"]}
	f.Restore(old, in)
	if in["id_no"] != "123456" {
		t.Fatal("原样提交的掩码应还原为旧值")
	}
	in = map[string]any{"id_no": "654321"}
	f.Restore(old, in)
	if in["id_no"] != "654321" {
		t.Fatal("新值不应被还原")
	}
	ids := f.FileIDs(old)
	if len(ids) != 3 {
		t.Fatalf("应找到 3 个文件：%v", ids)
	}
	if d := f.Defaults(); d["kind"] != "a" || len(d) != 1 {
		t.Fatalf("默认值不对：%v", d)
	}
}

func TestRegions(t *testing.T) {
	prov := applyment.CNRegions("")
	if len(prov) != 34 {
		t.Fatalf("省级行政区应为 34 个，得到 %d", len(prov))
	}
	cities := applyment.CNRegions("440000")
	found := false
	for _, c := range cities {
		if c.Value == "440300" && c.Label == "深圳市" {
			found = true
		}
	}
	if !found || applyment.CNRegionName("440300") != "深圳市" {
		t.Fatal("广东省下应有深圳市（440300）")
	}
	if bj := applyment.CNRegions("110000"); len(bj) != 1 || bj[0].Value != "110000" {
		t.Fatalf("直辖市的下级应为其本身：%v", bj)
	}
}
