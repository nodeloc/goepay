package importer

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/bepusdt"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// fakeSeal 让测试能看出某个值确实经过了加密函数。
func fakeSeal(s string) (string, error) { return "sealed(" + s + ")", nil }

func isSkip(err error) bool {
	var se errSkip
	return errors.As(err, &se)
}

func TestMapAdminPerms(t *testing.T) {
	cases := []struct {
		in      string
		want    []string
		unknown int
	}{
		{"", []string{model.PermDashboardView}, 0},
		{`["OrderList","RefundList","SettleList"]`, []string{model.PermOrderView, model.PermSettleView}, 0},
		{"MerchantList,PayChannel,ComplainList", []string{model.PermChannelView, model.PermComplaintView, model.PermMerchantView}, 0},
		{"Dashboard|SystemLog|Mystery", []string{model.PermDashboardView, model.PermSystemLog}, 1},
		{"Mystery,Other", []string{model.PermDashboardView}, 2},
	}
	for _, c := range cases {
		perms, unknown := mapAdminPerms(c.in)
		if !reflect.DeepEqual(perms, c.want) || len(unknown) != c.unknown {
			t.Errorf("mapAdminPerms(%q) = %v, %v；期望 %v，未识别 %d 个", c.in, perms, unknown, c.want, c.unknown)
		}
		for _, p := range perms {
			if strings.HasSuffix(p, ".operate") || strings.HasSuffix(p, ".edit") || p == model.PermSystemAdmin {
				t.Errorf("映射出的权限 %s 不是只读权限", p)
			}
		}
	}
}

func TestMapAdmin(t *testing.T) {
	const bcryptHash = "$2y$10$abcdefghijklmnopqrstuuJ8Zr0q0q0q0q0q0q0q0q0q0q0q0q0q0q"
	a, notes, err := mapAdmin(RowOf("uid", 1, "username", " root ", "password", bcryptHash, "totp", 1,
		"totp_secret", "jbswy3dpehpk3pxpjbswy3dpehpk3pxp", "status", 1, "super", 1, "permission", nil,
		"addtime", "2026-01-02 03:04:05", "lasttime", "2026-02-02 03:04:05"), fakeSeal)
	if err != nil {
		t.Fatal(err)
	}
	if a.Username != "root" || a.PasswordHash != bcryptHash || !a.IsSuper || a.Status != model.StatusOn || len(notes) != 0 {
		t.Errorf("超级管理员映射不对：%+v %v", a, notes)
	}
	if !a.TOTPEnabled || a.TOTPSecret == nil || *a.TOTPSecret != "sealed(JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP)" {
		t.Errorf("两步验证密钥应转成大写并加密，得到 %v", a.TOTPSecret)
	}
	if a.CreatedAt.IsZero() || a.LastLoginAt == nil {
		t.Error("时间应被带入")
	}

	// 普通管理员：只给查看类权限；无法识别的两步验证密钥 → 关闭两步验证
	a, notes, err = mapAdmin(RowOf("uid", 2, "username", "ops", "password", bcryptHash, "totp", 1, "totp_secret", "???",
		"status", 0, "super", 0, "permission", "OrderList,Whatever"), fakeSeal)
	if err != nil {
		t.Fatal(err)
	}
	if a.IsSuper || a.Status != model.StatusOff || a.TOTPEnabled || a.TOTPSecret != nil {
		t.Errorf("普通管理员映射不对：%+v", a)
	}
	if !strings.Contains(strings.Join(notes, "；"), "停用") {
		t.Errorf("无法识别两步验证密钥时应在报告中说明已导入为停用：%v", notes)
	}
	if !reflect.DeepEqual(a.Permissions, []string{model.PermOrderView}) || len(notes) != 3 {
		t.Errorf("权限或说明不对：%v %v", a.Permissions, notes)
	}

	// 回归（安全审查）：原本启用的管理员两步验证密钥无法识别时，不能静默关闭两步验证后照常启用，应导入为停用
	a, notes, err = mapAdmin(RowOf("uid", 6, "username", "boss", "password", bcryptHash, "totp", 1, "totp_secret", "???",
		"status", 1, "super", 1, "permission", nil), fakeSeal)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != model.StatusOff || a.TOTPEnabled || len(notes) != 1 || !strings.Contains(notes[0], "停用") {
		t.Errorf("两步验证密钥无法识别的管理员应导入为停用：%+v %v", a, notes)
	}

	for _, r := range []Row{
		RowOf("uid", 3, "username", "", "password", bcryptHash),
		RowOf("uid", 4, "username", "plain", "password", "123456"),
		RowOf("uid", 5, "username", "md5", "password", "e10adc3949ba59abbe56e057f20f883e"),
	} {
		if _, _, err := mapAdmin(r, fakeSeal); !isSkip(err) {
			t.Errorf("%v 应被跳过，得到 %v", r.Str("username"), err)
		}
	}
}

func newMerchantContext() *merchantContext {
	return &merchantContext{Groups: map[int64]bool{0: true, 2: true}, SeenEmails: map[string]int64{}, SeenPhones: map[string]int64{}}
}

