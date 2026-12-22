package applyment_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	ap "github.com/nodeloc/goepay/internal/applyment"
	apmock "github.com/nodeloc/goepay/internal/applyment/mock"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/applyment"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

// authPlugin 模拟「授权链接 + 浏览器回调」式的进件（与 alipay_auth 相同的流程，不调用上游）：
// 回调的 uid 参数就是授权的收款账号。
type authPlugin struct{ ap.Plugin }

func (authPlugin) Info() ap.Info {
	return ap.Info{Name: "authmock", Title: "授权进件（测试）", ChannelPlugins: []string{"mock"},
		MchTypes: []channel.Option{{Value: "M", Label: "商家"}}}
}

func (authPlugin) Form(context.Context, *ap.Env, string) (*ap.Form, error) {
	return &ap.Form{Steps: []ap.Step{{Title: "商户信息", Fields: []ap.Field{{Key: "merchant_name", Label: "商户名称", Type: ap.FieldText, Required: true}}}}}, nil
}

func (authPlugin) link(env *ap.Env, app *ap.Application) (*ap.Result, error) {
	st, err := env.State(app.ApplyNo)
	if err != nil {
		return nil, channel.NewError("", "暂时无法生成授权链接")
	}
	return &ap.Result{SignURL: "https://auth.example.com/?state=" + url.QueryEscape(st),
		Ext: map[string]any{ap.ExtSignURLExpires: time.Now().Add(env.StateTTL).Format(time.RFC3339)}}, nil
}

func (p authPlugin) Submit(_ context.Context, req *ap.SubmitRequest) (*ap.Result, error) {
	res, err := p.link(req.Env, req.App)
	if err == nil {
		res.Status = model.ApplyToSign
	}
	return res, err
}

func (authPlugin) Query(context.Context, *ap.QueryRequest) (*ap.Result, error) { return nil, nil }

func (authPlugin) Operations(app *ap.Application) []ap.Operation {
	switch app.Status {
	case model.ApplyToSign:
		return []ap.Operation{{Key: "auth_link", Type: "action"}}
	case model.ApplyFinished:
		return []ap.Operation{{Key: "reauthorize", Type: "action"}}
	}
	return nil
}

func (p authPlugin) Operate(_ context.Context, req *ap.QueryRequest, _ string) (*ap.Result, string, error) {
	res, err := p.link(req.Env, req.App)
	return res, "ok", err
}

func (authPlugin) Notify(_ context.Context, env *ap.Env, req *channel.NotifyRequest) (*ap.NotifyResult, error) {
	no, ok := env.CheckState(req.Query.Get("state"))
	if !ok {
		return &ap.NotifyResult{Ack: channel.Ack{Status: http.StatusBadRequest, Body: []byte("链接无效")}}, errors.New("state")
	}
	uid := req.Query.Get("uid")
	return &ap.NotifyResult{
		Ack: channel.Ack{Status: http.StatusOK, Body: []byte("授权成功")}, ApplyNo: no,
		Reject: func(msg string) channel.Ack {
			return channel.Ack{Status: http.StatusOK, Body: []byte("未生效：" + msg)}
		},
		Update: &ap.Result{Status: model.ApplyFinished, SubMchID: uid, Secrets: map[string]string{"token": "tok-" + uid},
			SubConfig: map[string]string{"sub_mchid": uid}},
	}, nil
}

var authPluginOnce sync.Once

type authEnv struct {
	*env
	mr *miniredis.Miniredis
}

func newAuthEnv(t *testing.T) *authEnv {
	t.Helper()
	registerPlugins()
	authPluginOnce.Do(func() { ap.Register(authPlugin{Plugin: apmock.New()}) })
	a, mr := apptest.NewWithRedis(t)
	e := &env{t: t, ctx: testutil.Ctx(t), a: a, s: a.Applyment, m: testutil.NewMerchant(t, a.Pool)}
	e.ch = testutil.NewChannel(t, a.Pool, directMode)
	name, on := "授权进件", int16(model.ApplyChannelOn)
	ac, _, err := e.s.CreateChannel(e.ctx, applyment.ChannelInput{Plugin: "authmock", ChannelID: &e.ch.ID, Name: &name, Status: &on})
	if err != nil {
		t.Fatal(err)
	}
	e.ac = ac
	return &authEnv{env: e, mr: mr}
}

