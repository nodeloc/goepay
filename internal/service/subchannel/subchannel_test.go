package subchannel_test

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/alipay"
	"github.com/nodeloc/goepay/internal/channel/epay"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/subchannel"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

var registerOnce sync.Once

func registerPlugins() {
	registerOnce.Do(func() {
		if _, ok := channel.Get("mock"); !ok {
			channel.Register(mock.New(channel.Deps{}))
		}
		if _, ok := channel.Get("epay"); !ok {
			channel.Register(epay.New(channel.Deps{}))
		}
	})
}

type env struct {
	t  *testing.T
	a  *app.App
	s  *subchannel.Service
	m  *model.Merchant
	ch *model.Channel
}

func newEnv(t *testing.T, chOpts ...func(*model.Channel)) *env {
	t.Helper()
	registerPlugins()
	a := apptest.New(t)
	e := &env{t: t, a: a, s: a.SubChannel, m: testutil.NewMerchant(t, a.Pool)}
	e.ch = testutil.NewChannel(t, a.Pool, chOpts...)
	return e
}

func (e *env) conf(k, v string) {
	e.t.Helper()
	if err := e.a.Conf.Set(testutil.Ctx(e.t), k, v); err != nil {
		e.t.Fatal(err)
	}
}

func str(s string) *string { return &s }
func intp(n int) *int      { return &n }
func boolp(b bool) *bool   { return &b }

func wantStatus(t *testing.T, err error, status int) {
	t.Helper()
	be, ok := model.AsBizError(err)
	if !ok || be.HTTPStatus != status {
		t.Fatalf("期望 HTTP %d 的业务错误，得到 %v", status, err)
	}
}

const longSecret = "abcdefghijklmnop"

// direct 把测试通道设为商户直清：只有这种通道的子通道才能覆盖通知密钥这类凭证。
func direct(c *model.Channel) { c.Mode = model.ChannelModeDirect }

func TestCreateValidatesAndMasks(t *testing.T) {
	e := newEnv(t, direct)
	ctx := testutil.Ctx(t)
	base := subchannel.Input{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: str("自有商户号")}

	bad := base
	bad.Config = map[string]string{"submit_result": "error"}
	_, err := e.s.Create(ctx, bad, false)
	wantStatus(t, err, http.StatusBadRequest)

	bad.Config = map[string]string{}
	_, err = e.s.Create(ctx, bad, false)
	wantStatus(t, err, http.StatusBadRequest)

	bad.Config = map[string]string{"refund_result": "maybe"}
	_, err = e.s.Create(ctx, bad, false)
	wantStatus(t, err, http.StatusBadRequest)

	bad.Config = map[string]string{"secret": longSecret}
	bad.Weight = intp(10001)
	_, err = e.s.Create(ctx, bad, false)
	wantStatus(t, err, http.StatusBadRequest)

	bad.Weight = nil
	lo, hi := money.Amount(500), money.Amount(100)
	bad.PayMin, bad.PayMax = &lo, &hi
	_, err = e.s.Create(ctx, bad, false)
	wantStatus(t, err, http.StatusBadRequest)

	in := base
	in.Config = map[string]string{"secret": longSecret, "refund_result": "fail"}
	sc, err := e.s.Create(ctx, in, false)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Status != model.SubChannelOn || sc.Source != model.SubSourceAdmin || sc.Weight != 1 {
		t.Fatalf("管理员添加的默认值不对：%+v", sc)
	}
	if sc.Config == "" || sc.Config == longSecret {
		t.Fatal("参数应加密存储")
	}
	v := e.s.View(ctx, sc, nil)
	if v.Config["secret"] != "" || v.ConfigMasked["secret"] != secret.Mask(longSecret, 2) || !v.ConfigSet["secret"] {
		t.Fatalf("密钥项应脱敏：%+v", v)
	}
	if v.Config["refund_result"] != "fail" || v.ConfigMasked["refund_result"] != "" {
		t.Fatalf("非密钥项应原样回显：%+v", v)
	}
	if v.StatusText == "" {
		t.Fatal("缺少状态文字")
	}

	// 同名冲突
	_, err = e.s.Create(ctx, in, false)
	wantStatus(t, err, http.StatusConflict)

	// 插件不支持子通道
	ep := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Plugin = "epay" })
	in.ChannelID = ep.ID
	_, err = e.s.Create(ctx, in, false)
	wantStatus(t, err, http.StatusUnprocessableEntity)
}