func TestMapMerchant(t *testing.T) {
	mc := newMerchantContext()
	m, notes, err := mapMerchant(RowOf(
		"uid", 1000, "gid", 2, "upid", 0, "key", "k0123456789abcdef0123456789abcde", "pwd", "0123456789abcdef0123456789abcdef",
		"account", "payee@example.com", "username", "张三", "settle_id", 2, "money", "1234.56",
		"email", "Shop@Example.com", "phone", "13800000000", "qq", "10001", "url", "shop.example.com",
		"addtime", "2026-01-02 03:04:05", "lasttime", nil,
		"pay", 1, "settle", 1, "keylogin", 1, "mode", 1, "status", 1, "refund", 0, "transfer", 1, "keytype", 0,
		"publickey", nil, "pay_minmoney", "1", "pay_maxmoney", "", "totp", 0,
	), mc, fakeSeal)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 0 {
		t.Errorf("不应有说明：%v", notes)
	}
	if m.ID != 1000 || m.GroupID != 2 || m.APIKey != "sealed(k0123456789abcdef0123456789abcde)" {
		t.Errorf("基本字段不对：%+v", m)
	}
	// 回归（安全审查）：旧 MD5 哈希不能原样落库，应再包一层 argon2id
	if !strings.HasPrefix(m.PasswordHash, auth.LegacyWrappedPrefix+"argon2id$") || strings.Contains(m.PasswordHash, "0123456789abcdef0123456789abcdef") {
		t.Errorf("口令哈希应为包装后的 argon2id，得到 %q", m.PasswordHash)
	}
	if m.Balance != 123456 || m.SettleType != model.SettleWxpay || m.SettleAccount != "payee@example.com" || m.SettleName != "张三" {
		t.Errorf("余额或结算信息不对：%+v", m)
	}
	if m.Email == nil || *m.Email != "Shop@Example.com" || m.Phone == nil || *m.Phone != "13800000000" {
		t.Errorf("邮箱 / 手机不对：%v %v", m.Email, m.Phone)
	}
	if m.Status != model.MerchantNormal || m.PayStatus != 1 || m.SettleStatus != 1 || m.RefundEnabled || !m.TransferEnabled || !m.KeyLogin {
		t.Errorf("开关不对：%+v", m)
	}
	if m.FeeMode != model.FeeModeBuyer {
		t.Error("mode=1 应映射为买家承担手续费")
	}
	if m.PayMin == nil || *m.PayMin != 100 || m.PayMax != nil {
		t.Errorf("限额不对：%v %v", m.PayMin, m.PayMax)
	}
	if m.CreatedAt.IsZero() || m.LastLoginAt != nil {
		t.Error("时间不对")
	}

	// 第二个商户：邮箱只差大小写（重复）、手机为空串、用户组不存在、封禁、公钥无效、有保证金
	m2, notes, err := mapMerchant(RowOf(
		"uid", 1001, "gid", 9, "key", "kkkk", "pwd", "", "money", "-5.00", "email", "shop@example.com", "phone", "",
		"status", 0, "pay", 1, "settle", 0, "keytype", 1, "publickey", "not-a-key", "deposit", "100.00", "cert", 1,
		"totp", 1, "totp_secret", "",
	), mc, fakeSeal)
	if err != nil {
		t.Fatal(err)
	}
	if m2.Email != nil || m2.Phone != nil {
		t.Errorf("重复的邮箱与空手机号都应为 NULL：%v %v", m2.Email, m2.Phone)
	}
	if m2.GroupID != 0 || m2.Status != model.MerchantBanned || m2.SettleStatus != 0 || m2.Balance != -500 || m2.PasswordHash != "" {
		t.Errorf("映射不对：%+v", m2)
	}
	if m2.KeyType != model.KeyTypeRSAOnly || m2.PublicKey != "" || m2.TOTPEnabled {
		t.Errorf("密钥类型 / 公钥 / 两步验证不对：%+v", m2)
	}
	if !m2.RefundEnabled || m2.TransferEnabled || m2.KeyLogin {
		t.Error("源库缺少的列应取默认值：允许退款、不允许代付、不允许密钥登录")
	}
	if len(notes) != 7 {
		t.Errorf("应有 7 条说明（用户组、公钥×2、邮箱、两步验证、保证金、实名），得到 %d 条：%v", len(notes), notes)
	}
	for _, n := range notes {
		if strings.Contains(n, "shop@example.com") || strings.Contains(n, "kkkk") {
			t.Errorf("说明里不应出现邮箱或密钥：%s", n)
		}
	}

	// 待审核；口令哈希格式不对
	m3, notes, err := mapMerchant(RowOf("uid", 1002, "key", "k", "pwd", "short", "pay", 2, "status", 1), mc, fakeSeal)
	if err != nil {
		t.Fatal(err)
	}
	if m3.Status != model.MerchantPending || m3.PayStatus != 1 || m3.PasswordHash != "" || len(notes) != 1 {
		t.Errorf("待审核商户映射不对：%+v %v", m3, notes)
	}

	for name, r := range map[string]Row{
		"ID 无效": RowOf("uid", 0, "key", "k"),
		"密钥为空":  RowOf("uid", 1003, "key", " "),
		"余额非法":  RowOf("uid", 1004, "key", "k", "money", "abc"),
	} {
		if _, _, err := mapMerchant(r, mc, fakeSeal); !isSkip(err) {
			t.Errorf("%s：应被跳过，得到 %v", name, err)
		}
	}
}

