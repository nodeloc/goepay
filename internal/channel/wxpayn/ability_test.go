package wxpayn

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// errBody 生成微信的标准错误体。
func errBody(code, msg string) string { return `{"code":"` + code + `","message":"` + msg + `"}` }

// assertUnknown 断言结果未知：没有结果，错误不是业务错误。
func assertUnknown(t *testing.T, res any, err error) {
	t.Helper()
	var ce *channel.Error
	if err == nil || errors.As(err, &ce) {
		t.Fatalf("结果未知时应返回非业务错误, got res=%+v err=%v", res, err)
	}
}

// ---------------------------------------------------------------- 查单 / 关单

func TestQuery(t *testing.T) {
	tx := func(kv ...any) map[string]any {
		m := paidTransaction()
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	cases := []struct {
		name     string
		status   int
		body     any
		wantPaid bool
		wantErr  bool
	}{
		{"已支付", 200, paidTransaction(), true, false},
		{"未支付", 200, map[string]any{"mchid": testMchID, "out_trade_no": "2026121110000000001", "trade_state": "NOTPAY"}, false, false},
		{"已关闭", 200, tx("trade_state", "CLOSED"), false, false},
		{"订单不存在", 404, errBody("ORDER_NOT_EXIST", "订单不存在"), false, false},
		{"返回了别的订单", 200, tx("out_trade_no", "OTHER"), false, true},
		{"返回了别的商户号", 200, tx("mchid", "1900000002"), false, true},
		{"参数错误", 400, errBody("PARAM_ERROR", "参数错误"), false, true},
		{"系统错误", 500, errBody("SYSTEM_ERROR", "系统错误"), false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("GET /v3/pay/transactions/out-trade-no/2026121110000000001", func(c wxCall) (int, any) { return tc.status, tc.body })
			p := newPlugin(s.srv.Client())
			paid, err := p.Query(context.Background(), pubKeyChannel(t, s.srv.URL), testOrder())
			if (err != nil) != tc.wantErr || (paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v err = %v", paid, err)
			}
			if tc.wantPaid && (paid.APITradeNo != "4200000000202612110000000001" || paid.Amount != 1230 || paid.Buyer != "oTestOpenid0000000000000001") {
				t.Errorf("paid = %+v", paid)
			}
			if got := s.last().Query.Get("mchid"); got != testMchID {
				t.Errorf("mchid = %q", got)
			}
		})
	}
	p := newPlugin(http.DefaultClient)
	if _, err := p.Query(context.Background(), certChannel(t, ""), nil); err == nil {
		t.Error("订单为空应失败")
	}
}

func TestClose(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    any
		wantErr bool
	}{
		{"成功（204 无内容）", 204, nil, false},
		{"已关闭", 400, errBody("ORDER_CLOSED", "订单已关闭"), false},
		{"不存在", 404, errBody("ORDER_NOT_EXIST", "订单不存在"), false},
		{"已支付", 400, errBody("ORDERPAID", "订单已支付"), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("POST /v3/pay/transactions/out-trade-no/2026121110000000001/close", func(c wxCall) (int, any) { return tc.status, tc.body })
			p := newPlugin(s.srv.Client())
			if err := p.Close(context.Background(), pubKeyChannel(t, s.srv.URL), testOrder()); (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
			if got := s.last().Body["mchid"]; got != testMchID {
				t.Errorf("body = %v", s.last().Body)
			}
		})
	}
}

func TestPathEscaping(t *testing.T) {
	// 单号里的特殊字符必须转义，且签名覆盖的是转义后的路径（服务端按收到的请求行验签）。
	s := newPubKeyServer(t)
	p := newPlugin(s.srv.Client())
	o := testOrder()
	o.TradeNo = "A/B C?x=1"
	if _, err := p.Query(context.Background(), pubKeyChannel(t, s.srv.URL), o); err != nil {
		t.Fatal(err) // 未注册的路径返回 404 → 视为未支付
	}
	if got := s.last().Path; got != "/v3/pay/transactions/out-trade-no/A/B C?x=1" {
		t.Errorf("path = %q", got)
	}
	if got := s.last().Query; len(got) != 1 || got.Get("mchid") != testMchID {
		t.Errorf("query = %v", got)
	}
}

// ---------------------------------------------------------------- 退款

func refundReq(ch *channel.Channel) *channel.RefundRequest {
	o := testOrder()
	o.APITradeNo = "4200000000202612110000000001"
	return &channel.RefundRequest{Channel: ch, Order: o, RefundNo: "R2026121110000000001", Amount: 500, Reason: "测试退款"}
}

