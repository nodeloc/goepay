package alipay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// 分账与投诉能力的测试。网关（helpers_test.go）会独立验证每个请求的签名，并用「支付宝私钥」对响应加签。

const (
	okNode      = `{"code":"10000","msg":"Success"}`
	sysErrNode  = `{"code":"20000","msg":"Service Currently Unavailable","sub_code":"aop.unknow-error","sub_msg":"系统繁忙"}`
	testTradeNo = "2026121122001400001000000002"
)

// assertUnknown 断言 err 属于「结果未知」：非 nil，且不是可按失败处理的业务错误。
func assertUnknown(t *testing.T, err error) {
	t.Helper()
	var ce *channel.Error
	if err == nil || errors.As(err, &ce) {
		t.Fatalf("应返回结果未知的错误, got %v", err)
	}
}

// ---------------------------------------------------------------- 下单冻结

func TestSubmitRoyaltyFreeze(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.trade.precreate", func(c gwCall) string {
		return `{"code":"10000","msg":"Success","qr_code":"https://qr.example.com/bax00001"}`
	})
	g.on("alipay.trade.pay", func(c gwCall) string {
		return `{"code":"10000","msg":"Success","trade_no":"` + testTradeNo + `","total_amount":"12.30","gmt_payment":"2026-12-11 10:00:05"}`
	})
	p := newPlugin(g.srv.Client())
	req := &channel.PayRequest{
		Channel: keyChannel(g.srv.URL, appQR), Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC,
		NotifyURL: "https://pay.example.com/pay/notify/1",
	}
	if _, err := p.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.last().Biz["extend_params"]; ok {
		t.Error("未要求分账时不应带 extend_params")
	}
	frozen := func(biz map[string]any) bool {
		ext, _ := biz["extend_params"].(map[string]any)
		return ext["royalty_freeze"] == "true"
	}
	req.ProfitSharing = true
	if _, err := p.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if !frozen(g.last().Biz) {
		t.Errorf("当面付未冻结资金: %v", g.last().Biz)
	}
	// 付款码支付。
	req.Method, req.AuthCode = channel.MethodScan, "280000000000000000"
	if _, err := p.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if c := g.last(); c.Method != "alipay.trade.pay" || !frozen(c.Biz) {
		t.Errorf("付款码支付未冻结资金: %v", c.Biz)
	}
	// 网页支付的表单参数（本地签名，不经过网关）。
	req.Method, req.AuthCode, req.Channel = channel.MethodWeb, "", keyChannel(g.srv.URL, appPC)
	res, err := p.Submit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.HTML, "royalty_freeze") {
		t.Error("电脑网站支付的 biz_content 未带 royalty_freeze")
	}
}

// ---------------------------------------------------------------- 分账接收方