func TestMapGroupRules(t *testing.T) {
	rc := ruleContext{PayTypes: map[int]bool{1: true, 2: true, 3: true, 4: true}, Channels: map[int64]bool{7: true}, Rolls: map[int64]bool{5: true}}
	info := `{"1":{"type":"","channel":"-1","rate":""},"2":{"type":"","channel":"0","rate":""},` +
		`"3":{"type":"","channel":"7","rate":"98.5"},"4":{"type":"roll","channel":5,"rate":99},"9":{"type":"","channel":"-1","rate":""}}`
	rules, notes, err := mapGroupRules(3, info, rc)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 4 || len(notes) != 1 {
		t.Fatalf("应得到 4 条规则、1 条说明（支付方式 9 不存在），得到 %d / %v", len(rules), notes)
	}
	bp := func(v money.BP) *money.BP { return &v }
	id := func(v int64) *int64 { return &v }
	want := []model.GroupPayRule{
		{GroupID: 3, PayTypeID: 1, Mode: model.RuleAuto},
		{GroupID: 3, PayTypeID: 2, Mode: model.RuleOff},
		{GroupID: 3, PayTypeID: 3, Mode: model.RuleChannel, ChannelID: id(7), RateBP: bp(9850)},
		{GroupID: 3, PayTypeID: 4, Mode: model.RuleRoll, RollID: id(5), RateBP: bp(9900)},
	}
	if !reflect.DeepEqual(rules, want) {
		t.Errorf("规则不对：\n得到 %+v\n期望 %+v", rules, want)
	}

	// 引用不存在的通道 / 轮询组 → 自动；非法费率 → 使用通道费率；子通道模式 → 自动
	rules, notes, err = mapGroupRules(1, `{"1":{"type":"","channel":"99","rate":"abc"},"2":{"type":"roll","channel":"99","rate":""},"3":{"channel":"-4"}}`, rc)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 3 || len(notes) != 4 {
		t.Fatalf("得到 %d 条规则、%d 条说明：%v", len(rules), len(notes), notes)
	}
	for _, r := range rules {
		if r.Mode != model.RuleAuto || r.ChannelID != nil || r.RollID != nil || r.RateBP != nil {
			t.Errorf("应退回自动：%+v", r)
		}
	}

	for _, in := range []string{"", "null", "[]"} {
		if rules, _, err := mapGroupRules(1, in, rc); err != nil || len(rules) != 0 {
			t.Errorf("mapGroupRules(%q) 应为空，得到 %v %v", in, rules, err)
		}
	}
	if _, _, err := mapGroupRules(1, "{bad json", rc); err == nil {
		t.Error("非法 JSON 应报错")
	}
}

