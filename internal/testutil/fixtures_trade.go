package testutil

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// 迁移内置的支付方式 ID（pay_types 初始数据）。
const (
	PayTypeAlipay = 1
	PayTypeWxpay  = 2
)

var noStart = func() int64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return int64(binary.BigEndian.Uint64(b[:]) % 100000)
}()

// NewNo 生成一个 19 位纯数字单号（yyyyMMddHHmmss + 5 位），同一进程内同秒不重复。
// 可用作 trade_no / refund_no / biz_no / batch_no。
func NewNo() string {
	return fmt.Sprintf("%s%05d", time.Now().In(model.Location).Format("20060102150405"), (noStart+Seq())%100000)
}

// NewChannel 插入一个开启状态的 mock 通道（支付宝、平台代收、费率 100%、成本 0、config 为明文 "{}"）。
func NewChannel(t testing.TB, q db.Querier, opts ...func(*model.Channel)) *model.Channel {
	t.Helper()
	c := &model.Channel{
		PayTypeID: PayTypeAlipay,
		Plugin:    "mock",
		Name:      fmt.Sprintf("测试通道%d", Seq()),
		Mode:      model.ChannelModePlatform,
		RateBP:    money.FullBP,
		Status:    model.StatusOn,
		Config:    "{}",
	}
	for _, o := range opts {
		o(c)
	}
	if err := store.ChannelInsert(Ctx(t), q, c); err != nil {
		t.Fatalf("NewChannel: %v", err)
	}
	return c
}

// NewWxAccount 插入一个公众号（appsecret 为明文占位值）。
func NewWxAccount(t testing.TB, q db.Querier, opts ...func(*model.WxAccount)) *model.WxAccount {
	t.Helper()
	n := Seq()
	a := &model.WxAccount{
		Kind:      model.WxKindMP,
		Name:      fmt.Sprintf("测试公众号%d", n),
		AppID:     fmt.Sprintf("wx%016d", n),
		AppSecret: "test-appsecret",
		Status:    model.StatusOn,
	}
	for _, o := range opts {
		o(a)
	}
	if err := store.WxAccountInsert(Ctx(t), q, a); err != nil {
		t.Fatalf("NewWxAccount: %v", err)
	}
	return a
}

// NewGroup 插入一个商户组。
func NewGroup(t testing.TB, q db.Querier, opts ...func(*model.MerchantGroup)) *model.MerchantGroup {
	t.Helper()
	g := &model.MerchantGroup{Name: fmt.Sprintf("测试组%d", Seq())}
	for _, o := range opts {
		o(g)
	}
	if err := store.GroupInsert(Ctx(t), q, g); err != nil {
		t.Fatalf("NewGroup: %v", err)
	}
	return g
}

// NewGroupRule 为商户组写入一条支付规则。
func NewGroupRule(t testing.TB, q db.Querier, r model.GroupPayRule) *model.GroupPayRule {
	t.Helper()
	if err := store.GroupRuleUpsert(Ctx(t), q, &r); err != nil {
		t.Fatalf("NewGroupRule: %v", err)
	}
	return &r
}

// NewRoll 插入一个开启状态的轮询组（默认支付宝、顺序轮询），成员为给定的通道（权重 1）。
func NewRoll(t testing.TB, q db.Querier, channelIDs []int64, opts ...func(*model.ChannelRoll)) *model.ChannelRoll {
	t.Helper()
	r := &model.ChannelRoll{
		PayTypeID: PayTypeAlipay,
		Name:      fmt.Sprintf("测试轮询组%d", Seq()),
		Kind:      model.RollSequential,
		Status:    model.StatusOn,
	}
	for _, id := range channelIDs {
		r.Items = append(r.Items, model.RollItem{ChannelID: id, Weight: 1})
	}
	for _, o := range opts {
		o(r)
	}
	if err := store.RollInsert(Ctx(t), q, r); err != nil {
		t.Fatalf("NewRoll: %v", err)
	}
	return r
}

// NewOrder 插入一个未支付订单：金额 10.00 元（amount = pay_amount = merchant_amount = 1000 分）、
// 支付宝、未选通道（channel_id=0）、V1 签名、回调地址为 example.com 占位。可用 opts 在插入前修改。
func NewOrder(t testing.TB, q db.Querier, merchantID int64, opts ...func(*model.Order)) *model.Order {
	t.Helper()
	o := newOrder(merchantID)
	for _, fn := range opts {
		fn(o)
	}
	if err := store.OrderInsert(Ctx(t), q, o); err != nil {
		t.Fatalf("NewOrder: %v", err)
	}
	return o
}

