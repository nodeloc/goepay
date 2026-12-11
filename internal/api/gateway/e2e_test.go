package gateway_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/testutil"
)

// V1 全流程：下单 → 上游通知 → 入账 → 商户收到回调（商户侧 MD5 验签）→ 查询 → 部分退款 → 退到全额 → 再查询。
func TestV1EndToEnd(t *testing.T) {
	e := newEnv(t)
	pid := pidOf(e.m)

	// 1. API 下单
	p := e.orderParams("10.00")
	p["param"] = "uid=42"
	r := e.post("/mapi.php", e.v1Sign(p))
	wantCode(t, r, 1, "")
	tradeNo := r.str("trade_no")
	if tradeNo == "" || r.str("qrcode") != "http://pay.test.example/pay/mock/"+tradeNo {
		t.Fatalf("电脑端应返回二维码内容：%s", r.Body)
	}
	if _, has := r.JSON["payurl"]; has {
		t.Fatalf("payurl / qrcode / urlscheme 只返回其一：%s", r.Body)
	}
	if e.order(tradeNo).SignVersion != model.SignV1 {
		t.Fatal("MD5 下单的订单回调应使用 V1 签名")
	}

	// 未支付时查询
	q := e.api(http.MethodGet, "order", map[string]string{"out_trade_no": p["out_trade_no"]})
	wantCode(t, q, 1, "succ")
	wantField(t, q, "status", "0")
	if q.JSON["endtime"] != nil || q.JSON["api_trade_no"] != nil {
		t.Fatalf("未支付订单的 endtime / api_trade_no 应为 null：%s", q.Body)
	}

	// 2. 上游通知 → 3. 入账
	up := e.upstream(tradeNo, 1000)
	if up.Status != 200 || up.Body != "success" {
		t.Fatalf("上游通知应答应为 success：%d %q", up.Status, up.Body)
	}
	if bal := e.balance(e.m.ID); bal != 990 {
		t.Fatalf("费率 99%% 的 10.00 元订单应入账 9.90，得到 %s", bal)
	}

	// 4. 商户收到回调并验签
	if n := e.deliver(); n != 1 {
		t.Fatalf("应投递 1 个回调，得到 %d", n)
	}
	cbs := e.ms.Callbacks()
	if len(cbs) != 1 || cbs[0].Method != http.MethodGet {
		t.Fatalf("商户应收到一次 GET 回调：%+v", cbs)
	}
	cb := valuesMap(cbs[0].Query)
	want := map[string]string{
		"pid": pid, "trade_no": tradeNo, "out_trade_no": p["out_trade_no"], "type": "alipay", "name": "测试商品",
		"money": "10.00", "trade_status": "TRADE_SUCCESS", "param": "uid=42", "sign_type": "MD5",
	}
	for k, v := range want {
		if cb[k] != v {
			t.Fatalf("回调字段 %s 期望 %q，得到 %q（%v）", k, v, cb[k], cb)
		}
	}
	if len(cb) != len(want)+1 {
		t.Fatalf("V1 回调不应有多余字段：%v", cb)
	}
	if merchantMD5(cb, testutil.TestAPIKey) != cb["sign"] {
		t.Fatalf("商户侧 MD5 验签失败：%v", cb)
	}

	// 5. 查询（按商户订单号、按平台订单号）
	for _, by := range []map[string]string{{"out_trade_no": p["out_trade_no"]}, {"trade_no": tradeNo}} {
		q = e.api(http.MethodGet, "order", by)
		wantCode(t, q, 1, "succ")
		for k, v := range map[string]string{
			"trade_no": tradeNo, "out_trade_no": p["out_trade_no"], "api_trade_no": "MOCK" + tradeNo, "type": "alipay",
			"pid": pid, "name": "测试商品", "money": "10.00", "param": "uid=42", "buyer": "buyer@example.com", "status": "1",
		} {
			wantField(t, q, k, v)
		}
		if q.str("addtime") == "" || q.str("endtime") == "" {
			t.Fatalf("已支付订单应有 addtime / endtime：%s", q.Body)
		}
	}
	info := e.api(http.MethodGet, "query", nil)
	wantCode(t, info, 1, "")
	for k, v := range map[string]string{"pid": pid, "key": testutil.TestAPIKey, "active": "1", "money": "9.90", "orders": "1", "orders_today": "1", "orders_lastday": "0"} {
		wantField(t, info, k, v)
	}
	list := e.api(http.MethodGet, "orders", nil)
	wantCode(t, list, 1, "")
	if rows := list.list("data"); len(rows) != 1 || rows[0]["trade_no"] != tradeNo || list.str("count") != "1" {
		t.Fatalf("批量查询应返回这一笔订单：%s", list.Body)
	}

	// 6. 部分退款 3.00
	rf := e.api(http.MethodPost, "refund", map[string]string{"out_trade_no": p["out_trade_no"], "money": "3.00"})
	wantCode(t, rf, 0, "退款成功")
	if bal := e.balance(e.m.ID); bal != 690 {
		t.Fatalf("退款 3.00 后余额应为 6.90，得到 %s", bal)
	}
	if o := e.order(tradeNo); o.Refunded != 300 || o.Status != model.OrderRefunded {
		t.Fatalf("部分退款后的订单：%+v", o)
	}

	// 超过可退金额
	over := e.api(http.MethodPost, "refund", map[string]string{"trade_no": tradeNo, "money": "7.01"})
	if over.code() >= 0 {
		t.Fatalf("超额退款应被拒绝：%s", over.Body)
	}

	// 7. 再退 7.00 到全额
	rf = e.api(http.MethodPost, "refund", map[string]string{"trade_no": tradeNo, "money": "7.00"})
	wantCode(t, rf, 0, "退款成功")
	if bal := e.balance(e.m.ID); bal != 0 {
		t.Fatalf("全额退款后余额应为 0（商户只承担实收的 9.90），得到 %s", bal)
	}
	again := e.api(http.MethodPost, "refund", map[string]string{"trade_no": tradeNo, "money": "0.01"})
	if again.code() >= 0 {
		t.Fatalf("已全额退款的订单不能再退：%s", again.Body)
	}

	// 8. 再查询：状态为已退款
	q = e.api(http.MethodGet, "order", map[string]string{"trade_no": tradeNo})
	wantCode(t, q, 1, "succ")
	wantField(t, q, "status", "2")
	if o := e.order(tradeNo); o.Refunded != 1000 {
		t.Fatalf("累计退款应为 10.00：%s", o.Refunded)
	}
	e.verifyLedger(e.m.ID)
	// 退款不会再触发回调
	if n := e.deliver(); n != 0 || e.ms.Count() != 1 {
		t.Fatalf("退款后不应再有回调：%d / %d", n, e.ms.Count())
	}
}