func TestMapOrder(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, model.Location)
	oc := orderContext{
		Channels: map[int64]channelState{1: {RateBP: 9900, Mode: model.ChannelModePlatform}, 2: {RateBP: 10000, Mode: model.ChannelModeDirect}},
		Now:      now, Expire: 30 * time.Minute,
	}
	base := func(extra ...any) Row {
		r := RowOf("trade_no", "2026053112000000001", "out_trade_no", "M1", "api_trade_no", "UP1", "uid", 1000, "tid", 0,
			"type", 1, "channel", 1, "name", "测试商品", "money", "100.00", "realmoney", "100.00", "getmoney", "99.00",
			"profitmoney", "1.00", "refundmoney", nil, "notify_url", "https://shop.example.com/notify",
			"return_url", "https://shop.example.com/return", "param", "p", "addtime", "2026-05-31 23:59:58",
			"endtime", "2026-06-01 00:00:05", "date", "2026-05-31", "domain", "shop.example.com", "ip", "192.0.2.10",
			"buyer", "buyer-1", "status", 1, "notify", 0, "notifytime", nil, "version", 1)
		for k, v := range RowOf(extra...) {
			r[k] = v
		}
		return r
	}

	// 已支付、回调成功
	mo, err := mapOrder(base(), oc)
	if err != nil {
		t.Fatal(err)
	}
	o := mo.Order
	if o.Amount != 10000 || o.PayAmount != 10000 || o.MerchantAmount != 9900 || o.Profit != 100 || o.Refunded != 0 {
		t.Errorf("金额不对：%+v", o)
	}
	if o.RateBP != 9900 || o.ChannelMode != model.ChannelModePlatform || o.BizType != model.BizAPI || o.SignVersion != model.SignV2 {
		t.Errorf("费率 / 模式 / 类型 / 版本不对：%+v", o)
	}
	if o.TradeDate.String() != "2026-05-31" || !o.CreatedAt.Equal(time.Date(2026, 5, 31, 15, 59, 58, 0, time.UTC)) {
		t.Errorf("时间不对：%s %s", o.TradeDate, o.CreatedAt.UTC())
	}
	if o.PaidAt == nil || model.DateOf(*o.PaidAt).String() != "2026-06-01" || o.ClosedAt != nil || o.ExpireAt != nil {
		t.Errorf("支付时间应保留，且已支付订单没有关闭 / 过期时间：%+v", o)
	}
	if mo.Notify == nil || mo.Notify.Status != model.NotifySuccess || mo.Notify.Attempts != 1 || mo.Notify.LastError != "" {
		t.Errorf("回调记录应为成功：%+v", mo.Notify)
	}
	if string(o.Ext) != `{"import":"epay"}` || len(mo.Notes) != 0 {
		t.Errorf("ext 或说明不对：%s %v", o.Ext, mo.Notes)
	}

	cases := []struct {
		name  string
		row   Row
		check func(t *testing.T, mo *mappedOrder)
	}{
		{"回调失败 2 次 → 放弃", base("notify", 2, "notifytime", "2026-06-01 00:10:00"), func(t *testing.T, mo *mappedOrder) {
			n := mo.Notify
			if n == nil || n.Status != model.NotifyAbandoned || n.Attempts != 2 || n.LastError == "" {
				t.Fatalf("回调记录不对：%+v", n)
			}
			if !n.LastAt.Equal(time.Date(2026, 6, 1, 0, 10, 0, 0, model.Location)) {
				t.Errorf("最近尝试时间不对：%s", n.LastAt)
			}
		}},
		{"回调已放弃（-1）", base("notify", -1), func(t *testing.T, mo *mappedOrder) {
			if mo.Notify == nil || mo.Notify.Status != model.NotifyAbandoned || mo.Notify.Attempts != 5 {
				t.Errorf("回调记录不对：%+v", mo.Notify)
			}
		}},
		{"没有回调地址 → 不生成回调记录", base("notify_url", nil), func(t *testing.T, mo *mappedOrder) {
			if mo.Notify != nil {
				t.Error("不应生成回调记录")
			}
		}},
		{"充值订单（tid=2）不回调", base("tid", 2), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.BizType != model.BizRecharge || mo.Notify != nil {
				t.Errorf("不对：%+v %+v", mo.Order.BizType, mo.Notify)
			}
		}},
		{"收款码订单（tid=3）", base("tid", 3, "version", 0), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.BizType != model.BizQRCode || mo.Order.SignVersion != model.SignV1 {
				t.Errorf("不对：%+v", mo.Order)
			}
		}},
		{"无对应类型（tid=4）→ 普通订单并记录原值", base("tid", 4), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.BizType != model.BizAPI || !strings.Contains(string(mo.Order.Ext), `"epay_tid":4`) || len(mo.Notes) != 1 || mo.Notify != nil {
				t.Errorf("不对：%+v %s %v", mo.Order.BizType, mo.Order.Ext, mo.Notes)
			}
		}},
		{"已退款且有退款金额", base("status", 2, "refundmoney", "30.00"), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.Status != model.OrderRefunded || mo.Order.Refunded != 3000 {
				t.Errorf("不对：%+v", mo.Order)
			}
		}},
		{"已退款但没有退款金额 → 视为全额", base("status", 2), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.Refunded != 10000 {
				t.Errorf("累计退款应为实付金额，得到 %d", mo.Order.Refunded)
			}
		}},
		{"已支付但缺少支付时间 → 用创建时间", base("endtime", nil), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.PaidAt == nil || !mo.Order.PaidAt.Equal(mo.Order.CreatedAt) || len(mo.Notes) != 1 {
				t.Errorf("不对：%v %v", mo.Order.PaidAt, mo.Notes)
			}
		}},
		{"已支付但没有 realmoney → 实付取订单金额", base("realmoney", nil, "getmoney", "100.00"), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.PayAmount != 10000 {
				t.Errorf("实付应为订单金额，得到 %d", mo.Order.PayAmount)
			}
		}},
		{"过期的未支付订单 → 直接关闭", base("status", 0, "endtime", nil, "api_trade_no", nil), func(t *testing.T, mo *mappedOrder) {
			o := mo.Order
			if o.PaidAt != nil || o.ClosedAt == nil || o.ExpireAt == nil || !o.ClosedAt.Equal(o.CreatedAt.Add(30*time.Minute)) || mo.Notify != nil {
				t.Errorf("不对：%+v", o)
			}
		}},
		{"刚创建的未支付订单 → 保持可支付", base("status", 0, "endtime", nil, "addtime", "2026-06-01 11:50:00"), func(t *testing.T, mo *mappedOrder) {
			o := mo.Order
			if o.ClosedAt != nil || o.ExpireAt == nil || !o.ExpireAt.After(now) {
				t.Errorf("不对：%+v", o)
			}
		}},
		{"收银台未选通道（type=0, channel=0）", base("status", 0, "type", 0, "channel", 0, "realmoney", nil, "getmoney", nil, "endtime", nil), func(t *testing.T, mo *mappedOrder) {
			o := mo.Order
			if o.PayTypeID != 0 || o.ChannelID != 0 || o.PayAmount != 0 || o.RateBP != money.FullBP {
				t.Errorf("不对：%+v", o)
			}
		}},
		{"直清通道：记录通道模式", base("channel", 2, "getmoney", "100.00"), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.ChannelMode != model.ChannelModeDirect || mo.Order.RateBP != 10000 {
				t.Errorf("不对：%+v", mo.Order)
			}
		}},
		{"缺少 date 列 → 取创建时间的业务日", base("date", nil), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.TradeDate.String() != "2026-05-31" {
				t.Errorf("得到 %s", mo.Order.TradeDate)
			}
		}},
		{"商户订单号为空 → 用平台订单号", base("out_trade_no", ""), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.OutTradeNo != mo.Order.TradeNo || len(mo.Notes) != 1 {
				t.Errorf("不对：%q %v", mo.Order.OutTradeNo, mo.Notes)
			}
		}},
		{"冻结订单状态原样保留", base("status", 3), func(t *testing.T, mo *mappedOrder) {
			if mo.Order.Status != model.OrderFrozen || mo.Order.PaidAt == nil {
				t.Errorf("不对：%+v", mo.Order)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mo, err := mapOrder(c.row, oc)
			if err != nil {
				t.Fatal(err)
			}
			c.check(t, mo)
		})
	}

	for name, r := range map[string]Row{
		"订单号为空":  base("trade_no", ""),
		"金额为 0":  base("money", "0.00"),
		"金额非法":   base("money", "x"),
		"未知状态":   base("status", 9),
		"创建时间无效": base("addtime", "0000-00-00 00:00:00"),
	} {
		if _, err := mapOrder(r, oc); !isSkip(err) {
			t.Errorf("%s：应被跳过，得到 %v", name, err)
		}
	}
}