func TestRefund(t *testing.T) {
	ok := func(status string) map[string]any {
		return map[string]any{"refund_id": "50000000002026121100000001", "out_refund_no": "R2026121110000000001", "status": status}
	}
	cases := []struct {
		name       string
		status     int
		body       any
		wantStatus channel.RefundStatus
		wantMsg    string
		unknown    bool
	}{
		{name: "受理→处理中", status: 200, body: ok("PROCESSING"), wantStatus: channel.StatusProcessing},
		{name: "直接成功", status: 200, body: ok("SUCCESS"), wantStatus: channel.StatusSuccess},
		{name: "已关闭→失败", status: 200, body: ok("CLOSED"), wantStatus: channel.StatusFailed, wantMsg: "退款已关闭"},
		{name: "异常→异常待人工", status: 200, body: ok("ABNORMAL"), wantStatus: channel.StatusAbnormal, wantMsg: "退款异常"},
		{name: "余额不足→失败", status: 403, body: errBody("NOT_ENOUGH", "余额不足"), wantStatus: channel.StatusFailed, wantMsg: "[NOT_ENOUGH]余额不足"},
		{name: "参数错误→失败", status: 400, body: errBody("PARAM_ERROR", "参数错误"), wantStatus: channel.StatusFailed, wantMsg: "[PARAM_ERROR]参数错误"},
		{name: "系统错误→未知", status: 500, body: errBody("SYSTEM_ERROR", "系统超时"), unknown: true},
		{name: "被限频→未知", status: 429, body: errBody("FREQUENCY_LIMITED", "频率超限"), unknown: true},
		{name: "网关 502→未知", status: 502, body: "<html>bad gateway</html>", unknown: true},
		{name: "未知状态→未知", status: 200, body: ok("WHAT"), unknown: true},
		{name: "应答不是 JSON→未知", status: 200, body: "not json", unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("POST /v3/refund/domestic/refunds", func(c wxCall) (int, any) { return tc.status, tc.body })
			p := newPlugin(s.srv.Client())
			res, err := p.Refund(context.Background(), refundReq(pubKeyChannel(t, s.srv.URL)))
			if tc.unknown {
				assertUnknown(t, res, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.wantStatus || !strings.Contains(res.Msg, tc.wantMsg) {
				t.Fatalf("res = %+v", res)
			}
			// 幂等参数：out_refund_no 等于平台退款单号；金额为分。
			b := s.last().Body
			amount, _ := b["amount"].(map[string]any)
			if b["out_refund_no"] != "R2026121110000000001" || b["transaction_id"] != "4200000000202612110000000001" || b["reason"] != "测试退款" ||
				amount["refund"] != float64(500) || amount["total"] != float64(1230) || amount["currency"] != "CNY" {
				t.Errorf("body = %v", b)
			}
			if _, ok := b["out_trade_no"]; ok {
				t.Error("有微信订单号时不应再发送 out_trade_no")
			}
		})
	}
}

func TestRefundValidationAndIdempotency(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/refund/domestic/refunds", func(c wxCall) (int, any) {
		return 200, map[string]any{"refund_id": "r1", "status": "PROCESSING"}
	})
	p := newPlugin(s.srv.Client())
	var ce *channel.Error
	for name, mutate := range map[string]func(r *channel.RefundRequest){
		"金额为 0":  func(r *channel.RefundRequest) { r.Amount = 0 },
		"超过订单金额": func(r *channel.RefundRequest) { r.Amount = 2000 },
		"缺退款单号":  func(r *channel.RefundRequest) { r.RefundNo = "" },
		"缺订单":    func(r *channel.RefundRequest) { r.Order = nil },
		"私钥缺失":   func(r *channel.RefundRequest) { r.Channel.Config["mch_private_key"] = "" },
	} {
		req := refundReq(pubKeyChannel(t, s.srv.URL))
		mutate(req)
		if _, err := p.Refund(context.Background(), req); !errors.As(err, &ce) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if s.paths() != "" {
		t.Fatalf("参数问题不应请求上游, got %s", s.paths())
	}
	// 没有微信订单号时退回使用商户订单号；重复请求的幂等参数完全一致。
	req := refundReq(pubKeyChannel(t, s.srv.URL))
	req.Order.APITradeNo, req.Reason = "", ""
	for i := 0; i < 2; i++ {
		if _, err := p.Refund(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	a, b := s.calls[0].Body, s.calls[1].Body
	if a["out_trade_no"] != "2026121110000000001" || a["out_refund_no"] != b["out_refund_no"] || a["out_trade_no"] != b["out_trade_no"] {
		t.Errorf("两次请求 = %v / %v", a, b)
	}
	if _, ok := a["reason"]; ok {
		t.Error("原因为空时不应发送 reason")
	}
}

func TestRefundQuery(t *testing.T) {
	ok := func(status string) map[string]any {
		return map[string]any{"refund_id": "id1", "out_refund_no": "R2026121110000000001", "status": status}
	}
	cases := []struct {
		name    string
		status  int
		body    any
		want    channel.RefundStatus
		wantErr bool
	}{
		{"成功", 200, ok("SUCCESS"), channel.StatusSuccess, false},
		{"处理中", 200, ok("PROCESSING"), channel.StatusProcessing, false},
		{"已关闭", 200, ok("CLOSED"), channel.StatusFailed, false},
		{"异常→异常待人工", 200, ok("ABNORMAL"), channel.StatusAbnormal, false},
		{"退款单不存在", 404, errBody("RESOURCE_NOT_EXISTS", "退款单不存在"), channel.StatusFailed, false},
		{"未知状态", 200, ok("WHAT"), 0, true},
		{"返回了别的退款单", 200, map[string]any{"refund_id": "id9", "out_refund_no": "R-other", "status": "SUCCESS"}, 0, true},
		{"参数错误不能当失败", 400, errBody("PARAM_ERROR", "参数错误"), 0, true},
		{"系统错误", 500, errBody("SYSTEM_ERROR", "系统错误"), 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("GET /v3/refund/domestic/refunds/R2026121110000000001", func(c wxCall) (int, any) { return tc.status, tc.body })
			p := newPlugin(s.srv.Client())
			res, err := p.RefundQuery(context.Background(), refundReq(pubKeyChannel(t, s.srv.URL)))
			if tc.wantErr {
				assertUnknown(t, res, err)
				return
			}
			if err != nil || res.Status != tc.want {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			if res.NotFound != (tc.status == 404) {
				t.Errorf("NotFound = %v", res.NotFound)
			}
			if tc.status == 200 && res.APIRefundNo != "id1" {
				t.Errorf("APIRefundNo = %s", res.APIRefundNo)
			}
		})
	}
}

// ---------------------------------------------------------------- 商家转账

func transferReq(ch *channel.Channel) *channel.TransferRequest {
	return &channel.TransferRequest{Channel: ch, BizNo: "T2026121110000000001", Type: "wxpay", Account: "oUser1", Name: "张三", Amount: 10000, Remark: "结算打款"}
}

const transferPath = "POST /v3/fund-app/mch-transfer/transfer-bills"

func TestTransfer(t *testing.T) {
	bill := func(state string, kv ...string) map[string]any {
		m := map[string]any{"out_bill_no": "T2026121110000000001", "transfer_bill_no": "1330000071100999991182020050700019480001",
			"create_time": "2026-12-11T10:00:07+08:00", "state": state}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	cases := []struct {
		name       string
		mutate     func(r *channel.TransferRequest)
		status     int
		body       any
		wantStatus channel.RefundStatus
		wantMsg    string
		wantPkg    string
		unknown    bool
		wantBizErr string
	}{
		{name: "等待用户确认→处理中并带回 package", status: 200, body: bill("WAIT_USER_CONFIRM", "package_info", "affffddafdfafddffda=="),
			wantStatus: channel.StatusProcessing, wantMsg: "确认收款", wantPkg: "affffddafdfafddffda=="},
		{name: "已受理→处理中", status: 200, body: bill("ACCEPTED"), wantStatus: channel.StatusProcessing},
		{name: "转账中→处理中", status: 200, body: bill("TRANSFERING"), wantStatus: channel.StatusProcessing},
		{name: "直接成功", status: 200, body: bill("SUCCESS"), wantStatus: channel.StatusSuccess},
		{name: "失败带原因", status: 200, body: bill("FAIL", "fail_reason", "REAL_NAME_CHECK_FAIL"), wantStatus: channel.StatusFailed, wantMsg: "[REAL_NAME_CHECK_FAIL]收款用户未实名"},
		{name: "失败未知原因码", status: 200, body: bill("FAIL", "fail_reason", "SOMETHING_NEW"), wantStatus: channel.StatusFailed, wantMsg: "[SOMETHING_NEW]转账失败"},
		{name: "已撤销→失败", status: 200, body: bill("CANCELLED"), wantStatus: channel.StatusFailed, wantMsg: "已撤销"},
		{name: "余额不足→失败", status: 403, body: errBody("NOT_ENOUGH", "商户运营账户资金不足"), wantStatus: channel.StatusFailed, wantMsg: "[NOT_ENOUGH]"},
		{name: "系统错误→未知", status: 500, body: errBody("SYSTEM_ERROR", "系统错误"), unknown: true},
		{name: "被限频→未知", status: 429, body: errBody("FREQUENCY_LIMITED", "频率超限"), unknown: true},
		{name: "未知状态→未知", status: 200, body: bill("WHAT"), unknown: true},
		{name: "不支持银行卡", mutate: func(r *channel.TransferRequest) { r.Type = "bank" }, wantBizErr: "零钱"},
		{name: "金额为 0", mutate: func(r *channel.TransferRequest) { r.Amount = 0 }, wantBizErr: "金额"},
		{name: "缺收款账号", mutate: func(r *channel.TransferRequest) { r.Account = "" }, wantBizErr: "不完整"},
		{name: "大额必须有姓名", mutate: func(r *channel.TransferRequest) { r.Amount, r.Name = 200000, "" }, wantBizErr: "2000 元"},
		{name: "未配置场景", mutate: func(r *channel.TransferRequest) { r.Channel.Config["transfer_scene_id"] = "" }, wantBizErr: "场景ID"},
		{name: "未配置报备信息", mutate: func(r *channel.TransferRequest) { r.Channel.Config["transfer_scene_report"] = " \n" }, wantBizErr: "报备信息"},
		{name: "报备信息格式错误", mutate: func(r *channel.TransferRequest) { r.Channel.Config["transfer_scene_report"] = "岗位类型" }, wantBizErr: "格式不正确"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on(transferPath, func(c wxCall) (int, any) { return tc.status, tc.body })
			p := newPlugin(s.srv.Client())
			req := transferReq(pubKeyChannel(t, s.srv.URL))
			if tc.mutate != nil {
				tc.mutate(req)
			}
			res, err := p.Transfer(context.Background(), req)
			var ce *channel.Error
			switch {
			case tc.wantBizErr != "":
				if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.wantBizErr) || s.paths() != "" {
					t.Fatalf("err = %v paths = %s", err, s.paths())
				}
				return
			case tc.unknown:
				assertUnknown(t, res, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.wantStatus || !strings.Contains(res.Msg, tc.wantMsg) || res.Package != tc.wantPkg {
				t.Fatalf("res = %+v", res)
			}
		})
	}
}

func TestTransferFields(t *testing.T) {
	s := newPubKeyServer(t)
	s.on(transferPath, func(c wxCall) (int, any) {
		return 200, map[string]any{"transfer_bill_no": "b1", "state": "WAIT_USER_CONFIRM", "package_info": "pkg"}
	})
	p := newPlugin(s.srv.Client())
	req := transferReq(pubKeyChannel(t, s.srv.URL))
	req.Remark = strings.Repeat("备", 40) // 超出 32 个字符
	res, err := p.Transfer(context.Background(), req)
	if err != nil || res.APIOrderNo != "b1" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	c := s.last()
	want := map[string]any{"appid": testAppID, "out_bill_no": "T2026121110000000001", "transfer_scene_id": "1005",
		"openid": "oUser1", "transfer_amount": float64(10000), "transfer_remark": strings.Repeat("备", 32)}
	for k, v := range want {
		if c.Body[k] != v {
			t.Errorf("%s = %v, want %v", k, c.Body[k], v)
		}
	}
	infos, _ := c.Body["transfer_scene_report_infos"].([]any)
	if len(infos) != 2 {
		t.Fatalf("报备信息 = %v", c.Body["transfer_scene_report_infos"])
	}
	first, _ := infos[0].(map[string]any)
	second, _ := infos[1].(map[string]any)
	if first["info_type"] != "岗位类型" || first["info_content"] != "推广员" || second["info_type"] != "报酬说明" || second["info_content"] != "12月推广佣金" {
		t.Errorf("报备信息 = %v", infos)
	}
	// 收款人姓名是密文：只有持有平台私钥的一方能解开；请求头声明加密所用的公钥。
	enc, _ := c.Body["user_name"].(string)
	if enc == "" || strings.Contains(enc, "张三") {
		t.Fatalf("user_name = %q", enc)
	}
	if got := oaepOpen(t, pubModeKey, enc); got != "张三" {
		t.Errorf("解密得到 %q", got)
	}
	if got := c.Header.Get("Wechatpay-Serial"); got != testPubKeyID {
		t.Errorf("Wechatpay-Serial = %q", got)
	}

	// 小额（不足 0.3 元）不允许带姓名；没有姓名时也不带。
	for _, mutate := range []func(r *channel.TransferRequest){
		func(r *channel.TransferRequest) { r.Amount = 29 },
		func(r *channel.TransferRequest) { r.Name = "" },
	} {
		req := transferReq(pubKeyChannel(t, s.srv.URL))
		mutate(req)
		if _, err := p.Transfer(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.last().Body["user_name"]; ok {
			t.Error("此时不应发送 user_name")
		}
	}
	if got := s.last().Body["transfer_remark"]; got != "结算打款" {
		t.Errorf("transfer_remark = %v", got)
	}
}

func TestTransferEncryptsWithPlatformCert(t *testing.T) {
	// 平台证书模式：先下载证书，用其公钥加密姓名，并在请求头带上该证书的序列号。
	s := newWxServer(t)
	s.on(transferPath, func(c wxCall) (int, any) { return 200, map[string]any{"transfer_bill_no": "b1", "state": "ACCEPTED"} })
	p := newPlugin(s.srv.Client())
	if _, err := p.Transfer(context.Background(), transferReq(certChannel(t, s.srv.URL))); err != nil {
		t.Fatal(err)
	}
	if got := s.paths(); got != "GET /v3/certificates,"+transferPath {
		t.Errorf("paths = %s", got)
	}
	c := s.last()
	if got := oaepOpen(t, platKey, c.Body["user_name"].(string)); got != "张三" {
		t.Errorf("解密得到 %q", got)
	}
	if got := c.Header.Get("Wechatpay-Serial"); got != platSerial {
		t.Errorf("Wechatpay-Serial = %q", got)
	}

	// 平台证书下载失败：转账请求尚未发出，必须是明确的业务错误而不是结果未知。
	s2 := newWxServer(t)
	s2.on("GET /v3/certificates", func(c wxCall) (int, any) { return 500, errBody("SYSTEM_ERROR", "系统错误") })
	p2 := newPlugin(s2.srv.Client())
	_, err := p2.Transfer(context.Background(), transferReq(certChannel(t, s2.srv.URL)))
	var ce *channel.Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "平台公钥") || s2.count(transferPath) != 0 {
		t.Fatalf("err = %v paths = %s", err, s2.paths())
	}
}

func TestTransferQuery(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    any
		want    channel.RefundStatus
		wantMsg string
		wantErr bool
	}{
		{"成功", 200, map[string]any{"state": "SUCCESS", "transfer_bill_no": "b1", "update_time": "2026-12-11T10:00:09+08:00"}, channel.StatusSuccess, "", false},
		{"等待确认", 200, map[string]any{"state": "WAIT_USER_CONFIRM", "transfer_bill_no": "b1"}, channel.StatusProcessing, "确认收款", false},
		{"撤销中", 200, map[string]any{"state": "CANCELING", "transfer_bill_no": "b1"}, channel.StatusProcessing, "", false},
		{"超时未确认被撤销", 200, map[string]any{"state": "CANCELLED", "transfer_bill_no": "b1"}, channel.StatusFailed, "已撤销", false},
		{"失败", 200, map[string]any{"state": "FAIL", "fail_reason": "ACCOUNT_FROZEN"}, channel.StatusFailed, "[ACCOUNT_FROZEN]", false},
		{"查无此单→处理中", 404, errBody("NOT_FOUND", "记录不存在"), channel.StatusProcessing, "查无此转账单", false},
		{"系统错误", 500, errBody("SYSTEM_ERROR", "系统错误"), 0, "", true},
		{"参数错误不能当失败", 400, errBody("PARAM_ERROR", "参数错误"), 0, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("GET /v3/fund-app/mch-transfer/transfer-bills/out-bill-no/T2026121110000000001", func(c wxCall) (int, any) { return tc.status, tc.body })
			p := newPlugin(s.srv.Client())
			res, err := p.TransferQuery(context.Background(), transferReq(pubKeyChannel(t, s.srv.URL)))
			if tc.wantErr {
				assertUnknown(t, res, err)
				return
			}
			if err != nil || res.Status != tc.want || !strings.Contains(res.Msg, tc.wantMsg) {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			if tc.name == "成功" && (res.APIOrderNo != "b1" || !res.PaidAt.Equal(time.Date(2026, 12, 11, 2, 0, 9, 0, time.UTC))) {
				t.Errorf("res = %+v", res)
			}
		})
	}
	p := newPlugin(http.DefaultClient)
	if _, err := p.Balance(context.Background(), certChannel(t, "")); !errors.Is(err, channel.ErrNotSupported) {
		t.Errorf("Balance err = %v", err)
	}
}

// ---------------------------------------------------------------- 分账

func TestReceivers(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/profitsharing/receivers/add", func(c wxCall) (int, any) {
		return 200, map[string]any{"type": c.Body["type"], "account": c.Body["account"]}
	})
	s.on("POST /v3/profitsharing/receivers/delete", func(c wxCall) (int, any) {
		if c.Body["account"] == "1900000009" {
			return 400, errBody("INVALID_REQUEST", "分账接收方不存在")
		}
		return 200, map[string]any{"type": c.Body["type"], "account": c.Body["account"]}
	})
	p := newPlugin(s.srv.Client())
	ctx := context.Background()
	ch := pubKeyChannel(t, s.srv.URL)

	// 商户接收方：名称加密、默认关系为 PARTNER。
	err := p.AddReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000002", Name: "示例商户全称"})
	if err != nil {
		t.Fatal(err)
	}
	c := s.last()
	if c.Body["appid"] != testAppID || c.Body["type"] != "MERCHANT_ID" || c.Body["account"] != "1900000002" || c.Body["relation_type"] != "PARTNER" {
		t.Errorf("body = %v", c.Body)
	}
	if got := oaepOpen(t, pubModeKey, c.Body["name"].(string)); got != "示例商户全称" {
		t.Errorf("name 解密得到 %q", got)
	}
	if c.Header.Get("Wechatpay-Serial") != testPubKeyID {
		t.Errorf("Wechatpay-Serial = %q", c.Header.Get("Wechatpay-Serial"))
	}
	// 个人接收方：姓名可选，关系原样大写。
	if err := p.AddReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSPersonalOpenID, Account: "oUser1", Relation: "staff"}); err != nil {
		t.Fatal(err)
	}
	c = s.last()
	if _, ok := c.Body["name"]; ok || c.Body["type"] != "PERSONAL_OPENID" || c.Body["relation_type"] != "STAFF" {
		t.Errorf("body = %v", c.Body)
	}
	// 删除。
	if err := p.DeleteReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000002"}); err != nil {
		t.Fatal(err)
	}
	if c = s.last(); c.key() != "POST /v3/profitsharing/receivers/delete" || c.Body["type"] != "MERCHANT_ID" || c.Body["account"] != "1900000002" {
		t.Errorf("call = %s %v", c.key(), c.Body)
	}
	var ce *channel.Error
	err = p.DeleteReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000009"})
	if !errors.As(err, &ce) || ce.Code != "INVALID_REQUEST" {
		t.Errorf("err = %v", err)
	}
	// 参数问题不请求上游。
	before := len(s.calls)
	for name, r := range map[string]channel.PSReceiver{
		"支付宝类型":  {Type: channel.PSAlipayUserID, Account: "2088000000000001"},
		"账号为空":   {Type: channel.PSMerchant},
		"商户缺少名称": {Type: channel.PSMerchant, Account: "1900000002"},
	} {
		if err := p.AddReceiver(ctx, ch, r); !errors.As(err, &ce) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if err := p.DeleteReceiver(ctx, ch, channel.PSReceiver{Type: "unknown", Account: "x"}); !errors.As(err, &ce) {
		t.Errorf("err = %v", err)
	}
	if len(s.calls) != before {
		t.Error("参数问题不应请求上游")
	}
}