func TestReceivers(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.trade.royalty.relation.bind", func(c gwCall) string { return `{"code":"10000","msg":"Success","result_code":"SUCCESS"}` })
	g.on("alipay.trade.royalty.relation.unbind", func(c gwCall) string { return `{"code":"10000","msg":"Success","result_code":"SUCCESS"}` })
	p := newPlugin(g.srv.Client())
	ctx := context.Background()
	ch := keyChannel(g.srv.URL)

	receiverOf := func(c gwCall) map[string]any {
		list, _ := c.Biz["receiver_list"].([]any)
		if len(list) != 1 {
			t.Fatalf("receiver_list = %v", c.Biz["receiver_list"])
		}
		return list[0].(map[string]any)
	}
	if err := p.AddReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSAlipayUserID, Account: "2088000000000001"}); err != nil {
		t.Fatal(err)
	}
	c := g.last()
	rec := receiverOf(c)
	if c.Method != "alipay.trade.royalty.relation.bind" || rec["type"] != "userId" || rec["account"] != "2088000000000001" || len(rec) != 2 {
		t.Errorf("call = %s %v", c.Method, rec)
	}
	first, _ := c.Biz["out_request_no"].(string)
	if !strings.HasPrefix(first, "20261211100000") || len(first) != 26 {
		t.Errorf("out_request_no = %q", first)
	}
	if err := p.AddReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSAlipayLoginName, Account: "payee@example.com", Name: "张三"}); err != nil {
		t.Fatal(err)
	}
	c = g.last()
	rec = receiverOf(c)
	if rec["type"] != "loginName" || rec["account"] != "payee@example.com" || rec["name"] != "张三" {
		t.Errorf("receiver = %v", rec)
	}
	if c.Biz["out_request_no"] == first {
		t.Error("每次绑定应使用新的请求流水号")
	}
	if err := p.DeleteReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSAlipayLoginName, Account: "payee@example.com", Name: "张三"}); err != nil {
		t.Fatal(err)
	}
	c = g.last()
	rec = receiverOf(c)
	if c.Method != "alipay.trade.royalty.relation.unbind" || rec["type"] != "loginName" || len(rec) != 2 {
		t.Errorf("call = %s %v", c.Method, rec)
	}

	// 参数问题不请求上游。
	before := len(g.methods())
	var ce *channel.Error
	for name, r := range map[string]channel.PSReceiver{
		"微信类型":    {Type: channel.PSMerchant, Account: "1900000002"},
		"账号为空":    {Type: channel.PSAlipayUserID},
		"登录号缺少实名": {Type: channel.PSAlipayLoginName, Account: "payee@example.com"},
	} {
		if err := p.AddReceiver(ctx, ch, r); !errors.As(err, &ce) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(g.methods()) != before {
		t.Error("参数问题不应请求上游")
	}

	// 上游明确拒绝 → 业务错误；result_code=FAIL → 业务错误；系统异常 → 结果未知。
	g.on("alipay.trade.royalty.relation.bind", func(c gwCall) string {
		return `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.USER_NOT_EXIST","sub_msg":"分账接收方不存在"}`
	})
	r := channel.PSReceiver{Type: channel.PSAlipayUserID, Account: "2088000000000001"}
	if err := p.AddReceiver(ctx, ch, r); !errors.As(err, &ce) || ce.Code != "ACQ.USER_NOT_EXIST" {
		t.Errorf("err = %v", err)
	}
	g.on("alipay.trade.royalty.relation.bind", func(c gwCall) string { return `{"code":"10000","msg":"Success","result_code":"FAIL"}` })
	if err := p.AddReceiver(ctx, ch, r); !errors.As(err, &ce) {
		t.Errorf("err = %v", err)
	}
	g.on("alipay.trade.royalty.relation.bind", func(c gwCall) string { return sysErrNode })
	assertUnknown(t, p.AddReceiver(ctx, ch, r))
}

// ---------------------------------------------------------------- 分账

func shareReq(ch *channel.Channel, n int) *channel.ProfitShareRequest {
	o := testOrder()
	o.APITradeNo = testTradeNo
	req := &channel.ProfitShareRequest{Channel: ch, Order: o, ShareNo: "P2026121110000000001"}
	for i := 0; i < n; i++ {
		req.Receivers = append(req.Receivers, channel.PSShare{
			Receiver: channel.PSReceiver{Type: channel.PSAlipayUserID, Account: fmt.Sprintf("20880000000000%02d", i+1)},
			Amount:   110, // 1.10 元
		})
	}
	return req
}

