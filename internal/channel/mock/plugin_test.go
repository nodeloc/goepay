package mock

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/money"
)

const testSecret = "mock-secret-for-tests-0123456789"

var fixedNow = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)

func newPlugin() *Plugin {
	return New(channel.Deps{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return fixedNow },
	})
}

func testChannel(kv ...string) *channel.Channel {
	ch := &channel.Channel{ID: 9, Plugin: "mock", PayType: "alipay", Config: map[string]string{"secret": testSecret}}
	for i := 0; i+1 < len(kv); i += 2 {
		ch.Config[kv[i]] = kv[i+1]
	}
	return ch
}

func testOrder() *channel.Order {
	return &channel.Order{TradeNo: "2026121110000000001", Name: "测试商品", Amount: 1230}
}

func TestSubmitMatrix(t *testing.T) {
	const payURL = "https://pay.example.com/pay/mock/2026121110000000001"
	cases := []struct {
		name     string
		method   channel.Method
		device   channel.Device
		cfg      []string
		openid   string
		authCode string
		wantType channel.ResultType
		wantErr  error
		wantCode string
	}{
		{name: "默认二维码", method: channel.MethodWeb, device: channel.DevicePC, wantType: channel.ResultQRCode},
		{name: "未指定方法", method: "", device: "", wantType: channel.ResultQRCode},
		{name: "QQ 内二维码", method: channel.MethodWeb, device: channel.DeviceQQ, wantType: channel.ResultQRCode},
		{name: "手机跳转", method: channel.MethodWeb, device: channel.DeviceMobile, wantType: channel.ResultJump},
		{name: "支付宝内表单", method: channel.MethodWeb, device: channel.DeviceAlipay, wantType: channel.ResultHTML},
		{name: "微信内默认二维码", method: channel.MethodWeb, device: channel.DeviceWechat, wantType: channel.ResultQRCode},
		{name: "微信内要求 openid", method: channel.MethodWeb, device: channel.DeviceWechat, cfg: []string{"need_openid", "1"}, wantErr: channel.ErrNeedOpenID},
		{name: "微信内带 openid", method: channel.MethodWeb, device: channel.DeviceWechat, cfg: []string{"need_openid", "1"}, openid: "oMock1", wantType: channel.ResultJSAPI},
		{name: "jump", method: channel.MethodJump, device: channel.DevicePC, wantType: channel.ResultJump},
		{name: "jsapi", method: channel.MethodJSAPI, openid: "oMock1", wantType: channel.ResultJSAPI},
		{name: "jsapi 缺 openid", method: channel.MethodJSAPI, wantErr: channel.ErrNeedOpenID},
		{name: "app", method: channel.MethodApp, wantType: channel.ResultApp},
		{name: "applet", method: channel.MethodApplet, wantType: channel.ResultURLScheme},
		{name: "scan", method: channel.MethodScan, authCode: "281234567890", wantType: channel.ResultScan},
		{name: "scan 失败", method: channel.MethodScan, authCode: "fail-1", wantCode: "MOCK_SCAN_FAIL"},
		{name: "scan 缺付款码", method: channel.MethodScan, wantCode: ""},
		{name: "固定表单", method: channel.MethodWeb, device: channel.DevicePC, cfg: []string{"submit_result", "html"}, wantType: channel.ResultHTML},
		{name: "固定跳转", method: channel.MethodWeb, device: channel.DevicePC, cfg: []string{"submit_result", "jump"}, wantType: channel.ResultJump},
		{name: "固定二维码", method: channel.MethodJump, device: channel.DeviceMobile, cfg: []string{"submit_result", "qrcode"}, wantType: channel.ResultQRCode},
		{name: "下单失败", method: channel.MethodWeb, device: channel.DevicePC, cfg: []string{"submit_result", "error"}, wantCode: "MOCK_SUBMIT_FAIL"},
		{name: "未知方法", method: "weird", wantErr: channel.ErrNotSupported},
	}
	p := newPlugin()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := p.Submit(context.Background(), &channel.PayRequest{
				Channel: testChannel(tc.cfg...), Order: testOrder(), Method: tc.method, Device: tc.device,
				SiteURL: "https://pay.example.com/", SubOpenID: tc.openid, AuthCode: tc.authCode,
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if tc.wantType == "" {
				var ce *channel.Error
				if !errors.As(err, &ce) || ce.Code != tc.wantCode {
					t.Fatalf("err = %#v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Type != tc.wantType {
				t.Fatalf("type = %s, want %s", res.Type, tc.wantType)
			}
			switch res.Type {
			case channel.ResultQRCode:
				if res.QRCode != payURL {
					t.Errorf("qrcode = %s", res.QRCode)
				}
			case channel.ResultJump:
				if res.URL != payURL {
					t.Errorf("url = %s", res.URL)
				}
			case channel.ResultHTML:
				if !strings.Contains(res.HTML, `action="`+payURL+`"`) {
					t.Errorf("html = %s", res.HTML)
				}
			case channel.ResultJSAPI:
				d := res.Data.(map[string]string)
				if d["openid"] != tc.openid || d["pay_url"] != payURL || d["trade_no"] != "2026121110000000001" {
					t.Errorf("data = %v", d)
				}
			case channel.ResultScan:
				if res.Paid == nil || res.Paid.Amount != 1230 || res.Paid.APITradeNo != "MOCK2026121110000000001" || !res.Paid.PaidAt.Equal(fixedNow) {
					t.Errorf("paid = %+v", res.Paid)
				}
			case channel.ResultURLScheme:
				if !strings.HasPrefix(res.URL, "weixin://") {
					t.Errorf("url = %s", res.URL)
				}
			}
		})
	}
	t.Run("未配置密钥", func(t *testing.T) {
		ch := testChannel()
		ch.Config["secret"] = ""
		var ce *channel.Error
		if _, err := p.Submit(context.Background(), &channel.PayRequest{Channel: ch, Order: testOrder()}); !errors.As(err, &ce) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestPayURL(t *testing.T) {
	if got := PayURL("https://pay.example.com", "T1"); got != "https://pay.example.com/pay/mock/T1" {
		t.Errorf("缺少结尾 / 时应自动补上, got %s", got)
	}
	if got := PayURL("https://pay.example.com/", "a/b"); got != "https://pay.example.com/pay/mock/a%2Fb" {
		t.Errorf("订单号应做路径转义, got %s", got)
	}
}

func TestSignNotifyAndNotify(t *testing.T) {
	p := newPlugin()
	good := func() url.Values {
		return SignNotify(testSecret, "2026121110000000001", 1230, "MOCK2026121110000000001", "buyer@example.com")
	}
	v := good()
	if v.Get("amount") != "12.30" || len(v.Get("sign")) != 64 {
		t.Fatalf("v = %v", v)
	}
	if v.Get("sign") != good().Get("sign") {
		t.Fatal("同样的输入必须得到同样的签名")
	}

	cases := []struct {
		name    string
		mutate  func(v url.Values)
		ch      *channel.Channel
		wantErr bool
	}{
		{name: "合法通知"},
		{name: "金额被篡改", mutate: func(v url.Values) { v.Set("amount", "0.01") }, wantErr: true},
		{name: "订单号被篡改", mutate: func(v url.Values) { v.Set("trade_no", "2026121110000000002") }, wantErr: true},
		{name: "上游单号被篡改", mutate: func(v url.Values) { v.Set("api_trade_no", "X") }, wantErr: true},
		{name: "买家被篡改", mutate: func(v url.Values) { v.Set("buyer", "evil") }, wantErr: true},
		{name: "缺少签名", mutate: func(v url.Values) { v.Del("sign") }, wantErr: true},
		{name: "签名不是十六进制", mutate: func(v url.Values) { v.Set("sign", "zzzz") }, wantErr: true},
		{name: "签名被截断", mutate: func(v url.Values) { v.Set("sign", v.Get("sign")[:32]) }, wantErr: true},
		{name: "密钥不同", ch: testChannel("secret", "another-secret"), wantErr: true},
		{name: "通道未配置密钥", ch: testChannel("secret", ""), wantErr: true},
		{name: "未签名的额外字段不影响", mutate: func(v url.Values) { v.Set("extra", "1") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := good()
			if tc.mutate != nil {
				tc.mutate(v)
			}
			ch := tc.ch
			if ch == nil {
				ch = testChannel()
			}
			res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Method: "POST", Form: v})
			if tc.wantErr {
				if err == nil || string(res.Ack.Body) != "fail" || res.Paid != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil || string(res.Ack.Body) != "success" {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			if res.TradeNo != "2026121110000000001" || res.Paid.Amount != money.Amount(1230) ||
				res.Paid.APITradeNo != "MOCK2026121110000000001" || res.Paid.Buyer != "buyer@example.com" || !res.Paid.PaidAt.Equal(fixedNow) {
				t.Errorf("res = %+v paid = %+v", res, res.Paid)
			}
		})
	}

	t.Run("字段边界不可混淆", func(t *testing.T) {
		// 把一个字段的内容挪到相邻字段，签名必须不同。
		a := SignNotify(testSecret, "T1", 100, "A&buyer=B", "")
		b := SignNotify(testSecret, "T1", 100, "A", "B")
		if a.Get("sign") == b.Get("sign") {
			t.Fatal("不同的字段划分得到了相同的签名")
		}
	})
	t.Run("原始 Body 与 Query", func(t *testing.T) {
		res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: testChannel(), Body: []byte(good().Encode())})
		if err != nil || res.Paid == nil {
			t.Fatalf("body: res = %+v err = %v", res, err)
		}
		res, err = p.Notify(context.Background(), &channel.NotifyRequest{Channel: testChannel(), Query: good()})
		if err != nil || res.Paid == nil {
			t.Fatalf("query: res = %+v err = %v", res, err)
		}
	})
}

func TestQueryAndClose(t *testing.T) {
	p := newPlugin()
	paid, err := p.Query(context.Background(), testChannel(), testOrder())
	if err != nil || paid != nil {
		t.Fatalf("默认应为未支付: %+v %v", paid, err)
	}
	paid, err = p.Query(context.Background(), testChannel("query_paid", "1"), testOrder())
	if err != nil || paid == nil || paid.Amount != 1230 || paid.APITradeNo != "MOCK2026121110000000001" {
		t.Fatalf("paid = %+v err = %v", paid, err)
	}
	if err := p.Close(context.Background(), testChannel(), testOrder()); err != nil {
		t.Fatal(err)
	}
}

func TestRefund(t *testing.T) {
	p := newPlugin()
	cases := []struct {
		name      string
		cfg       []string
		reason    string
		want      channel.RefundStatus
		wantQuery channel.RefundStatus
	}{
		{name: "默认成功", want: channel.StatusSuccess, wantQuery: channel.StatusSuccess},
		{name: "配置失败", cfg: []string{"refund_result", "fail"}, want: channel.StatusFailed, wantQuery: channel.StatusFailed},
		{name: "处理中→查询成功", cfg: []string{"refund_result", "processing"}, want: channel.StatusProcessing, wantQuery: channel.StatusSuccess},
		{name: "处理中→查询失败", cfg: []string{"refund_result", "processing", "refund_query_result", "fail"}, want: channel.StatusProcessing, wantQuery: channel.StatusFailed},
		{name: "处理中→仍处理中", cfg: []string{"refund_result", "processing", "refund_query_result", "processing"}, want: channel.StatusProcessing, wantQuery: channel.StatusProcessing},
		{name: "单笔覆盖为失败", reason: "mock:fail 测试补偿", want: channel.StatusFailed, wantQuery: channel.StatusFailed},
		{name: "单笔覆盖为处理中", reason: "mock:processing", want: channel.StatusProcessing, wantQuery: channel.StatusSuccess},
		{name: "普通原因不受影响", cfg: []string{"refund_result", "fail"}, reason: "买家申请退款", want: channel.StatusFailed, wantQuery: channel.StatusFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &channel.RefundRequest{Channel: testChannel(tc.cfg...), Order: testOrder(), RefundNo: "R1", Amount: 500, Reason: tc.reason}
			res, err := p.Refund(context.Background(), req)
			if err != nil || res.Status != tc.want || res.APIRefundNo != "MOCKRR1" {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			// 幂等：同一退款单号重复请求结果相同。
			again, _ := p.Refund(context.Background(), req)
			if *again != *res {
				t.Errorf("重复请求结果不同: %+v / %+v", res, again)
			}
			q, err := p.RefundQuery(context.Background(), req)
			if err != nil || q.Status != tc.wantQuery {
				t.Fatalf("query = %+v err = %v", q, err)
			}
		})
	}
	var ce *channel.Error
	if _, err := p.Refund(context.Background(), &channel.RefundRequest{Channel: testChannel(), Order: testOrder(), RefundNo: "R1", Amount: 99999}); !errors.As(err, &ce) {
		t.Errorf("超额退款应报错: %v", err)
	}
	if _, err := p.Refund(context.Background(), &channel.RefundRequest{Channel: testChannel(), Order: testOrder(), Amount: 1}); !errors.As(err, &ce) {
		t.Errorf("缺退款单号应报错: %v", err)
	}
}

func TestTransfer(t *testing.T) {
	p := newPlugin()
	cases := []struct {
		name      string
		account   string
		cfg       []string
		want      channel.RefundStatus
		wantQuery channel.RefundStatus
	}{
		{name: "默认成功", account: "user@example.com", want: channel.StatusSuccess, wantQuery: channel.StatusSuccess},
		{name: "fail 前缀", account: "fail-user", want: channel.StatusFailed, wantQuery: channel.StatusFailed},
		{name: "pending 前缀", account: "pending-user", want: channel.StatusProcessing, wantQuery: channel.StatusSuccess},
		{name: "pendingfail 前缀", account: "pendingfail-user", want: channel.StatusProcessing, wantQuery: channel.StatusFailed},
		{name: "pendingforever 前缀", account: "pendingforever-user", want: channel.StatusProcessing, wantQuery: channel.StatusProcessing},
		{name: "配置失败", account: "user", cfg: []string{"transfer_result", "fail"}, want: channel.StatusFailed, wantQuery: channel.StatusFailed},
		{name: "配置处理中", account: "user", cfg: []string{"transfer_result", "processing"}, want: channel.StatusProcessing, wantQuery: channel.StatusSuccess},
		{name: "前缀优先于配置", account: "fail-user", cfg: []string{"transfer_result", "success"}, want: channel.StatusFailed, wantQuery: channel.StatusFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &channel.TransferRequest{Channel: testChannel(tc.cfg...), BizNo: "T1", Type: "alipay", Account: tc.account, Amount: 100}
			res, err := p.Transfer(context.Background(), req)
			if err != nil || res.Status != tc.want || res.APIOrderNo != "MOCKTT1" {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			if (res.Status == channel.StatusSuccess) != !res.PaidAt.IsZero() {
				t.Errorf("只有成功才应有到账时间: %+v", res)
			}
			q, err := p.TransferQuery(context.Background(), req)
			if err != nil || q.Status != tc.wantQuery {
				t.Fatalf("query = %+v err = %v", q, err)
			}
		})
	}
	var ce *channel.Error
	if _, err := p.Transfer(context.Background(), &channel.TransferRequest{Channel: testChannel(), BizNo: "T1", Account: "a"}); !errors.As(err, &ce) {
		t.Errorf("金额为 0 应报错: %v", err)
	}
}

func TestBalance(t *testing.T) {
	p := newPlugin()
	if amt, err := p.Balance(context.Background(), testChannel()); err != nil || amt != 1000000 {
		t.Fatalf("amt = %d err = %v", amt, err)
	}
	if amt, err := p.Balance(context.Background(), testChannel("balance", "12.5")); err != nil || amt != 1250 {
		t.Fatalf("amt = %d err = %v", amt, err)
	}
	if _, err := p.Balance(context.Background(), testChannel("balance", "abc")); err == nil {
		t.Fatal("非法余额应报错")
	}
}

func TestComplaints(t *testing.T) {
	p := newPlugin()
	ch := testChannel()
	ctx := context.Background()
	list, err := p.ListComplaints(ctx, ch, time.Time{}, time.Time{})
	if err != nil || len(list) != 3 {
		t.Fatalf("list = %+v err = %v", list, err)
	}
	if list[0].ThirdID != "MOCKC0001" || list[0].Status != 0 || list[0].Amount != 9900 {
		t.Errorf("list[0] = %+v", list[0])
	}
	// 时间窗口过滤：只取最近 24 小时。
	recent, _ := p.ListComplaints(ctx, ch, fixedNow.Add(-24*time.Hour), fixedNow)
	if len(recent) != 1 || recent[0].ThirdID != "MOCKC0001" {
		t.Errorf("recent = %+v", recent)
	}

	if err := p.ReplyComplaint(ctx, ch, "MOCKC0001", "已为您办理退款", []string{"https://img.example.com/1.png"}); err != nil {
		t.Fatal(err)
	}
	list, _ = p.ListComplaints(ctx, ch, time.Time{}, time.Time{})
	if list[0].Status != 1 || list[0].Detail["replies"] == nil {
		t.Errorf("回复后应为处理中并带回复记录: %+v", list[0])
	}
	if r := p.Replies(ch, "MOCKC0001"); len(r) != 1 || r[0].Content != "已为您办理退款" || !r[0].At.Equal(fixedNow) {
		t.Errorf("replies = %+v", r)
	}
	if err := p.CompleteComplaint(ctx, ch, "MOCKC0001"); err != nil {
		t.Fatal(err)
	}
	if err := p.CompleteComplaint(ctx, ch, "MOCKC0001"); err != nil {
		t.Fatalf("重复完结应无副作用: %v", err)
	}
	list, _ = p.ListComplaints(ctx, ch, time.Time{}, time.Time{})
	if list[0].Status != 2 {
		t.Errorf("完结后状态 = %d", list[0].Status)
	}
	var ce *channel.Error
	if err := p.ReplyComplaint(ctx, ch, "MOCKC0001", "再说一句", nil); !errors.As(err, &ce) {
		t.Errorf("已完结的投诉不能再回复: %v", err)
	}
	if err := p.ReplyComplaint(ctx, ch, "NOPE", "x", nil); !errors.As(err, &ce) {
		t.Errorf("不存在的投诉应报错: %v", err)
	}
	if err := p.ReplyComplaint(ctx, ch, "MOCKC0002", "", nil); !errors.As(err, &ce) {
		t.Errorf("空回复应报错: %v", err)
	}
	if err := p.CompleteComplaint(ctx, ch, "NOPE"); !errors.As(err, &ce) {
		t.Errorf("不存在的投诉应报错: %v", err)
	}

	// 不同通道的处理记录互不影响。
	other := testChannel()
	other.ID = 10
	list, _ = p.ListComplaints(ctx, other, time.Time{}, time.Time{})
	if list[0].Status != 0 {
		t.Errorf("其它通道不应受影响: %+v", list[0])
	}
}

func TestComplaintsFromConfig(t *testing.T) {
	p := newPlugin()
	ctx := context.Background()
	ch := testChannel("complaints", `[
		{"third_id":"C1","trade_no":"2026121110000000001","kind":"交易纠纷","title":"未发货","content":"请退款","phone":"13800000009","amount":"12.30","status":0,"created_at":"2026-12-10T08:00:00+08:00"},
		{"third_id":"C2","title":"没有时间的投诉","amount":"1"}
	]`)
	list, err := p.ListComplaints(ctx, ch, time.Time{}, time.Time{})
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v err = %v", list, err)
	}
	// 按创建时间倒序：C2 未填时间，取当前时间，排在前面。
	if list[0].ThirdID != "C2" || !list[0].CreatedAt.Equal(fixedNow) || list[1].Amount != 1230 || list[1].TradeNo != "2026121110000000001" {
		t.Errorf("list = %+v", list)
	}
	var ce *channel.Error
	if _, err := p.ListComplaints(ctx, testChannel("complaints", "{bad json"), time.Time{}, time.Time{}); !errors.As(err, &ce) {
		t.Errorf("非法 JSON 应报错: %v", err)
	}
	if _, err := p.ListComplaints(ctx, testChannel("complaints", `[{"title":"x"}]`), time.Time{}, time.Time{}); !errors.As(err, &ce) {
		t.Errorf("缺 third_id 应报错: %v", err)
	}
}

func TestComplaintsConcurrent(t *testing.T) {
	p := newPlugin()
	ch := testChannel()
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = p.ReplyComplaint(ctx, ch, "MOCKC0002", "并发回复", nil)
			_, _ = p.ListComplaints(ctx, ch, time.Time{}, time.Time{})
		}()
	}
	wg.Wait()
	if n := len(p.Replies(ch, "MOCKC0002")); n != 20 {
		t.Errorf("回复数 = %d, want 20", n)
	}
}

func TestInfoAndCapabilities(t *testing.T) {
	p := New(channel.Deps{})
	info := p.Info()
	if info.Name != "mock" || strings.Join(info.PayTypes, ",") != "alipay,wxpay,qqpay,bank" {
		t.Fatalf("info = %+v", info)
	}
	caps := channel.CapsOf(p)
	if !caps.Query || !caps.Refund || !caps.Close || !caps.Transfer || !caps.Complaint {
		t.Errorf("caps = %+v", caps)
	}
	if _, ok := any(p).(channel.RefundQuerier); !ok {
		t.Error("应实现 RefundQuerier")
	}
}

func BenchmarkSignNotify(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		SignNotify(testSecret, "2026121110000000001", 1230, "MOCK2026121110000000001", "buyer")
	}
}

func BenchmarkNotifyVerify(b *testing.B) {
	p := newPlugin()
	ch := testChannel()
	v := SignNotify(testSecret, "2026121110000000001", 1230, "MOCK2026121110000000001", "buyer")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Form: v}); err != nil {
			b.Fatal(err)
		}
	}
}