func TestUpdateKeepsMaskedSecret(t *testing.T) {
	e := newEnv(t, direct)
	ctx := testutil.Ctx(t)
	sc, err := e.s.Create(ctx, subchannel.Input{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: str("A"),
		Config: map[string]string{"secret": longSecret}}, false)
	if err != nil {
		t.Fatal(err)
	}
	got, changed, err := e.s.Update(ctx, sc.ID, subchannel.Input{Config: map[string]string{
		"secret": secret.Mask(longSecret, 2), "refund_result": "processing"}}, 0)
	if err != nil || len(changed) != 0 {
		t.Fatalf("提交掩码应保持密钥不变：%v %v", changed, err)
	}
	cfg := map[string]string{}
	if err := e.a.Secret.OpenJSON(got.Config, &cfg); err != nil || cfg["secret"] != longSecret || cfg["refund_result"] != "processing" {
		t.Fatalf("参数不符：%v %v", cfg, err)
	}
	_, changed, err = e.s.Update(ctx, sc.ID, subchannel.Input{Config: map[string]string{"secret": "another-secret-value"}}, 0)
	if err != nil || len(changed) != 1 || changed[0] != "secret" {
		t.Fatalf("应报告变化的密钥字段：%v %v", changed, err)
	}
	// 清空金额区间、改权重与状态
	lo := money.Amount(100)
	if _, _, err := e.s.Update(ctx, sc.ID, subchannel.Input{PayMin: &lo, Weight: intp(5)}, 0); err != nil {
		t.Fatal(err)
	}
	off := int16(model.SubChannelOff)
	got, _, err = e.s.Update(ctx, sc.ID, subchannel.Input{ClearMin: true, Status: &off}, 0)
	if err != nil || got.PayMin != nil || got.Weight != 5 || got.Status != model.SubChannelOff {
		t.Fatalf("更新结果不符：%+v %v", got, err)
	}
	// 其它商户看不到
	other := testutil.NewMerchant(t, e.a.Pool)
	if _, _, err := e.s.Update(ctx, sc.ID, subchannel.Input{Name: str("x")}, other.ID); err == nil {
		t.Fatal("越权修改应失败")
	} else {
		wantStatus(t, err, http.StatusNotFound)
	}
}

