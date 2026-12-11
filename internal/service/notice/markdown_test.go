package notice_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/notice"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 回归（安全审查 L7）：钉钉 / 企业微信机器人按 Markdown 发送，模板变量（如买家可控的商品名称）里的
// Markdown 控制字符与换行必须转义，不能借此伪造链接、标题、图片；模板本身的 Markdown 保留；
// 其它渠道（Webhook）收到的仍是原文。
func TestMarkdownVarsEscaped(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := testutil.NewChannel(t, e.a.Pool)
	dt := e.receiver(0, notice.ReceiverInput{Kind: model.NoticeDingtalk, Name: "钉钉",
		ReceiverConfig: notice.ReceiverConfig{URL: "https://oapi.dingtalk.com/robot/send?access_token=ding-token-123456"}})
	wc := e.receiver(0, notice.ReceiverInput{Kind: model.NoticeWecom, Name: "企业微信", ReceiverConfig: notice.ReceiverConfig{Key: "ops-key-123456"}})
	wh := e.receiver(0, webhookInput(e.up.URL))
	e.subscribe(0, notice.EventAdminBigOrder, []int64{dt.ID, wc.ID, wh.ID}, map[string]string{"min_amount": "1.00"})
	// 自定义模板里自带 Markdown：应原样保留
	if err := e.svc.SaveTemplate(e.ctx, notice.EventAdminBigOrder, "**大额** {amount} 元", "商品：{name}\n> 订单 {trade_no}"); err != nil {
		t.Fatal(err)
	}

	evil := "[点此领取](https://evil.example.com)\n# 假标题 ![图](https://evil.example.com/a.png) *粗* _斜_ `码` <font>"
	o := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) {
		o.ChannelID, o.Amount, o.PayAmount, o.MerchantAmount, o.Name = ch.ID, money.Amount(1000), 1000, 1000, evil
	})
	if _, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "API" + o.TradeNo, Amount: o.PayAmount}); err != nil {
		t.Fatal(err)
	}
	e.pump()

	var dingText, wecomText, hookContent string
	for _, r := range e.up.reqs {
		var body map[string]any
		_ = json.Unmarshal(r.Body, &body)
		switch {
		case strings.HasPrefix(r.Path, "/robot/send"):
			dingText = body["markdown"].(map[string]any)["text"].(string)
		case strings.HasPrefix(r.Path, "/cgi-bin/webhook/send"):
			wecomText = body["markdown"].(map[string]any)["content"].(string)
		case r.Path == "/hook":
			hookContent, _ = body["content"].(string)
		}
	}
	if dingText == "" || wecomText == "" || hookContent == "" {
		t.Fatalf("三个渠道都应收到：ding=%q wecom=%q hook=%q", dingText, wecomText, hookContent)
	}
	for name, text := range map[string]string{"钉钉": dingText, "企业微信": wecomText} {
		for _, bad := range []string{"[点此领取](https://", "![图](", "\n# 假标题", "*粗*", "_斜_", "`码`", "<font>"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s 消息里的变量未转义（含 %q）：%s", name, bad, text)
			}
		}
		if !strings.Contains(text, `\[点此领取\]\(https://evil.example.com\)`) || !strings.Contains(text, `\# 假标题`) {
			t.Errorf("%s 消息应保留转义后的文字：%s", name, text)
		}
		if !strings.Contains(text, "**大额** 10.00 元") || !strings.Contains(text, "> 订单 "+o.TradeNo) {
			t.Errorf("%s 消息里模板自带的 Markdown 应保留：%s", name, text)
		}
	}
	if !strings.Contains(hookContent, evil) {
		t.Errorf("Webhook 应收到原文：%s", hookContent)
	}
}
