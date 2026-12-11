package wxpay

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

// 付款码支付（被扫）在结果未知时的处理：查单 → 撤销 → 失败或「结果未知」。
// 依据：微信支付 V2「付款码支付」业务流程（https://pay.weixin.qq.com/wiki/doc/api/micropay.php?chapter=5_4）、
// 提交付款码支付错误码（chapter=9_10&index=1）与撤销订单（chapter=9_11&index=3）。

// lossyTransport 把指定路径的请求照常发给上游，但丢弃应答、返回网络错误（模拟请求已送达而应答丢失）。
type lossyTransport struct {
	base http.RoundTripper
	mu   sync.Mutex
	lose map[string]int // 路径 → 剩余丢弃次数
}

func (t *lossyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(r)
	t.mu.Lock()
	defer t.mu.Unlock()
	if err == nil && t.lose[r.URL.Path] > 0 {
		t.lose[r.URL.Path]--
		resp.Body.Close()
		return nil, errors.New("connection reset by peer")
	}
	return resp, err
}

func scanReq(ch *channel.Channel) *channel.PayRequest {
	return &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodScan, AuthCode: "134567890123456789"}
}

func scanPaid() map[string]string {
	return map[string]string{"transaction_id": "4200000000202612110000000001", "openid": "oUser1", "total_fee": "1230",
		"time_end": "20261211100005", "trade_state": "SUCCESS"}
}

func wxFail(code, msg string) map[string]string {
	return map[string]string{"result_code": "FAIL", "err_code": code, "err_code_des": msg}
}

func countPath(s *wxServer, path string) int {
	n := 0
	for _, p := range strings.Split(s.paths(), ",") {
		if p == path {
			n++
		}
	}
	return n
}

func wantPaid(t *testing.T, res *channel.PayResult, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if res == nil || res.Paid == nil || res.Paid.APITradeNo != "4200000000202612110000000001" || res.Paid.Amount != 1230 {
		t.Fatalf("res = %+v", res)
	}
}

// wantReversedFailure：撤销成功后返回可展示的失败（不是「结果未知」）。
func wantReversedFailure(t *testing.T, err error) {
	t.Helper()
	var ce *channel.Error
	if !errors.As(err, &ce) || errors.Is(err, channel.ErrPayUnknown) {
		t.Fatalf("err = %v，want 已撤销的 *channel.Error", err)
	}
	if !strings.Contains(ce.Msg, "撤销") {
		t.Errorf("提示应说明订单已撤销: %s", ce.Msg)
	}
}

