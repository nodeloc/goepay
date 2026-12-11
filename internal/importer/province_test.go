package importer

import (
	"testing"
	"time"
)

func TestMapProvince(t *testing.T) {
	cases := map[string]int16{"44": 44, "11": 11, "71": 71, "81": 81, "82": 82, "": 0, "0": 0, "99": 0, "abc": 0, "-1": 0, "440": 0}
	for in, want := range cases {
		if got := mapProvince(in); got != want {
			t.Errorf("mapProvince(%q) = %d，期望 %d", in, got, want)
		}
	}
	// 订单映射带上省份；NULL（缺列）记为未知
	oc := orderContext{Now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	str := func(s string) *string { return &s }
	r := Row{"trade_no": str("2026010200000000001"), "out_trade_no": str("T1"), "uid": str("1000"), "type": str("1"), "channel": str("1"),
		"name": str("测试商品"), "money": str("1.00"), "status": str("0"), "addtime": str("2026-01-02 10:00:00")}
	r["province"] = str("33")
	mo, err := mapOrder(r, oc)
	if err != nil {
		t.Fatal(err)
	}
	if mo.Order.Province != 33 {
		t.Fatalf("省份应为 33，实际 %d", mo.Order.Province)
	}
	r["province"] = nil
	if mo, err = mapOrder(r, oc); err != nil || mo.Order.Province != 0 {
		t.Fatalf("NULL 省份应记为 0：%v %v", err, mo)
	}
}
