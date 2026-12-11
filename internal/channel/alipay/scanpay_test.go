package alipay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

// 付款码支付（alipay.trade.pay）在结果未知时的处理：查单 → 撤销（alipay.trade.cancel）→ 失败或「结果未知」。

// lossyTransport 把指定 method 的请求照常发给网关，但丢弃应答、返回网络错误（模拟请求已送达而应答丢失）。
type lossyTransport struct {
	base http.RoundTripper
	mu   sync.Mutex
	lose map[string]int // 接口名 → 剩余丢弃次数
}

func (t *lossyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	form, _ := url.ParseQuery(string(raw))
	resp, err := t.base.RoundTrip(r)
	t.mu.Lock()
	defer t.mu.Unlock()
	if m := form.Get("method"); err == nil && t.lose[m] > 0 {
		t.lose[m]--
		resp.Body.Close()
		return nil, errors.New("connection reset by peer")
	}
	return resp, err
}

const (
	scanPaidNode = `{"code":"10000","msg":"Success","trade_no":"2026121122001400001000000002","out_trade_no":"2026121110000000001","buyer_user_id":"2088102100000001","total_amount":"12.30","gmt_payment":"2026-12-11 10:00:05","send_pay_date":"2026-12-11 10:00:05","trade_status":"TRADE_SUCCESS"}`
	scanWaiting  = `{"code":"10003","msg":"order success pay inprocess","trade_no":"2026121122001400001000000002","out_trade_no":"2026121110000000001"}`
	queryWaiting = `{"code":"10000","msg":"Success","trade_status":"WAIT_BUYER_PAY"}`
	cancelOK     = `{"code":"10000","msg":"Success","trade_no":"2026121122001400001000000002","out_trade_no":"2026121110000000001","retry_flag":"N","action":"close"}`
)

func scanReq(ch *channel.Channel) *channel.PayRequest {
	return &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodScan, AuthCode: "281234567890123456"}
}

func countMethod(g *gateway, m string) int {
	n := 0
	for _, x := range g.methods() {
		if x == m {
			n++
		}
	}
	return n
}

func wantScanPaid(t *testing.T, res *channel.PayResult, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res == nil || res.Paid == nil || res.Paid.APITradeNo != "2026121122001400001000000002" || res.Paid.Amount != 1230 {
		t.Fatalf("res = %+v", res)
	}
}

func wantCancelledFailure(t *testing.T, err error) {
	t.Helper()
	var ce *channel.Error
	if !errors.As(err, &ce) || errors.Is(err, channel.ErrPayUnknown) {
		t.Fatalf("err = %v，want 已撤销的 *channel.Error", err)
	}
	if !strings.Contains(ce.Msg, "撤销") {
		t.Errorf("提示应说明交易已撤销: %s", ce.Msg)
	}
}

func wantPayUnknown(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, channel.ErrPayUnknown) {
		t.Fatalf("err = %v，want ErrPayUnknown", err)
	}
	var ce *channel.Error
	if errors.As(err, &ce) {
		t.Fatalf("结果未知不能是可展示的失败: %v", err)
	}
}