// V2 全流程：下单 → 上游通知 → 入账 → 商户收到回调（商户侧用平台公钥验签）→ 查询 → 部分退款 → 退到全额 → 退款查询。
// 每个成功响应都由 e.v2 用平台公钥验签。
func TestV2EndToEnd(t *testing.T) {
	e := newEnv(t)
	pid := pidOf(e.m)

	// 1. 统一下单
	p := e.orderParams("10.00")
	p["method"] = "web"
	p["param"] = "uid=42"
	r := e.v2("/api/pay/create", p)
	wantCode(t, r, 0, "")
	tradeNo := r.str("trade_no")
	wantField(t, r, "pay_type", "qrcode")
	wantField(t, r, "pay_info", "http://pay.test.example/pay/mock/"+tradeNo)
	if e.order(tradeNo).SignVersion != model.SignV2 {
		t.Fatal("RSA 下单的订单回调应使用 V2 签名")
	}

	// 2. 上游通知 → 3. 入账
	if up := e.upstream(tradeNo, 1000); up.Status != 200 || up.Body != "success" {
		t.Fatalf("上游通知应答应为 success：%d %q", up.Status, up.Body)
	}
	if bal := e.balance(e.m.ID); bal != 990 {
		t.Fatalf("应入账 9.90，得到 %s", bal)
	}

	// 4. 商户收到回调，用平台公钥验签
	if n := e.deliver(); n != 1 {
		t.Fatalf("应投递 1 个回调，得到 %d", n)
	}
	cbs := e.ms.Callbacks()
	if len(cbs) != 1 {
		t.Fatalf("商户应收到一次回调：%d", len(cbs))
	}
	cb := valuesMap(cbs[0].Query)
	for k, v := range map[string]string{
		"pid": pid, "trade_no": tradeNo, "out_trade_no": p["out_trade_no"], "type": "alipay", "name": "测试商品",
		"money": "10.00", "trade_status": "TRADE_SUCCESS", "param": "uid=42", "sign_type": "RSA",
		"api_trade_no": "MOCK" + tradeNo, "buyer": "buyer@example.com",
	} {
		if cb[k] != v {
			t.Fatalf("回调字段 %s 期望 %q，得到 %q（%v）", k, v, cb[k], cb)
		}
	}
	if cb["timestamp"] == "" || !merchantRSAVerify(cb, e.platPub, cb["sign"]) {
		t.Fatalf("商户侧 RSA 验签失败：%v", cb)
	}
	// 篡改任一字段后验签必须失败（确认验签助手不是摆设）
	cb["money"] = "0.01"
	if merchantRSAVerify(cb, e.platPub, cb["sign"]) {
		t.Fatal("篡改金额后验签不应通过")
	}

	// 5. 查询（JSON 请求体）
	body := map[string]any{}
	for k, v := range e.v2Sign(map[string]string{"out_trade_no": p["out_trade_no"]}) {
		body[k] = v
	}
	q := e.postJSON("/api/pay/query", body)
	wantCode(t, q, 0, "")
	e.verifyResp(q)
	for k, v := range map[string]string{
		"trade_no": tradeNo, "out_trade_no": p["out_trade_no"], "api_trade_no": "MOCK" + tradeNo, "type": "alipay",
		"status": "1", "pid": pid, "name": "测试商品", "money": "10.00", "param": "uid=42", "buyer": "buyer@example.com", "clientip": "192.0.2.10",
	} {
		wantField(t, q, k, v)
	}
	if _, has := q.JSON["refundmoney"]; has {
		t.Fatalf("未退款时不返回 refundmoney：%s", q.Body)
	}

	// 6. 部分退款 3.00（同一商户退款单号重试是幂等的）
	var refundNo string
	for i := 0; i < 2; i++ {
		rf := e.v2("/api/pay/refund", map[string]string{"trade_no": tradeNo, "money": "3.00", "out_refund_no": "RF-A-" + tradeNo})
		wantCode(t, rf, 0, "退款成功")
		for k, v := range map[string]string{"out_refund_no": "RF-A-" + tradeNo, "trade_no": tradeNo, "money": "3.00", "reducemoney": "3.00"} {
			wantField(t, rf, k, v)
		}
		if i == 1 && rf.str("refund_no") != refundNo {
			t.Fatalf("同一商户退款单号应返回同一笔退款：%s != %s", rf.str("refund_no"), refundNo)
		}
		refundNo = rf.str("refund_no")
	}
	if bal := e.balance(e.m.ID); bal != 690 {
		t.Fatalf("重复提交同一退款只应扣一次，余额应为 6.90，得到 %s", bal)
	}
	// 同一退款单号换金额：拒绝
	if bad := e.v2("/api/pay/refund", map[string]string{"trade_no": tradeNo, "money": "1.00", "out_refund_no": "RF-A-" + tradeNo}); bad.code() >= 0 {
		t.Fatalf("同一退款单号不同金额应被拒绝：%s", bad.Body)
	}
	q = e.v2("/api/pay/query", map[string]string{"trade_no": tradeNo})
	wantField(t, q, "status", "2")
	wantField(t, q, "refundmoney", "3.00")

	// 超额
	if over := e.v2("/api/pay/refund", map[string]string{"trade_no": tradeNo, "money": "7.01", "out_refund_no": "RF-X-" + tradeNo}); over.code() >= 0 {
		t.Fatalf("超额退款应被拒绝：%s", over.Body)
	}

	// 7. 再退 7.00 到全额
	rf := e.v2("/api/pay/refund", map[string]string{"out_trade_no": p["out_trade_no"], "money": "7.00", "out_refund_no": "RF-B-" + tradeNo})
	wantCode(t, rf, 0, "退款成功")
	wantField(t, rf, "reducemoney", "6.90")
	if bal := e.balance(e.m.ID); bal != 0 {
		t.Fatalf("全额退款后余额应为 0，得到 %s", bal)
	}

	// 8. 退款查询（按商户退款单号、按平台退款单号）
	for _, by := range []map[string]string{{"out_refund_no": "RF-A-" + tradeNo}, {"refund_no": refundNo}} {
		rq := e.v2("/api/pay/refundquery", by)
		wantCode(t, rq, 0, "退款成功")
		for k, v := range map[string]string{
			"refund_no": refundNo, "out_refund_no": "RF-A-" + tradeNo, "trade_no": tradeNo, "out_trade_no": p["out_trade_no"],
			"money": "3.00", "reducemoney": "3.00", "status": "1",
		} {
			wantField(t, rq, k, v)
		}
	}
	rq := e.v2("/api/pay/refundquery", map[string]string{"out_refund_no": "RF-B-" + tradeNo})
	wantField(t, rq, "money", "7.00")
	wantField(t, rq, "status", "1")
	wantCode(t, e.v2("/api/pay/refundquery", map[string]string{"out_refund_no": "nope"}), -1, "退款记录不存在")

	q = e.v2("/api/pay/query", map[string]string{"trade_no": tradeNo})
	wantField(t, q, "status", "2")
	if _, has := q.JSON["refundmoney"]; has {
		t.Fatalf("全额退款后不返回 refundmoney（仅部分退款返回）：%s", q.Body)
	}
	if o := e.order(tradeNo); o.Refunded != 1000 || o.Status != model.OrderRefunded {
		t.Fatalf("全额退款后的订单：%+v", o)
	}
	e.verifyLedger(e.m.ID)
	if n := e.deliver(); n != 0 || e.ms.Count() != 1 {
		t.Fatalf("退款后不应再有回调：%d / %d", n, e.ms.Count())
	}
}