func TestSelfServiceAndReview(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)
	in := subchannel.Input{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: str("我的"), Config: map[string]string{"secret": longSecret}}

	// 系统未开放自助
	_, err := e.s.Create(ctx, in, true)
	wantStatus(t, err, http.StatusUnprocessableEntity)
	e.conf(sysconf.KeySubChannelSelfService, "1")
	// 平台代收通道不能开启自助
	_, err = e.s.SetChannelFeatures(ctx, e.ch.ID, subchannel.Features{SubSelfService: boolp(true)})
	wantStatus(t, err, http.StatusUnprocessableEntity)
	_, err = e.s.Create(ctx, in, true)
	wantStatus(t, err, http.StatusUnprocessableEntity)

	direct := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Mode = model.ChannelModeDirect })
	if _, err := e.s.SetChannelFeatures(ctx, direct.ID, subchannel.Features{SubSelfService: boolp(true)}); err != nil {
		t.Fatal(err)
	}
	if list, err := e.s.SelfServiceChannels(ctx); err != nil || len(list) != 1 || list[0].ID != direct.ID {
		t.Fatalf("可自助的通道：%+v %v", list, err)
	}
	in.ChannelID = direct.ID
	sc, err := e.s.Create(ctx, in, true)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Status != model.SubChannelPending || sc.Source != model.SubSourceMerchant {
		t.Fatalf("开启审核时商户添加应待审核：%+v", sc)
	}
	_, err = e.s.SetStatus(ctx, sc.ID, true, e.m.ID)
	wantStatus(t, err, http.StatusUnprocessableEntity)

	// 驳回需要原因
	_, err = e.s.Review(ctx, sc.ID, false, "")
	wantStatus(t, err, http.StatusBadRequest)
	sc, err = e.s.Review(ctx, sc.ID, false, "商户号与营业执照不符")
	if err != nil || sc.Status != model.SubChannelRejected || sc.ReviewNote == "" {
		t.Fatalf("驳回：%+v %v", sc, err)
	}
	_, err = e.s.SetStatus(ctx, sc.ID, true, e.m.ID)
	wantStatus(t, err, http.StatusUnprocessableEntity)
	// 修改后重新提交 → 待审核
	sc, _, err = e.s.Update(ctx, sc.ID, subchannel.Input{Remark: str("已更正")}, e.m.ID)
	if err != nil || sc.Status != model.SubChannelPending || sc.ReviewNote != "" {
		t.Fatalf("驳回后修改应重新待审：%+v %v", sc, err)
	}
	sc, err = e.s.Review(ctx, sc.ID, true, "")
	if err != nil || sc.Status != model.SubChannelOn {
		t.Fatalf("审核通过：%+v %v", sc, err)
	}
	_, err = e.s.Review(ctx, sc.ID, true, "")
	wantStatus(t, err, http.StatusUnprocessableEntity)

	// 商户改了参数 → 回到待审核；改备注不影响
	sc, _, err = e.s.Update(ctx, sc.ID, subchannel.Input{Remark: str("仅改备注")}, e.m.ID)
	if err != nil || sc.Status != model.SubChannelOn {
		t.Fatalf("只改备注不需要重审：%+v %v", sc, err)
	}
	sc, _, err = e.s.Update(ctx, sc.ID, subchannel.Input{Config: map[string]string{"secret": "changed-secret-value"}}, e.m.ID)
	if err != nil || sc.Status != model.SubChannelPending {
		t.Fatalf("改参数应重审：%+v %v", sc, err)
	}
	// 商户可以停用自己的
	sc, err = e.s.SetStatus(ctx, sc.ID, false, e.m.ID)
	if err != nil || sc.Status != model.SubChannelOff {
		t.Fatalf("停用：%+v %v", sc, err)
	}
	// 重新启用在开启审核时进入待审核
	sc, err = e.s.SetStatus(ctx, sc.ID, true, e.m.ID)
	if err != nil || sc.Status != model.SubChannelPending {
		t.Fatalf("重新启用应待审：%+v %v", sc, err)
	}

	// 关闭审核：商户添加直接启用
	e.conf(sysconf.KeySubChannelReview, "0")
	in.Name = str("免审")
	sc2, err := e.s.Create(ctx, in, true)
	if err != nil || sc2.Status != model.SubChannelOn {
		t.Fatalf("关闭审核时应直接启用：%+v %v", sc2, err)
	}
	// 商户不能指定状态
	off := int16(model.SubChannelOff)
	in.Name, in.Status = str("指定状态"), &off
	sc3, err := e.s.Create(ctx, in, true)
	if err != nil || sc3.Status != model.SubChannelOn {
		t.Fatalf("商户提交的状态应被忽略：%+v %v", sc3, err)
	}
	// 系统关闭自助后商户不能再改
	e.conf(sysconf.KeySubChannelSelfService, "0")
	_, _, err = e.s.Update(ctx, sc2.ID, subchannel.Input{Remark: str("x")}, e.m.ID)
	wantStatus(t, err, http.StatusUnprocessableEntity)
}

func TestDeleteRules(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)
	mk := func(name string) *model.SubChannel {
		sc, err := e.s.Create(ctx, subchannel.Input{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: str(name),
			Config: map[string]string{"refund_result": "fail"}}, false)
		if err != nil {
			t.Fatal(err)
		}
		return sc
	}
	used, free := mk("用过"), mk("没用过")
	testutil.NewOrder(t, e.a.Pool, e.m.ID, func(o *model.Order) { o.ChannelID = e.ch.ID; o.SubChannelID = used.ID })
	_, err := e.s.Delete(ctx, used.ID, 0)
	wantStatus(t, err, http.StatusUnprocessableEntity)
	other := testutil.NewMerchant(t, e.a.Pool)
	_, err = e.s.Delete(ctx, free.ID, other.ID)
	wantStatus(t, err, http.StatusNotFound)
	if _, err := e.s.Delete(ctx, free.ID, e.m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SubChannelGet(ctx, e.a.Pool, free.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("应已删除：%v", err)
	}
}

