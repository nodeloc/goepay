package growth_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func openInvite(e *env, extra map[string]string) {
	kv := map[string]string{
		sysconf.KeyInviteOpen: "1", sysconf.KeyInviteRateBP: "50.00", sysconf.KeyInviteBase: sysconf.InviteBaseProfit,
		sysconf.KeyInviteCapProfit: "1", sysconf.KeyInviteSettleDays: "1",
	}
	for k, v := range extra {
		kv[k] = v
	}
	e.conf(kv)
}

// settleAfter 以「现在 + d」为当前时间跑一轮返利入账任务（返利至少挂账 1 天才入账）。
func (e *env) settleAfter(d time.Duration) *growth.RebateStats {
	e.t.Helper()
	st, err := e.withClock(testutil.NewClock(time.Now().Add(d))).SettleRebates(e.ctx, 100)
	if err != nil {
		e.t.Fatalf("返利入账任务：%v", err)
	}
	return st
}

const day = 24 * time.Hour

func (e *env) riskEvents(merchantID int64, kind string) int64 {
	e.t.Helper()
	return count(e.t, e, `SELECT count(*) FROM risk_events WHERE merchant_id = $1 AND kind = $2`, merchantID, kind)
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

	// 实付 100 元、商户实收 98 元：平台利润 2 元，返利 50% = 1 元；先挂账，过了入账延迟才记给邀请人
	o := e.paid(invitee.ID, 10000, 9800)
	rb := e.rebate(o.TradeNo)
	if rb == nil || rb.Amount != 100 || rb.InviterID != inviter.ID || rb.Status != model.RebatePending {
		t.Fatalf("返利：%+v", rb)
	}
	if st, err := e.g.SettleRebates(e.ctx, 100); err != nil || st.Settled != 0 || e.balance(inviter.ID) != 0 {
		t.Fatalf("入账延迟内不应入账：%+v %v 余额 %s", st, err, e.balance(inviter.ID))
	}
	if st := e.settleAfter(2 * day); st.Settled != 1 {
		t.Fatalf("到期应入账：%+v", st)
	}
	if rb = e.rebate(o.TradeNo); rb.Status != model.RebateSettled {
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
	e.settleAfter(2 * day)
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
	if got := e.balance(inviter.ID); got != 0 {
		t.Fatalf("用户组购买返利同样要过入账延迟，实际 %s", got)
	}
	e.settleAfter(2 * day)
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

	// 余额足够支付服务费：正常产生返利，到期入账
	e.give(invitee.ID, 10200)
	o2 := e.paid(invitee.ID, 10000, 9800, direct)
	e.settleAfter(36 * time.Hour)
	rb := e.rebate(o2.TradeNo)
	if rb == nil || rb.Status != model.RebateSettled || e.balance(inviter.ID) != 100 {
		t.Fatalf("服务费已收到时应产生并入账返利：%+v 邀请人余额 %s", rb, e.balance(inviter.ID))
	}

	// 平台代收订单已登记的返利，在被邀请人余额为负时暂缓入账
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

// 回归（安全审查 B2）：入账延迟至少 1 天。修复前默认 0（即时入账），邀请人与被邀请人串通即可
// 「下单 → 返利立刻进邀请人余额并提走 → 退款」，冲回只能把一个用完即弃的账号扣成负数。
func TestInviteSettleDaysMinimum(t *testing.T) {
	e := newEnv(t)
	// 新保存的值不能小于 1
	err := e.a.Conf.Set(e.ctx, sysconf.KeyInviteSettleDays, "0")
	wantStatus(t, err, 400)
	// 默认值为 7 天
	if d, _ := sysconf.Lookup(sysconf.KeyInviteSettleDays); d.Default != "7" {
		t.Fatalf("默认入账延迟应为 7 天：%q", d.Default)
	}
	e.conf(map[string]string{sysconf.KeyInviteOpen: "1", sysconf.KeyInviteRateBP: "50.00"})
	if got := e.g.InviteRules(e.ctx).SettleDays; got != 7 {
		t.Fatalf("未配置时入账延迟应为 7 天：%d", got)
	}
	// 升级前保存的 0（绕过校验直接写库）：按最小值 1 天处理，不再即时入账
	if _, err := e.a.Pool.Exec(e.ctx, `INSERT INTO sys_config (k, v) VALUES ($1, '0')
		ON CONFLICT (k) DO UPDATE SET v = '0'`, sysconf.KeyInviteSettleDays); err != nil {
		t.Fatal(err)
	}
	e.a.Conf.Invalidate(e.ctx)
	if got := e.g.InviteRules(e.ctx).SettleDays; got != 1 {
		t.Fatalf("历史配置 0 应按 1 天处理：%d", got)
	}
	inviter, invitee := e.invited()
	o := e.paid(invitee.ID, 10000, 9800)
	rb := e.rebate(o.TradeNo)
	if rb == nil || rb.Status != model.RebatePending || rb.SettleAt.Sub(rb.CreatedAt) < 23*time.Hour {
		t.Fatalf("返利应挂账至少 1 天：%+v", rb)
	}
	if st, _ := e.g.SettleRebates(e.ctx, 100); st.Settled != 0 || e.balance(inviter.ID) != 0 {
		t.Fatalf("入账延迟内不应入账：%+v", st)
	}
	// 管理员配置的更长的延迟原样生效
	e.conf(map[string]string{sysconf.KeyInviteSettleDays: "30"})
	if got := e.g.InviteRules(e.ctx).SettleDays; got != 30 {
		t.Fatalf("配置的延迟应原样生效：%d", got)
	}
}

// 回归（安全审查 B2）：套取返利的完整序列。
//
//  1. 入账延迟内退款：待入账的返利按退款比例直接冲减（全额退款则取消），邀请人拿不到钱；
//  2. 入账后才退款，而邀请人已经把返利提走：只扣到余额为 0 为止，不把账号扣成负数；扣不到的部分
//     留在返利行上作为欠款并记风控事件，邀请人余额转正后继续扣回。
func TestInviteRebateRefundAbuse(t *testing.T) {
	e := newEnv(t)
	openInvite(e, nil)
	inviter, invitee := e.invited()
	e.give(invitee.ID, 100000) // 被邀请商户有钱退款

	// ---- 1) 入账前退款
	o1 := e.paid(invitee.ID, 10000, 9800) // 返利 1.00
	e.refund(o1, 5000)
	if rb := e.rebate(o1.TradeNo); rb.Status != model.RebatePending || rb.Reversed != 50 || rb.Net() != 50 {
		t.Fatalf("部分退款应按比例冲减待入账返利：%+v", rb)
	}
	e.refund(o1, 0)
	if rb := e.rebate(o1.TradeNo); rb.Status != model.RebateCanceled || rb.Net() != 0 {
		t.Fatalf("全额退款应取消待入账返利：%+v", rb)
	}
	if st := e.settleAfter(2 * day); st.Settled != 0 || st.Clawed != 0 || st.Owed != 0 || e.balance(inviter.ID) != 0 {
		t.Fatalf("已取消的返利不应入账：%+v 余额 %s", st, e.balance(inviter.ID))
	}

	// ---- 2) 入账 → 邀请人提走 → 退款
	o2 := e.paid(invitee.ID, 10000, 9800) // 返利 1.00
	if st := e.settleAfter(2 * day); st.Settled != 1 || e.balance(inviter.ID) != 100 {
		t.Fatalf("到期入账：%+v", st)
	}
	// 邀请人把 0.70 提走，只剩 0.30
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{
		MerchantID: inviter.ID, Direction: model.DirExpense, Amount: 70, BizType: model.BalAdjust, Remark: "测试扣款（模拟已结算提走）",
	}); err != nil {
		t.Fatal(err)
	}
	e.refund(o2, 0) // 全额退款：应冲回 1.00
	st, err := e.g.SettleRebates(e.ctx, 100)
	if err != nil || st.Clawed != 0 || st.Owed != 1 || st.Failed != 0 {
		t.Fatalf("余额不足时应部分扣回并记欠款：%+v %v", st, err)
	}
	rb := e.rebate(o2.TradeNo)
	if e.balance(inviter.ID) != 0 || rb.ReversedApplied != 30 || rb.Debt() != 70 || rb.DebtAt == nil {
		t.Fatalf("应只扣到余额为 0，其余 0.70 记为欠款：余额 %s %+v", e.balance(inviter.ID), rb)
	}
	if n := e.riskEvents(inviter.ID, model.RiskRebateDebt); n != 1 {
		t.Fatalf("应记一条风控事件：%d", n)
	}
	if total, n, err := e.g.RebateDebt(e.ctx, 0); err != nil || total != 70 || n != 1 {
		t.Fatalf("欠款合计：%s %d %v", total, n, err)
	}
	// 邀请人没有余额时，后续各轮任务不再处理这条返利，也不重复告警
	for i := 0; i < 3; i++ {
		if st, err := e.g.SettleRebates(e.ctx, 100); err != nil || st.Clawed+st.Owed+st.Failed != 0 {
			t.Fatalf("没有余额可扣时不应反复处理：%+v %v", st, err)
		}
	}
	if e.balance(inviter.ID) != 0 || e.riskEvents(inviter.ID, model.RiskRebateDebt) != 1 {
		t.Fatalf("余额不应为负、不应重复告警：%s", e.balance(inviter.ID))
	}
	// 邀请人余额转正（新的收入）：继续扣回，先扣一部分
	e.give(inviter.ID, 20)
	if st, _ := e.g.SettleRebates(e.ctx, 100); st.Owed != 1 || e.balance(inviter.ID) != 0 {
		t.Fatalf("有余额时应继续扣回：%+v 余额 %s", st, e.balance(inviter.ID))
	}
	if rb = e.rebate(o2.TradeNo); rb.Debt() != 50 || rb.DebtAt == nil || e.riskEvents(inviter.ID, model.RiskRebateDebt) != 1 {
		t.Fatalf("欠款应减少且不重复告警：%+v", rb)
	}
	// 余额足够：扣清，欠款标记清空
	e.give(inviter.ID, 200)
	if st, _ := e.g.SettleRebates(e.ctx, 100); st.Clawed != 1 || st.Owed != 0 {
		t.Fatalf("余额足够时应扣清：%+v", st)
	}
	if rb = e.rebate(o2.TradeNo); rb.Debt() != 0 || rb.DebtAt != nil || rb.ReversedApplied != 100 || e.balance(inviter.ID) != 150 {
		t.Fatalf("扣清后：余额 %s %+v", e.balance(inviter.ID), rb)
	}
	if total, n, _ := e.g.RebateDebt(e.ctx, inviter.ID); total != 0 || n != 0 {
		t.Fatalf("扣清后不应再有欠款：%s %d", total, n)
	}
	// 流水：三次扣回合计 1.00，没有任何一笔把余额扣成负数
	var sum money.Amount
	for _, r := range e.records(inviter.ID, model.BalInviteReverse) {
		sum += r.Amount
		if r.BalanceAfter < 0 {
			t.Fatalf("冲回流水不应把余额扣成负数：%+v", r)
		}
	}
	if sum != 100 {
		t.Fatalf("冲回流水合计应为 1.00：%s", sum)
	}
	e.verify(inviter.ID, invitee.ID)
}

// 欠款期间订单再次退款（应冲回金额变化）：重新评估并再次告警；新入账的返利先被用来抵扣欠款。
func TestInviteRebateDebtReevaluated(t *testing.T) {
	e := newEnv(t)
	openInvite(e, nil)
	inviter, invitee := e.invited()
	e.give(invitee.ID, 100000)

	o := e.paid(invitee.ID, 10000, 9800) // 返利 1.00
	e.settleAfter(2 * day)
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{
		MerchantID: inviter.ID, Direction: model.DirExpense, Amount: 100, BizType: model.BalAdjust, Remark: "测试扣款（模拟已结算提走）",
	}); err != nil {
		t.Fatal(err)
	}
	e.refund(o, 4000)
	if st, _ := e.g.SettleRebates(e.ctx, 100); st.Owed != 1 {
		t.Fatalf("应记欠款：%+v", st)
	}
	if rb := e.rebate(o.TradeNo); rb.Debt() != 40 || rb.DebtAt == nil {
		t.Fatalf("欠款 0.40：%+v", rb)
	}
	e.refund(o, 0) // 再退剩余：应冲回金额变为 1.00
	if rb := e.rebate(o.TradeNo); rb.Debt() != 100 || rb.DebtAt != nil {
		t.Fatalf("应冲回金额变化后应清空标记等待重新评估：%+v", rb)
	}
	// 多等一分钟：风控事件对同一商户、同一内容一分钟内去重（这里内容不同，不受影响）
	if st, _ := e.g.SettleRebates(e.ctx, 100); st.Owed != 1 {
		t.Fatalf("应再次评估：%+v", st)
	}
	if n := e.riskEvents(inviter.ID, model.RiskRebateDebt); n != 2 {
		t.Fatalf("欠款金额变化应再次告警：%d", n)
	}
	// 新的一笔返利入账后，同一轮任务里即被用来抵扣欠款
	e.paid(invitee.ID, 10000, 9800)
	st := e.settleAfter(2 * day)
	if st.Settled != 1 || st.Clawed != 1 || e.balance(inviter.ID) != 0 {
		t.Fatalf("新返利应先抵扣欠款：%+v 余额 %s", st, e.balance(inviter.ID))
	}
	if total, _, _ := e.g.RebateDebt(e.ctx, inviter.ID); total != 0 {
		t.Fatalf("欠款应已还清：%s", total)
	}
	e.verify(inviter.ID, invitee.ID)
}