func TestScanPayUnknownOutcome(t *testing.T) {
	t.Run("trade.pay 应答丢失后查单成功", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(gwCall) string { return scanPaidNode })
		g.on("alipay.trade.query", func(gwCall) string { return scanPaidNode })
		lt := &lossyTransport{base: g.srv.Client().Transport, lose: map[string]int{"alipay.trade.pay": 1}}
		p := newPlugin(&http.Client{Transport: lt})
		res, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
		wantScanPaid(t, res, err)
		if got := strings.Join(g.methods(), ","); got != "alipay.trade.pay,alipay.trade.query" {
			t.Errorf("调用序列 = %s", got)
		}
	})
	for name, node := range map[string]string{
		"20000":            `{"code":"20000","msg":"Service Currently Unavailable","sub_code":"isp.unknow-error","sub_msg":"系统繁忙"}`,
		"ACQ.SYSTEM_ERROR": `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.SYSTEM_ERROR","sub_msg":"系统错误"}`,
	} {
		t.Run(name+" 后查单成功", func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.trade.pay", func(gwCall) string { return node })
			g.on("alipay.trade.query", func(gwCall) string { return scanPaidNode })
			p := newPlugin(g.srv.Client())
			res, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
			wantScanPaid(t, res, err)
		})
	}
	t.Run("查单出错（交易不存在、系统错误、应答丢失）后继续轮询并成功", func(t *testing.T) {
		g := newGateway(t)
		n := 0
		g.on("alipay.trade.pay", func(gwCall) string { return scanWaiting })
		g.on("alipay.trade.query", func(gwCall) string {
			n++
			switch n {
			case 1: // 应答被丢弃
				return queryWaiting
			case 2:
				return `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_NOT_EXIST","sub_msg":"交易不存在"}`
			case 3:
				return `{"code":"20000","msg":"Service Currently Unavailable","sub_code":"isp.unknow-error","sub_msg":"系统繁忙"}`
			case 4:
				return queryWaiting
			}
			return scanPaidNode
		})
		lt := &lossyTransport{base: g.srv.Client().Transport, lose: map[string]int{"alipay.trade.query": 1}}
		p := newPlugin(&http.Client{Transport: lt})
		res, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
		wantScanPaid(t, res, err)
		if countMethod(g, "alipay.trade.cancel") != 0 {
			t.Error("支付成功不应撤销")
		}
	})
	t.Run("轮询总时长到上限后撤销成功", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(gwCall) string { return scanWaiting })
		g.on("alipay.trade.query", func(gwCall) string { return queryWaiting })
		g.on("alipay.trade.cancel", func(gwCall) string { return cancelOK })
		p := newPlugin(g.srv.Client())
		p.scanAttempts, p.scanTimeout = 1_000_000, 50*time.Millisecond
		start := time.Now()
		_, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
		wantCancelledFailure(t, err)
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("轮询没有受总时长限制: %v", d)
		}
		if countMethod(g, "alipay.trade.cancel") != 1 {
			t.Errorf("调用序列 = %v", g.methods())
		}
	})
	t.Run("终态 TRADE_CLOSED 也撤销", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(gwCall) string { return scanWaiting })
		g.on("alipay.trade.query", func(gwCall) string { return `{"code":"10000","msg":"Success","trade_status":"TRADE_CLOSED"}` })
		g.on("alipay.trade.cancel", func(gwCall) string { return cancelOK })
		p := newPlugin(g.srv.Client())
		_, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
		wantCancelledFailure(t, err)
		if got := strings.Join(g.methods(), ","); got != "alipay.trade.pay,alipay.trade.query,alipay.trade.cancel" {
			t.Errorf("调用序列 = %s", got)
		}
		if biz := g.last().Biz; biz["out_trade_no"] != "2026121110000000001" {
			t.Errorf("撤销参数 = %v", biz)
		}
	})
	t.Run("撤销返回明确失败：结果未知", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(gwCall) string { return scanWaiting })
		g.on("alipay.trade.query", func(gwCall) string { return queryWaiting })
		g.on("alipay.trade.cancel", func(gwCall) string {
			return `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_CANCEL_TIME_OUT","sub_msg":"超过撤销时间范围","retry_flag":"N"}`
		})
		p := newPlugin(g.srv.Client())
		p.scanAttempts = 1
		_, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
		wantPayUnknown(t, err)
		if n := countMethod(g, "alipay.trade.cancel"); n != 1 {
			t.Errorf("retry_flag=N 不应重试撤销，实际 %d 次", n)
		}
	})
	t.Run("撤销一直要求重试：次数用尽后结果未知", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(gwCall) string { return scanWaiting })
		g.on("alipay.trade.query", func(gwCall) string { return queryWaiting })
		g.on("alipay.trade.cancel", func(gwCall) string {
			return `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.SYSTEM_ERROR","sub_msg":"系统错误","retry_flag":"Y"}`
		})
		p := newPlugin(g.srv.Client())
		p.scanAttempts = 1
		_, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
		wantPayUnknown(t, err)
		if n := countMethod(g, "alipay.trade.cancel"); n != p.cancelAttempts || n < 2 {
			t.Errorf("撤销次数 = %d, want %d", n, p.cancelAttempts)
		}
	})
	t.Run("撤销成功但 retry_flag=Y：再次撤销", func(t *testing.T) {
		g := newGateway(t)
		n := 0
		g.on("alipay.trade.pay", func(gwCall) string { return scanWaiting })
		g.on("alipay.trade.query", func(gwCall) string { return queryWaiting })
		g.on("alipay.trade.cancel", func(gwCall) string {
			n++
			if n == 1 {
				return `{"code":"10000","msg":"Success","retry_flag":"Y"}`
			}
			return cancelOK
		})
		p := newPlugin(g.srv.Client())
		p.scanAttempts = 1
		_, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
		wantCancelledFailure(t, err)
		if n != 2 {
			t.Errorf("撤销次数 = %d", n)
		}
	})
	t.Run("撤销应答丢失：重试后成功", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(gwCall) string { return scanWaiting })
		g.on("alipay.trade.query", func(gwCall) string { return queryWaiting })
		g.on("alipay.trade.cancel", func(gwCall) string { return cancelOK })
		lt := &lossyTransport{base: g.srv.Client().Transport, lose: map[string]int{"alipay.trade.cancel": 1}}
		p := newPlugin(&http.Client{Transport: lt})
		p.scanAttempts = 1
		_, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
		wantCancelledFailure(t, err)
		if n := countMethod(g, "alipay.trade.cancel"); n != 2 {
			t.Errorf("撤销次数 = %d", n)
		}
	})
	t.Run("原请求被取消后撤销仍执行", func(t *testing.T) {
		g := newGateway(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		g.on("alipay.trade.pay", func(gwCall) string { return scanWaiting })
		g.on("alipay.trade.query", func(gwCall) string {
			cancel() // 收银台断开
			return queryWaiting
		})
		g.on("alipay.trade.cancel", func(gwCall) string { return cancelOK })
		p := newPlugin(g.srv.Client())
		p.scanAttempts = 1_000_000
		_, err := p.Submit(ctx, scanReq(keyChannel(g.srv.URL)))
		wantCancelledFailure(t, err)
		if countMethod(g, "alipay.trade.cancel") != 1 {
			t.Errorf("调用序列 = %v", g.methods())
		}
	})
	t.Run("明确失败不查单不撤销", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(gwCall) string {
			return `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.BUYER_BALANCE_NOT_ENOUGH","sub_msg":"买家余额不足"}`
		})
		p := newPlugin(g.srv.Client())
		_, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
		var ce *channel.Error
		if !errors.As(err, &ce) || ce.Code != "ACQ.BUYER_BALANCE_NOT_ENOUGH" || errors.Is(err, channel.ErrPayUnknown) {
			t.Fatalf("err = %v", err)
		}
		if got := strings.Join(g.methods(), ","); got != "alipay.trade.pay" {
			t.Errorf("调用序列 = %s", got)
		}
	})
}
