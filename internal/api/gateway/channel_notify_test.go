package gateway_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/stripe"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

var stripeOnce sync.Once

const testWhsec = "whsec_FakeWebhookSecretForGatewayTests"

func stripeEvent(tradeNo string, amount int64) []byte {
	return []byte(`{"id":"evt_gw_1","object":"event","type":"checkout.session.completed","created":` +
		strconv.FormatInt(time.Now().Unix(), 10) + `,"data":{"object":{"id":"cs_test_gw","object":"checkout.session",` +
		`"mode":"payment","status":"complete","payment_status":"paid","client_reference_id":"` + tradeNo +
		`","metadata":{"trade_no":"` + tradeNo + `"},"amount_total":` + strconv.FormatInt(amount, 10) +
		`,"currency":"cny","payment_intent":"pi_test_gw"}}}`)
}

func (e *env) postStripe(path, secret string, body []byte) resp {
	e.t.Helper()
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "." + string(body)))
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Stripe-Signature", "t="+ts+",v1="+hex.EncodeToString(m.Sum(nil)))
	return e.do(req)
}

// 回归（审查 4）：Stripe Webhook 端点只能登记一个固定地址，旧的 /pay/notify/{trade_no} 收不到通知。
// 按通道入口 /pay/notify/ch/{channel_id}：按通道参数验签，订单号取自 metadata.trade_no。
func TestStripeWebhookByChannel(t *testing.T) {
	stripeOnce.Do(func() {
		if _, ok := channel.Get("stripe"); !ok {
			channel.Register(stripe.New(channel.Deps{}))
		}
	})
	e := newEnv(t)
	ch := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) {
		c.Plugin = "stripe"
		c.Config = `{"secret_key":"sk_test_x","webhook_secret":"` + testWhsec + `"}`
	})
	e.a.Trade.InvalidateChannels(e.ctx)
	o := testutil.NewOrder(t, e.a.Pool, e.m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	path := "/pay/notify/ch/" + strconv.FormatInt(ch.ID, 10)

	// 签名错误：400，不入账
	if r := e.postStripe(path, "whsec_wrong", stripeEvent(o.TradeNo, 1000)); r.Status != http.StatusBadRequest {
		t.Fatalf("签名错误：%d %s", r.Status, r.Body)
	}
	// 不关心的事件：2xx
	if r := e.postStripe(path, testWhsec, []byte(`{"id":"evt_2","type":"customer.created","created":1,"data":{"object":{}}}`)); r.Status != http.StatusOK {
		t.Fatalf("无关事件：%d %s", r.Status, r.Body)
	}
	// 不是 Webhook 型插件的通道、非法通道号：404
	if r := e.postStripe("/pay/notify/ch/"+strconv.FormatInt(e.ch.ID, 10), testWhsec, stripeEvent(o.TradeNo, 1000)); r.Status != http.StatusNotFound {
		t.Fatalf("mock 通道：%d", r.Status)
	}
	if r := e.postStripe("/pay/notify/ch/abc", testWhsec, stripeEvent(o.TradeNo, 1000)); r.Status != http.StatusNotFound {
		t.Fatalf("非法通道号：%d", r.Status)
	}
	// 正常入账（尾部斜杠也可）
	if r := e.postStripe(path+"/", testWhsec, stripeEvent(o.TradeNo, 1000)); r.Status != http.StatusOK {
		t.Fatalf("支付成功通知：%d %s", r.Status, r.Body)
	}
	cur, err := store.OrderGet(e.ctx, e.a.Pool, o.TradeNo)
	if err != nil || cur.Status != model.OrderPaid || cur.APITradeNo != "pi_test_gw" {
		t.Fatalf("订单应已入账：%v %+v", err, cur)
	}
}