func newOrder(merchantID int64) *model.Order {
	no := NewNo()
	return &model.Order{
		TradeNo:        no,
		OutTradeNo:     "OUT" + no,
		MerchantID:     merchantID,
		BizType:        model.BizAPI,
		PayTypeID:      PayTypeAlipay,
		Name:           "测试商品",
		Amount:         1000,
		PayAmount:      1000,
		MerchantAmount: 1000,
		RateBP:         money.FullBP,
		Status:         model.OrderUnpaid,
		NotifyURL:      "https://merchant.example.com/notify",
		ReturnURL:      "https://merchant.example.com/return",
		SignVersion:    model.SignV1,
		ClientIP:       "203.0.113.10",
		Device:         "pc",
	}
}

// NewPaidOrder 插入一个已支付订单（先插入未支付订单，再经 store.OrderMarkPaid 置为已支付）。
// 只改订单本身：不记账、不写统计、不建回调任务——需要完整支付流程的测试请走 trade.MarkPaid。
func NewPaidOrder(t testing.TB, q db.Querier, merchantID int64, opts ...func(*model.Order)) *model.Order {
	t.Helper()
	o := NewOrder(t, q, merchantID, opts...)
	paid, hit, err := store.OrderMarkPaid(Ctx(t), q, o.TradeNo, "API"+o.TradeNo, "buyer@example.com", time.Now())
	if err != nil || !hit {
		t.Fatalf("NewPaidOrder: hit=%v err=%v", hit, err)
	}
	return paid
}

// NewRefund 为订单插入一条处理中的退款单（deduct_amount = amount，来源 API）。
// 只插入 refunds 行：不改订单的 refunded、不扣余额。
func NewRefund(t testing.TB, q db.Querier, o *model.Order, amount money.Amount, opts ...func(*model.Refund)) *model.Refund {
	t.Helper()
	no := NewNo()
	r := &model.Refund{
		RefundNo:     no,
		OutRefundNo:  "RF" + no,
		TradeNo:      o.TradeNo,
		MerchantID:   o.MerchantID,
		Amount:       amount,
		DeductAmount: amount,
		Status:       model.RefundProcessing,
		Source:       model.RefundSourceAPI,
	}
	for _, fn := range opts {
		fn(r)
	}
	if err := store.RefundInsert(Ctx(t), q, r); err != nil {
		t.Fatalf("NewRefund: %v", err)
	}
	return r
}

// NewSettlement 为商户插入一条待结算的结算单（金额 amount、手续费 0）。只插入 settlements 行，不扣余额。
func NewSettlement(t testing.TB, q db.Querier, merchantID int64, amount money.Amount, opts ...func(*model.Settlement)) *model.Settlement {
	t.Helper()
	s := &model.Settlement{
		MerchantID: merchantID,
		SettleType: model.SettleAlipay,
		Account:    fmt.Sprintf("settle%d@example.com", Seq()),
		Name:       "测试收款人",
		Amount:     amount,
		RealAmount: amount,
		Status:     model.SettlePending,
	}
	for _, fn := range opts {
		fn(s)
	}
	if err := store.SettlementInsert(Ctx(t), q, s); err != nil {
		t.Fatalf("NewSettlement: %v", err)
	}
	return s
}

// NewTransfer 插入一条处理中的代付单（支付宝、cost_amount = amount）。只插入 transfers 行，不扣余额。
func NewTransfer(t testing.TB, q db.Querier, merchantID, channelID int64, amount money.Amount, opts ...func(*model.Transfer)) *model.Transfer {
	t.Helper()
	no := NewNo()
	tr := &model.Transfer{
		BizNo:      no,
		OutBizNo:   "TF" + no,
		MerchantID: merchantID,
		PayType:    "alipay",
		ChannelID:  channelID,
		Account:    "payee@example.com",
		Name:       "测试收款人",
		Amount:     amount,
		CostAmount: amount,
		Status:     model.TransferProcessing,
		Source:     model.TransferSourceAPI,
	}
	for _, fn := range opts {
		fn(tr)
	}
	if err := store.TransferInsert(Ctx(t), q, tr); err != nil {
		t.Fatalf("NewTransfer: %v", err)
	}
	return tr
}