func TestProfitShare(t *testing.T) {
	cases := []struct {
		name       string
		receivers  int
		finish     bool
		node       string
		wantMode   string
		wantStatus channel.RefundStatus
		wantMsg    string
		unknown    bool
	}{
		{name: "同步分账成功", receivers: 2, node: `{"code":"10000","msg":"Success","trade_no":"` + testTradeNo + `","settle_no":"20261211000000000001"}`, wantMode: "sync", wantStatus: channel.StatusSuccess},
		{name: "分账并完结", receivers: 1, finish: true, node: `{"code":"10000","msg":"Success","settle_no":"20261211000000000001"}`, wantMode: "sync", wantStatus: channel.StatusSuccess},
		{name: "超过三个接收方走异步", receivers: 4, node: `{"code":"10000","msg":"Success","settle_no":"20261211000000000001"}`, wantMode: "async", wantStatus: channel.StatusProcessing},
		{name: "上游拒绝→失败", receivers: 1, node: `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.ALLOC_AMOUNT_VALIDATE_ERROR","sub_msg":"分账金额超限"}`, wantMode: "sync", wantStatus: channel.StatusFailed, wantMsg: "[ACQ.ALLOC_AMOUNT_VALIDATE_ERROR]分账金额超限"},
		{name: "系统异常→未知", receivers: 1, node: sysErrNode, unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.trade.order.settle", func(c gwCall) string { return tc.node })
			p := newPlugin(g.srv.Client())
			req := shareReq(keyChannel(g.srv.URL), tc.receivers)
			req.Finish = tc.finish
			req.Receivers[0].Desc = "平台服务费"
			res, err := p.ProfitShare(context.Background(), req)
			if tc.unknown {
				if res != nil {
					t.Fatalf("res = %+v", res)
				}
				assertUnknown(t, err)
				return
			}
			if err != nil || res.Status != tc.wantStatus || res.Msg != tc.wantMsg {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			biz := g.last().Biz
			// 幂等键：out_request_no 等于平台分账单号。
			if biz["out_request_no"] != "P2026121110000000001" || biz["trade_no"] != testTradeNo || biz["royalty_mode"] != tc.wantMode {
				t.Errorf("biz = %v", biz)
			}
			params, _ := biz["royalty_parameters"].([]any)
			if len(params) != tc.receivers {
				t.Fatalf("royalty_parameters = %v", biz["royalty_parameters"])
			}
			first := params[0].(map[string]any)
			if first["royalty_type"] != "transfer" || first["trans_in_type"] != "userId" || first["trans_in"] != "2088000000000001" ||
				first["amount"] != "1.10" || first["desc"] != "平台服务费" {
				t.Errorf("first = %v", first)
			}
			if tc.receivers > 1 && params[1].(map[string]any)["desc"] != "订单分账" {
				t.Errorf("默认描述不正确: %v", params[1])
			}
			ext, hasExt := biz["extend_params"].(map[string]any)
			if tc.finish != (hasExt && ext["royalty_finish"] == "true") {
				t.Errorf("extend_params = %v", biz["extend_params"])
			}
			switch tc.wantStatus {
			case channel.StatusSuccess:
				if res.APIShareNo != "20261211000000000001" || len(res.Receivers) != tc.receivers ||
					res.Receivers[0].Account != "2088000000000001" || res.Receivers[0].Amount != 110 || res.Receivers[0].Status != channel.StatusSuccess {
					t.Errorf("res = %+v", res)
				}
			case channel.StatusProcessing:
				if res.APIShareNo != "20261211000000000001" || len(res.Receivers) != 0 {
					t.Errorf("异步模式不应提前给出明细: %+v", res)
				}
			}
		})
	}
}

func TestProfitShareValidation(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	var ce *channel.Error
	for name, mutate := range map[string]func(r *channel.ProfitShareRequest){
		"缺分账单号":   func(r *channel.ProfitShareRequest) { r.ShareNo = "" },
		"缺支付宝交易号": func(r *channel.ProfitShareRequest) { r.Order.APITradeNo = "" },
		"没有接收方":   func(r *channel.ProfitShareRequest) { r.Receivers = nil },
		"接收方过多":   func(r *channel.ProfitShareRequest) { r.Receivers = make([]channel.PSShare, maxShareReceivers+1) },
		"金额为 0":   func(r *channel.ProfitShareRequest) { r.Receivers[0].Amount = 0 },
		"账号为空":    func(r *channel.ProfitShareRequest) { r.Receivers[0].Receiver.Account = "" },
		"接收方类型不对": func(r *channel.ProfitShareRequest) { r.Receivers[0].Receiver.Type = channel.PSPersonalOpenID },
		"通道配置不完整": func(r *channel.ProfitShareRequest) { r.Channel.Config["appsecret"] = "" },
	} {
		r := shareReq(keyChannel(g.srv.URL), 2)
		mutate(r)
		if res, err := p.ProfitShare(context.Background(), r); !errors.As(err, &ce) || res != nil {
			t.Errorf("%s: res = %+v err = %v", name, res, err)
		}
	}
	if len(g.methods()) != 0 {
		t.Errorf("参数问题不应请求上游, got %v", g.methods())
	}
}

