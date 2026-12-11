package wxpay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
)

// assertHMAC 断言请求使用了 HMAC-SHA256 签名（服务端已按 sign_type 验过签）。
func assertHMAC(t *testing.T, req map[string]string) {
	t.Helper()
	if req["sign_type"] != "HMAC-SHA256" || len(req["sign"]) != 64 {
		t.Errorf("分账接口必须使用 HMAC-SHA256 签名, sign_type = %q, sign 长度 = %d", req["sign_type"], len(req["sign"]))
	}
	if req["sign"] != sign(req, testKey, "HMAC-SHA256") {
		t.Error("签名与独立计算的 HMAC-SHA256 不一致")
	}
}

func TestSubmitProfitSharingFlag(t *testing.T) {
	s := newWxServer(t)
	s.on("/pay/unifiedorder", func(req map[string]string) map[string]string {
		return map[string]string{"code_url": "weixin://wxpay/bizpayurl?pr=x"}
	})
	p := newPlugin(s.srv.Client())
	req := &channel.PayRequest{
		Channel: testChannel(s.srv.URL, "1"), Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC,
		NotifyURL: "https://pay.example.com/pay/notify/1",
	}
	if _, err := p.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.last().Req["profit_sharing"]; ok {
		t.Error("未要求分账时不应带 profit_sharing")
	}
	req.ProfitSharing = true
	if _, err := p.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := s.last().Req["profit_sharing"]; got != "Y" {
		t.Errorf("profit_sharing = %q", got)
	}
	// 付款码支付同样需要冻结资金。
	s.on("/pay/micropay", func(req map[string]string) map[string]string {
		return map[string]string{"transaction_id": "T1", "openid": "o1", "total_fee": "1230", "time_end": "20261211100005"}
	})
	req.Method, req.AuthCode = channel.MethodScan, "134567890123456789"
	if _, err := p.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := s.last().Req["profit_sharing"]; got != "Y" {
		t.Errorf("micropay profit_sharing = %q", got)
	}
}

func TestHMACResponseVerification(t *testing.T) {
	// 分账接口的应答用 HMAC-SHA256 签名且不带 sign_type：用 MD5 伪造的签名必须被拒绝。
	s := newWxServer(t)
	s.on("/pay/profitsharingaddreceiver", func(req map[string]string) map[string]string { return map[string]string{} })
	p := newPlugin(s.srv.Client())
	r := channel.PSReceiver{Type: channel.PSPersonalOpenID, Account: "oUser1"}
	if err := p.AddReceiver(context.Background(), testChannel(s.srv.URL), r); err != nil {
		t.Fatal(err)
	}
	s.badSign = true
	err := p.AddReceiver(context.Background(), testChannel(s.srv.URL), r)
	if err == nil || !strings.Contains(err.Error(), "验签失败") {
		t.Fatalf("err = %v", err)
	}
	if !verifySignAs(map[string]string{"a": "1", "sign": sign(map[string]string{"a": "1"}, testKey, "HMAC-SHA256")}, testKey, "HMAC-SHA256") {
		t.Error("HMAC 签名应通过")
	}
	if verifySignAs(map[string]string{"a": "1", "sign": sign(map[string]string{"a": "1"}, testKey, "MD5")}, testKey, "HMAC-SHA256") {
		t.Error("MD5 签名不能冒充 HMAC 签名")
	}
}