// submitted 新建并提交一张申请，返回申请与授权链接里的 state。
func (e *authEnv) submitted() (*model.ApplyMerchant, string) {
	e.t.Helper()
	a, err := e.s.Create(e.ctx, applyment.SaveInput{ApplyChannelID: e.ac.ID, MchType: "M", Info: map[string]any{"merchant_name": "示例小店"}, Submit: true}, e.m)
	if err != nil || a.Status != model.ApplyToSign {
		e.t.Fatalf("提交失败：%+v %v", a, err)
	}
	return a, stateOf(e.t, e.item(a, true).SignURL)
}

func (e *authEnv) item(a *model.ApplyMerchant, forMerchant bool) applyment.Item {
	e.t.Helper()
	items, err := e.s.Items(e.ctx, []model.ApplyMerchant{*a}, forMerchant)
	if err != nil {
		e.t.Fatal(err)
	}
	return items[0]
}

func stateOf(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil || u.Query().Get("state") == "" {
		t.Fatalf("链接里没有 state：%q", link)
	}
	return u.Query().Get("state")
}

func (e *authEnv) callback(state, uid string) string {
	e.t.Helper()
	return string(e.s.Notify(e.ctx, e.ac.ID, &channel.NotifyRequest{Method: http.MethodGet,
		Query: url.Values{"state": {state}, "uid": {uid}}}).Body)
}