func TestProfitShareQuery(t *testing.T) {
	detail := func(account, amount, state string) string {
		s := `{"operation_type":"transfer","trans_in":"` + account + `","trans_in_type":"userId","amount":"` + amount + `","state":"` + state + `"`
		if state == "FAIL" {
			s += `,"error_code":"TRANS_IN_ACCOUNT_ERROR","error_desc":"收款账户异常"`
		}
		return s + `}`
	}
	node := func(details ...string) string {
		return `{"code":"10000","msg":"Success","out_request_no":"P2026121110000000001","royalty_detail_list":[` + strings.Join(details, ",") + `]}`
	}
	a, b := "2088000000000001", "2088000000000002"
	cases := []struct {
		name      string
		node      string
		want      channel.RefundStatus
		wantMsg   string
		wantItems []channel.RefundStatus
		wantErr   bool
	}{
		{name: "全部成功", node: node(detail(a, "1.10", "SUCCESS"), detail(b, "2.00", "SUCCESS")), want: channel.StatusSuccess, wantItems: []channel.RefundStatus{1, 1}},
		{name: "仍有处理中", node: node(detail(a, "1.10", "SUCCESS"), detail(b, "2.00", "PROCESSING")), want: channel.StatusProcessing, wantItems: []channel.RefundStatus{1, 0}},
		{name: "部分失败仍算成功并给出明细", node: node(detail(a, "1.10", "SUCCESS"), detail(b, "2.00", "FAIL")), want: channel.StatusSuccess,
			wantMsg: "[TRANS_IN_ACCOUNT_ERROR]收款账户异常", wantItems: []channel.RefundStatus{1, 2}},
		{name: "全部失败", node: node(detail(a, "1.10", "FAIL"), detail(b, "2.00", "FAIL")), want: channel.StatusFailed,
			wantMsg: "[TRANS_IN_ACCOUNT_ERROR]收款账户异常", wantItems: []channel.RefundStatus{2, 2}},
		{name: "忽略非分账明细", node: node(detail(a, "1.10", "SUCCESS"), `{"operation_type":"replenish","trans_in":"`+b+`","amount":"0.01","state":"PROCESSING"}`),
			want: channel.StatusSuccess, wantItems: []channel.RefundStatus{1}},
		{name: "查无此单→处理中并带原因", node: `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_SETTLE_ERROR","sub_msg":"分账请求不存在"}`,
			want: channel.StatusProcessing, wantMsg: "分账请求不存在"},
		{name: "未知状态", node: node(detail(a, "1.10", "WHAT")), wantErr: true},
		{name: "没有明细", node: node(), wantErr: true},
		{name: "明细格式不对", node: `{"code":"10000","msg":"Success","royalty_detail_list":"x"}`, wantErr: true},
		{name: "系统异常", node: sysErrNode, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.trade.order.settle.query", func(c gwCall) string { return tc.node })
			p := newPlugin(g.srv.Client())
			req := shareReq(keyChannel(g.srv.URL), 0)
			req.APIShareNo = "20261211000000000001"
			res, err := p.ProfitShareQuery(context.Background(), req)
			if tc.wantErr {
				if res != nil {
					t.Fatalf("res = %+v", res)
				}
				assertUnknown(t, err)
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
			if len(res.Receivers) > 0 && (res.Receivers[0].Account != a || res.Receivers[0].Amount != 110) {
				t.Errorf("明细 = %+v", res.Receivers[0])
			}
			if biz := g.last().Biz; biz["settle_no"] != "20261211000000000001" || len(biz) != 1 {
				t.Errorf("biz = %v", biz)
			}
		})
	}

	// 没有上游分账单号时用 out_request_no + trade_no 定位；两者都没有则不请求上游。
	g := newGateway(t)
	g.on("alipay.trade.order.settle.query", func(c gwCall) string { return node(detail(a, "1.10", "SUCCESS")) })
	p := newPlugin(g.srv.Client())
	req := shareReq(keyChannel(g.srv.URL), 0)
	if _, err := p.ProfitShareQuery(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if biz := g.last().Biz; biz["out_request_no"] != "P2026121110000000001" || biz["trade_no"] != testTradeNo || len(biz) != 2 {
		t.Errorf("biz = %v", biz)
	}
	req.Order.APITradeNo = ""
	var ce *channel.Error
	if _, err := p.ProfitShareQuery(context.Background(), req); !errors.As(err, &ce) || len(g.methods()) != 1 {
		t.Errorf("err = %v methods = %v", err, g.methods())
	}
}

func returnReq(ch *channel.Channel) *channel.ProfitShareReturnRequest {
	o := testOrder()
	o.APITradeNo = testTradeNo
	return &channel.ProfitShareReturnRequest{
		Channel: ch, Order: o, ReturnNo: "PR2026121110000000001", ShareNo: "P2026121110000000001",
		Receiver: channel.PSReceiver{Type: channel.PSAlipayUserID, Account: "2088000000000001"}, Amount: 110,
	}
}

func TestProfitShareReturn(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(r *channel.ProfitShareReturnRequest)
		node    string
		want    channel.RefundStatus
		wantMsg string
		unknown bool
		bizErr  string
	}{
		{name: "成功", node: `{"code":"10000","msg":"Success","trade_no":"` + testTradeNo + `","refund_fee":"0.00","fund_change":"N"}`, want: channel.StatusSuccess},
		{name: "上游拒绝→失败", node: `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.REFUND_ROYALTY_PAYEE_ACCOUNT_NOT_EXIST","sub_msg":"退分账收入方账户不存在"}`,
			want: channel.StatusFailed, wantMsg: "[ACQ.REFUND_ROYALTY_PAYEE_ACCOUNT_NOT_EXIST]退分账收入方账户不存在"},
		{name: "系统异常→未知", node: sysErrNode, unknown: true},
		{name: "微信接收方", mutate: func(r *channel.ProfitShareReturnRequest) { r.Receiver.Type = channel.PSMerchant }, bizErr: "支付宝"},
		{name: "金额为 0", mutate: func(r *channel.ProfitShareReturnRequest) { r.Amount = 0 }, bizErr: "金额"},
		{name: "缺回退单号", mutate: func(r *channel.ProfitShareReturnRequest) { r.ReturnNo = "" }, bizErr: "不完整"},
		{name: "缺交易号", mutate: func(r *channel.ProfitShareReturnRequest) { r.Order.APITradeNo = "" }, bizErr: "交易号"},
		{name: "账号为空", mutate: func(r *channel.ProfitShareReturnRequest) { r.Receiver.Account = "" }, bizErr: "账号"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.trade.refund", func(c gwCall) string { return tc.node })
			p := newPlugin(g.srv.Client())
			req := returnReq(keyChannel(g.srv.URL))
			if tc.mutate != nil {
				tc.mutate(req)
			}
			res, err := p.ProfitShareReturn(context.Background(), req)
			var ce *channel.Error
			switch {
			case tc.bizErr != "":
				if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.bizErr) || len(g.methods()) != 0 {
					t.Fatalf("err = %v methods = %v", err, g.methods())
				}
				return
			case tc.unknown:
				if res != nil {
					t.Fatalf("res = %+v", res)
				}
				assertUnknown(t, err)
				return
			}
			if err != nil || res.Status != tc.want || res.Msg != tc.wantMsg {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			biz := g.last().Biz
			// 幂等键 out_request_no 等于平台回退单号；退款金额必须为 0，只回退分账资金。
			if biz["out_request_no"] != "PR2026121110000000001" || biz["trade_no"] != testTradeNo || biz["refund_amount"] != "0" || biz["refund_reason"] != "分账回退" {
				t.Errorf("biz = %v", biz)
			}
			params, _ := biz["refund_royalty_parameters"].([]any)
			if len(params) != 1 {
				t.Fatalf("refund_royalty_parameters = %v", biz["refund_royalty_parameters"])
			}
			if d := params[0].(map[string]any); d["royalty_type"] != "transfer" || d["trans_out_type"] != "userId" || d["trans_out"] != "2088000000000001" || d["amount"] != "1.10" {
				t.Errorf("detail = %v", d)
			}
			if tc.want == channel.StatusSuccess && (len(res.Receivers) != 1 || res.Receivers[0].Amount != 110) {
				t.Errorf("res = %+v", res)
			}
		})
	}
}