func TestReceivers(t *testing.T) {
	s := newWxServer(t)
	s.on("/pay/profitsharingaddreceiver", func(req map[string]string) map[string]string {
		return map[string]string{"receiver": req["receiver"]}
	})
	s.on("/pay/profitsharingremovereceiver", func(req map[string]string) map[string]string {
		if strings.Contains(req["receiver"], "1900000009") {
			return map[string]string{"result_code": "FAIL", "err_code": "PARAM_ERROR", "err_code_des": "分账接收方不存在"}
		}
		return map[string]string{"receiver": req["receiver"]}
	})
	p := newPlugin(s.srv.Client())
	ctx := context.Background()
	ch := testChannel(s.srv.URL) // 接收方管理不需要 API 证书

	if err := p.AddReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000002", Name: "示例商户全称"}); err != nil {
		t.Fatal(err)
	}
	c := s.last()
	assertHMAC(t, c.Req)
	if c.Path != "/pay/profitsharingaddreceiver" || c.Req["appid"] != testAppID || c.Req["mch_id"] != testMchID || c.PeerCert {
		t.Errorf("call = %+v", c)
	}
	var rec map[string]string
	if err := json.Unmarshal([]byte(c.Req["receiver"]), &rec); err != nil {
		t.Fatalf("receiver 不是 JSON: %q", c.Req["receiver"])
	}
	if rec["type"] != "MERCHANT_ID" || rec["account"] != "1900000002" || rec["name"] != "示例商户全称" || rec["relation_type"] != "PARTNER" {
		t.Errorf("receiver = %v", rec)
	}
	if !strings.Contains(c.Req["receiver"], "示例商户全称") {
		t.Errorf("中文不应被转义: %s", c.Req["receiver"])
	}
	if err := p.AddReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSPersonalOpenID, Account: "oUser1", Relation: "user"}); err != nil {
		t.Fatal(err)
	}
	rec = nil
	_ = json.Unmarshal([]byte(s.last().Req["receiver"]), &rec)
	if _, ok := rec["name"]; ok || rec["type"] != "PERSONAL_OPENID" || rec["relation_type"] != "USER" {
		t.Errorf("receiver = %v", rec)
	}
	if err := p.DeleteReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000002"}); err != nil {
		t.Fatal(err)
	}
	c = s.last()
	assertHMAC(t, c.Req)
	rec = nil
	_ = json.Unmarshal([]byte(c.Req["receiver"]), &rec)
	if c.Path != "/pay/profitsharingremovereceiver" || len(rec) != 2 || rec["account"] != "1900000002" {
		t.Errorf("call = %s %v", c.Path, rec)
	}
	var ce *channel.Error
	if err := p.DeleteReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000009"}); !errors.As(err, &ce) || ce.Code != "PARAM_ERROR" {
		t.Errorf("err = %v", err)
	}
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
			{Receiver: channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000002"}, Amount: 300, Desc: "平台服务费"},
			{Receiver: channel.PSReceiver{Type: channel.PSPersonalOpenID, Account: "oUser1"}, Amount: 100},
		},
	}
}

