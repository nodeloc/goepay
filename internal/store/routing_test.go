package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestGroupsAndRules(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	def, err := store.GroupGet(ctx, pool, 0)
	if err != nil || def.Name == "" || string(def.Settings) != "{}" {
		t.Fatalf("默认组应由迁移创建：%+v %v", def, err)
	}
	vip := testutil.NewGroup(t, pool, func(g *model.MerchantGroup) {
		g.Name = "VIP"
		g.Sort = 5
		g.Settings = []byte(`{"settle_rate_bp":30}`)
	})
	if vip.ID == 0 || vip.CreatedAt.IsZero() {
		t.Fatalf("回填不完整：%+v", vip)
	}
	// 指定 ID 插入（导入场景）
	imp := &model.MerchantGroup{ID: 77, Name: "导入组"}
	if err := store.GroupInsert(ctx, pool, imp); err != nil || imp.ID != 77 {
		t.Fatalf("%+v %v", imp, err)
	}
	list, err := store.GroupList(ctx, pool)
	if err != nil || len(list) != 3 || list[2].ID != vip.ID {
		t.Fatalf("按 sort 排序，VIP(sort=5) 应在最后：%+v %v", list, err)
	}
	if hit, err := store.GroupUpdate(ctx, pool, vip.ID, store.Fields{"name": "VIP2", "settings": `{"a":1}`}); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	got, _ := store.GroupGet(ctx, pool, vip.ID)
	if got.Name != "VIP2" || string(got.Settings) != `{"a": 1}` {
		t.Fatalf("%+v", got)
	}
	if _, err := store.GroupUpdate(ctx, pool, vip.ID, store.Fields{"id": 9}); err == nil {
		t.Fatal("主键不允许更新")
	}

	// 规则：无记录 → (nil, nil)
	if r, err := store.GroupRuleGet(ctx, pool, vip.ID, testutil.PayTypeAlipay); r != nil || err != nil {
		t.Fatalf("无规则应返回 (nil, nil)：%+v %v", r, err)
	}
	ch := testutil.NewChannel(t, pool)
	roll := testutil.NewRoll(t, pool, []int64{ch.ID})
	rate := money.BP(9900)
	testutil.NewGroupRule(t, pool, model.GroupPayRule{GroupID: vip.ID, PayTypeID: testutil.PayTypeAlipay, Mode: model.RuleChannel, ChannelID: &ch.ID, RateBP: &rate})
	testutil.NewGroupRule(t, pool, model.GroupPayRule{GroupID: vip.ID, PayTypeID: testutil.PayTypeWxpay, Mode: model.RuleOff})
	r, err := store.GroupRuleGet(ctx, pool, vip.ID, testutil.PayTypeAlipay)
	if err != nil || r.Mode != model.RuleChannel || *r.ChannelID != ch.ID || r.RollID != nil || *r.RateBP != 9900 {
		t.Fatalf("%+v %v", r, err)
	}
	// 覆盖写：改为轮询组、费率置空
	testutil.NewGroupRule(t, pool, model.GroupPayRule{GroupID: vip.ID, PayTypeID: testutil.PayTypeAlipay, Mode: model.RuleRoll, RollID: &roll.ID})
	r, _ = store.GroupRuleGet(ctx, pool, vip.ID, testutil.PayTypeAlipay)
	if r.Mode != model.RuleRoll || r.ChannelID != nil || *r.RollID != roll.ID || r.RateBP != nil {
		t.Fatalf("upsert 应整体覆盖：%+v", r)
	}
	rules, _ := store.GroupRulesList(ctx, pool, vip.ID)
	if len(rules) != 2 || rules[0].PayTypeID != testutil.PayTypeAlipay {
		t.Fatalf("%+v", rules)
	}
	testutil.NewGroupRule(t, pool, model.GroupPayRule{GroupID: 0, PayTypeID: testutil.PayTypeAlipay, Mode: model.RuleAuto})
	all, _ := store.GroupRulesAll(ctx, pool)
	if len(all) != 3 || all[0].GroupID != 0 {
		t.Fatalf("%+v", all)
	}
	// 删除轮询组 → 规则中的 roll_id 置空（ON DELETE SET NULL）
	if hit, _ := store.RollDelete(ctx, pool, roll.ID); !hit {
		t.Fatal("删除轮询组应命中")
	}
	r, _ = store.GroupRuleGet(ctx, pool, vip.ID, testutil.PayTypeAlipay)
	if r == nil || r.RollID != nil {
		t.Fatalf("roll_id 应被置空：%+v", r)
	}
	if hit, _ := store.GroupRuleDelete(ctx, pool, vip.ID, testutil.PayTypeWxpay); !hit {
		t.Fatal("删除规则应命中")
	}
	if hit, _ := store.GroupRuleDelete(ctx, pool, vip.ID, testutil.PayTypeWxpay); hit {
		t.Fatal("重复删除不应命中")
	}

	// 删除：默认组不可删；有商户引用时外键冲突；空组可删且规则级联删除
	if hit, err := store.GroupDelete(ctx, pool, 0); err != nil || hit {
		t.Fatalf("默认组不可删除：hit=%v err=%v", hit, err)
	}
	m := testutil.NewMerchant(t, pool, func(m *model.Merchant) { m.GroupID = vip.ID })
	if _, err := store.GroupDelete(ctx, pool, vip.ID); !db.IsForeignKeyViolation(err) {
		t.Fatalf("仍有商户的组应外键冲突：%v", err)
	}
	_, _ = store.MerchantUpdate(ctx, pool, m.ID, store.Fields{"group_id": 0})
	if hit, err := store.GroupDelete(ctx, pool, vip.ID); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	if rules, _ := store.GroupRulesList(ctx, pool, vip.ID); len(rules) != 0 {
		t.Fatal("组规则应级联删除")
	}
	if _, err := store.GroupGet(ctx, pool, vip.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestPayTypes(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	all, err := store.PayTypeList(ctx, pool, false)
	if err != nil || len(all) != 7 || all[0].Name != "alipay" || all[6].Name != "usdt" {
		t.Fatalf("初始 7 种支付方式（含默认关闭的 paypal / stripe / usdt）：%+v %v", all, err)
	}
	enabled, _ := store.PayTypeList(ctx, pool, true)
	if len(enabled) != 2 {
		t.Fatalf("默认启用支付宝与微信：%+v", enabled)
	}
	// 新增「仅移动端」的支付宝
	mob := &model.PayType{Name: "alipay", ShowName: "支付宝(H5)", Device: model.PayDeviceMobile, Sort: 1, Status: model.StatusOn}
	if err := store.PayTypeInsert(ctx, pool, mob); err != nil {
		t.Fatal(err)
	}
	if mob.ID <= 100 {
		t.Fatalf("自增 ID 应从 100 之后开始：%d", mob.ID)
	}
	if err := store.PayTypeInsert(ctx, pool, &model.PayType{Name: "alipay", ShowName: "重复", Device: model.PayDeviceMobile}); !db.IsUniqueViolation(err) {
		t.Fatalf("(name, device) 应唯一：%v", err)
	}
	// 设备匹配：移动端优先精确设备；PC 回落到「全部设备」；0 只匹配全部设备
	if p, err := store.PayTypeGetByName(ctx, pool, "alipay", model.PayDeviceMobile); err != nil || p.ID != mob.ID {
		t.Fatalf("移动端应命中专用记录：%+v %v", p, err)
	}
	if p, err := store.PayTypeGetByName(ctx, pool, "alipay", model.PayDevicePC); err != nil || p.ID != 1 {
		t.Fatalf("PC 应回落到通用记录：%+v %v", p, err)
	}
	if p, err := store.PayTypeGetByName(ctx, pool, "alipay", 0); err != nil || p.ID != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	// 专用记录被禁用后，移动端回落到仍启用的通用记录
	if hit, err := store.PayTypeUpdate(ctx, pool, mob.ID, store.Fields{"status": model.StatusOff}); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	if p, _ := store.PayTypeGetByName(ctx, pool, "alipay", model.PayDeviceMobile); p.ID != 1 {
		t.Fatalf("应优先已启用的记录：%+v", p)
	}
	if _, err := store.PayTypeGetByName(ctx, pool, "nopay", 0); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if p, err := store.PayTypeGet(ctx, pool, 2); err != nil || p.Name != "wxpay" {
		t.Fatalf("%+v %v", p, err)
	}
	// 被通道引用的支付方式不可删除
	testutil.NewChannel(t, pool)
	if _, err := store.PayTypeDelete(ctx, pool, testutil.PayTypeAlipay); !db.IsForeignKeyViolation(err) {
		t.Fatalf("被引用应外键冲突：%v", err)
	}
	if hit, err := store.PayTypeDelete(ctx, pool, mob.ID); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
}

func TestChannels(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	mp := testutil.NewWxAccount(t, pool)
	a := testutil.NewChannel(t, pool, func(c *model.Channel) {
		c.Name = "支付宝主通道"
		c.Plugin = "alipay"
		c.RateBP = 9940
		c.CostBP = 38
		c.AppTypes = []string{"1", "2"}
		c.Config = "enc:v1:ciphertext"
		c.PayMin = ptr(money.Amount(100))
		c.DayLimit = 5_000_000
		c.TimeStart = ptr(int16(8))
		c.TimeStop = ptr(int16(22))
	})
	b := testutil.NewChannel(t, pool, func(c *model.Channel) {
		c.PayTypeID = testutil.PayTypeWxpay
		c.Plugin = "wxpay"
		c.Name = "微信直清通道"
		c.Mode = model.ChannelModeDirect
		c.Status = model.StatusOff
		c.WxMPID = &mp.ID
	})
	c := testutil.NewChannel(t, pool, func(c *model.Channel) { c.Name = "备用通道" }) // 名称不含数字，避免干扰「数字关键字匹配 ID」

	got, err := store.ChannelGet(ctx, pool, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Config != "enc:v1:ciphertext" || got.RateBP != 9940 || got.CostBP != 38 || len(got.AppTypes) != 2 ||
		*got.PayMin != 100 || got.PayMax != nil || got.DayLimit != 5_000_000 || *got.TimeStart != 8 || *got.TimeStop != 22 || got.LastPaidAt != nil {
		t.Fatalf("读取不符：%+v", got)
	}
	if c.AppTypes == nil || len(c.AppTypes) != 0 {
		t.Fatalf("app_types 应为非 nil 空切片：%#v", c.AppTypes)
	}
	if g, _ := store.ChannelGet(ctx, pool, b.ID); g.WxMPID == nil || *g.WxMPID != mp.ID || g.WxMiniID != nil {
		t.Fatalf("%+v", g)
	}

	all, _ := store.ChannelsAll(ctx, pool)
	if len(all) != 3 || all[0].ID != a.ID {
		t.Fatalf("%d", len(all))
	}
	byType, _ := store.ChannelsByPayType(ctx, pool, testutil.PayTypeAlipay, true)
	if len(byType) != 2 {
		t.Fatalf("%d", len(byType))
	}
	if wx, _ := store.ChannelsByPayType(ctx, pool, testutil.PayTypeWxpay, true); len(wx) != 0 {
		t.Fatal("关闭的通道不应返回")
	}
	if wx, _ := store.ChannelsByPayType(ctx, pool, testutil.PayTypeWxpay, false); len(wx) != 1 {
		t.Fatal("onlyEnabled=false 应包含关闭的通道")
	}

	// 列表过滤
	items, total, err := store.ChannelList(ctx, pool, store.ChannelFilter{}, store.Page{})
	if err != nil || total != 3 || items[0].ID != a.ID {
		t.Fatalf("默认 id 升序：%d %v", total, err)
	}
	_, total, _ = store.ChannelList(ctx, pool, store.ChannelFilter{Plugin: "mock"}, store.Page{})
	if total != 1 {
		t.Fatalf("按插件：%d", total)
	}
	_, total, _ = store.ChannelList(ctx, pool, store.ChannelFilter{Status: ptr(int16(model.StatusOff)), PayTypeID: testutil.PayTypeWxpay}, store.Page{})
	if total != 1 {
		t.Fatalf("按状态+支付方式：%d", total)
	}
	_, total, _ = store.ChannelList(ctx, pool, store.ChannelFilter{Mode: ptr(int16(model.ChannelModeDirect))}, store.Page{})
	if total != 1 {
		t.Fatalf("按模式：%d", total)
	}
	items, total, _ = store.ChannelList(ctx, pool, store.ChannelFilter{Keyword: "主通道"}, store.Page{})
	if total != 1 || items[0].ID != a.ID {
		t.Fatalf("关键字：%d", total)
	}
	items, _, _ = store.ChannelList(ctx, pool, store.ChannelFilter{Keyword: itoa(c.ID)}, store.Page{})
	if len(items) != 1 || items[0].ID != c.ID {
		t.Fatalf("数字关键字匹配 ID：%d", len(items))
	}
	items, _, _ = store.ChannelList(ctx, pool, store.ChannelFilter{Sort: "-id"}, store.Page{Size: 1})
	if len(items) != 1 || items[0].ID != c.ID {
		t.Fatal("-id 排序 + 分页")
	}
	if _, _, err := store.ChannelList(ctx, pool, store.ChannelFilter{Sort: "name;DROP TABLE channels"}, store.Page{}); err != nil {
		t.Fatalf("非法排序键应回落默认：%v", err)
	}

	// 更新：白名单
	hit, err := store.ChannelUpdate(ctx, pool, a.ID, store.Fields{"status": model.StatusOff, "config": "enc:v1:new", "app_types": []string{"3"}, "pay_min": nil})
	if err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	got, _ = store.ChannelGet(ctx, pool, a.ID)
	if got.Status != model.StatusOff || got.Config != "enc:v1:new" || len(got.AppTypes) != 1 || got.PayMin != nil {
		t.Fatalf("%+v", got)
	}
	for _, bad := range []store.Fields{{"id": 1}, {"last_paid_at": time.Now()}, {"created_at": time.Now()}, {"nope": 1}} {
		if _, err := store.ChannelUpdate(ctx, pool, a.ID, bad); err == nil {
			t.Errorf("%v 应被拒绝", bad)
		}
	}
	if _, err := store.ChannelUpdate(ctx, pool, a.ID, store.Fields{"rate_bp": 10001}); !db.IsCheckViolation(err) {
		t.Fatalf("费率超范围应违反 CHECK：%v", err)
	}

	at := time.Now().Truncate(time.Millisecond)
	if err := store.ChannelTouchPaid(ctx, pool, a.ID, at); err != nil {
		t.Fatal(err)
	}
	if got, _ = store.ChannelGet(ctx, pool, a.ID); got.LastPaidAt == nil || !got.LastPaidAt.Equal(at) {
		t.Fatalf("%+v", got.LastPaidAt)
	}

	// 公众号被通道绑定时不可删除
	if _, err := store.WxAccountDelete(ctx, pool, mp.ID); !db.IsForeignKeyViolation(err) {
		t.Fatalf("被绑定应外键冲突：%v", err)
	}
	if hit, err := store.ChannelDelete(ctx, pool, b.ID); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	if hit, _ := store.ChannelDelete(ctx, pool, b.ID); hit {
		t.Fatal("重复删除不应命中")
	}
	if _, err := store.ChannelGet(ctx, pool, b.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	// 不存在的支付方式 → 外键冲突
	bad := &model.Channel{PayTypeID: 99999, Plugin: "mock", Name: "x"}
	if err := store.ChannelInsert(ctx, pool, bad); !db.IsForeignKeyViolation(err) {
		t.Fatalf("%v", err)
	}
}

func TestRolls(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	c1, c2 := testutil.NewChannel(t, pool), testutil.NewChannel(t, pool)

	empty := testutil.NewRoll(t, pool, nil)
	if empty.Items == nil || len(empty.Items) != 0 {
		t.Fatalf("无成员应读出空切片：%#v", empty.Items)
	}
	r := testutil.NewRoll(t, pool, []int64{c1.ID, c2.ID}, func(r *model.ChannelRoll) {
		r.Kind = model.RollWeighted
		r.Items[1].Weight = 9
	})
	got, err := store.RollGet(ctx, pool, r.ID)
	if err != nil || got.Kind != model.RollWeighted || len(got.Items) != 2 || got.Items[0].ChannelID != c1.ID || got.Items[1].Weight != 9 {
		t.Fatalf("%+v %v", got, err)
	}
	// 更新 items：传结构体切片或 nil
	if hit, err := store.RollUpdate(ctx, pool, r.ID, store.Fields{"items": []model.RollItem{{ChannelID: c2.ID, Weight: 3}}, "name": "新名称"}); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	got, _ = store.RollGet(ctx, pool, r.ID)
	if got.Name != "新名称" || len(got.Items) != 1 || got.Items[0].ChannelID != c2.ID || got.Items[0].Weight != 3 {
		t.Fatalf("%+v", got)
	}
	if hit, err := store.RollUpdate(ctx, pool, r.ID, store.Fields{"items": nil}); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	if got, _ = store.RollGet(ctx, pool, r.ID); len(got.Items) != 0 {
		t.Fatalf("%+v", got.Items)
	}
	if _, err := store.RollUpdate(ctx, pool, r.ID, store.Fields{"id": 5}); err == nil {
		t.Fatal("主键不允许更新")
	}

	wx := testutil.NewRoll(t, pool, nil, func(r *model.ChannelRoll) { r.PayTypeID = testutil.PayTypeWxpay })
	all, _ := store.RollsAll(ctx, pool)
	if len(all) != 3 {
		t.Fatalf("%d", len(all))
	}
	if l, _ := store.RollList(ctx, pool, testutil.PayTypeWxpay); len(l) != 1 || l[0].ID != wx.ID {
		t.Fatalf("%+v", l)
	}
	if l, _ := store.RollList(ctx, pool, 0); len(l) != 3 {
		t.Fatalf("%d", len(l))
	}
	if hit, _ := store.RollDelete(ctx, pool, wx.ID); !hit {
		t.Fatal("删除应命中")
	}
	if _, err := store.RollGet(ctx, pool, wx.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestWxAccounts(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	mp := testutil.NewWxAccount(t, pool, func(a *model.WxAccount) { a.AppID = "wx0000000000000001"; a.AppSecret = "enc:v1:s" })
	mini := testutil.NewWxAccount(t, pool, func(a *model.WxAccount) { a.Kind = model.WxKindMini })

	got, err := store.WxAccountGet(ctx, pool, mp.ID)
	if err != nil || got.AppSecret != "enc:v1:s" || got.Kind != model.WxKindMP || got.CreatedAt.IsZero() {
		t.Fatalf("%+v %v", got, err)
	}
	if g, err := store.WxAccountGetByAppID(ctx, pool, "wx0000000000000001"); err != nil || g.ID != mp.ID {
		t.Fatalf("%+v %v", g, err)
	}
	if l, _ := store.WxAccountList(ctx, pool, nil); len(l) != 2 {
		t.Fatalf("%d", len(l))
	}
	if l, _ := store.WxAccountList(ctx, pool, ptr(int16(model.WxKindMini))); len(l) != 1 || l[0].ID != mini.ID {
		t.Fatalf("%+v", l)
	}
	if hit, err := store.WxAccountUpdate(ctx, pool, mp.ID, store.Fields{"name": "改名", "appsecret": "enc:v1:new", "status": model.StatusOff}); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	if got, _ = store.WxAccountGet(ctx, pool, mp.ID); got.Name != "改名" || got.AppSecret != "enc:v1:new" || got.Status != model.StatusOff {
		t.Fatalf("%+v", got)
	}
	if hit, _ := store.WxAccountDelete(ctx, pool, mini.ID); !hit {
		t.Fatal("删除应命中")
	}
	if _, err := store.WxAccountGet(ctx, pool, mini.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
}