func TestMapRefund(t *testing.T) {
	rf, err := mapRefund(RowOf("refund_no", "R1", "out_refund_no", "", "trade_no", "T1", "uid", 1000, "money", "12.30",
		"reducemoney", "12.00", "status", 1, "addtime", "2026-01-01 10:00:00", "endtime", "2026-01-01 10:00:03"))
	if err != nil {
		t.Fatal(err)
	}
	if rf.OutRefundNo != "R1" || rf.Amount != 1230 || rf.DeductAmount != 1200 || rf.Status != model.RefundSuccess || rf.FinishedAt == nil {
		t.Errorf("不对：%+v", rf)
	}
	rf, err = mapRefund(RowOf("refund_no", "R2", "out_refund_no", "OR2", "trade_no", "T1", "uid", 1000, "money", "1", "status", 0,
		"addtime", "2026-01-01 10:00:00"))
	if err != nil || rf.Status != model.RefundProcessing || rf.FinishedAt != nil || rf.DeductAmount != 0 {
		t.Errorf("处理中的退款不应有完成时间：%+v %v", rf, err)
	}
	for name, r := range map[string]Row{
		"金额为 0": RowOf("refund_no", "R3", "trade_no", "T1", "money", "0", "status", 1, "addtime", "2026-01-01 10:00:00"),
		"缺订单号":  RowOf("refund_no", "R4", "trade_no", "", "money", "1", "status", 1, "addtime", "2026-01-01 10:00:00"),
		"未知状态":  RowOf("refund_no", "R5", "trade_no", "T1", "money", "1", "status", 7, "addtime", "2026-01-01 10:00:00"),
		"没有时间":  RowOf("refund_no", "R6", "trade_no", "T1", "money", "1", "status", 1),
	} {
		if _, err := mapRefund(r); !isSkip(err) {
			t.Errorf("%s：应被跳过，得到 %v", name, err)
		}
	}
}