func TestProfitShare(t *testing.T) {
	cases := []struct {
		name       string
		finish     bool
		resp       map[string]string
		wantPath   string
		wantStatus channel.RefundStatus
		wantMsg    string
		unknown    bool
	}{
		{name: "单次分账（完结）", finish: true, resp: map[string]string{"order_id": "30000000002026121100000001"}, wantPath: "/secapi/pay/profitsharing", wantStatus: channel.StatusProcessing},
		{name: "多次分账", finish: false, resp: map[string]string{"order_id": "30000000002026121100000001"}, wantPath: "/secapi/pay/multiprofitsharing", wantStatus: channel.StatusProcessing},
		{name: "上游拒绝→失败", finish: true, resp: map[string]string{"result_code": "FAIL", "err_code": "RECEIVER_INVALID", "err_code_des": "分账接收方未添加"}, wantPath: "/secapi/pay/profitsharing", wantStatus: channel.StatusFailed, wantMsg: "[RECEIVER_INVALID]分账接收方未添加"},
		{name: "系统错误→未知", finish: true, resp: map[string]string{"result_code": "FAIL", "err_code": "SYSTEMERROR", "err_code_des": "系统错误"}, wantPath: "/secapi/pay/profitsharing", unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxTLSServer(t)
			s.on(tc.wantPath, func(req map[string]string) map[string]string { return tc.resp })
			p := newPlugin(s.srv.Client())
			req := shareReq(certChannel(t, s.srv.URL))
			req.Finish = tc.finish
			res, err := p.ProfitShare(context.Background(), req)
			if s.paths() != tc.wantPath {
				t.Fatalf("paths = %s, want %s", s.paths(), tc.wantPath)
			}
			if tc.unknown {
				var ce *channel.Error
				if err == nil || errors.As(err, &ce) || res != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil || res.Status != tc.wantStatus || res.Msg != tc.wantMsg {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			c := s.last()
			assertHMAC(t, c.Req)
			if !c.PeerCert {
				t.Error("请求分账必须携带客户端证书")
			}
			// 幂等键：out_order_no 等于平台分账单号。
			if c.Req["out_order_no"] != "P2026121110000000001" || c.Req["transaction_id"] != "4200000000202612110000000001" || c.Req["appid"] != testAppID {
				t.Errorf("req = %v", c.Req)
			}
			var rs []map[string]any
			if err := json.Unmarshal([]byte(c.Req["receivers"]), &rs); err != nil || len(rs) != 2 {
				t.Fatalf("receivers = %q", c.Req["receivers"])
			}
			if rs[0]["type"] != "MERCHANT_ID" || rs[0]["account"] != "1900000002" || rs[0]["amount"] != float64(300) || rs[0]["description"] != "平台服务费" ||
				rs[1]["type"] != "PERSONAL_OPENID" || rs[1]["amount"] != float64(100) || rs[1]["description"] != "订单分账" {
				t.Errorf("receivers = %v", rs)
			}
			if tc.wantStatus == channel.StatusProcessing && res.APIShareNo != "30000000002026121100000001" {
				t.Errorf("res = %+v", res)
			}
		})
	}
}

func TestProfitShareValidation(t *testing.T) {
	s := newWxServer(t)
	p := newPlugin(s.srv.Client())
	var ce *channel.Error
	for name, mutate := range map[string]func(r *channel.ProfitShareRequest){
		"缺分账单号":   func(r *channel.ProfitShareRequest) { r.ShareNo = "" },
		"缺微信订单号":  func(r *channel.ProfitShareRequest) { r.Order.APITradeNo = "" },
		"没有接收方":   func(r *channel.ProfitShareRequest) { r.Receivers = nil },
		"接收方过多":   func(r *channel.ProfitShareRequest) { r.Receivers = make([]channel.PSShare, 51) },
		"金额为 0":   func(r *channel.ProfitShareRequest) { r.Receivers[0].Amount = 0 },
		"接收方类型不对": func(r *channel.ProfitShareRequest) { r.Receivers[0].Receiver.Type = channel.PSAlipayLoginName },
		"未配置证书":   func(r *channel.ProfitShareRequest) { r.Channel = testChannel(s.srv.URL) },
	} {
		r := shareReq(certChannel(t, s.srv.URL))
		mutate(r)
		if _, err := p.ProfitShare(context.Background(), r); !errors.As(err, &ce) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if s.paths() != "" {
		t.Errorf("参数问题不应请求上游, got %s", s.paths())
	}
}

func TestProfitShareQuery(t *testing.T) {
	receivers := func(results ...string) string {
		accounts := []string{"1900000002", "oUser1"}
		types := []string{"MERCHANT_ID", "PERSONAL_OPENID"}
		amounts := []int{300, 100}
		var out []map[string]any
		for i, r := range results {
			result, reason, _ := strings.Cut(r, ":")
			item := map[string]any{"type": types[i], "account": accounts[i], "amount": amounts[i], "result": result}
			if reason != "" {
				item["fail_reason"] = reason
			}
			out = append(out, item)
		}
		// 解冻给分账方自己的一行，不应计入结果。
		out = append(out, map[string]any{"type": "MERCHANT_ID", "account": testMchID, "amount": 830, "result": "SUCCESS"})
		js, _ := json.Marshal(out)
		return string(js)
	}
	ok := func(status string, results ...string) map[string]string {
		return map[string]string{"order_id": "30000000002026121100000001", "status": status, "receivers": receivers(results...)}
	}
	cases := []struct {
		name      string
		resp      map[string]string
		want      channel.RefundStatus
		wantMsg   string
		wantItems []channel.RefundStatus
		wantErr   bool
	}{
		{name: "全部成功", resp: ok("FINISHED", "SUCCESS", "SUCCESS"), want: channel.StatusSuccess, wantItems: []channel.RefundStatus{1, 1}},
		{name: "已受理", resp: ok("ACCEPTED", "PENDING", "PENDING"), want: channel.StatusProcessing, wantItems: []channel.RefundStatus{0, 0}},
		{name: "处理中", resp: ok("PROCESSING", "SUCCESS", "PENDING"), want: channel.StatusProcessing, wantItems: []channel.RefundStatus{1, 0}},
		{name: "部分成功仍算成功并给出明细", resp: ok("FINISHED", "SUCCESS", "CLOSED:RECEIVER_REAL_NAME_NOT_VERIFIED"), want: channel.StatusSuccess,
			wantMsg: "[RECEIVER_REAL_NAME_NOT_VERIFIED]接收方未实名", wantItems: []channel.RefundStatus{1, 2}},
		{name: "全部失败", resp: ok("FINISHED", "CLOSED:NO_RELATION", "RETURNED"), want: channel.StatusFailed, wantMsg: "[NO_RELATION]分账关系已解除", wantItems: []channel.RefundStatus{2, 2}},
		{name: "待调账→处理中", resp: ok("FINISHED", "SUCCESS", "ADJUST"), want: channel.StatusProcessing, wantItems: []channel.RefundStatus{1, 0}},
		{name: "分账单关闭", resp: map[string]string{"status": "CLOSED", "close_reason": "NO_AUTH"}, want: channel.StatusFailed, wantMsg: "[NO_AUTH]分账权限已解除"},
		{name: "查无此单→处理中", resp: map[string]string{"result_code": "FAIL", "err_code": "ORDER_NOT_EXIST", "err_code_des": "分账单不存在"}, want: channel.StatusProcessing, wantMsg: "查无此分账单"},
		{name: "未知状态", resp: map[string]string{"status": "WHAT"}, wantErr: true},
		{name: "明细不是 JSON", resp: map[string]string{"status": "FINISHED", "receivers": "{{"}, wantErr: true},
		{name: "系统错误", resp: map[string]string{"result_code": "FAIL", "err_code": "SYSTEMERROR", "err_code_des": "系统错误"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxServer(t)
			s.on("/pay/profitsharingquery", func(req map[string]string) map[string]string { return tc.resp })
			p := newPlugin(s.srv.Client())
			req := shareReq(testChannel(s.srv.URL)) // 查询不需要 API 证书
			req.Receivers = nil
			res, err := p.ProfitShareQuery(context.Background(), req)
			if tc.wantErr {
				var ce *channel.Error
				if err == nil || errors.As(err, &ce) || res != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil || res.Status != tc.want || !strings.Contains(res.Msg, tc.wantMsg) || len(res.Receivers) != len(tc.wantItems) {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			for i, st := range tc.wantItems {
				if res.Receivers[i].Status != st {
					t.Errorf("接收方 %d 状态 = %d, want %d", i, res.Receivers[i].Status, st)
				}
			}
			c := s.last()
			assertHMAC(t, c.Req)
			if _, hasAppID := c.Req["appid"]; hasAppID || c.Req["mch_id"] != testMchID ||
				c.Req["out_order_no"] != "P2026121110000000001" || c.Req["transaction_id"] != "4200000000202612110000000001" {
				t.Errorf("req = %v", c.Req)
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
	cases := []struct {
		name    string
		mutate  func(r *channel.ProfitShareReturnRequest)
		resp    map[string]string
		want    channel.RefundStatus
		wantMsg string
		unknown bool
		bizErr  string
	}{
		{name: "成功", resp: map[string]string{"result": "SUCCESS", "return_no": "RN1"}, want: channel.StatusSuccess},
		{name: "处理中", resp: map[string]string{"result": "PROCESSING", "return_no": "RN1"}, want: channel.StatusProcessing},
		{name: "失败", resp: map[string]string{"result": "FAILED", "return_no": "RN1", "fail_reason": "ACCOUNT_ABNORMAL"}, want: channel.StatusFailed, wantMsg: "[ACCOUNT_ABNORMAL]分账接收账户异常"},
		{name: "上游拒绝→失败", resp: map[string]string{"result_code": "FAIL", "err_code": "PARAM_ERROR", "err_code_des": "回退金额超限"}, want: channel.StatusFailed, wantMsg: "[PARAM_ERROR]回退金额超限"},
		{name: "系统错误→未知", resp: map[string]string{"result_code": "FAIL", "err_code": "SYSTEMERROR", "err_code_des": "系统错误"}, unknown: true},
		{name: "未知状态→未知", resp: map[string]string{"result": "WHAT"}, unknown: true},
		{name: "个人接收方不能回退", mutate: func(r *channel.ProfitShareReturnRequest) { r.Receiver.Type = channel.PSPersonalOpenID }, bizErr: "个人"},
		{name: "金额为 0", mutate: func(r *channel.ProfitShareReturnRequest) { r.Amount = 0 }, bizErr: "金额"},
		{name: "缺回退单号", mutate: func(r *channel.ProfitShareReturnRequest) { r.ReturnNo = "" }, bizErr: "不完整"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxTLSServer(t)
			s.on("/secapi/pay/profitsharingreturn", func(req map[string]string) map[string]string { return tc.resp })
			p := newPlugin(s.srv.Client())
			req := returnReq(certChannel(t, s.srv.URL))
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
				if err == nil || errors.As(err, &ce) || res != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil || res.Status != tc.want || res.Msg != tc.wantMsg {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			c := s.last()
			assertHMAC(t, c.Req)
			want := map[string]string{"out_return_no": "PR2026121110000000001", "out_order_no": "P2026121110000000001",
				"return_account_type": "MERCHANT_ID", "return_account": "1900000002", "return_amount": "300", "description": "订单退款"}
			for k, v := range want {
				if c.Req[k] != v {
					t.Errorf("%s = %q, want %q", k, c.Req[k], v)
				}
			}
			if !c.PeerCert {
				t.Error("分账回退必须携带客户端证书")
			}
		})
	}
	// 只有上游分账单号时用 order_id 定位。
	s := newWxTLSServer(t)
	s.on("/secapi/pay/profitsharingreturn", func(req map[string]string) map[string]string { return map[string]string{"result": "SUCCESS"} })
	req := returnReq(certChannel(t, s.srv.URL))
	req.ShareNo, req.APIShareNo, req.Desc = "", "30000000002026121100000001", ""
	if _, err := newPlugin(s.srv.Client()).ProfitShareReturn(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if r := s.last().Req; r["order_id"] != "30000000002026121100000001" || r["out_order_no"] != "" || r["description"] != "分账回退" {
		t.Errorf("req = %v", r)
	}
}

func TestProfitShareFinish(t *testing.T) {
	cases := []struct {
		name    string
		resp    map[string]string
		wantBiz bool
		unknown bool
	}{
		{"成功", map[string]string{"order_id": "30000000002026121100000002"}, false, false},
		{"上游拒绝", map[string]string{"result_code": "FAIL", "err_code": "ORDER_NOT_READY", "err_code_des": "订单处理中，暂时无法完结"}, true, false},
		{"系统错误→未知", map[string]string{"result_code": "FAIL", "err_code": "SYSTEMERROR", "err_code_des": "系统错误"}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxTLSServer(t)
			s.on("/secapi/pay/profitsharingfinish", func(req map[string]string) map[string]string { return tc.resp })
			p := newPlugin(s.srv.Client())
			o := testOrder()
			o.APITradeNo = "4200000000202612110000000001"
			err := p.ProfitShareFinish(context.Background(), certChannel(t, s.srv.URL), o, "PF2026121110000000001")
			var ce *channel.Error
			switch {
			case tc.unknown:
				if err == nil || errors.As(err, &ce) {
					t.Fatalf("err = %v", err)
				}
			case tc.wantBiz:
				if !errors.As(err, &ce) || ce.Code != "ORDER_NOT_READY" {
					t.Fatalf("err = %v", err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			c := s.last()
			assertHMAC(t, c.Req)
			if !c.PeerCert || c.Req["transaction_id"] != "4200000000202612110000000001" || c.Req["out_order_no"] != "PF2026121110000000001" || c.Req["description"] == "" {
				t.Errorf("call = %+v", c)
			}
		})
	}
	p := newPlugin(nil)
	var ce *channel.Error
	if err := p.ProfitShareFinish(context.Background(), testChannel(""), testOrder(), "PF1"); !errors.As(err, &ce) {
		t.Errorf("缺微信订单号: err = %v", err)
	}
	if !channel.CapsOf(p).ProfitShare {
		t.Error("应声明分账能力")
	}
}