func wantUnknown(t *testing.T, err error) {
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
	t.Run("micropay 应答丢失后查单成功", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/micropay", func(map[string]string) map[string]string { return scanPaid() })
		s.on("/pay/orderquery", func(map[string]string) map[string]string { return scanPaid() })
		lt := &lossyTransport{base: s.srv.Client().Transport, lose: map[string]int{"/pay/micropay": 1}}
		p := newPlugin(&http.Client{Transport: lt})
		res, err := p.Submit(context.Background(), scanReq(testChannel(s.srv.URL)))
		wantPaid(t, res, err)
		if got := s.paths(); got != "/pay/micropay,/pay/orderquery" {
			t.Errorf("调用序列 = %s", got)
		}
	})
	t.Run("SYSTEMERROR 后查单成功", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/micropay", func(map[string]string) map[string]string { return wxFail("SYSTEMERROR", "系统超时") })
		s.on("/pay/orderquery", func(map[string]string) map[string]string { return scanPaid() })
		p := newPlugin(s.srv.Client())
		res, err := p.Submit(context.Background(), scanReq(testChannel(s.srv.URL)))
		wantPaid(t, res, err)
	})
	t.Run("查单出错（订单不存在、系统错误、应答丢失）后继续轮询并成功", func(t *testing.T) {
		s := newWxServer(t)
		n := 0
		s.on("/pay/micropay", func(map[string]string) map[string]string {
			return wxFail("USERPAYING", "需要用户输入支付密码")
		})
		s.on("/pay/orderquery", func(map[string]string) map[string]string {
			n++
			switch n {
			case 1: // 应答被丢弃
				return map[string]string{"trade_state": "USERPAYING"}
			case 2:
				return wxFail("ORDERNOTEXIST", "此交易订单号不存在")
			case 3:
				return wxFail("SYSTEMERROR", "系统错误")
			case 4:
				return map[string]string{"trade_state": "USERPAYING"}
			}
			return scanPaid()
		})
		// 第一次查单的应答丢失（网络错误），第二、三次查单返回错误，之后仍在支付中，最后成功。
		lt := &lossyTransport{base: s.srv.Client().Transport, lose: map[string]int{"/pay/orderquery": 1}}
		p := newPlugin(&http.Client{Transport: lt})
		res, err := p.Submit(context.Background(), scanReq(testChannel(s.srv.URL)))
		wantPaid(t, res, err)
		if countPath(s, "/secapi/pay/reverse") != 0 {
			t.Error("支付成功不应撤销")
		}
	})
	t.Run("轮询总时长到上限后撤销成功", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/micropay", func(map[string]string) map[string]string {
			return wxFail("USERPAYING", "需要用户输入支付密码")
		})
		s.on("/pay/orderquery", func(map[string]string) map[string]string { return map[string]string{"trade_state": "USERPAYING"} })
		s.on("/secapi/pay/reverse", func(map[string]string) map[string]string { return map[string]string{"recall": "N"} })
		p := newPlugin(s.srv.Client())
		p.scanAttempts, p.scanTimeout = 1_000_000, 50*time.Millisecond
		start := time.Now()
		_, err := p.Submit(context.Background(), scanReq(certChannel(t, s.srv.URL)))
		wantReversedFailure(t, err)
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("轮询没有受总时长限制: %v", d)
		}
		if countPath(s, "/secapi/pay/reverse") != 1 || countPath(s, "/pay/orderquery") < 1 {
			t.Errorf("调用序列 = %s", s.paths())
		}
	})
	for _, state := range []string{"CLOSED", "PAYERROR", "REVOKED"} {
		t.Run("终态 "+state+" 也撤销", func(t *testing.T) {
			s := newWxServer(t)
			s.on("/pay/micropay", func(map[string]string) map[string]string {
				return wxFail("USERPAYING", "需要用户输入支付密码")
			})
			s.on("/pay/orderquery", func(map[string]string) map[string]string { return map[string]string{"trade_state": state} })
			s.on("/secapi/pay/reverse", func(map[string]string) map[string]string { return map[string]string{"recall": "N"} })
			p := newPlugin(s.srv.Client())
			_, err := p.Submit(context.Background(), scanReq(certChannel(t, s.srv.URL)))
			wantReversedFailure(t, err)
			if got := s.paths(); got != "/pay/micropay,/pay/orderquery,/secapi/pay/reverse" {
				t.Errorf("调用序列 = %s", got)
			}
		})
	}
	t.Run("撤销返回错误：结果未知", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/micropay", func(map[string]string) map[string]string { return wxFail("SYSTEMERROR", "系统超时") })
		s.on("/pay/orderquery", func(map[string]string) map[string]string { return map[string]string{"trade_state": "PAYERROR"} })
		s.on("/secapi/pay/reverse", func(map[string]string) map[string]string { return wxFail("REVERSE_EXPIRE", "订单无法撤销") })
		p := newPlugin(s.srv.Client())
		_, err := p.Submit(context.Background(), scanReq(certChannel(t, s.srv.URL)))
		wantUnknown(t, err)
	})
	t.Run("撤销一直 recall=Y：次数用尽后结果未知", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/micropay", func(map[string]string) map[string]string {
			return wxFail("USERPAYING", "需要用户输入支付密码")
		})
		s.on("/pay/orderquery", func(map[string]string) map[string]string { return map[string]string{"trade_state": "USERPAYING"} })
		s.on("/secapi/pay/reverse", func(map[string]string) map[string]string {
			return map[string]string{"result_code": "FAIL", "err_code": "SYSTEMERROR", "err_code_des": "系统错误", "recall": "Y"}
		})
		p := newPlugin(s.srv.Client())
		p.scanAttempts = 2
		_, err := p.Submit(context.Background(), scanReq(certChannel(t, s.srv.URL)))
		wantUnknown(t, err)
		if n := countPath(s, "/secapi/pay/reverse"); n != p.reverseAttempts || n < 2 {
			t.Errorf("撤销次数 = %d, want %d", n, p.reverseAttempts)
		}
	})
	t.Run("撤销成功但 recall=Y：再次撤销", func(t *testing.T) {
		s := newWxServer(t)
		n := 0
		s.on("/pay/micropay", func(map[string]string) map[string]string {
			return wxFail("USERPAYING", "需要用户输入支付密码")
		})
		s.on("/pay/orderquery", func(map[string]string) map[string]string { return map[string]string{"trade_state": "USERPAYING"} })
		s.on("/secapi/pay/reverse", func(map[string]string) map[string]string {
			n++
			if n == 1 {
				return map[string]string{"recall": "Y"}
			}
			return map[string]string{"recall": "N"}
		})
		p := newPlugin(s.srv.Client())
		p.scanAttempts = 1
		_, err := p.Submit(context.Background(), scanReq(certChannel(t, s.srv.URL)))
		wantReversedFailure(t, err)
		if n != 2 {
			t.Errorf("撤销次数 = %d", n)
		}
	})
	t.Run("没有 API 证书：无法撤销，结果未知", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/micropay", func(map[string]string) map[string]string {
			return wxFail("USERPAYING", "需要用户输入支付密码")
		})
		s.on("/pay/orderquery", func(map[string]string) map[string]string { return map[string]string{"trade_state": "USERPAYING"} })
		p := newPlugin(s.srv.Client())
		p.scanAttempts = 1
		_, err := p.Submit(context.Background(), scanReq(testChannel(s.srv.URL)))
		wantUnknown(t, err)
		if countPath(s, "/secapi/pay/reverse") != 0 {
			t.Errorf("调用序列 = %s", s.paths())
		}
	})
	t.Run("原请求被取消后撤销仍执行", func(t *testing.T) {
		s := newWxServer(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		s.on("/pay/micropay", func(map[string]string) map[string]string {
			return wxFail("USERPAYING", "需要用户输入支付密码")
		})
		s.on("/pay/orderquery", func(map[string]string) map[string]string {
			cancel() // 收银台断开
			return map[string]string{"trade_state": "USERPAYING"}
		})
		s.on("/secapi/pay/reverse", func(map[string]string) map[string]string { return map[string]string{"recall": "N"} })
		p := newPlugin(s.srv.Client())
		p.scanAttempts = 1_000_000
		_, err := p.Submit(ctx, scanReq(certChannel(t, s.srv.URL)))
		wantReversedFailure(t, err)
		if countPath(s, "/secapi/pay/reverse") != 1 {
			t.Errorf("调用序列 = %s", s.paths())
		}
	})
	t.Run("明确失败不查单不撤销", func(t *testing.T) {
		s := newWxServer(t)
		s.on("/pay/micropay", func(map[string]string) map[string]string { return wxFail("NOTENOUGH", "余额不足") })
		p := newPlugin(s.srv.Client())
		_, err := p.Submit(context.Background(), scanReq(certChannel(t, s.srv.URL)))
		var ce *channel.Error
		if !errors.As(err, &ce) || ce.Code != "NOTENOUGH" || errors.Is(err, channel.ErrPayUnknown) {
			t.Fatalf("err = %v", err)
		}
		if got := s.paths(); got != "/pay/micropay" {
			t.Errorf("调用序列 = %s", got)
		}
	})
}
