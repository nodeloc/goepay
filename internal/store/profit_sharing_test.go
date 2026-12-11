package store_test

import (
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 0003 迁移新增的表：登记到「表 → 结构体」对照表，纳入 TestModelsMatchSchema 的一致性校验。
func init() {
	tableModels["sub_channels"] = model.SubChannel{}
	tableModels["ps_receivers"] = model.PSReceiver{}
	tableModels["ps_orders"] = model.PSOrder{}
	tableModels["ps_order_items"] = model.PSOrderItem{}
	tableModels["ps_returns"] = model.PSReturn{}
}

func TestSubChannelStore(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	ch := testutil.NewChannel(t, pool)

	sc := &model.SubChannel{ChannelID: ch.ID, MerchantID: m.ID, Name: "自有商户号", Status: model.SubChannelOn, Weight: 3, Config: "enc"}
	if err := store.SubChannelInsert(ctx, pool, sc); err != nil {
		t.Fatal(err)
	}
	if sc.ID == 0 || sc.CreatedAt.IsZero() {
		t.Fatalf("未回填：%+v", sc)
	}
	dup := &model.SubChannel{ChannelID: ch.ID, MerchantID: m.ID, Name: "自有商户号"}
	if err := store.SubChannelInsert(ctx, pool, dup); err == nil {
		t.Fatal("同一商户同一通道下重名应冲突")
	}
	off := &model.SubChannel{ChannelID: ch.ID, MerchantID: m.ID, Name: "停用的", Status: model.SubChannelOff}
	if err := store.SubChannelInsert(ctx, pool, off); err != nil {
		t.Fatal(err)
	}
	on, err := store.SubChannelsEnabled(ctx, pool)
	if err != nil || len(on) != 1 || on[0].ID != sc.ID {
		t.Fatalf("SubChannelsEnabled = %+v, %v", on, err)
	}
	if hit, err := store.SubChannelUpdate(ctx, pool, sc.ID, store.Fields{"weight": 5, "status": model.SubChannelOff}); err != nil || !hit {
		t.Fatalf("SubChannelUpdate: %v %v", hit, err)
	}
	if _, err := store.SubChannelUpdate(ctx, pool, sc.ID, store.Fields{"merchant_id": 1}); err == nil {
		t.Fatal("merchant_id 不应允许通用更新")
	}
	st := int16(model.SubChannelOff)
	list, total, err := store.SubChannelList(ctx, pool, store.SubChannelFilter{MerchantID: m.ID, Status: &st}, store.Page{})
	if err != nil || total != 2 || len(list) != 2 {
		t.Fatalf("SubChannelList = %d %v", total, err)
	}
	if used, err := store.SubChannelInUse(ctx, pool, sc.ID); err != nil || used {
		t.Fatalf("SubChannelInUse = %v %v", used, err)
	}
	testutil.NewOrder(t, pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID; o.SubChannelID = sc.ID })
	if used, _ := store.SubChannelInUse(ctx, pool, sc.ID); !used {
		t.Fatal("有订单使用后应为 in use")
	}

	yes := true
	if hit, err := store.ChannelSetFeatures(ctx, pool, ch.ID, &yes, nil, &yes); err != nil || !hit {
		t.Fatalf("ChannelSetFeatures: %v %v", hit, err)
	}
	got, _ := store.ChannelGet(ctx, pool, ch.ID)
	if !got.ProfitSharing || got.SubRequired || !got.SubSelfService {
		t.Fatalf("通道开关不符：%+v", got)
	}
}

func TestPSOrderStore(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	ch := testutil.NewChannel(t, pool)
	o := testutil.NewPaidOrder(t, pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })

	rc := &model.PSReceiver{ChannelID: ch.ID, AccountType: "merchant", Account: "enc-a", AccountMask: "19****01", RateBP: 500, Status: model.StatusOn}
	if err := store.PSReceiverInsert(ctx, pool, rc); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PSReceiverUpdate(ctx, pool, rc.ID, store.Fields{"account": "x"}); err == nil {
		t.Fatal("接收方账号不应允许修改")
	}
	now := time.Now()
	p := &model.PSOrder{ShareNo: "PS" + o.TradeNo, TradeNo: o.TradeNo, MerchantID: m.ID, ChannelID: ch.ID, OrderAmount: o.PayAmount, Amount: 50, DueAt: now.Add(-time.Minute)}
	if ins, err := store.PSOrderInsert(ctx, pool, p); err != nil || !ins {
		t.Fatalf("PSOrderInsert: %v %v", ins, err)
	}
	// 同一订单第二次插入（换一个分账单号也不行）
	p2 := *p
	p2.ShareNo = "PX" + o.TradeNo
	if ins, err := store.PSOrderInsert(ctx, pool, &p2); err != nil || ins {
		t.Fatalf("重复插入应被忽略：%v %v", ins, err)
	}
	it := &model.PSOrderItem{ShareNo: p.ShareNo, ReceiverID: rc.ID, AccountType: rc.AccountType, Account: rc.Account, RateBP: 500, Amount: 50}
	if err := store.PSOrderItemInsert(ctx, pool, it); err != nil {
		t.Fatal(err)
	}
	if n, _ := store.PSReceiverOpenItems(ctx, pool, rc.ID); n != 1 {
		t.Fatalf("PSReceiverOpenItems = %d", n)
	}
	due, err := store.PSOrdersDue(ctx, pool, now, 10)
	if err != nil || len(due) != 1 || due[0] != p.ShareNo {
		t.Fatalf("PSOrdersDue = %v %v", due, err)
	}
	if hit, err := store.PSOrderUpdate(ctx, pool, p.ShareNo, store.Fields{"status": model.PSSuccess, "finished_at": now}); err != nil || !hit {
		t.Fatalf("PSOrderUpdate: %v %v", hit, err)
	}
	sum, err := store.PSOrderSummary(ctx, pool, store.PSOrderFilter{MerchantID: m.ID, ReceiverID: rc.ID})
	if err != nil || sum.Count != 1 || sum.SuccessAmount != 50 {
		t.Fatalf("PSOrderSummary = %+v %v", sum, err)
	}
	rt := &model.PSReturn{ReturnNo: "PR1", ShareNo: p.ShareNo, ItemID: it.ID, TradeNo: o.TradeNo, MerchantID: m.ID, Amount: 20}
	if err := store.PSReturnInsert(ctx, pool, rt); err != nil {
		t.Fatal(err)
	}
	nos, err := store.PSReturnsProcessing(ctx, pool, now.Add(time.Hour), 10)
	if err != nil || len(nos) != 1 {
		t.Fatalf("PSReturnsProcessing = %v %v", nos, err)
	}
	if hit, _ := store.PSReceiverSoftDelete(ctx, pool, rc.ID, now); !hit {
		t.Fatal("软删除未命中")
	}
	if act, _ := store.PSReceiversActive(ctx, pool); len(act) != 0 {
		t.Fatalf("软删除后不应再出现在启用列表：%+v", act)
	}
	if got, err := store.PSReceiverGet(ctx, pool, rc.ID); err != nil || got.DeletedAt == nil {
		t.Fatalf("软删除后仍应能按 ID 读到：%+v %v", got, err)
	}
}