// 重复的上游通知只入账一次；并发 50 个相同通知也只入账一次。
func TestUpstreamNotifyIdempotent(t *testing.T) {
	e := newEnv(t)
	r := e.post("/mapi.php", e.v1Sign(e.orderParams("25.00")))
	wantCode(t, r, 1, "")
	tradeNo := r.str("trade_no")

	for i := 0; i < 3; i++ {
		if up := e.upstream(tradeNo, 2500); up.Body != "success" {
			t.Fatalf("第 %d 次通知应答：%q", i+1, up.Body)
		}
	}
	// 结尾带 / 的地址、GET 方式的通知同样受理
	form := mock.SignNotify(mockSecret, tradeNo, 2500, "MOCK"+tradeNo, "buyer@example.com")
	if up := e.postValues("/pay/notify/"+tradeNo+"/", form); up.Status != 200 || up.Body != "success" {
		t.Fatalf("结尾带 / 的通知地址应可用：%d %q", up.Status, up.Body)
	}
	if up := e.get("/pay/notify/"+tradeNo+"?"+form.Encode(), nil); up.Status != 200 || up.Body != "success" {
		t.Fatalf("GET 方式的通知应可用：%d %q", up.Status, up.Body)
	}

	var wg sync.WaitGroup
	fails := make(chan string, 50)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if up := e.upstream(tradeNo, 2500); up.Body != "success" {
				fails <- up.Body
			}
		}()
	}
	wg.Wait()
	close(fails)
	for f := range fails {
		t.Fatalf("并发通知的应答应为 success：%q", f)
	}

	if bal := e.balance(e.m.ID); bal != 2475 {
		t.Fatalf("55 次通知只应入账一次（24.75），得到 %s", bal)
	}
	if n := e.count(`SELECT count(*) FROM balance_records WHERE merchant_id = $1`, e.m.ID); n != 1 {
		t.Fatalf("应只有 1 条资金流水，得到 %d", n)
	}
	if n := e.count(`SELECT count(*) FROM notify_tasks WHERE trade_no = $1`, tradeNo); n != 1 {
		t.Fatalf("应只有 1 个回调任务，得到 %d", n)
	}
	e.verifyLedger(e.m.ID)
	if n := e.deliver(); n != 1 || e.ms.Count() != 1 {
		t.Fatalf("商户只应收到一次回调：%d / %d", n, e.ms.Count())
	}
}