func TestSetChannelFeatures(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)
	c, err := e.s.SetChannelFeatures(ctx, e.ch.ID, subchannel.Features{ProfitSharing: boolp(true), SubRequired: boolp(true)})
	if err != nil || !c.ProfitSharing || !c.SubRequired || c.SubSelfService {
		t.Fatalf("开关：%+v %v", c, err)
	}
	ep := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Plugin = "epay" })
	_, err = e.s.SetChannelFeatures(ctx, ep.ID, subchannel.Features{SubRequired: boolp(true)})
	wantStatus(t, err, http.StatusUnprocessableEntity)
	if _, ok := channel.Get("epay"); ok {
		p, _ := channel.Get("epay")
		if _, can := p.(channel.ProfitSharer); !can {
			_, err = e.s.SetChannelFeatures(ctx, ep.ID, subchannel.Features{ProfitSharing: boolp(true)})
			wantStatus(t, err, http.StatusUnprocessableEntity)
		}
	}
	// 关闭总能成功
	if _, err := e.s.SetChannelFeatures(ctx, ep.ID, subchannel.Features{ProfitSharing: boolp(false), SubRequired: boolp(false)}); err != nil {
		t.Fatal(err)
	}
	_, err = e.s.SetChannelFeatures(ctx, 999999, subchannel.Features{})
	wantStatus(t, err, http.StatusNotFound)
}

func TestChangeTakesEffectInRouting(t *testing.T) {
	e := newEnv(t, direct, func(c *model.Channel) { c.Config = `{"secret":"platform-secret-0123456789"}` })
	ctx := testutil.Ctx(t)
	sc, err := e.s.Create(ctx, subchannel.Input{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: str("A"),
		Config: map[string]string{"secret": longSecret}}, false)
	if err != nil {
		t.Fatal(err)
	}
	_, _, ch, err := e.a.Trade.ChannelWithSub(ctx, e.ch.ID, sc.ID)
	if err != nil || ch.Config["secret"] != longSecret {
		t.Fatalf("叠加：%+v %v", ch, err)
	}
	if _, _, err := e.s.Update(ctx, sc.ID, subchannel.Input{Config: map[string]string{"secret": "updated-secret-value"}}, 0); err != nil {
		t.Fatal(err)
	}
	_, _, ch, err = e.a.Trade.ChannelWithSub(ctx, e.ch.ID, sc.ID)
	if err != nil || ch.Config["secret"] != "updated-secret-value" {
		t.Fatalf("修改后应立即生效（缓存已失效）：%+v %v", ch, err)
	}
}

// ---------------------------------------------------------------- 平台代收通道下的子通道只能覆盖标识

