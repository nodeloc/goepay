package mock

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/money"
)

func share(account string, amount int64) channel.PSShare {
	return channel.PSShare{Receiver: channel.PSReceiver{Type: channel.PSMerchant, Account: account}, Amount: money.Amount(amount)}
}

func shareReq(ch *channel.Channel, shareNo string, receivers ...channel.PSShare) *channel.ProfitShareRequest {
	o := testOrder()
	o.APITradeNo = "MOCK2026121110000000001"
	return &channel.ProfitShareRequest{Channel: ch, Order: o, ShareNo: shareNo, Receivers: receivers}
}

func TestShareReceivers(t *testing.T) {
	p := newPlugin()
	ctx := context.Background()
	ch := testChannel()
	other := testChannel()
	other.ID = 10
	r := channel.PSReceiver{Type: channel.PSMerchant, Account: "1900000002", Name: "示例商户"}
	if err := p.AddReceiver(ctx, ch, r); err != nil {
		t.Fatal(err)
	}
	if err := p.AddReceiver(ctx, ch, r); err != nil {
		t.Fatalf("重复登记应视为成功: %v", err)
	}
	if err := p.AddReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSPersonalOpenID, Account: "oUser1"}); err != nil {
		t.Fatal(err)
	}
	var ce *channel.Error
	if err := p.AddReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSMerchant, Account: "fail-1"}); !errors.As(err, &ce) || ce.Code != "MOCK_RECEIVER_INVALID" {
		t.Errorf("err = %v", err)
	}
	if err := p.AddReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSMerchant}); !errors.As(err, &ce) {
		t.Errorf("err = %v", err)
	}
	got := p.ShareReceivers(ch)
	if len(got) != 2 || got[0].Account != "1900000002" || got[0].Name != "示例商户" || got[1].Account != "oUser1" {
		t.Errorf("receivers = %+v", got)
	}
	if len(p.ShareReceivers(other)) != 0 {
		t.Error("不同通道的接收方应互不影响")
	}
	if err := p.DeleteReceiver(ctx, ch, r); err != nil {
		t.Fatal(err)
	}
	if err := p.DeleteReceiver(ctx, ch, r); err != nil {
		t.Fatalf("重复解除应视为成功: %v", err)
	}
	if err := p.DeleteReceiver(ctx, ch, channel.PSReceiver{}); !errors.As(err, &ce) {
		t.Errorf("err = %v", err)
	}
	if got := p.ShareReceivers(ch); len(got) != 1 || got[0].Account != "oUser1" {
		t.Errorf("receivers = %+v", got)
	}
}

func TestProfitShare(t *testing.T) {
	const (
		ok, pending, failed = channel.StatusSuccess, channel.StatusProcessing, channel.StatusFailed
	)
	cases := []struct {
		name       string
		accounts   []string
		want       channel.RefundStatus
		wantItems  []channel.RefundStatus
		query      channel.RefundStatus
		queryItems []channel.RefundStatus
	}{
		{"全部成功", []string{"a1", "a2"}, ok, []channel.RefundStatus{ok, ok}, ok, []channel.RefundStatus{ok, ok}},
		{"部分失败仍算成功", []string{"a1", "fail-2"}, ok, []channel.RefundStatus{ok, failed}, ok, []channel.RefundStatus{ok, failed}},
		{"全部失败", []string{"fail-1", "fail-2"}, failed, []channel.RefundStatus{failed, failed}, failed, []channel.RefundStatus{failed, failed}},
		{"处理中→查询成功", []string{"a1", "pending-2"}, pending, []channel.RefundStatus{ok, pending}, ok, []channel.RefundStatus{ok, ok}},
		{"处理中→查询失败", []string{"pendingfail-1"}, pending, []channel.RefundStatus{pending}, failed, []channel.RefundStatus{failed}},
		{"一直处理中", []string{"a1", "pendingforever-2"}, pending, []channel.RefundStatus{ok, pending}, pending, []channel.RefundStatus{ok, pending}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPlugin()
			ctx := context.Background()
			ch := testChannel()
			var receivers []channel.PSShare
			for _, a := range tc.accounts {
				receivers = append(receivers, share(a, 100))
			}
			req := shareReq(ch, "P1", receivers...)
			check := func(stage string, res *channel.ProfitShareResult, err error, want channel.RefundStatus, items []channel.RefundStatus) {
				t.Helper()
				if err != nil || res.Status != want || res.APIShareNo != "MOCKPP1" || len(res.Receivers) != len(items) {
					t.Fatalf("%s: res = %+v err = %v", stage, res, err)
				}
				for i, st := range items {
					if got := res.Receivers[i]; got.Status != st || got.Account != tc.accounts[i] || got.Amount != 100 || (st == failed) != (got.Msg != "") {
						t.Errorf("%s: 接收方 %d = %+v, want status %d", stage, i, got, st)
					}
				}
				if (want == failed) != (res.Msg != "") && want != ok {
					t.Errorf("%s: Msg = %q", stage, res.Msg)
				}
			}
			res, err := p.ProfitShare(ctx, req)
			check("分账", res, err, tc.want, tc.wantItems)
			// 幂等：同一分账单号重复请求得到相同结果，且只记一笔。
			res, err = p.ProfitShare(ctx, req)
			check("重复分账", res, err, tc.want, tc.wantItems)
			res, err = p.ProfitShareQuery(ctx, shareReq(ch, "P1"))
			check("查询", res, err, tc.query, tc.queryItems)
			rec, ok := p.Share(ch, "P1")
			if !ok || rec.TradeNo != "2026121110000000001" || len(rec.Receivers) != len(tc.accounts) || rec.Finish {
				t.Errorf("record = %+v", rec)
			}
		})
	}
}