// 伪造 / 篡改的上游通知一律拒绝，不入账。
func TestUpstreamNotifyRejected(t *testing.T) {
	e := newEnv(t)
	r := e.post("/mapi.php", e.v1Sign(e.orderParams("100.00")))
	wantCode(t, r, 1, "")
	tradeNo := r.str("trade_no")
	unpaid := func(what string) {
		t.Helper()
		if o := e.order(tradeNo); o.Status != model.OrderUnpaid || e.balance(e.m.ID) != 0 {
			t.Fatalf("%s：订单不应被置为已支付（status=%d，余额 %s）", what, o.Status, e.balance(e.m.ID))
		}
	}

	// 1) 金额被改小且用通道密钥重新签了名（如通道侧少收）：验签通过但金额核对不过
	if up := e.upstream(tradeNo, 1); up.Body == "success" {
		t.Fatalf("金额不符的通知不应应答 success：%q", up.Body)
	}
	unpaid("金额不符")

	// 2) 改了金额但没有密钥重签
	form := mock.SignNotify(mockSecret, tradeNo, 1, "MOCK"+tradeNo, "buyer@example.com")
	form.Set("amount", "100.00")
	if up := e.postValues("/pay/notify/"+tradeNo, form); up.Body != "fail" {
		t.Fatalf("签名不符的通知应答应为 fail：%q", up.Body)
	}
	unpaid("签名不符")
	if n := e.count(`SELECT count(*) FROM risk_events WHERE merchant_id = $1 AND kind = $2`, e.m.ID, model.RiskNotifyFail); n != 1 {
		t.Fatalf("验签失败应记一条风控事件，得到 %d", n)
	}

	// 3) 用错误的密钥签名
	if up := e.postValues("/pay/notify/"+tradeNo, mock.SignNotify("wrong-secret", tradeNo, 10000, "X", "x")); up.Body != "fail" {
		t.Fatalf("错误密钥的通知应答应为 fail：%q", up.Body)
	}
	// 4) 没有任何参数
	if up := e.postValues("/pay/notify/"+tradeNo, nil); up.Body != "fail" {
		t.Fatalf("空通知应答应为 fail：%q", up.Body)
	}
	// 5) 拿另一笔订单的合法通知打到这笔订单的地址
	r2 := e.post("/mapi.php", e.v1Sign(e.orderParams("100.00")))
	other := r2.str("trade_no")
	if up := e.postValues("/pay/notify/"+tradeNo, mock.SignNotify(mockSecret, other, 10000, "MOCK"+other, "b")); up.Body == "success" {
		t.Fatalf("其它订单的通知不应被受理：%q", up.Body)
	}
	unpaid("订单号不符")
	if o := e.order(other); o.Status != model.OrderUnpaid {
		t.Fatal("另一笔订单也不应被置为已支付")
	}
	// 6) 订单不存在
	if up := e.postValues("/pay/notify/20990101000000000000", mock.SignNotify(mockSecret, "20990101000000000000", 100, "X", "x")); up.Status != 404 || up.Body == "success" {
		t.Fatalf("不存在的订单：%d %q", up.Status, up.Body)
	}
	// 7) 请求体超过 1MB
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/pay/notify/"+tradeNo, strings.NewReader(strings.Repeat("a", 1<<20+10)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if up := e.do(req); up.Status != http.StatusRequestEntityTooLarge {
		t.Fatalf("超大请求体应被拒绝：%d", up.Status)
	}
	unpaid("超大请求体")

	// 最后发一份真的：正常入账
	if up := e.upstream(tradeNo, 10000); up.Body != "success" {
		t.Fatalf("合法通知：%q", up.Body)
	}
	if bal := e.balance(e.m.ID); bal != 9900 {
		t.Fatalf("合法通知后应入账 99.00，得到 %s", bal)
	}
}