// 回归（安全审查）：只有子通道编辑权限的管理员不能给平台代收通道挂一个带自己凭证的子通道
// （换上自己的通知密钥 / 验签公钥后就能伪造支付成功通知，给商户凭空记余额）。
func TestPlatformChannelSubOnlyIdentifiers(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Config = `{"secret":"platform-secret-0123456789"}` }) // 平台代收
	ctx := testutil.Ctx(t)

	// 表单里只有标识类的输入项
	_, inputs, err := e.s.SubInputs(ctx, e.ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range inputs {
		if !in.SubIdent {
			t.Errorf("平台代收通道的子通道表单不应出现凭证类输入项 %s", in.Key)
		}
		if in.Key == "secret" {
			t.Error("通知签名密钥不应可覆盖")
		}
	}
	if len(inputs) == 0 {
		t.Fatal("标识类输入项应保留")
	}

	base := subchannel.Input{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: str("子商户")}
	// 新增：带凭证的一律拒绝（单独提交，或与标识一起提交）
	for _, cfg := range []map[string]string{
		{"secret": longSecret},
		{"refund_result": "fail", "secret": longSecret},
	} {
		in := base
		in.Config = cfg
		_, err := e.s.Create(ctx, in, false)
		wantStatus(t, err, http.StatusBadRequest)
	}
	// 只有标识：可以；表单原样带回的空凭证项不算
	in := base
	in.Config = map[string]string{"refund_result": "fail", "secret": ""}
	sc, err := e.s.Create(ctx, in, false)
	if err != nil {
		t.Fatal(err)
	}
	// 修改：不能借修改加上凭证
	_, _, err = e.s.Update(ctx, sc.ID, subchannel.Input{Config: map[string]string{"secret": longSecret}}, 0)
	wantStatus(t, err, http.StatusBadRequest)
	cfg := map[string]string{}
	if cur, _ := store.SubChannelGet(ctx, e.a.Pool, sc.ID); e.a.Secret.OpenJSON(cur.Config, &cfg) != nil || cfg["secret"] != "" || cfg["refund_result"] != "fail" {
		t.Fatalf("被拒绝的修改不应落库：%v", cfg)
	}
	// 叠加后验签仍用平台通道自己的密钥
	_, _, ch, err := e.a.Trade.ChannelWithSub(ctx, e.ch.ID, sc.ID)
	if err != nil || ch.Config["secret"] != "platform-secret-0123456789" || ch.Config["refund_result"] != "fail" {
		t.Fatalf("叠加结果不符：%v", err)
	}

	// 同一个插件挂在商户直清通道下：凭证可以覆盖（直清订单入账时不给商户记余额）
	dc := testutil.NewChannel(t, e.a.Pool, direct)
	in = base
	in.ChannelID, in.Config = dc.ID, map[string]string{"secret": longSecret}
	if _, err := e.s.Create(ctx, in, false); err != nil {
		t.Fatalf("直清通道的子通道应可覆盖凭证：%v", err)
	}
}