func TestProfitShareFinish(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.trade.order.settle", func(c gwCall) string { return `{"code":"10000","msg":"Success","settle_no":"20261211000000000002"}` })
	p := newPlugin(g.srv.Client())
	ctx := context.Background()
	ch := keyChannel(g.srv.URL)
	o := testOrder()
	o.APITradeNo = testTradeNo
	if err := p.ProfitShareFinish(ctx, ch, o, "PF2026121110000000001"); err != nil {
		t.Fatal(err)
	}
	biz := g.last().Biz
	ext, _ := biz["extend_params"].(map[string]any)
	if biz["out_request_no"] != "PF2026121110000000001" || biz["trade_no"] != testTradeNo || ext["royalty_finish"] != "true" {
		t.Errorf("biz = %v", biz)
	}
	if _, ok := biz["royalty_parameters"]; ok {
		t.Error("完结分账不应带接收方")
	}
	var ce *channel.Error
	g.on("alipay.trade.order.settle", func(c gwCall) string {
		return `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_SETTLE_ERROR","sub_msg":"交易已完结分账"}`
	})
	if err := p.ProfitShareFinish(ctx, ch, o, "PF2026121110000000001"); !errors.As(err, &ce) || ce.Code != "ACQ.TRADE_SETTLE_ERROR" {
		t.Errorf("err = %v", err)
	}
	g.on("alipay.trade.order.settle", func(c gwCall) string { return sysErrNode })
	assertUnknown(t, p.ProfitShareFinish(ctx, ch, o, "PF2026121110000000001"))

	before := len(g.methods())
	if err := p.ProfitShareFinish(ctx, ch, testOrder(), "PF1"); !errors.As(err, &ce) {
		t.Errorf("缺交易号: err = %v", err)
	}
	if err := p.ProfitShareFinish(ctx, ch, o, ""); !errors.As(err, &ce) {
		t.Errorf("缺单号: err = %v", err)
	}
	if len(g.methods()) != before {
		t.Error("参数问题不应请求上游")
	}
}