func TestMapSettlement(t *testing.T) {
	s, notes, err := mapSettlement(RowOf("id", 1, "uid", 1000, "batch", "B1", "auto", 1, "type", 1, "account", "a@example.com",
		"username", "张三", "money", "100.00", "realmoney", "99.50", "status", 1, "addtime", "2026-01-01 00:00:00", "endtime", "2026-01-01 09:00:00"))
	if err != nil || len(notes) != 0 {
		t.Fatal(err, notes)
	}
	if s.Amount != 10000 || s.RealAmount != 9950 || s.Fee != 50 || s.Status != model.SettleDone || !s.Auto || s.FinishedAt == nil {
		t.Errorf("不对：%+v", s)
	}
	// 结算失败（3）：源系统没有退回余额，不能当作「已驳回」
	s, notes, err = mapSettlement(RowOf("id", 2, "uid", 1000, "auto", 0, "type", 9, "account", "a", "username", "b",
		"money", "50", "realmoney", nil, "status", 3, "result", "账号不存在"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != model.SettlePending || !strings.Contains(s.Result, "结算失败") || !strings.Contains(s.Result, "账号不存在") || len(notes) != 2 {
		t.Errorf("不对：%+v %v", s, notes)
	}
	if s.SettleType != model.SettleAlipay || s.RealAmount != 5000 || s.Fee != 0 || s.Auto {
		t.Errorf("不对：%+v", s)
	}
	if _, _, err := mapSettlement(RowOf("id", 3, "money", "0", "status", 0)); !isSkip(err) {
		t.Error("金额为 0 应被跳过")
	}
	if _, _, err := mapSettlement(RowOf("id", 4, "money", "1", "status", 8)); !isSkip(err) {
		t.Error("未知状态应被跳过")
	}
}

func TestMapTransfer(t *testing.T) {
	tr, err := mapTransfer(RowOf("biz_no", "B1", "out_biz_no", "OB1", "pay_order_no", "UP1", "uid", 1000, "type", "Alipay", "channel", 1,
		"account", "a@example.com", "username", "张三", "money", "10.00", "costmoney", "10.10", "addtime", "2026-01-01 10:00:00",
		"paytime", "2026-01-01 10:00:05", "status", 1, "api", 1, "desc", "备注", "result", ""))
	if err != nil {
		t.Fatal(err)
	}
	if tr.PayType != "alipay" || tr.Amount != 1000 || tr.CostAmount != 1010 || tr.Status != model.TransferSuccess ||
		tr.Source != model.TransferSourceAPI || tr.PaidAt == nil || tr.APIOrderNo != "UP1" || tr.Remark != "备注" {
		t.Errorf("不对：%+v", tr)
	}
	tr, _ = mapTransfer(RowOf("biz_no", "B2", "uid", 0, "type", "bank", "money", "1", "status", 2, "api", 0))
	if tr == nil || tr.Source != model.TransferSourceAdmin || tr.PaidAt != nil {
		t.Errorf("平台发起的代付不对：%+v", tr)
	}
	tr, _ = mapTransfer(RowOf("biz_no", "B3", "uid", 1000, "type", "wxpay", "money", "1", "status", 0, "api", 0))
	if tr == nil || tr.Source != model.TransferSourceMerchant {
		t.Errorf("商户后台发起的代付不对：%+v", tr)
	}
	for name, r := range map[string]Row{
		"方式不支持": RowOf("biz_no", "B4", "type", "paypal", "money", "1", "status", 0),
		"金额为 0": RowOf("biz_no", "B5", "type", "alipay", "money", "0", "status", 0),
		"未知状态":  RowOf("biz_no", "B6", "type", "alipay", "money", "1", "status", 5),
		"单号为空":  RowOf("biz_no", "", "type", "alipay", "money", "1", "status", 0),
	} {
		if _, err := mapTransfer(r); !isSkip(err) {
			t.Errorf("%s：应被跳过，得到 %v", name, err)
		}
	}
}

func TestRiskKindAndLog(t *testing.T) {
	for typ, want := range map[int64]string{0: model.RiskKeyword, 1: "success_rate", 2: model.RiskNotifyFail, 3: "complaint_rate", 8: "epay_8"} {
		if got := riskKind(typ); got != want {
			t.Errorf("riskKind(%d) = %q，期望 %q", typ, got, want)
		}
	}
	cases := []struct {
		typ    string
		uid    int64
		actor  int16
		action string
	}{
		{"登录后台", 1, model.ActorAdmin, "login"},
		{"登录失败", 0, model.ActorAdmin, "login_fail"},
		{"普通登录", 1000, model.ActorMerchant, "login"},
		{"微信快捷登录", 1001, model.ActorMerchant, "login"},
		{"别的什么", 0, model.ActorSystem, "epay_log"},
	}
	for _, c := range cases {
		if actor, action := mapLog(c.typ, c.uid); actor != c.actor || action != c.action {
			t.Errorf("mapLog(%q, %d) = %d, %q；期望 %d, %q", c.typ, c.uid, actor, action, c.actor, c.action)
		}
	}
}

// ---------------------------------------------------------------- 系统配置

func TestMapSysConfig(t *testing.T) {
	src := map[string]string{
		"sitename": "示例支付", "siteurl": "https://pay.example.com/", "localurl": "http://192.0.2.1/",
		"settle_open": "3", "settle_money": "30", "settle_rate": "0.5", "settle_fee_min": "0.1", "settle_fee_max": "20",
		"settle_alipay": "1", "settle_wxpay": "1", "settle_qqpay": "0", "settle_bank": "1", "settle_type": "1",
		"refund_fee_type": "1", "reg_open": "2", "user_review": "1", "verifytype": "0",
		"blockname": "违禁A|违禁B", "blockalert": "禁止出售", "pay_domain_open": "1", "black_payact": "2",
		"pay_minmoney": "1", "pay_maxmoney": "", "test_open": "1", "test_pay_uid": "1000",
		"mail_cloud": "0", "mail_smtp": "smtp.example.com", "mail_port": "465", "mail_name": "noreply@example.com",
		"mail_pwd": "smtp-secret", "mail_name2": "",
		"user_transfer": "1", "transfer_rate": "1.5", "transfer_minmoney": "", "transfer_maxmoney": "5000",
		"private_key": "PRIV", "public_key": "PUB",
		"template": "default", "syskey": "abc", "cronkey": "123456", "version": "2064",
	}
	m := mapSysConfig(src, sysconf.Lookup, confOptions{})
	want := map[string]string{
		sysconf.KeySiteName: "示例支付", sysconf.KeySiteURL: "https://pay.example.com/",
		sysconf.KeySettleOpen: "3", sysconf.KeySettleMinAmount: "30.00", sysconf.KeySettleRateBP: "0.50",
		sysconf.KeySettleFeeMin: "0.10", sysconf.KeySettleFeeMax: "20.00", sysconf.KeySettleTypes: "1,2,4",
		sysconf.KeyRefundFeeType: "1", sysconf.KeyRegOpen: "1", sysconf.KeyRegInviteRequired: "1", sysconf.KeyRegNeedReview: "1",
		sysconf.KeyRegEmailVerify: "1", sysconf.KeyKeyLoginOpen: "1",
		sysconf.KeyBlockedKeywords: "违禁A|违禁B", sysconf.KeyBlockedAlert: "禁止出售", sysconf.KeyDomainCheck: "1",
		sysconf.KeyBlacklistAutoRefund: "1", sysconf.KeyPayMinAmount: "1.00",
		sysconf.KeyTestPayOpen: "1", sysconf.KeyTestPayMerchantID: "1000",
		sysconf.KeySMTPHost: "smtp.example.com", sysconf.KeySMTPPort: "465", sysconf.KeySMTPSSL: "1",
		sysconf.KeySMTPUser: "noreply@example.com", sysconf.KeySMTPPass: "smtp-secret",
		sysconf.KeyTransferOpen: "1", sysconf.KeyTransferRateBP: "1.50", sysconf.KeyTransferMaxAmount: "5000.00",
	}
	if !reflect.DeepEqual(m.Values, want) {
		for k, v := range want {
			if m.Values[k] != v {
				t.Errorf("%s = %q，期望 %q", k, m.Values[k], v)
			}
		}
		for k, v := range m.Values {
			if _, ok := want[k]; !ok {
				t.Errorf("多出了 %s = %q", k, v)
			}
		}
	}
	if got := unmappedKeys(src, m.Used); !reflect.DeepEqual(got, []string{"cronkey", "settle_type", "syskey", "template", "version"}) {
		t.Errorf("未迁移的 key 不对：%v", got)
	}
	for _, n := range m.Notes {
		if strings.Contains(n, "smtp-secret") || strings.Contains(n, "PRIV") {
			t.Errorf("说明里不应出现配置值：%s", n)
		}
	}

	// 不带入站点地址；仅有 localurl 时取它；关闭注册；手机验证；API 发信；关闭密钥登录
	m = mapSysConfig(map[string]string{"siteurl": "https://pay.example.com/"}, sysconf.Lookup, confOptions{SkipSiteURL: true})
	if _, ok := m.Values[sysconf.KeySiteURL]; ok || !m.Used["siteurl"] {
		t.Error("SkipSiteURL 时不应带入站点地址，但应视为已处理")
	}
	m = mapSysConfig(map[string]string{"localurl": "https://old.example.com/", "reg_open": "0", "verifytype": "1",
		"mail_cloud": "1", "mail_smtp": "smtp.example.com", "close_keylogin": "1", "black_payact": "1", "settle_alipay": "0"},
		sysconf.Lookup, confOptions{})
	if m.Values[sysconf.KeySiteURL] != "https://old.example.com/" || m.Values[sysconf.KeyRegOpen] != "0" ||
		m.Values[sysconf.KeyKeyLoginOpen] != "0" || m.Values[sysconf.KeyBlacklistAutoRefund] != "0" {
		t.Errorf("不对：%v", m.Values)
	}
	for _, k := range []string{sysconf.KeySMTPHost, sysconf.KeyRegEmailVerify, sysconf.KeySettleTypes} {
		if _, ok := m.Values[k]; ok {
			t.Errorf("不应写入 %s", k)
		}
	}

	// 非法值不迁移，也不会让整个映射失败
	m = mapSysConfig(map[string]string{"settle_rate": "abc", "settle_open": "9", "siteurl": "ftp://x"}, sysconf.Lookup, confOptions{})
	if len(m.Values) != 1 || m.Values[sysconf.KeyKeyLoginOpen] != "1" {
		t.Errorf("非法值不应被写入：%v", m.Values)
	}

	// 目标配置项未注册：放弃并说明
	none := func(string) (sysconf.Def, bool) { return sysconf.Def{}, false }
	m = mapSysConfig(map[string]string{"sitename": "x"}, none, confOptions{})
	if len(m.Values) != 0 || len(m.Notes) == 0 || m.Used["sitename"] {
		t.Errorf("未注册的目标项不应写入：%v %v", m.Values, m.Notes)
	}

	// 用户组覆盖配置：只取结算 / 代付相关项，0 表示跟随全局
	m = mapSysConfig(map[string]string{"settle_open": "0", "settle_rate": "1", "user_transfer": "0", "sitename": "x"}, sysconf.Lookup, confOptions{GroupScope: true})
	if !reflect.DeepEqual(m.Values, map[string]string{sysconf.KeySettleRateBP: "1.00"}) {
		t.Errorf("用户组覆盖配置不对：%v", m.Values)
	}
}

// ---------------------------------------------------------------- 通道参数

var fakeAlipay = channel.Info{
	Name: "alipay",
	Inputs: []channel.Input{
		{Key: "sign_type", Required: true, Default: "0"},
		{Key: "appid", Required: true},
		{Key: "appsecret", Required: true, Secret: true},
		{Key: "appkey", Required: true, ShowIf: "sign_type=0"},
		{Key: "app_cert", Required: true, ShowIf: "sign_type=1"},
		{Key: "alipay_cert", Required: true, ShowIf: "sign_type=1"},
		{Key: "root_cert", Required: true, ShowIf: "sign_type=1"},
		{Key: "appmchid"},
	},
	AppTypes: []channel.Option{{Value: "1"}, {Value: "2"}, {Value: "3"}},
}

var fakeWxpay = channel.Info{
	Name: "wxpay",
	Inputs: []channel.Input{
		{Key: "appid", Required: true}, {Key: "appmchid", Required: true}, {Key: "appkey", Required: true, Secret: true},
		{Key: "sslcert", Secret: true}, {Key: "sslkey", Secret: true},
	},
	AppTypes: []channel.Option{{Value: "1"}, {Value: "2"}},
}

var fakeEpay = channel.Info{
	Name:   "epay",
	Inputs: []channel.Input{{Key: "apiurl", Required: true}, {Key: "pid", Required: true}, {Key: "key", Required: true, Secret: true}},
}

func TestDecodeChannelConfig(t *testing.T) {
	got, err := decodeChannelConfig(`{"appid":"2021000000000000","sign_type":1,"flag":true,"none":null,"obj":{"a":1}}`)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"appid": "2021000000000000", "sign_type": "1", "flag": "1", "none": "", "obj": `{"a":1}`}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("得到 %v，期望 %v", got, want)
	}
	for _, in := range []string{"", "null", "[]", "  "} {
		if got, err := decodeChannelConfig(in); err != nil || len(got) != 0 {
			t.Errorf("decodeChannelConfig(%q) 应为空：%v %v", in, got, err)
		}
	}
	if _, err := decodeChannelConfig("a:1:{}"); err == nil {
		t.Error("非 JSON 应报错")
	}
}

func TestMapChannelConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("cert.pem", "-----BEGIN CERTIFICATE-----\nFAKE\n-----END CERTIFICATE-----\n")
	write("key.pem", "-----BEGIN PRIVATE KEY-----\nFAKE\n-----END PRIVATE KEY-----\n")
	read := dirCertReader(dir)

	// 微信：证书文件名 → 内容
	res := mapChannelConfig(map[string]string{"appid": "wx0000000000000000", "appmchid": "1900000000", "appkey": "k",
		"sslcert_path": "cert.pem", "sslkey_path": "key.pem"}, &fakeWxpay, read)
	if len(res.Missing) != 0 || len(res.Unmapped) != 0 || len(res.Notes) != 0 {
		t.Errorf("不应有问题：%+v", res)
	}
	if !strings.Contains(res.Config["sslcert"], "BEGIN CERTIFICATE") || !strings.Contains(res.Config["sslkey"], "BEGIN PRIVATE KEY") {
		t.Errorf("证书内容应被读入：%v", res.Config)
	}
	if _, ok := res.Config["sslcert_path"]; ok {
		t.Error("文件名参数不应保留")
	}

	// 证书文件缺失 / 路径穿越 / 未提供目录：只说明，不失败，也不带入
	for name, tc := range map[string]struct {
		file string
		read certReader
	}{
		"文件不存在":   {"missing.pem", read},
		"路径穿越":    {"../cert.pem", read},
		"绝对路径":    {filepath.Join(dir, "cert.pem"), read},
		"未提供证书目录": {"cert.pem", dirCertReader("")},
	} {
		res := mapChannelConfig(map[string]string{"appid": "a", "appmchid": "m", "appkey": "k", "sslcert_path": tc.file}, &fakeWxpay, tc.read)
		if res.Config["sslcert"] != "" || len(res.Notes) != 1 {
			t.Errorf("%s：应只留下一条说明，得到 %+v", name, res)
		}
		if strings.Contains(res.Notes[0], dir) {
			t.Errorf("%s：说明里不应出现本地路径：%s", name, res.Notes[0])
		}
	}

	// 支付宝密钥模式：证书项不是必填；空的证书文件名被忽略；未知参数只列出名字
	res = mapChannelConfig(map[string]string{"sign_type": "0", "appid": "a", "appsecret": "s", "appkey": "k",
		"app_cert_path": "", "alipay_cert_path": "", "root_cert_path": "", "appmchid": "", "mystery": "v", "empty_unknown": ""}, &fakeAlipay, read)
	if len(res.Missing) != 0 || !reflect.DeepEqual(res.Unmapped, []string{"mystery"}) {
		t.Errorf("不对：%+v", res)
	}
	// 没写 sign_type 时取默认值 0
	res = mapChannelConfig(map[string]string{"appid": "a", "appsecret": "s", "appkey": "k"}, &fakeAlipay, read)
	if len(res.Missing) != 0 {
		t.Errorf("默认密钥模式下不应缺参数：%v", res.Missing)
	}
	// 证书模式但证书没带入：缺少必填参数
	res = mapChannelConfig(map[string]string{"sign_type": "1", "appid": "a", "appsecret": "s", "app_cert_path": "cert.pem"}, &fakeAlipay, read)
	if !reflect.DeepEqual(res.Missing, []string{"alipay_cert", "root_cert"}) || res.Config["app_cert"] == "" {
		t.Errorf("不对：%+v", res.Missing)
	}

	// 易支付上游：参数改名
	res = mapChannelConfig(map[string]string{"appurl": "https://up.example.com/", "appid": "1001", "appkey": "k", "appswitch": "1"}, &fakeEpay, read)
	want := map[string]string{"apiurl": "https://up.example.com/", "pid": "1001", "key": "k"}
	if !reflect.DeepEqual(res.Config, want) || len(res.Unmapped) != 0 || len(res.Missing) != 0 {
		t.Errorf("不对：%+v", res)
	}

	// BEpusdt：接口地址与令牌改名，其余同名带入（用真实插件的参数定义，改名时这里会失败）
	bep := bepusdt.New(channel.Deps{}).Info()
	res = mapChannelConfig(map[string]string{"appurl": "https://usdt.example.com/", "appkey": "tok", "address": "", "timeout": "1200",
		"rate": "~1.02", "fiat": "CNY"}, &bep, read)
	want = map[string]string{"apiurl": "https://usdt.example.com/", "token": "tok", "timeout": "1200", "rate": "~1.02", "fiat": "CNY"}
	for k, v := range want {
		if res.Config[k] != v {
			t.Errorf("bepusdt：%s = %q，期望 %q", k, res.Config[k], v)
		}
	}
	if len(res.Unmapped) != 0 || len(res.Missing) != 0 {
		t.Errorf("bepusdt：不应有无法映射或缺失的参数：%+v", res)
	}

	// GoePay 没有的插件：参数原样保留
	src := map[string]string{"a": "1", "b": "2"}
	res = mapChannelConfig(src, nil, read)
	if !reflect.DeepEqual(res.Config, src) || len(res.Unmapped) != 0 || len(res.Missing) != 0 {
		t.Errorf("不对：%+v", res)
	}
}