func (e *authEnv) row(id int64) *model.ApplyMerchant {
	e.t.Helper()
	a, err := e.s.Get(e.ctx, id, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	return a
}

func (e *authEnv) auditCount(action string) int {
	e.t.Helper()
	list, _, err := store.AuditList(e.ctx, e.a.Pool, store.AuditFilter{Action: action}, store.Page{Page: 1, Size: 100})
	if err != nil {
		e.t.Fatal(err)
	}
	for _, l := range list {
		if strings.Contains(string(l.Detail), "tok-") {
			e.t.Fatalf("审计里不能出现授权令牌：%s", l.Detail)
		}
	}
	return len(list)
}

func (e *authEnv) subMchID(a *model.ApplyMerchant) string {
	e.t.Helper()
	sc, err := e.a.SubChannel.Get(e.ctx, *a.SubChannelID, e.m.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.a.SubChannel.View(e.ctx, sc, nil).Config["sub_mchid"]
}

// 回归（控制台审查 1）：修复前 state 由申请单号推导、永久有效，拿到过一次链接的人随时可以用自己的支付宝账号
// 重新走一遍回调，把已完成的申请（及其子通道）换成自己的收款账号。
func TestAuthorizeStateIsSingleUseAndBound(t *testing.T) {
	e := newAuthEnv(t)
	a, state := e.submitted()
	if body := e.callback(state, "2088-owner"); body != "授权成功" {
		t.Fatalf("正常授权应成功：%s", body)
	}
	a = e.row(a.ID)
	if a.Status != model.ApplyFinished || a.SubMchID != "2088-owner" || a.SubChannelID == nil {
		t.Fatalf("授权后应完成并创建子通道：%+v", a)
	}
	if e.auditCount(applyment.ActionAuthorized) != 1 {
		t.Fatal("授权成功应写审计")
	}
	// 用过的链接再用一次
	if body := e.callback(state, "2088-thief"); body != "链接无效" {
		t.Fatalf("state 只能用一次：%s", body)
	}
	if got := e.row(a.ID); got.SubMchID != "2088-owner" {
		t.Fatalf("收款账号被改动：%s", got.SubMchID)
	}

	// 明确发起重新授权：换账号仍然拒绝，原账号可以
	op, err := e.s.Operate(e.ctx, a.ID, e.m.ID, "reauthorize")
	if err != nil || op.URL == "" {
		t.Fatalf("应能重新授权：%+v %v", op, err)
	}
	if it := e.item(e.row(a.ID), true); it.SignURL != "" || strings.Contains(string(it.Ext), "state") {
		t.Fatalf("重新授权的链接不应保存在申请里：%+v", it)
	}
	if body := e.callback(stateOf(t, op.URL), "2088-thief"); !strings.HasPrefix(body, "未生效") {
		t.Fatalf("换成别的账号必须拒绝：%s", body)
	}
	if got := e.row(a.ID); got.SubMchID != "2088-owner" || e.subMchID(got) != "2088-owner" {
		t.Fatal("被拒绝的授权不应改动申请或子通道")
	}
	if e.auditCount(applyment.ActionAuthRejected) != 1 {
		t.Fatal("被拒绝的授权应写审计")
	}
	if op, err = e.s.Operate(e.ctx, a.ID, e.m.ID, "reauthorize"); err != nil {
		t.Fatal(err)
	}
	if body := e.callback(stateOf(t, op.URL), "2088-owner"); body != "授权成功" {
		t.Fatalf("原账号重新授权应成功：%s", body)
	}
}

func TestAuthorizeStateExpiresAndIsReplaced(t *testing.T) {
	e := newAuthEnv(t)
	a, first := e.submitted()
	// 重新获取链接后，之前的立即失效
	op, err := e.s.Operate(e.ctx, a.ID, e.m.ID, "auth_link")
	if err != nil {
		t.Fatal(err)
	}
	if body := e.callback(first, "2088-owner"); body != "链接无效" {
		t.Fatalf("被取代的链接应失效：%s", body)
	}
	e.mr.FastForward(31 * time.Minute)
	if body := e.callback(stateOf(t, op.URL), "2088-owner"); body != "链接无效" {
		t.Fatalf("过期的链接应失效：%s", body)
	}

	// 待签约时签发、申请却已被后台改为完成 / 转给别的商户：不能再用
	op, _ = e.s.Operate(e.ctx, a.ID, e.m.ID, "auth_link")
	if _, _, err := e.s.SetStatus(e.ctx, a.ID, model.ApplyFinished, ""); err != nil {
		t.Fatal(err)
	}
	if body := e.callback(stateOf(t, op.URL), "2088-x"); !strings.HasPrefix(body, "未生效") {
		t.Fatalf("不是重新授权时签发的链接不能更新已完成的申请：%s", body)
	}
	if _, _, err := e.s.SetStatus(e.ctx, a.ID, model.ApplyToSign, ""); err != nil {
		t.Fatal(err)
	}
	op, _ = e.s.Operate(e.ctx, a.ID, e.m.ID, "auth_link")
	other := testutil.NewMerchant(t, e.a.Pool)
	if _, _, err := e.s.ChangeMerchant(e.ctx, a.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	if body := e.callback(stateOf(t, op.URL), "2088-x"); !strings.HasPrefix(body, "未生效") {
		t.Fatalf("转给其它商户后旧链接应失效：%s", body)
	}
	if got := e.row(a.ID); got.SubMchID != "" || got.Status != model.ApplyToSign {
		t.Fatalf("申请不应被改动：%+v", got)
	}

	// Redis 不可用：不签发、也不接受
	e.mr.SetError("down")
	defer e.mr.SetError("")
	if _, err := e.s.Operate(e.ctx, a.ID, other.ID, "auth_link"); err == nil {
		t.Fatal("Redis 不可用时不应签发授权链接")
	}
}

// 签约链接只在等待签约时输出；没有操作权限的查看者看不到。
func TestSignURLVisibility(t *testing.T) {
	e := newAuthEnv(t)
	a, state := e.submitted()
	it := e.item(a, false)
	if it.SignURL == "" || !strings.Contains(string(it.Ext), "sign_url") {
		t.Fatalf("待签约时应输出链接：%+v", it)
	}
	it.HideLinks()
	if it.SignURL != "" || strings.Contains(string(it.Ext), "auth.example.com") {
		t.Fatalf("隐藏后不应再有链接：%s", it.Ext)
	}
	e.callback(state, "2088-owner")
	if it = e.item(e.row(a.ID), false); it.SignURL != "" || strings.Contains(string(it.Ext), "auth.example.com") {
		t.Fatalf("完成后不应再输出链接：%s", it.Ext)
	}
}

// 回归（控制台审查 2）：平台代收的通道不能用于进件——上游已直接结算给商户，平台又把同一笔计入余额，等于付两次。
func TestApplymentRequiresDirectChannel(t *testing.T) {
	e := newEnv(t)
	platform := testutil.NewChannel(t, e.a.Pool)
	name := "代收"
	_, _, err := e.s.CreateChannel(e.ctx, applyment.ChannelInput{Plugin: "mock", ChannelID: &platform.ID, Name: &name})
	wantStatus(t, err, http.StatusUnprocessableEntity)
	_, _, err = e.s.UpdateChannel(e.ctx, e.ac.ID, applyment.ChannelInput{ChannelID: &platform.ID})
	wantStatus(t, err, http.StatusUnprocessableEntity)

	e.give(e.m, 5*price)
	a := e.create(e.m, "示例小店")
	if a, err = e.s.Submit(e.ctx, a.ID, e.m.ID); err != nil {
		t.Fatal(err)
	}
	if a, err = e.s.Query(e.ctx, a.ID, e.m.ID); err != nil {
		t.Fatal(err)
	}
	setMode := func(mode int16) {
		t.Helper()
		if _, err := store.ChannelUpdate(e.ctx, e.a.Pool, e.ch.ID, store.Fields{"mode": mode}); err != nil {
			t.Fatal(err)
		}
	}
	// 通道绕过后台被改成平台代收（旧数据、直接改库）：不收费提交、不创建子通道，并说明原因
	setMode(model.ChannelModePlatform)
	before := e.balance(e.m)
	b := e.create(e.m, "另一家店")
	_, err = e.s.Submit(e.ctx, b.ID, e.m.ID)
	wantStatus(t, err, http.StatusUnprocessableEntity)
	if e.balance(e.m) != before {
		t.Fatal("被拒绝的提交不应扣费")
	}
	op, err := e.s.Operate(e.ctx, a.ID, e.m.ID, "sign")
	if err != nil {
		t.Fatal(err)
	}
	if op.Row.SubChannelID != nil || !strings.Contains(string(op.Row.Ext), "sub_channel_error") {
		t.Fatalf("平台代收的通道不应创建子通道：%+v", op.Row)
	}
	// 改回直清后重新查询即可创建；再改成代收时不能重新启用
	setMode(model.ChannelModeDirect)
	if a, err = e.s.Query(e.ctx, a.ID, e.m.ID); err != nil || a.SubChannelID == nil {
		t.Fatalf("改回直清后应创建子通道：%+v %v", a, err)
	}
	if used, err := store.ChannelUsedByApplyments(e.ctx, e.a.Pool, e.ch.ID); err != nil || !used {
		t.Fatalf("通道应视为已用于进件：%v %v", used, err)
	}
	if used, err := store.ChannelUsedByApplyments(e.ctx, e.a.Pool, platform.ID); err != nil || used {
		t.Fatalf("没有关联的通道不应受限：%v %v", used, err)
	}
	if _, err := e.s.SetPayStatus(e.ctx, a.ID, e.m.ID, false); err != nil {
		t.Fatal(err)
	}
	setMode(model.ChannelModePlatform)
	_, err = e.s.SetPayStatus(e.ctx, a.ID, e.m.ID, true)
	wantStatus(t, err, http.StatusUnprocessableEntity)
}