func TestProfitShareTimeoutAnd5xx(t *testing.T) {
	g := newGateway(t)
	g.delay = 300 * time.Millisecond
	client := g.srv.Client()
	client.Timeout = 50 * time.Millisecond
	p := newPlugin(client)
	ch := keyChannel(g.srv.URL)
	res, err := p.ProfitShare(context.Background(), shareReq(ch, 1))
	var ne *chutil.NetError
	if res != nil || !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	for _, secret := range []string{ch.Config["appsecret"][:40], "sign=", "biz_content"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("错误信息泄露了敏感内容: %q", secret)
		}
	}
	if _, err := p.ProfitShareReturn(context.Background(), returnReq(ch)); !chutil.IsUnknownOutcome(err) {
		t.Fatalf("err = %v", err)
	}

	g2 := newGateway(t)
	g2.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	})
	p2 := newPlugin(g2.srv.Client())
	ch2 := keyChannel(g2.srv.URL)
	if _, err := p2.ProfitShare(context.Background(), shareReq(ch2, 1)); !chutil.IsUnknownOutcome(err) {
		t.Fatalf("err = %v", err)
	}
	o := testOrder()
	o.APITradeNo = testTradeNo
	if err := p2.ProfitShareFinish(context.Background(), ch2, o, "PF1"); !chutil.IsUnknownOutcome(err) {
		t.Fatalf("err = %v", err)
	}
	if _, err := p2.ListComplaints(context.Background(), ch2, fixedNow.Add(-time.Hour), fixedNow); !chutil.IsUnknownOutcome(err) {
		t.Fatalf("err = %v", err)
	}

	// 被篡改的响应不能被当作分账成功。
	g3 := newGateway(t)
	g3.tamper = true
	g3.on("alipay.trade.order.settle", func(c gwCall) string { return `{"code":"10000","msg":"Success","settle_no":"S1"}` })
	res, err = newPlugin(g3.srv.Client()).ProfitShare(context.Background(), shareReq(keyChannel(g3.srv.URL), 1))
	if res != nil || !chutil.IsUnknownOutcome(err) {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

// ---------------------------------------------------------------- 投诉

func complaintNode(id, status string) string {
	return `{"complain_event_id":"` + id + `","status":"` + status + `","trade_no":"` + testTradeNo + `","merchant_order_no":"2026121110000000001",` +
		`"gmt_create":"2026-12-11 09:30:00","gmt_modified":"2026-12-11 09:40:00","leaf_category_name":"商品问题","complain_reason":"未收到货",` +
		`"content":"付款后一直没有发货","images":["https://img.example.com/a.png"],"phone_no":"13800000001","trade_amount":"12.30"}`
}

func TestListComplaints(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.merchant.tradecomplain.batchquery", func(c gwCall) string {
		page := int(c.Biz["page_num"].(float64))
		var items []string
		switch page {
		case 1:
			for i := 0; i < complaintPageSize; i++ {
				items = append(items, complaintNode(fmt.Sprintf("E%03d", i), "MERCHANT_PROCESSING"))
			}
		case 2:
			items = []string{
				complaintNode("E019", "MERCHANT_PROCESSING"), // 翻页期间新增投诉导致的重复项
				complaintNode("E100", "MERCHANT_FEEDBACKED"),
				complaintNode("E101", "FINISHED"),
				complaintNode("E102", "SOMETHING_NEW"),
			}
		}
		return `{"code":"10000","msg":"Success","page_num":` + fmt.Sprint(page) + `,"total_num":23,"trade_complain_infos":[` + strings.Join(items, ",") + `]}`
	})
	p := newPlugin(g.srv.Client())
	list, err := p.ListComplaints(context.Background(), keyChannel(g.srv.URL), fixedNow.Add(-24*time.Hour), fixedNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != complaintPageSize+3 || len(g.methods()) != 2 {
		t.Fatalf("len = %d calls = %d", len(list), len(g.methods()))
	}
	biz := g.last().Biz
	if biz["begin_time"] != "2026-12-10 10:00:00" || biz["end_time"] != "2026-12-11 10:00:00" || biz["page_size"] != float64(complaintPageSize) {
		t.Errorf("biz = %v", biz)
	}
	first := list[0]
	if first.ThirdID != "E000" || first.TradeNo != "2026121110000000001" || first.Kind != "商品问题" || first.Title != "未收到货" ||
		first.Content != "付款后一直没有发货" || first.Phone != "13800000001" || first.Amount != 1230 || first.Status != 0 {
		t.Errorf("first = %+v", first)
	}
	if !first.CreatedAt.Equal(time.Date(2026, 12, 11, 1, 30, 0, 0, time.UTC)) {
		t.Errorf("CreatedAt = %v", first.CreatedAt)
	}
	if first.Detail["api_trade_no"] != testTradeNo || first.Detail["status"] != "MERCHANT_PROCESSING" || first.Detail["images"] == nil {
		t.Errorf("detail = %v", first.Detail)
	}
	want := map[string]int{"E100": 1, "E101": 2, "E102": 1}
	for _, c := range list[complaintPageSize:] {
		if st, ok := want[c.ThirdID]; !ok || c.Status != st {
			t.Errorf("%s 状态 = %d", c.ThirdID, c.Status)
		}
	}
}