func TestProfitShareIdempotentKeepsFirstRequest(t *testing.T) {
	p := newPlugin()
	ctx := context.Background()
	ch := testChannel()
	if _, err := p.ProfitShare(ctx, shareReq(ch, "P1", share("a1", 100))); err != nil {
		t.Fatal(err)
	}
	// 同一单号换了接收方再请求：仍返回首次请求的结果，记录不被覆盖。
	res, err := p.ProfitShare(ctx, shareReq(ch, "P1", share("fail-9", 999)))
	if err != nil || res.Status != channel.StatusSuccess || res.Receivers[0].Account != "a1" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if rec, _ := p.Share(ch, "P1"); len(rec.Receivers) != 1 || rec.Receivers[0].Amount != 100 {
		t.Errorf("record = %+v", rec)
	}
	// 返回的记录是副本，修改它不影响插件内部状态。
	rec, _ := p.Share(ch, "P1")
	rec.Receivers[0].Amount = 1
	if again, _ := p.Share(ch, "P1"); again.Receivers[0].Amount != 100 {
		t.Error("Share 应返回副本")
	}
	if _, ok := p.Share(ch, "nope"); ok {
		t.Error("不存在的分账单不应返回记录")
	}
}

func TestProfitShareValidation(t *testing.T) {
	p := newPlugin()
	ctx := context.Background()
	ch := testChannel()
	var ce *channel.Error
	for name, req := range map[string]*channel.ProfitShareRequest{
		"空请求":    nil,
		"缺分账单号":  shareReq(ch, "", share("a1", 100)),
		"没有接收方":  shareReq(ch, "P1"),
		"金额为 0":  shareReq(ch, "P1", share("a1", 0)),
		"账号为空":   shareReq(ch, "P1", share("", 100)),
		"超过订单金额": shareReq(ch, "P1", share("a1", 1000), share("a2", 231)),
		"缺订单":    {Channel: ch, ShareNo: "P1", Receivers: []channel.PSShare{share("a1", 100)}},
	} {
		if res, err := p.ProfitShare(ctx, req); !errors.As(err, &ce) || res != nil {
			t.Errorf("%s: res = %+v err = %v", name, res, err)
		}
	}
	if _, ok := p.Share(ch, "P1"); ok {
		t.Error("校验失败的请求不应留下记录")
	}
	if _, err := p.ProfitShareQuery(ctx, shareReq(ch, "")); !errors.As(err, &ce) {
		t.Errorf("err = %v", err)
	}
}

