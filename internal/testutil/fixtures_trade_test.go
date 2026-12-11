package testutil_test

import (
	"regexp"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestNewNoIsUniqueAndWellFormed(t *testing.T) {
	re := regexp.MustCompile(`^\d{19}$`)
	seen := map[string]bool{}
	for i := 0; i < 5000; i++ {
		no := testutil.NewNo()
		if !re.MatchString(no) {
			t.Fatalf("单号应为 19 位数字：%q", no)
		}
		if seen[no] {
			t.Fatalf("重复单号：%s", no)
		}
		seen[no] = true
	}
}

func TestTradeFixtures(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	m := testutil.NewMerchant(t, pool)
	ch := testutil.NewChannel(t, pool)
	if ch.ID == 0 || ch.Plugin != "mock" || ch.Status != model.StatusOn || ch.PayTypeID != testutil.PayTypeAlipay {
		t.Fatalf("%+v", ch)
	}
	g := testutil.NewGroup(t, pool)
	roll := testutil.NewRoll(t, pool, []int64{ch.ID})
	testutil.NewGroupRule(t, pool, model.GroupPayRule{GroupID: g.ID, PayTypeID: testutil.PayTypeAlipay, Mode: model.RuleRoll, RollID: &roll.ID})
	if wx := testutil.NewWxAccount(t, pool); wx.ID == 0 || wx.AppID == "" {
		t.Fatalf("%+v", wx)
	}

	o := testutil.NewOrder(t, pool, m.ID)
	if o.Status != model.OrderUnpaid || o.Amount != 1000 || o.PayAmount != 1000 || o.MerchantAmount != 1000 || len(o.TradeNo) != 19 {
		t.Fatalf("%+v", o)
	}
	paid := testutil.NewPaidOrder(t, pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	if paid.Status != model.OrderPaid || paid.PaidAt == nil || paid.APITradeNo == "" || paid.ChannelID != ch.ID {
		t.Fatalf("%+v", paid)
	}
	r := testutil.NewRefund(t, pool, paid, 250)
	if r.Status != model.RefundProcessing || r.Amount != 250 || r.TradeNo != paid.TradeNo || r.MerchantID != m.ID {
		t.Fatalf("%+v", r)
	}
	if s := testutil.NewSettlement(t, pool, m.ID, 8800); s.ID == 0 || s.RealAmount != 8800 || s.Status != model.SettlePending {
		t.Fatalf("%+v", s)
	}
	if tr := testutil.NewTransfer(t, pool, m.ID, ch.ID, 600); tr.Status != model.TransferProcessing || tr.CostAmount != 600 {
		t.Fatalf("%+v", tr)
	}
	// 造数函数不碰余额：余额只能经 ledger 变更
	if got, err := store.MerchantGet(ctx, pool, m.ID); err != nil || got.Balance != 0 {
		t.Fatalf("balance=%v err=%v", got.Balance, err)
	}
}
