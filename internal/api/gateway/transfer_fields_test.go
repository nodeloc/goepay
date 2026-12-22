package gateway

import (
	"testing"

	"github.com/nodeloc/goepay/internal/model"
)

// 需要收款人确认的转账要把确认凭据交给商户；没有凭据时不出现这个字段，既有商户的响应与验签不受影响。
func TestTransferFieldsConfirmPackage(t *testing.T) {
	get := func(tr *model.Transfer) (string, bool) {
		for _, f := range transferFields(tr) {
			if f.K == "confirm_package" {
				s, _ := f.V.(string)
				return s, true
			}
		}
		return "", false
	}
	if v, ok := get(&model.Transfer{ConfirmPackage: "pkg-1"}); !ok || v != "pkg-1" {
		t.Fatalf("应返回确认凭据，得到 %q %v", v, ok)
	}
	if _, ok := get(&model.Transfer{}); ok {
		t.Fatal("没有凭据时不应返回该字段")
	}
}
