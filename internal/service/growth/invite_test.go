package growth_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func openInvite(e *env, extra map[string]string) {
	kv := map[string]string{
		sysconf.KeyInviteOpen: "1", sysconf.KeyInviteRateBP: "50.00", sysconf.KeyInviteBase: sysconf.InviteBaseProfit,
		sysconf.KeyInviteCapProfit: "1", sysconf.KeyInviteSettleDays: "0",
	}
	for k, v := range extra {
		kv[k] = v
	}
	e.conf(kv)
}

// invited 建一对邀请关系（经推广码绑定），返回邀请人与被邀请人。
func (e *env) invited() (inviter, invitee *model.Merchant) {
	e.t.Helper()
	inviter = e.merchant()
	code, err := e.g.ReferralCode(e.ctx, inviter.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	invitee = e.merchant()
	e.g.OnRegistered(e.ctx, invitee.ID, "", strings.ToLower(code))
	if got := e.get(invitee.ID); got.ParentID != inviter.ID {
		e.t.Fatalf("邀请关系未建立：parent=%d", got.ParentID)
	}
	return inviter, invitee
}

func (e *env) rebate(tradeNo string) *model.InviteRebate {
	e.t.Helper()
	list, _, err := store.InviteRebateList(e.ctx, e.a.Pool, store.InviteRebateFilter{TradeNo: tradeNo}, store.Page{})
	if err != nil {
		e.t.Fatal(err)
	}
	if len(list) == 0 {
		return nil
	}
	return &list[0]
}

func TestInviteBindAndOverview(t *testing.T) {
	e := newEnv(t)
	inviter, invitee := e.invited()
	rel, err := store.InviteRelationGetForUpdate(e.ctx, e.a.Pool, invitee.ID)
	if err != nil || rel == nil || rel.Source != model.InviteSourceLink {
		t.Fatalf("关系附加信息：%+v %v", rel, err)
	}
	ov, err := e.g.InviteOverview(e.ctx, inviter.ID)
	if err != nil || ov.InviteeCount != 1 || !strings.HasPrefix(ov.Link, "http://pay.test.example/merchant/register?ref=") {
		t.Fatalf("概览：%+v %v", ov, err)
	}
	// 已有邀请人的不会被改绑；推广码不存在的忽略；自己的推广码不能邀请自己
	other := e.merchant()
	code, _ := e.g.ReferralCode(e.ctx, other.ID)
	e.g.OnRegistered(e.ctx, invitee.ID, "", code)
	if got := e.get(invitee.ID); got.ParentID != inviter.ID {
		t.Fatal("已有邀请人不应被改绑")
	}
	self := e.merchant()
	selfCode, _ := e.g.ReferralCode(e.ctx, self.ID)
	e.g.OnRegistered(e.ctx, self.ID, "", selfCode)
	e.g.OnRegistered(e.ctx, self.ID, "", "NOSUCHCODE")
	if got := e.get(self.ID); got.ParentID != 0 {
		t.Fatal("不能自己邀请自己")
	}
	// 超过绑定窗口（注册很久以后）不再建立关系
	old := e.merchant()
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE merchants SET created_at = now() - interval '2 days' WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	e.g.OnRegistered(e.ctx, old.ID, "", code)
	if got := e.get(old.ID); got.ParentID != 0 {
		t.Fatal("老商户不应被绑定")
	}
}

func TestInviteOwnedCode(t *testing.T) {
	e := newEnv(t)
	inviter := e.merchant()
	_, err := e.g.CreateInviteCode(e.ctx, inviter.ID, "")
	wantBiz(t, err, model.CodeFeatureClosed)
	e.conf(map[string]string{sysconf.KeyInviteCodeQuota: "2"})
	ic, err := e.g.CreateInviteCode(e.ctx, inviter.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.CreateInviteCode(e.ctx, inviter.ID, ""); err != nil {
		t.Fatal(err)
	}
	_, err = e.g.CreateInviteCode(e.ctx, inviter.ID, "")
	wantBiz(t, err, model.CodeLimitExceeded)

	// 码被新商户核销后，以码的归属建立关系；没被该商户核销的码不认
	newbie := e.merchant()
	stranger := e.merchant()
	e.g.OnRegistered(e.ctx, stranger.ID, ic.Code, "")
	if e.get(stranger.ID).ParentID != 0 {
		t.Fatal("未核销邀请码的商户不应被绑定")
	}
	if hit, err := store.InviteUse(e.ctx, e.a.Pool, ic.Code, newbie.ID, time.Now()); err != nil || !hit {
		t.Fatalf("核销：%v %v", hit, err)
	}
	e.g.OnRegistered(e.ctx, newbie.ID, ic.Code, "")
	if e.get(newbie.ID).ParentID != inviter.ID {
		t.Fatal("应按邀请码归属建立关系")
	}
	// 已使用的码不能删除；别人的码当作不存在
	wantStatus(t, e.g.DeleteInviteCode(e.ctx, inviter.ID, ic.ID, ""), 404)
	codes, total, err := e.g.InviteCodes(e.ctx, inviter.ID, store.Page{})
	if err != nil || total != 2 {
		t.Fatalf("邀请码列表：%v %v", total, err)
	}
	var unused int64
	for _, c := range codes {
		if c.Status == model.InviteUnused {
			unused = c.ID
		}
	}
	wantStatus(t, e.g.DeleteInviteCode(e.ctx, stranger.ID, unused, ""), 404)
	if err := e.g.DeleteInviteCode(e.ctx, inviter.ID, unused, ""); err != nil {
		t.Fatal(err)
	}
}

func TestInviteRebateSettleAndRefund(t *testing.T) {
	e := newEnv(t)
	openInvite(e, nil)
	inviter, invitee := e.invited()

	// 实付 100 元、商户实收 98 元：平台利润 2 元，返利 50% = 1 元，入账后即时记给邀请人
	o := e.paid(invitee.ID, 10000, 9800)
	rb := e.rebate(o.TradeNo)
	if rb == nil || rb.Amount != 100 || rb.InviterID != inviter.ID || rb.Status != model.RebateSettled {
		t.Fatalf("返利：%+v", rb)
	}
	if got := e.balance(inviter.ID); got != 100 {
		t.Fatalf("邀请人余额 %s", got)
	}

	// 退款 40%：冲回 0.40 元，由任务从邀请人余额扣回
	e.give(invitee.ID, 10000)
	e.refund(o, 4000)
	rb = e.rebate(o.TradeNo)
	if rb.Reversed != 40 || rb.ReversedApplied != 0 {
		t.Fatalf("冲回：%+v", rb)
	}
	st, err := e.g.SettleRebates(e.ctx, 100)
	if err != nil || st.Clawed != 1 {
		t.Fatalf("扣回：%+v %v", st, err)
	}
	if got := e.balance(inviter.ID); got != 60 {
		t.Fatalf("扣回后邀请人余额 %s", got)
	}
	// 剩余全部退款：全部冲回
	e.refund(o, 0)
	if _, err := e.g.SettleRebates(e.ctx, 100); err != nil {
		t.Fatal(err)
	}
	if got := e.balance(inviter.ID); got != 0 {
		t.Fatalf("全额退款后邀请人余额应为 0，实际 %s", got)
	}
	if st, _ := e.g.SettleRebates(e.ctx, 100); st.Clawed != 0 || st.Settled != 0 {
		t.Fatalf("重复执行不应再处理：%+v", st)
	}
	if n := len(e.records(inviter.ID, model.BalInviteReverse)); n != 2 {
		t.Fatalf("冲回流水 %d 条", n)
	}
	rel, _ := store.InviteRelationGetForUpdate(e.ctx, e.a.Pool, invitee.ID)
	if rel.RebateTotal != 0 {
		t.Fatalf("累计返利净额应为 0，实际 %s", rel.RebateTotal)
	}
	e.verify(inviter.ID, invitee.ID)
}

func TestInviteRebateDelayedAndCanceled(t *testing.T) {
	e := newEnv(t)
	openInvite(e, map[string]string{sysconf.KeyInviteSettleDays: "7", sysconf.KeyInviteBase: sysconf.InviteBaseAmount, sysconf.KeyInviteRateBP: "1.00"})
	inviter, invitee := e.invited()

	// 基数为订单金额 100 元 × 1% = 1 元，但不超过平台利润 0.50 元
	o := e.paid(invitee.ID, 10000, 9950)
	rb := e.rebate(o.TradeNo)
	if rb == nil || rb.Amount != 50 || rb.Status != model.RebatePending {
		t.Fatalf("返利：%+v", rb)
	}
	if st, _ := e.g.SettleRebates(e.ctx, 100); st.Settled != 0 {
		t.Fatal("未到期不应入账")
	}
	// 入账前全额退款：返利直接取消，邀请人余额不变
	e.refund(o, 0)
	if rb := e.rebate(o.TradeNo); rb.Status != model.RebateCanceled || rb.Reversed != rb.Amount {
		t.Fatalf("应取消：%+v", rb)
	}
	clock := testutil.NewClock(time.Now().Add(8 * 24 * time.Hour))
	if st, err := e.withClock(clock).SettleRebates(e.ctx, 100); err != nil || st.Settled != 0 {
		t.Fatalf("已取消的返利不应入账：%+v %v", st, err)
	}
	if got := e.balance(inviter.ID); got != 0 {
		t.Fatalf("邀请人余额 %s", got)
	}

	// 部分退款后到期：入账净额
	o2 := e.paid(invitee.ID, 10000, 9950)
	e.give(invitee.ID, 10000)
	e.refund(o2, 5000)
	if st, _ := e.withClock(clock).SettleRebates(e.ctx, 100); st.Settled != 1 {
		t.Fatalf("入账：%+v", st)
	}
	if got := e.balance(inviter.ID); got != 25 {
		t.Fatalf("应入账净额 0.25，实际 %s", got)
	}

	// 后台取消待入账返利
	o3 := e.paid(invitee.ID, 10000, 9950)
	rb3 := e.rebate(o3.TradeNo)
	if _, err := e.g.CancelRebate(e.ctx, rb3.ID, ""); err == nil {
		t.Fatal("原因必填")
	}
	if _, err := e.g.CancelRebate(e.ctx, rb3.ID, "刷单"); err != nil {
		t.Fatal(err)
	}
	_, err := e.g.CancelRebate(e.ctx, rb3.ID, "再次")
	wantStatus(t, err, 409)
	e.verify(inviter.ID, invitee.ID)
}

func TestInviteCapAndValidity(t *testing.T) {
	e := newEnv(t)
	openInvite(e, map[string]string{sysconf.KeyInviteCapAmount: "1.50"})
	inviter, invitee := e.invited()
	for i := 0; i < 3; i++ {
		e.paid(invitee.ID, 10000, 9800) // 每笔返 1 元，累计封顶 1.50
	}
	if got := e.balance(inviter.ID); got != 150 {
		t.Fatalf("封顶后邀请人余额应为 1.50，实际 %s", got)
	}
	// 有效期：关系建立超过 N 天后不再返利
	e.conf(map[string]string{sysconf.KeyInviteCapAmount: "0", sysconf.KeyInviteValidDays: "30"})
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE invite_relations SET bound_at = now() - interval '31 days' WHERE invitee_id = $1`, invitee.ID); err != nil {
		t.Fatal(err)
	}
	o := e.paid(invitee.ID, 10000, 9800)
	if e.rebate(o.TradeNo) != nil {
		t.Fatal("超过有效期不应返利")
	}
	// 关闭返利后不再产生
	e.conf(map[string]string{sysconf.KeyInviteValidDays: "0", sysconf.KeyInviteOpen: "0"})
	o = e.paid(invitee.ID, 10000, 9800)
	if e.rebate(o.TradeNo) != nil {
		t.Fatal("关闭后不应返利")
	}
}

func TestInviteGroupRebate(t *testing.T) {
	e := newEnv(t)
	openInvite(e, map[string]string{sysconf.KeyInviteGroupRateBP: "10.00"})
	e.conf(map[string]string{sysconf.KeyGroupBuyOpen: "1"})
	inviter, invitee := e.invited()
	silver := e.group("白银", 5000, 30)
	e.give(invitee.ID, 5000)
	o, _, err := e.g.BuyGroup(e.ctx, growth.GroupBuyInput{MerchantID: invitee.ID, GroupID: silver.ID, Periods: 1, RequestID: rid("g")})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.balance(inviter.ID); got != 500 {
		t.Fatalf("用户组购买返利应为 5.00，实际 %s", got)
	}
	list, _, _ := store.InviteRebateList(e.ctx, e.a.Pool, store.InviteRebateFilter{TradeNo: o.OrderNo}, store.Page{})
	if len(list) != 1 || list[0].Kind != model.RebateGroup {
		t.Fatalf("返利记录：%+v", list)
	}
	e.verify(inviter.ID, invitee.ID)
}

func TestSetInviterRejectsCycle(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.merchant(), e.merchant(), e.merchant()
	if err := e.g.SetInviter(e.ctx, b.ID, a.ID); err != nil { // a → b
		t.Fatal(err)
	}
	if err := e.g.SetInviter(e.ctx, c.ID, b.ID); err != nil { // b → c
		t.Fatal(err)
	}
	wantStatus(t, e.g.SetInviter(e.ctx, a.ID, c.ID), 422) // c → a 成环
	wantStatus(t, e.g.SetInviter(e.ctx, a.ID, a.ID), 422) // 自邀
	wantStatus(t, e.g.SetInviter(e.ctx, a.ID, 99999999), 404)
	if err := e.g.SetInviter(e.ctx, c.ID, 0); err != nil { // 解除
		t.Fatal(err)
	}
	if err := e.g.SetInviter(e.ctx, a.ID, c.ID); err != nil { // 解除后不再成环
		t.Fatal(err)
	}
	rows, total, err := store.InviteeList(e.ctx, e.a.Pool, store.InviteeFilter{InviterID: a.ID}, store.Page{})
	if err != nil || total != 1 || rows[0].ID != b.ID || rows[0].Source != model.InviteSourceAdmin {
		t.Fatalf("邀请列表：%+v %v", rows, err)
	}
}

// 并发执行入账任务：每条返利只记账一次。
func TestInviteSettleConcurrent(t *testing.T) {
	e := newEnv(t)
	openInvite(e, map[string]string{sysconf.KeyInviteSettleDays: "1"})
	inviter, invitee := e.invited()
	var want money.Amount
	for i := 0; i < 5; i++ {
		e.paid(invitee.ID, 10000, 9800)
		want += 100
	}
	g := e.withClock(testutil.NewClock(time.Now().Add(48 * time.Hour)))
	errs := parallel(6, func(int) error {
		_, err := g.SettleRebates(bg(), 100)
		return err
	})
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := e.balance(inviter.ID); got != want {
		t.Fatalf("邀请人余额应为 %s，实际 %s", want, got)
	}
	e.verify(inviter.ID)
}

// 回归（安全审查 M3）：直清订单的服务费从余额扣（允许为负）。余额被扣成负数 = 服务费没收到，不产生返利；
// 被邀请商户余额为负时，已登记的返利暂缓入账。
func TestInviteRebateDirectOrderNeedsFeeCollected(t *testing.T) {
	e := newEnv(t)
	openInvite(e, nil)
	inviter, invitee := e.invited()
	direct := func(o *model.Order) { o.ChannelMode = model.ChannelModeDirect }

	// 余额为 0：服务费 2 元把余额扣成 -2，不产生返利
	o := e.paid(invitee.ID, 10000, 9800, direct)
	if rb := e.rebate(o.TradeNo); rb != nil {
		t.Fatalf("服务费未实际收到时不应产生返利：%+v", rb)
	}
	if got := e.balance(invitee.ID); got != -200 {
		t.Fatalf("被邀请人余额 %s", got)
	}
	if got := e.balance(inviter.ID); got != 0 {
		t.Fatalf("邀请人余额 %s", got)
	}

	// 余额足够支付服务费：正常产生返利并入账
	e.give(invitee.ID, 10200)
	o2 := e.paid(invitee.ID, 10000, 9800, direct)
	rb := e.rebate(o2.TradeNo)
	if rb == nil || rb.Status != model.RebateSettled || e.balance(inviter.ID) != 100 {
		t.Fatalf("服务费已收到时应产生并入账返利：%+v 邀请人余额 %s", rb, e.balance(inviter.ID))
	}

	// 平台代收订单已登记的返利，在被邀请人余额为负时暂缓入账
	openInvite(e, map[string]string{sysconf.KeyInviteSettleDays: "1"})
	o3 := e.paid(invitee.ID, 10000, 9800)
	if rb := e.rebate(o3.TradeNo); rb == nil || rb.Status != model.RebatePending {
		t.Fatalf("应登记待入账返利：%+v", rb)
	}
	e.paid(invitee.ID, 100000, 0, direct) // 服务费 1000 元，把余额扣成负数
	if e.balance(invitee.ID) >= 0 {
		t.Fatalf("前提：被邀请人余额应为负：%s", e.balance(invitee.ID))
	}
	clock := testutil.NewClock(time.Now().Add(2 * 24 * time.Hour))
	if st, err := e.withClock(clock).SettleRebates(e.ctx, 100); err != nil || st.Settled != 0 {
		t.Fatalf("被邀请人余额为负时不应入账：%+v %v", st, err)
	}
	if rb := e.rebate(o3.TradeNo); rb.Status != model.RebatePending || !rb.SettleAt.After(clock.Now()) {
		t.Fatalf("应推迟入账：%+v", rb)
	}
	if got := e.balance(inviter.ID); got != 100 {
		t.Fatalf("邀请人余额 %s", got)
	}
	// 被邀请人补足欠款后到期即入账
	e.give(invitee.ID, -e.balance(invitee.ID))
	clock2 := testutil.NewClock(time.Now().Add(3 * 24 * time.Hour))
	if st, err := e.withClock(clock2).SettleRebates(e.ctx, 100); err != nil || st.Settled != 1 {
		t.Fatalf("余额恢复后应入账：%+v %v", st, err)
	}
	e.verify(inviter.ID, invitee.ID)
}
