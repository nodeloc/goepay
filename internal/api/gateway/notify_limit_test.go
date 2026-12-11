package gateway_test

import (
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// 回归（安全审查 L6）：上游通知入口按 IP 限速，超限 429；订单不存在不写风控事件；
// 同一订单的验签失败短时间内只记一条风控事件。
func TestUpstreamNotifyRateLimitAndRiskNoise(t *testing.T) {
	e := newEnv(t)
	e.noOrderLimit()
	e.setConf(sysconf.KeyNotifyLimitIPPerMinute, "5")
	r := e.post("/mapi.php", e.v1Sign(e.orderParams("100.00")))
	tradeNo := r.str("trade_no")

	bad := mock.SignNotify("wrong-secret", tradeNo, 10000, "X", "x")
	for i := 0; i < 3; i++ {
		if up := e.postValues("/pay/notify/"+tradeNo, bad); up.Status != http.StatusOK || up.Body != "fail" {
			t.Fatalf("第 %d 次伪造通知：%d %q", i+1, up.Status, up.Body)
		}
	}
	if n := e.count(`SELECT count(*) FROM risk_events WHERE merchant_id = $1 AND kind = $2`, e.m.ID, model.RiskNotifyFail); n != 1 {
		t.Fatalf("同一订单的验签失败短时间内只记一条风控事件，得到 %d", n)
	}
	before := e.count(`SELECT count(*) FROM risk_events`)
	if up := e.postValues("/pay/notify/20990101000000000000", bad); up.Status != http.StatusNotFound {
		t.Fatalf("订单不存在：%d", up.Status)
	}
	if after := e.count(`SELECT count(*) FROM risk_events`); after != before {
		t.Fatal("订单不存在时不应写风控事件")
	}
	if e.a.Trade.NotifyNotFoundCount() < 1 {
		t.Fatal("订单不存在的通知应计数")
	}
	// 第 5 次仍放行，第 6 次超限
	if up := e.postValues("/pay/notify/"+tradeNo, bad); up.Status != http.StatusOK {
		t.Fatalf("第 5 次应放行：%d", up.Status)
	}
	up := e.postValues("/pay/notify/"+tradeNo, bad)
	if up.Status != http.StatusTooManyRequests || up.Body != "fail" {
		t.Fatalf("超限应返回 429：%d %q", up.Status, up.Body)
	}
	// 关闭限速后恢复
	e.setConf(sysconf.KeyNotifyLimitIPPerMinute, "0")
	if up := e.upstream(tradeNo, 10000); up.Body != "success" {
		t.Fatalf("合法通知：%d %q", up.Status, up.Body)
	}
}