func TestFilterAppTypes(t *testing.T) {
	kept, dropped := filterAppTypes([]string{"1", "2", "9"}, &fakeWxpay)
	if !reflect.DeepEqual(kept, []string{"1", "2"}) || !reflect.DeepEqual(dropped, []string{"9"}) {
		t.Errorf("得到 %v / %v", kept, dropped)
	}
	kept, dropped = filterAppTypes([]string{"7"}, nil)
	if !reflect.DeepEqual(kept, []string{"7"}) || dropped != nil {
		t.Errorf("未知插件应原样保留：%v / %v", kept, dropped)
	}
	if kept, _ := filterAppTypes(nil, &fakeWxpay); kept == nil {
		t.Error("结果应是非 nil 的空切片（TEXT[] 列不接受 NULL）")
	}
}

// 内置插件的参数名变更时提醒同步更新映射表：映射的目标 key 必须是插件真实存在的参数。
func TestPluginKeyMapsTargetsAreConsistent(t *testing.T) {
	for name, info := range map[string]channel.Info{"alipay": fakeAlipay, "wxpay": fakeWxpay, "epay": fakeEpay,
		"bepusdt": bepusdt.New(channel.Deps{}).Info()} {
		inputs := map[string]bool{}
		for _, in := range info.Inputs {
			inputs[in.Key] = true
		}
		km := pluginKeyMaps[name]
		for from, to := range km.Files {
			if !inputs[to] {
				t.Errorf("%s：%s → %s 的目标参数不存在", name, from, to)
			}
		}
		for from, to := range km.Rename {
			if !inputs[to] {
				t.Errorf("%s：%s → %s 的目标参数不存在", name, from, to)
			}
		}
	}
}
