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

// 回归（安全审查 M-4）：上游通知入口只对验签失败（含订单不存在）的请求按来源计数——同一来源（上游通道的出口 IP）
// 大量的真实回调不会被挡；修复前按 IP 计全部请求，超过每分钟上限后真实回调也收到 429。
func TestUpstreamNotifyOnlyFailuresCounted(t *testing.T) {
	e := newEnv(t)
	e.noOrderLimit()
	e.setConf(sysconf.KeyNotifyLimitIPPerMinute, "2")
	var nos []string
	for i := 0; i < 6; i++ {
		r := e.post("/mapi.php", e.v1Sign(e.orderParams("1.00")))
		nos = append(nos, r.str("trade_no"))
	}
	// 6 次真实回调（含重复通知）都应成功：远超每分钟 2 次的上限
	for _, no := range nos {
		if up := e.upstream(no, 100); up.Status != http.StatusOK || up.Body != "success" {
			t.Fatalf("真实回调不应被限流：%d %q", up.Status, up.Body)
		}
	}
	if up := e.upstream(nos[0], 100); up.Body != "success" {
		t.Fatalf("重复的真实回调：%d %q", up.Status, up.Body)
	}
	// 伪造请求计数：2 次之后该来源被拒绝
	bad := mock.SignNotify("wrong-secret", nos[1], 100, "X", "x")
	for i := 0; i < 2; i++ {
		if up := e.postValues("/pay/notify/"+nos[1], bad); up.Status != http.StatusOK || up.Body != "fail" {
			t.Fatalf("第 %d 次伪造通知：%d %q", i+1, up.Status, up.Body)
		}
	}
	if up := e.postValues("/pay/notify/"+nos[1], bad); up.Status != http.StatusTooManyRequests || up.Header.Get("Retry-After") == "" {
		t.Fatalf("验签失败超限应返回 429：%d", up.Status)
	}
}

// 回归（安全审查 M-4）：商户接口验签前按来源的总量限速默认关闭（合法请求不计入来源维度），
// 只对验签失败的请求按来源计数；验签通过后按商户限速。
func TestAPIFailGuard(t *testing.T) {
	e := newEnv(t)
	e.noOrderLimit()
	if e.a.Conf.GetInt(e.ctx, sysconf.KeyAPILimitIPPerMinute) != 0 {
		t.Fatal("验签前按来源的总量限速应默认关闭")
	}
	e.setConf(sysconf.KeyAPIFailLimitIPPerMinute, "3")
	// 合法请求不计数
	for i := 0; i < 8; i++ {
		wantCode(t, e.v2("/api/merchant/info", nil), 0, "")
	}
	// 签名错误计数：第 4 次起该来源被拒绝（429，不再验签）
	bad := e.v1Sign(e.orderParams("1.00"))
	bad["sign"] = "00000000000000000000000000000000"
	for i := 0; i < 3; i++ {
		wantCode(t, e.post("/mapi.php", bad), -3, "签名")
	}
	r := e.post("/mapi.php", e.v1Sign(e.orderParams("1.00")))
	if r.Status != http.StatusTooManyRequests {
		t.Fatalf("验签失败超限后应返回 429：%d %s", r.Status, r.Body)
	}
}