// 库里已有的带凭证的子通道（规则收紧之前保存的）：详情里给出提示；管理员重新保存即把凭证清掉、恢复可用。
func TestPlatformChannelExistingCredentialSub(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Config = `{"secret":"platform-secret-0123456789"}` })
	ctx := testutil.Ctx(t)
	sealed, err := e.a.Secret.SealJSON(map[string]string{"refund_result": "fail", "secret": longSecret})
	if err != nil {
		t.Fatal(err)
	}
	sc := &model.SubChannel{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: "旧数据", Status: model.SubChannelOn, Weight: 1,
		Config: sealed, Source: model.SubSourceAdmin}
	if err := store.SubChannelInsert(ctx, e.a.Pool, sc); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateSubChannels(ctx)

	v := e.s.View(ctx, sc, nil)
	if v.ConfigError == "" {
		t.Fatal("应提示该子通道覆盖了凭证、已停止使用")
	}
	if _, ok := v.Config["secret"]; ok || v.ConfigMasked["secret"] != "" {
		t.Fatalf("凭证项不应出现在展示结果里：%+v", v)
	}
	if _, _, _, err := e.a.Trade.ChannelWithSub(ctx, e.ch.ID, sc.ID); err == nil {
		t.Fatal("交易核心不应使用带凭证的子通道")
	}

	// 只改名称等不动参数的修改不受影响
	if _, _, err := e.s.Update(ctx, sc.ID, subchannel.Input{Remark: str("备注")}, 0); err != nil {
		t.Fatal(err)
	}
	// 重新保存参数（哪怕标识没有变化）：凭证被清掉
	got, _, err := e.s.Update(ctx, sc.ID, subchannel.Input{Config: map[string]string{"refund_result": "fail"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	cfg := map[string]string{}
	if err := e.a.Secret.OpenJSON(got.Config, &cfg); err != nil || len(cfg) != 1 || cfg["refund_result"] != "fail" {
		t.Fatalf("重新保存后应只剩标识：%v %v", cfg, err)
	}
	if v := e.s.View(ctx, got, nil); v.ConfigError != "" {
		t.Fatalf("清掉凭证后不应再提示：%s", v.ConfigError)
	}
	if _, _, ch, err := e.a.Trade.ChannelWithSub(ctx, e.ch.ID, sc.ID); err != nil || ch.Config["secret"] != "platform-secret-0123456789" {
		t.Fatalf("清掉凭证后应恢复可用并使用平台密钥：%v", err)
	}
}

// 平台代收通道的子通道不能改变收款方（对管理员同样适用）：保存、启用、审核都拒绝；库里已有的给出提示，仍可停用。
func TestPlatformChannelRejectsPayeeOverride(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)
	for _, k := range []string{"sub_mchid", "app_auth_token"} {
		_, err := e.s.Create(ctx, subchannel.Input{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: str(k),
			Config: map[string]string{k: "x1900000001"}}, false)
		wantStatus(t, err, http.StatusBadRequest)
	}
	sealed, err := e.a.Secret.SealJSON(map[string]string{"sub_mchid": "1900000001"})
	if err != nil {
		t.Fatal(err)
	}
	sc := &model.SubChannel{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: "旧数据", Status: model.SubChannelPending, Weight: 1,
		Config: sealed, Source: model.SubSourceAdmin}
	if err := store.SubChannelInsert(ctx, e.a.Pool, sc); err != nil {
		t.Fatal(err)
	}
	if v := e.s.View(ctx, sc, nil); !strings.Contains(v.ConfigError, "子商户号") {
		t.Fatalf("应提示原因：%q", v.ConfigError)
	}
	_, err = e.s.Review(ctx, sc.ID, true, "")
	wantStatus(t, err, http.StatusBadRequest)
	_, err = e.s.SetStatus(ctx, sc.ID, true, 0)
	wantStatus(t, err, http.StatusBadRequest)
	on := int16(model.SubChannelOn)
	_, _, err = e.s.Update(ctx, sc.ID, subchannel.Input{Status: &on}, 0)
	wantStatus(t, err, http.StatusBadRequest)
	if got, err := e.s.SetStatus(ctx, sc.ID, false, 0); err != nil || got.Status != model.SubChannelOff {
		t.Fatalf("应可停用：%+v %v", got, err)
	}
}

// 收款凭证必须成套填写，错误里说明缺哪些；只填标识的服务商模式不受影响。
func TestCredentialsAllOrNothing(t *testing.T) {
	if _, ok := channel.Get("alipay"); !ok {
		channel.Register(alipay.New(channel.Deps{}))
	}
	e := newEnv(t, direct, func(c *model.Channel) {
		c.Plugin, c.Config = "alipay", `{"sign_type":"0","appid":"2021000000000001","appsecret":"platform-private","appkey":"platform-public"}`
	})
	ctx := testutil.Ctx(t)
	n := 0
	create := func(cfg map[string]string) error {
		n++
		_, err := e.s.Create(ctx, subchannel.Input{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: str("子" + strings.Repeat("x", n)), Config: cfg}, false)
		return err
	}
	err := create(map[string]string{"appkey": "merchant-public"})
	wantStatus(t, err, http.StatusBadRequest)
	if !strings.Contains(err.Error(), "应用APPID") || !strings.Contains(err.Error(), "应用私钥") || strings.Contains(err.Error(), "证书") {
		t.Fatalf("应说明缺少的参数：%v", err)
	}
	// 改用证书模式：缺的是证书，不是公钥
	err = create(map[string]string{"sign_type": "1", "appid": "2021000000000002", "appsecret": "p"})
	wantStatus(t, err, http.StatusBadRequest)
	if !strings.Contains(err.Error(), "支付宝根证书") || strings.Contains(err.Error(), "「支付宝公钥」") {
		t.Fatalf("应说明缺少的参数：%v", err)
	}
	if err := create(map[string]string{"appid": "2021000000000002", "appsecret": "p", "appkey": "k"}); err != nil {
		t.Fatalf("成套的凭证应可保存：%v", err)
	}
	// 服务商模式：只有授权令牌（表单会带上与平台相同的加签方式）
	if err := create(map[string]string{"app_auth_token": "tok", "sign_type": "0"}); err != nil {
		t.Fatalf("只填标识应可保存：%v", err)
	}
}