func TestComplaintStatus(t *testing.T) {
	for in, want := range map[string]int{
		"MERCHANT_PROCESSING": 0, "MERCHANT_FEEDBACKED": 1, "PLATFORM_PROCESSING": 1,
		"FINISHED": 2, "PLATFORM_FINISH": 2, "CANCELLED": 2, "CLOSED": 2, "": 1,
	} {
		if got := complaintStatus(in); got != want {
			t.Errorf("complaintStatus(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestListComplaintsErrors(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	ctx := context.Background()
	ch := keyChannel(g.srv.URL)
	var ce *channel.Error
	if _, err := p.ListComplaints(ctx, ch, time.Time{}, fixedNow); !errors.As(err, &ce) {
		t.Errorf("缺起始时间: err = %v", err)
	}
	if _, err := p.ListComplaints(ctx, ch, fixedNow, fixedNow.Add(-time.Hour)); !errors.As(err, &ce) {
		t.Errorf("时间倒置: err = %v", err)
	}
	if len(g.methods()) != 0 {
		t.Error("参数问题不应请求上游")
	}
	g.on("alipay.merchant.tradecomplain.batchquery", func(c gwCall) string {
		return `{"code":"40004","msg":"Business Failed","sub_code":"ISV.INSUFFICIENT_PERMISSIONS","sub_msg":"应用未开通投诉处理权限"}`
	})
	if _, err := p.ListComplaints(ctx, ch, fixedNow.Add(-time.Hour), time.Time{}); !errors.As(err, &ce) || !strings.Contains(ce.Msg, "未开通") {
		t.Errorf("err = %v", err)
	}
	// until 为零值时取当前时间。
	if biz := g.last().Biz; biz["end_time"] != "2026-12-11 10:00:00" {
		t.Errorf("biz = %v", biz)
	}
	g.on("alipay.merchant.tradecomplain.batchquery", func(c gwCall) string {
		return `{"code":"10000","msg":"Success","trade_complain_infos":"oops"}`
	})
	if _, err := p.ListComplaints(ctx, ch, fixedNow.Add(-time.Hour), fixedNow); err == nil {
		t.Error("列表格式不对应报错")
	}
	// 没有投诉。
	g.on("alipay.merchant.tradecomplain.batchquery", func(c gwCall) string { return `{"code":"10000","msg":"Success","total_num":0}` })
	if list, err := p.ListComplaints(ctx, ch, fixedNow.Add(-time.Hour), fixedNow); err != nil || len(list) != 0 {
		t.Errorf("list = %v err = %v", list, err)
	}
}

func TestReplyAndCompleteComplaint(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.merchant.tradecomplain.reply.submit", func(c gwCall) string { return okNode })
	g.on("alipay.merchant.tradecomplain.feedback.submit", func(c gwCall) string { return okNode })
	p := newPlugin(g.srv.Client())
	ctx := context.Background()
	ch := keyChannel(g.srv.URL)

	if err := p.ReplyComplaint(ctx, ch, "E001", "  您好，已为您安排发货  ", []string{"IMG1", "IMG2"}); err != nil {
		t.Fatal(err)
	}
	c := g.last()
	if c.Method != "alipay.merchant.tradecomplain.reply.submit" || c.Biz["complain_event_id"] != "E001" ||
		c.Biz["reply_content"] != "您好，已为您安排发货" || c.Biz["reply_images"] != "IMG1,IMG2" {
		t.Errorf("call = %s %v", c.Method, c.Biz)
	}
	if err := p.ReplyComplaint(ctx, ch, "E001", "好的", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.last().Biz["reply_images"]; ok {
		t.Error("没有图片时不应带 reply_images")
	}
	if err := p.CompleteComplaint(ctx, ch, "E001"); err != nil {
		t.Fatal(err)
	}
	c = g.last()
	if c.Method != "alipay.merchant.tradecomplain.feedback.submit" || c.Biz["complain_event_id"] != "E001" ||
		c.Biz["feedback_code"] != "04" || c.Biz["feedback_content"] == "" {
		t.Errorf("call = %s %v", c.Method, c.Biz)
	}

	before := len(g.methods())
	var ce *channel.Error
	for name, err := range map[string]error{
		"缺投诉单号": p.ReplyComplaint(ctx, ch, "", "内容", nil),
		"内容为空":  p.ReplyComplaint(ctx, ch, "E001", "   ", nil),
		"内容过长":  p.ReplyComplaint(ctx, ch, "E001", strings.Repeat("字", complaintTextMax+1), nil),
		"完结缺单号": p.CompleteComplaint(ctx, ch, ""),
	} {
		if !errors.As(err, &ce) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(g.methods()) != before {
		t.Error("参数问题不应请求上游")
	}
	if err := p.ReplyComplaint(ctx, ch, "E001", strings.Repeat("字", complaintTextMax), nil); err != nil {
		t.Errorf("恰好 200 字应允许: %v", err)
	}

	g.on("alipay.merchant.tradecomplain.reply.submit", func(c gwCall) string {
		return `{"code":"40004","msg":"Business Failed","sub_code":"COMPLAIN_STATUS_ERROR","sub_msg":"投诉单状态不允许回复"}`
	})
	if err := p.ReplyComplaint(ctx, ch, "E001", "内容", nil); !errors.As(err, &ce) || ce.Code != "COMPLAIN_STATUS_ERROR" {
		t.Errorf("err = %v", err)
	}
	g.on("alipay.merchant.tradecomplain.feedback.submit", func(c gwCall) string { return sysErrNode })
	assertUnknown(t, p.CompleteComplaint(ctx, ch, "E001"))
}
