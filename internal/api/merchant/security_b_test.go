package merchant_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 回归（安全审查 B6）：商户中心的测试支付在没有配置统一测试收款商户（test_pay_merchant_id）时，钱按正常费率进发起商户
// 自己的余额，与真实收款没有区别。修复前这类订单不检查商户的收款开关（pay_status），被关闭收款的商户仍可以靠
// 「测试支付」继续收款（单笔上限 100 元，但不限笔数）。
func TestSelfTestPayRespectsPayStatus(t *testing.T) {
	e := setup(t)
	m := e.newMerchant(func(m *model.Merchant) { m.PayStatus = model.StatusOff })
	testutil.NewChannel(t, e.a.Pool)
	e.a.Trade.InvalidateRouting(e.ctx)
	e.conf(map[string]string{sysconf.KeyTestPayOpen: "1"})
	c := e.as(m)

	// 收款方是自己：受收款开关约束
	c.post("/tools/test-pay", map[string]any{"amount": "1.00", "pay_type": "alipay"}).fail(http.StatusUnprocessableEntity, 0)
	var n int
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT count(*) FROM orders WHERE merchant_id = $1`, m.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("关闭收款的商户不应生成测试支付订单：%d %v", n, err)
	}

	// 配置了统一的测试收款商户：钱不进发起商户，不受发起商户的收款开关影响
	payee := e.newMerchant()
	e.conf(map[string]string{sysconf.KeyTestPayMerchantID: strconv.FormatInt(payee.ID, 10)})
	r := c.post("/tools/test-pay", map[string]any{"amount": "1.00", "pay_type": "alipay"}).ok()
	o, err := store.OrderGet(e.ctx, e.a.Pool, r.str("trade_no"))
	if err != nil || o.MerchantID != payee.ID || o.BizType != model.BizTest {
		t.Fatalf("测试支付应计入统一的测试收款商户：%+v %v", o, err)
	}

	// 恢复收款后自己收款的测试支付可用
	e.conf(map[string]string{sysconf.KeyTestPayMerchantID: "0"})
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"pay_status": model.StatusOn}); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateMerchant(e.ctx, m.ID)
	c.post("/tools/test-pay", map[string]any{"amount": "1.00", "pay_type": "alipay"}).ok()
}