func TestProfitShareQueryWithoutRecord(t *testing.T) {
	p := newPlugin()
	ctx := context.Background()
	ch := testChannel()
	// 没有记录也没有接收方：处理中并说明原因。
	res, err := p.ProfitShareQuery(ctx, shareReq(ch, "P404"))
	if err != nil || res.Status != channel.StatusProcessing || res.Msg == "" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	// 没有记录但请求带了接收方（进程重启后的情形）：按请求计算。
	res, err = p.ProfitShareQuery(ctx, shareReq(ch, "P404", share("pending-1", 100)))
	if err != nil || res.Status != channel.StatusSuccess || len(res.Receivers) != 1 {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

func TestProfitShareFinish(t *testing.T) {
	p := newPlugin()
	ctx := context.Background()
	ch := testChannel()
	o := testOrder()
	if p.ShareFinished(ch, o.TradeNo) {
		t.Fatal("初始不应为已完结")
	}
	if _, err := p.ProfitShare(ctx, shareReq(ch, "P1", share("a1", 100))); err != nil {
		t.Fatal(err)
	}
	if err := p.ProfitShareFinish(ctx, ch, o, "PF1"); err != nil {
		t.Fatal(err)
	}
	if err := p.ProfitShareFinish(ctx, ch, o, "PF1"); err != nil {
		t.Fatalf("同一完结单号重复调用应成功: %v", err)
	}
	var ce *channel.Error
	if err := p.ProfitShareFinish(ctx, ch, o, "PF2"); !errors.As(err, &ce) || ce.Code != "MOCK_ALREADY_FINISHED" {
		t.Errorf("err = %v", err)
	}
	if err := p.ProfitShareFinish(ctx, ch, nil, "PF1"); !errors.As(err, &ce) {
		t.Errorf("err = %v", err)
	}
	if err := p.ProfitShareFinish(ctx, ch, o, ""); !errors.As(err, &ce) {
		t.Errorf("err = %v", err)
	}
	if !p.ShareFinished(ch, o.TradeNo) {
		t.Error("应为已完结")
	}
	// 完结后新的分账单失败，已有分账单的重复请求不受影响。
	res, err := p.ProfitShare(ctx, shareReq(ch, "P2", share("a1", 100)))
	if err != nil || res.Status != channel.StatusFailed || res.Msg == "" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if _, ok := p.Share(ch, "P2"); ok {
		t.Error("失败的分账单不应记账")
	}
	if res, err := p.ProfitShare(ctx, shareReq(ch, "P1", share("a1", 100))); err != nil || res.Status != channel.StatusSuccess {
		t.Fatalf("res = %+v err = %v", res, err)
	}

	// 分账请求自带 Finish：同样完结订单。
	p2 := newPlugin()
	req := shareReq(ch, "P1", share("a1", 100))
	req.Finish = true
	if _, err := p2.ProfitShare(ctx, req); err != nil {
		t.Fatal(err)
	}
	if rec, _ := p2.Share(ch, "P1"); !rec.Finish || !p2.ShareFinished(ch, o.TradeNo) {
		t.Errorf("record = %+v", rec)
	}
	if res, _ := p2.ProfitShare(ctx, req); res.Status != channel.StatusSuccess {
		t.Errorf("重复请求应返回原结果: %+v", res)
	}
	if res, _ := p2.ProfitShare(ctx, shareReq(ch, "P2", share("a1", 100))); res.Status != channel.StatusFailed {
		t.Errorf("完结后不应再分账: %+v", res)
	}
}

func TestProfitShareReturn(t *testing.T) {
	p := newPlugin()
	ctx := context.Background()
	ch := testChannel()
	ret := func(returnNo, account string, amount int64) *channel.ProfitShareReturnRequest {
		return &channel.ProfitShareReturnRequest{
			Channel: ch, Order: testOrder(), ReturnNo: returnNo, ShareNo: "P1",
			Receiver: channel.PSReceiver{Type: channel.PSMerchant, Account: account}, Amount: money.Amount(amount),
		}
	}
	res, err := p.ProfitShareReturn(ctx, ret("PR1", "a1", 100))
	if err != nil || res.Status != channel.StatusSuccess || res.APIShareNo != "MOCKPRPR1" || len(res.Receivers) != 1 || res.Receivers[0].Amount != 100 {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	res, err = p.ProfitShareReturn(ctx, ret("PR2", "returnfail-1", 50))
	if err != nil || res.Status != channel.StatusFailed || res.Msg == "" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	// 处理中：用相同回退单号再次调用取得最终结果。
	res, err = p.ProfitShareReturn(ctx, ret("PR3", "returnpending-1", 30))
	if err != nil || res.Status != channel.StatusProcessing {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	res, err = p.ProfitShareReturn(ctx, ret("PR3", "returnpending-1", 30))
	if err != nil || res.Status != channel.StatusSuccess {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	// 幂等：同一回退单号只记一笔，金额以首次请求为准。
	if _, err := p.ProfitShareReturn(ctx, ret("PR1", "a1", 999)); err != nil {
		t.Fatal(err)
	}
	got := p.ShareReturns(ch)
	if len(got) != 3 || got[0].ReturnNo != "PR1" || got[0].Amount != 100 || got[0].Calls != 2 || got[0].ShareNo != "P1" || got[2].Calls != 2 {
		t.Errorf("returns = %+v", got)
	}
	var ce *channel.Error
	for name, req := range map[string]*channel.ProfitShareReturnRequest{
		"空请求":   nil,
		"缺回退单号": ret("", "a1", 100),
		"账号为空":  ret("PR9", "", 100),
		"金额为 0": ret("PR9", "a1", 0),
	} {
		if res, err := p.ProfitShareReturn(ctx, req); !errors.As(err, &ce) || res != nil {
			t.Errorf("%s: res = %+v err = %v", name, res, err)
		}
	}
	if len(p.ShareReturns(ch)) != 3 {
		t.Error("校验失败的请求不应留下记录")
	}
}

func TestProfitShareConcurrent(t *testing.T) {
	p := newPlugin()
	ctx := context.Background()
	ch := testChannel()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = p.ProfitShare(ctx, shareReq(ch, "P1", share("a1", 100)))
			_, _ = p.ProfitShareQuery(ctx, shareReq(ch, "P1"))
			_ = p.AddReceiver(ctx, ch, channel.PSReceiver{Type: channel.PSMerchant, Account: "a1"})
			_ = p.ShareReceivers(ch)
		}()
	}
	wg.Wait()
	if rec, ok := p.Share(ch, "P1"); !ok || len(rec.Receivers) != 1 {
		t.Errorf("record = %+v", rec)
	}
	if !channel.CapsOf(p).ProfitShare {
		t.Error("应声明分账能力")
	}
}