func shareReq(ch *channel.Channel) *channel.ProfitShareRequest {
	o := testOrder()
	o.APITradeNo = "4200000000202612110000000001"
	return &channel.ProfitShareRequest{
		Channel: ch, Order: o, ShareNo: "P2026121110000000001", Finish: true,
		Receivers: []channel.PSShare{
			{Receiver: channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000002", Name: "示例商户全称"}, Amount: 300, Desc: "平台服务费"},
			{Receiver: channel.PSReceiver{Type: channel.PSPersonalOpenID, Account: "oUser1", Name: "张三"}, Amount: 100},
		},
	}
}

// shareBody 生成分账单应答；results 依次是两个接收方的结果。
func shareBody(state string, results ...string) map[string]any {
	accounts := []string{"1900000002", "oUser1"}
	types := []string{"MERCHANT_ID", "PERSONAL_OPENID"}
	amounts := []int{300, 100}
	var receivers []map[string]any
	for i, r := range results {
		result, reason, _ := strings.Cut(r, ":")
		item := map[string]any{"type": types[i], "account": accounts[i], "amount": amounts[i], "result": result}
		if reason != "" {
			item["fail_reason"] = reason
		}
		receivers = append(receivers, item)
	}
	// 解冻给分账方自己的一行，不应计入结果。
	receivers = append(receivers, map[string]any{"type": "MERCHANT_ID", "account": testMchID, "amount": 830, "result": "SUCCESS", "description": "解冻给分账方"})
	return map[string]any{"transaction_id": "4200000000202612110000000001", "out_order_no": "P2026121110000000001",
		"order_id": "30000000002026121100000001", "state": state, "receivers": receivers}
}

func TestProfitShare(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       any
		wantStatus channel.RefundStatus
		wantMsg    string
		wantItems  []channel.RefundStatus
		unknown    bool
	}{
		{name: "受理→处理中", status: 200, body: shareBody("PROCESSING", "PENDING", "PENDING"), wantStatus: channel.StatusProcessing,
			wantItems: []channel.RefundStatus{channel.StatusProcessing, channel.StatusProcessing}},
		{name: "全部成功", status: 200, body: shareBody("FINISHED", "SUCCESS", "SUCCESS"), wantStatus: channel.StatusSuccess,
			wantItems: []channel.RefundStatus{channel.StatusSuccess, channel.StatusSuccess}},
		{name: "部分成功仍算成功并给出明细", status: 200, body: shareBody("FINISHED", "SUCCESS", "CLOSED:RECEIVER_REAL_NAME_NOT_VERIFIED"), wantStatus: channel.StatusSuccess,
			wantMsg: "[RECEIVER_REAL_NAME_NOT_VERIFIED]接收方未实名", wantItems: []channel.RefundStatus{channel.StatusSuccess, channel.StatusFailed}},
		{name: "全部失败", status: 200, body: shareBody("FINISHED", "CLOSED:NO_RELATION", "CLOSED:ACCOUNT_ABNORMAL"), wantStatus: channel.StatusFailed,
			wantMsg: "[NO_RELATION]分账关系已解除", wantItems: []channel.RefundStatus{channel.StatusFailed, channel.StatusFailed}},
		{name: "已完结但仍有待处理", status: 200, body: shareBody("FINISHED", "SUCCESS", "PENDING"), wantStatus: channel.StatusProcessing,
			wantItems: []channel.RefundStatus{channel.StatusSuccess, channel.StatusProcessing}},
		{name: "上游拒绝→失败", status: 400, body: errBody("INVALID_REQUEST", "分账金额超限"), wantStatus: channel.StatusFailed, wantMsg: "[INVALID_REQUEST]分账金额超限"},
		{name: "系统错误→未知", status: 500, body: errBody("SYSTEM_ERROR", "系统错误"), unknown: true},
		{name: "被限频→未知", status: 429, body: errBody("RATELIMIT_EXCEEDED", "频率超限"), unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("POST /v3/profitsharing/orders", func(c wxCall) (int, any) { return tc.status, tc.body })
			p := newPlugin(s.srv.Client())
			res, err := p.ProfitShare(context.Background(), shareReq(pubKeyChannel(t, s.srv.URL)))
			if tc.unknown {
				assertUnknown(t, res, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.wantStatus || !strings.Contains(res.Msg, tc.wantMsg) || len(res.Receivers) != len(tc.wantItems) {
				t.Fatalf("res = %+v", res)
			}
			for i, st := range tc.wantItems {
				if res.Receivers[i].Status != st {
					t.Errorf("接收方 %d 状态 = %d, want %d", i, res.Receivers[i].Status, st)
				}
			}
			if tc.status == 200 && (res.APIShareNo != "30000000002026121100000001" || res.Receivers[0].Account != "1900000002" || res.Receivers[0].Amount != 300) {
				t.Errorf("res = %+v", res)
			}
		})
	}
}

func TestProfitShareFields(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/profitsharing/orders", func(c wxCall) (int, any) { return 200, shareBody("PROCESSING", "PENDING", "PENDING") })
	p := newPlugin(s.srv.Client())
	req := shareReq(pubKeyChannel(t, s.srv.URL))
	if _, err := p.ProfitShare(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	c := s.last()
	// 幂等键：out_order_no 等于平台分账单号；Finish → unfreeze_unsplit。
	if c.Body["appid"] != testAppID || c.Body["transaction_id"] != "4200000000202612110000000001" ||
		c.Body["out_order_no"] != "P2026121110000000001" || c.Body["unfreeze_unsplit"] != true {
		t.Errorf("body = %v", c.Body)
	}
	rs, _ := c.Body["receivers"].([]any)
	if len(rs) != 2 {
		t.Fatalf("receivers = %v", c.Body["receivers"])
	}
	m, _ := rs[0].(map[string]any)
	o, _ := rs[1].(map[string]any)
	if m["type"] != "MERCHANT_ID" || m["account"] != "1900000002" || m["amount"] != float64(300) || m["description"] != "平台服务费" {
		t.Errorf("商户接收方 = %v", m)
	}
	if _, ok := m["name"]; ok {
		t.Error("商户接收方分账时不带名称")
	}
	if o["type"] != "PERSONAL_OPENID" || o["amount"] != float64(100) || o["description"] != "订单分账" {
		t.Errorf("个人接收方 = %v", o)
	}
	if got := oaepOpen(t, pubModeKey, o["name"].(string)); got != "张三" {
		t.Errorf("个人姓名解密得到 %q", got)
	}
	// 不完结：unfreeze_unsplit 为 false，仍显式发送。
	req.Finish = false
	if _, err := p.ProfitShare(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got, ok := s.last().Body["unfreeze_unsplit"]; !ok || got != false {
		t.Errorf("unfreeze_unsplit = %v", got)
	}
	// 参数校验。
	before := len(s.calls)
	var ce *channel.Error
	for name, mutate := range map[string]func(r *channel.ProfitShareRequest){
		"缺分账单号":   func(r *channel.ProfitShareRequest) { r.ShareNo = "" },
		"缺微信订单号":  func(r *channel.ProfitShareRequest) { r.Order.APITradeNo = "" },
		"没有接收方":   func(r *channel.ProfitShareRequest) { r.Receivers = nil },
		"接收方过多":   func(r *channel.ProfitShareRequest) { r.Receivers = make([]channel.PSShare, 51) },
		"金额为 0":   func(r *channel.ProfitShareRequest) { r.Receivers[0].Amount = 0 },
		"接收方类型不对": func(r *channel.ProfitShareRequest) { r.Receivers[0].Receiver.Type = channel.PSAlipayLoginName },
	} {
		r := shareReq(pubKeyChannel(t, s.srv.URL))
		mutate(r)
		if _, err := p.ProfitShare(context.Background(), r); !errors.As(err, &ce) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(s.calls) != before {
		t.Error("参数问题不应请求上游")
	}
}

func TestProfitShareQuery(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    any
		want    channel.RefundStatus
		wantMsg string
		wantErr bool
	}{
		{"成功", 200, shareBody("FINISHED", "SUCCESS", "SUCCESS"), channel.StatusSuccess, "", false},
		{"处理中", 200, shareBody("PROCESSING", "PENDING", "PENDING"), channel.StatusProcessing, "", false},
		{"失败", 200, shareBody("FINISHED", "CLOSED:NO_AUTH", "CLOSED:NO_AUTH"), channel.StatusFailed, "分账权限已解除", false},
		{"查无此单→处理中", 404, errBody("RESOURCE_NOT_EXISTS", "记录不存在"), channel.StatusProcessing, "查无此分账单", false},
		{"系统错误", 500, errBody("SYSTEM_ERROR", "系统错误"), 0, "", true},
		{"参数错误不能当失败", 400, errBody("PARAM_ERROR", "参数错误"), 0, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("GET /v3/profitsharing/orders/P2026121110000000001", func(c wxCall) (int, any) { return tc.status, tc.body })
			p := newPlugin(s.srv.Client())
			req := shareReq(pubKeyChannel(t, s.srv.URL))
			req.Receivers = nil // 查询不需要接收方
			res, err := p.ProfitShareQuery(context.Background(), req)
			if tc.wantErr {
				assertUnknown(t, res, err)
				return
			}
			if err != nil || res.Status != tc.want || !strings.Contains(res.Msg, tc.wantMsg) {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			if got := s.last().Query.Get("transaction_id"); got != "4200000000202612110000000001" {
				t.Errorf("transaction_id = %q", got)
			}
		})
	}
}

func returnReq(ch *channel.Channel) *channel.ProfitShareReturnRequest {
	o := testOrder()
	o.APITradeNo = "4200000000202612110000000001"
	return &channel.ProfitShareReturnRequest{
		Channel: ch, Order: o, ReturnNo: "PR2026121110000000001", ShareNo: "P2026121110000000001",
		Receiver: channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000002"}, Amount: 300, Desc: "订单退款",
	}
}

func TestProfitShareReturn(t *testing.T) {
	ok := func(result string) map[string]any {
		return map[string]any{"return_id": "3008450740201411110007820472", "out_return_no": "PR2026121110000000001", "result": result, "fail_reason": "ACCOUNT_ABNORMAL"}
	}
	cases := []struct {
		name    string
		mutate  func(r *channel.ProfitShareReturnRequest)
		status  int
		body    any
		want    channel.RefundStatus
		unknown bool
		bizErr  string
	}{
		{name: "成功", status: 200, body: ok("SUCCESS"), want: channel.StatusSuccess},
		{name: "处理中", status: 200, body: ok("PROCESSING"), want: channel.StatusProcessing},
		{name: "失败", status: 200, body: ok("FAILED"), want: channel.StatusFailed},
		{name: "上游拒绝→失败", status: 400, body: errBody("INVALID_REQUEST", "回退金额超限"), want: channel.StatusFailed},
		{name: "系统错误→未知", status: 500, body: errBody("SYSTEM_ERROR", "系统错误"), unknown: true},
		{name: "未知状态→未知", status: 200, body: ok("WHAT"), unknown: true},
		{name: "个人接收方不能回退", mutate: func(r *channel.ProfitShareReturnRequest) { r.Receiver.Type = channel.PSPersonalOpenID }, bizErr: "个人"},
		{name: "金额为 0", mutate: func(r *channel.ProfitShareReturnRequest) { r.Amount = 0 }, bizErr: "金额"},
		{name: "缺回退单号", mutate: func(r *channel.ProfitShareReturnRequest) { r.ReturnNo = "" }, bizErr: "不完整"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("POST /v3/profitsharing/return-orders", func(c wxCall) (int, any) { return tc.status, tc.body })
			p := newPlugin(s.srv.Client())
			req := returnReq(pubKeyChannel(t, s.srv.URL))
			if tc.mutate != nil {
				tc.mutate(req)
			}
			res, err := p.ProfitShareReturn(context.Background(), req)
			var ce *channel.Error
			switch {
			case tc.bizErr != "":
				if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.bizErr) || s.paths() != "" {
					t.Fatalf("err = %v paths = %s", err, s.paths())
				}
				return
			case tc.unknown:
				assertUnknown(t, res, err)
				return
			}
			if err != nil || res.Status != tc.want {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			b := s.last().Body
			if b["out_return_no"] != "PR2026121110000000001" || b["out_order_no"] != "P2026121110000000001" ||
				b["return_mchid"] != "1900000002" || b["amount"] != float64(300) || b["description"] != "订单退款" {
				t.Errorf("body = %v", b)
			}
			if tc.status == 200 && res.APIShareNo != "3008450740201411110007820472" {
				t.Errorf("res = %+v", res)
			}
		})
	}
	// 只有上游分账单号时用 order_id 定位。
	s := newPubKeyServer(t)
	s.on("POST /v3/profitsharing/return-orders", func(c wxCall) (int, any) { return 200, ok("SUCCESS") })
	req := returnReq(pubKeyChannel(t, s.srv.URL))
	req.ShareNo, req.APIShareNo, req.Desc = "", "30000000002026121100000001", ""
	if _, err := newPlugin(s.srv.Client()).ProfitShareReturn(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if b := s.last().Body; b["order_id"] != "30000000002026121100000001" || b["out_order_no"] != nil || b["description"] != "分账回退" {
		t.Errorf("body = %v", b)
	}
}

func TestProfitShareFinish(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    any
		wantBiz bool
		unknown bool
	}{
		{"成功", 200, map[string]any{"order_id": "3008450740201411110007820472", "state": "PROCESSING"}, false, false},
		{"上游拒绝", 400, errBody("INVALID_REQUEST", "订单未分账或已解冻"), true, false},
		{"系统错误→未知", 500, errBody("SYSTEM_ERROR", "系统错误"), false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("POST /v3/profitsharing/orders/unfreeze", func(c wxCall) (int, any) { return tc.status, tc.body })
			p := newPlugin(s.srv.Client())
			o := testOrder()
			o.APITradeNo = "4200000000202612110000000001"
			err := p.ProfitShareFinish(context.Background(), pubKeyChannel(t, s.srv.URL), o, "PF2026121110000000001")
			var ce *channel.Error
			switch {
			case tc.unknown:
				assertUnknown(t, nil, err)
			case tc.wantBiz:
				if !errors.As(err, &ce) || ce.Code != "INVALID_REQUEST" {
					t.Fatalf("err = %v", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			b := s.last().Body
			if b["transaction_id"] != "4200000000202612110000000001" || b["out_order_no"] != "PF2026121110000000001" || b["description"] == "" {
				t.Errorf("body = %v", b)
			}
		})
	}
	p := newPlugin(http.DefaultClient)
	var ce *channel.Error
	if err := p.ProfitShareFinish(context.Background(), certChannel(t, ""), testOrder(), "PF1"); !errors.As(err, &ce) {
		t.Errorf("缺微信订单号: err = %v", err)
	}
}

// ---------------------------------------------------------------- 投诉

func complaintJSON(id, state, when string) map[string]any {
	return map[string]any{
		"complaint_id": id, "complaint_time": when, "complaint_detail": "反馈一个重复扣费的问题", "complaint_state": state,
		"payer_phone":          oaepSeal(&mchKey.PublicKey, "13800000001"), // 微信用商户证书公钥加密
		"problem_description":  "不满意商家服务",
		"problem_type":         "REFUND",
		"apply_refund_amount":  500,
		"user_complaint_times": 2,
		"complaint_order_info": []map[string]any{{"transaction_id": "4200000000202612110000000001", "out_trade_no": "2026121110000000001", "amount": 1230}},
		"complaint_media_list": []map[string]any{{"media_type": "USER_COMPLAINT_IMAGE", "media_url": []string{"https://wxpay.example.com/v3/merchant-service/images/abc"}}},
	}
}

func TestListComplaints(t *testing.T) {
	testKeys(t)
	s := newPubKeyServer(t)
	s.on("GET /v3/merchant-service/complaints-v2", func(c wxCall) (int, any) {
		if c.Query.Get("offset") != "0" {
			return 200, map[string]any{"data": []any{}, "total_count": 3}
		}
		return 200, map[string]any{"total_count": 3, "data": []map[string]any{
			complaintJSON("C1", "PENDING", "2026-12-10T09:00:00+08:00"),
			complaintJSON("C2", "PROCESSING", "2026-12-09T09:00:00+08:00"),
			complaintJSON("C3", "PROCESSED", "2026-12-01T00:00:00+08:00"), // 早于 since，被精确过滤
			complaintJSON("C1", "PENDING", "2026-12-10T09:00:00+08:00"),   // 重复项
		}}
	})
	p := newPlugin(s.srv.Client())
	since := time.Date(2026, 12, 8, 16, 30, 0, 0, time.UTC) // 北京时间 12-09 00:30
	list, err := p.ListComplaints(context.Background(), pubKeyChannel(t, s.srv.URL), since, fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list = %+v", list)
	}
	c := list[0]
	if c.ThirdID != "C1" || c.TradeNo != "2026121110000000001" || c.Kind != "申请退款" || c.Title != "不满意商家服务" ||
		c.Content != "反馈一个重复扣费的问题" || c.Amount != 1230 || c.Status != 0 || c.Phone != "13800000001" ||
		!c.CreatedAt.Equal(time.Date(2026, 12, 10, 1, 0, 0, 0, time.UTC)) {
		t.Errorf("complaint = %+v", c)
	}
	if c.Detail["transaction_id"] != "4200000000202612110000000001" || c.Detail["user_complaint_times"] != 2 || len(c.Detail["images"].([]string)) != 1 {
		t.Errorf("detail = %v", c.Detail)
	}
	if list[1].ThirdID != "C2" || list[1].Status != 1 {
		t.Errorf("complaint = %+v", list[1])
	}
	q := s.last().Query
	if q.Get("begin_date") != "2026-12-09" || q.Get("end_date") != "2026-12-11" || q.Get("limit") != "50" || q.Get("offset") != "0" || q.Get("complainted_mchid") != testMchID {
		t.Errorf("query = %v", q)
	}
}

func TestListComplaintsPagingAndWindows(t *testing.T) {
	testKeys(t)
	s := newPubKeyServer(t)
	var windows []string
	s.on("GET /v3/merchant-service/complaints-v2", func(c wxCall) (int, any) {
		offset, _ := strconv.Atoi(c.Query.Get("offset"))
		if offset == 0 {
			windows = append(windows, c.Query.Get("begin_date")+"~"+c.Query.Get("end_date"))
		}
		if c.Query.Get("begin_date") != "2026-10-01" {
			return 200, map[string]any{"data": []any{}, "total_count": 0}
		}
		// 第一个窗口共 120 条，分三页返回。
		n := 50
		if offset == 100 {
			n = 20
		}
		data := make([]map[string]any, n)
		for i := range data {
			data[i] = map[string]any{"complaint_id": "C" + strconv.Itoa(offset+i), "complaint_state": "PENDING", "complaint_time": "2026-10-02T10:00:00+08:00"}
		}
		return 200, map[string]any{"data": data, "total_count": 120}
	})
	p := newPlugin(s.srv.Client())
	since := time.Date(2026, 10, 1, 0, 0, 0, 0, chutil.Beijing)
	list, err := p.ListComplaints(context.Background(), pubKeyChannel(t, s.srv.URL), since, fixedNow)
	if err != nil || len(list) != 120 {
		t.Fatalf("len = %d err = %v", len(list), err)
	}
	// 72 天被切成三个不超过 30 天且互不重叠的窗口。
	if want := "2026-10-01~2026-10-30,2026-10-31~2026-11-29,2026-11-30~2026-12-11"; strings.Join(windows, ",") != want {
		t.Errorf("windows = %v", windows)
	}
	if n := s.count("GET /v3/merchant-service/complaints-v2"); n != 5 {
		t.Errorf("请求次数 = %d", n)
	}
	// 手机号缺失或无法解密都不影响列表。
	if list[0].Phone != "" || list[0].TradeNo != "" {
		t.Errorf("complaint = %+v", list[0])
	}
	// 起止时间为零值：默认查询最近 29 天。
	windows = nil
	if _, err := p.ListComplaints(context.Background(), pubKeyChannel(t, s.srv.URL), time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if want := "2026-11-12~2026-12-11"; strings.Join(windows, ",") != want {
		t.Errorf("windows = %v", windows)
	}
	// 起始晚于结束：不请求上游。
	before := len(s.calls)
	if list, err := p.ListComplaints(context.Background(), pubKeyChannel(t, s.srv.URL), fixedNow, fixedNow.Add(-time.Hour)); err != nil || list != nil || len(s.calls) != before {
		t.Errorf("list = %v err = %v", list, err)
	}
	// 上游报错转成业务错误。
	s.on("GET /v3/merchant-service/complaints-v2", func(c wxCall) (int, any) { return 403, errBody("NO_AUTH", "商户无权限") })
	var ce *channel.Error
	if _, err := p.ListComplaints(context.Background(), pubKeyChannel(t, s.srv.URL), time.Time{}, time.Time{}); !errors.As(err, &ce) || ce.Code != "NO_AUTH" {
		t.Errorf("err = %v", err)
	}
}

func TestReplyAndCompleteComplaint(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/merchant-service/complaints-v2/200201820200101080076610000/response", func(c wxCall) (int, any) { return 204, nil })
	s.on("POST /v3/merchant-service/complaints-v2/200201820200101080076610000/complete", func(c wxCall) (int, any) { return 204, nil })
	s.on("POST /v3/merchant-service/complaints-v2/GONE/complete", func(c wxCall) (int, any) {
		return 400, errBody("INVALID_REQUEST", "投诉单状态不允许该操作")
	})
	p := newPlugin(s.srv.Client())
	ctx := context.Background()
	ch := pubKeyChannel(t, s.srv.URL)
	const id = "200201820200101080076610000"

	if err := p.ReplyComplaint(ctx, ch, id, strings.Repeat("复", 210), []string{"media-1", "media-2"}); err != nil {
		t.Fatal(err)
	}
	b := s.last().Body
	images, _ := b["response_images"].([]any)
	if b["complainted_mchid"] != testMchID || b["response_content"] != strings.Repeat("复", 200) || len(images) != 2 || images[0] != "media-1" {
		t.Errorf("body = %v", b)
	}
	if err := p.ReplyComplaint(ctx, ch, id, "已为您办理退款", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.last().Body["response_images"]; ok {
		t.Error("没有图片时不应发送 response_images")
	}
	if err := p.CompleteComplaint(ctx, ch, id); err != nil {
		t.Fatal(err)
	}
	if c := s.last(); !strings.HasSuffix(c.Path, "/complete") || c.Body["complainted_mchid"] != testMchID {
		t.Errorf("call = %s %v", c.key(), c.Body)
	}
	var ce *channel.Error
	if err := p.CompleteComplaint(ctx, ch, "GONE"); !errors.As(err, &ce) || ce.Code != "INVALID_REQUEST" {
		t.Errorf("err = %v", err)
	}
	before := len(s.calls)
	if err := p.ReplyComplaint(ctx, ch, id, "", nil); !errors.As(err, &ce) {
		t.Errorf("内容为空: err = %v", err)
	}
	if err := p.ReplyComplaint(ctx, ch, "", "x", nil); !errors.As(err, &ce) {
		t.Errorf("单号为空: err = %v", err)
	}
	if err := p.CompleteComplaint(ctx, ch, ""); !errors.As(err, &ce) {
		t.Errorf("单号为空: err = %v", err)
	}
	if len(s.calls) != before {
		t.Error("参数问题不应请求上游")
	}
}

// ---------------------------------------------------------------- 网络错误与元信息

func TestTimeoutIsUnknownAndLeaksNothing(t *testing.T) {
	s := newPubKeyServer(t)
	s.delay = 300 * time.Millisecond
	client := s.srv.Client()
	client.Timeout = 50 * time.Millisecond
	p := newPlugin(client)
	ch := pubKeyChannel(t, s.srv.URL)
	check := func(name string, res any, err error) {
		t.Helper()
		var ne *chutil.NetError
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("%s: 应为超时错误, got res=%+v err=%T %v", name, res, err, err)
		}
		var ce *channel.Error
		if errors.As(err, &ce) {
			t.Errorf("%s: 超时不能被当作明确的业务失败", name)
		}
		for _, secret := range []string{testAPIKey, "PRIVATE KEY", "signature", "Authorization", s.srv.URL} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: 错误信息泄露了敏感内容: %q", name, secret)
			}
		}
	}
	r1, err := p.Refund(context.Background(), refundReq(ch))
	check("退款", r1, err)
	r2, err := p.Transfer(context.Background(), transferReq(ch))
	check("转账", r2, err)
	r3, err := p.ProfitShare(context.Background(), shareReq(ch))
	check("分账", r3, err)
	r4, err := p.ProfitShareReturn(context.Background(), returnReq(ch))
	check("分账回退", r4, err)
}

func TestBadGatewayIsUnknown(t *testing.T) {
	s := newPubKeyServer(t)
	s.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway)
	})
	p := newPlugin(s.srv.Client())
	if _, err := p.Query(context.Background(), pubKeyChannel(t, s.srv.URL), testOrder()); !chutil.IsUnknownOutcome(err) {
		t.Fatalf("err = %v", err)
	}
	if _, err := p.TransferQuery(context.Background(), transferReq(pubKeyChannel(t, s.srv.URL))); !chutil.IsUnknownOutcome(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestInfoAndCapabilities(t *testing.T) {
	p := New(channel.Deps{})
	info := p.Info()
	if info.Name != "wxpayn" || !info.NeedWxMP || !info.NeedWxMini || len(info.AppTypes) != 4 || len(info.PayTypes) != 1 || info.PayTypes[0] != "wxpay" {
		t.Fatalf("info = %+v", info)
	}
	keys := map[string]channel.Input{}
	for _, in := range info.Inputs {
		keys[in.Key] = in
	}
	for _, k := range []string{"appid", "appmchid", "apiv3_key", "mch_serial_no", "mch_private_key", "wechatpay_public_key_id",
		"wechatpay_public_key", "transfer_scene_id", "transfer_scene_report", "api_base"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("缺少参数 %s", k)
		}
	}
	if !keys["apiv3_key"].Secret || !keys["mch_private_key"].Secret || keys["mch_private_key"].Type != channel.InputTextarea || keys["wechatpay_public_key"].Secret {
		t.Errorf("参数定义不正确")
	}
	caps := channel.CapsOf(p)
	if !caps.Query || !caps.Refund || !caps.Close || !caps.Transfer || !caps.Complaint || !caps.ProfitShare {
		t.Errorf("caps = %+v", caps)
	}
	// 默认随机源：两次 nonce 不同且为 32 位。
	a, b := p.nonce(), p.nonce()
	if len(a) != 32 || a == b {
		t.Errorf("nonce = %s / %s", a, b)
	}
}

// ---------------------------------------------------------------- 基准

// BenchmarkNotify 衡量一次完整的回调处理：RSA 验签 + AES-GCM 解密 + 解析。
func BenchmarkNotify(b *testing.B) {
	p := newPlugin(http.DefaultClient)
	ch := pubKeyChannel(b, "")
	req := signedNotify(b, ch, paidTransaction(), notifyOpt{key: pubModeKey, serial: testPubKeyID})
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := p.Notify(context.Background(), req); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSign 衡量一次请求签名（RSA-2048）。
func BenchmarkSign(b *testing.B) {
	testKeys(b)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := signMessage(mchKey, "POST", "/v3/pay/transactions/native", "1796954400", strings.Repeat("0", 32), `{"out_trade_no":"2026121110000000001"}`); err != nil {
			b.Fatal(err)
		}
	}
}
