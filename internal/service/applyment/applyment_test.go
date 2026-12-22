package applyment_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/app"
	ap "github.com/nodeloc/goepay/internal/applyment"
	apmock "github.com/nodeloc/goepay/internal/applyment/mock"
	"github.com/nodeloc/goepay/internal/channel"
	chmock "github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/applyment"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

var registerOnce sync.Once

func registerPlugins() {
	registerOnce.Do(func() {
		if _, ok := channel.Get("mock"); !ok {
			channel.Register(chmock.New(channel.Deps{}))
		}
		if _, ok := ap.Get("mock"); !ok {
			ap.Register(apmock.New())
		}
	})
}

// directMode：进件只能关联商户直清的通道。
func directMode(c *model.Channel) { c.Mode = model.ChannelModeDirect }

type env struct {
	t   *testing.T
	ctx context.Context
	a   *app.App
	s   *applyment.Service
	m   *model.Merchant
	ch  *model.Channel
	ac  *model.ApplyChannel
}

const price = money.Amount(1000) // 10.00 元

func newEnv(t *testing.T) *env {
	t.Helper()
	registerPlugins()
	a := apptest.New(t)
	e := &env{t: t, ctx: testutil.Ctx(t), a: a, s: a.Applyment, m: testutil.NewMerchant(t, a.Pool)}
	e.ch = testutil.NewChannel(t, a.Pool, directMode)
	name, p, on := "测试进件", price, int16(model.ApplyChannelOn)
	ac, _, err := e.s.CreateChannel(e.ctx, applyment.ChannelInput{
		Plugin: "mock", ChannelID: &e.ch.ID, Name: &name, Price: &p, Status: &on,
		Config: map[string]string{"auto_sign": "0", "notify_token": "mock-token-0001"},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.ac = ac
	return e
}

func (e *env) give(m *model.Merchant, amount money.Amount) {
	e.t.Helper()
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: amount,
		BizType: model.BalAdjust, Remark: "测试充值"}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) balance(m *model.Merchant) money.Amount {
	e.t.Helper()
	cur, err := store.MerchantGet(e.ctx, e.a.Pool, m.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return cur.Balance
}

var jpg = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 1, 2, 3, 4, 5, 6, 7}

func (e *env) upload(m *model.Merchant, data []byte) string {
	e.t.Helper()
	f, err := e.s.Upload(e.ctx, applyment.UploadInput{MerchantID: m.ID, ApplyChannelID: e.ac.ID, Kind: "image", Name: "身份证.jpg", Data: data})
	if err != nil {
		e.t.Fatal(err)
	}
	return idStr(f.ID)
}

func idStr(n int64) string { return strconv.FormatInt(n, 10) }

// info 返回一份完整的个人主体资料（虚构）。
func (e *env) info(m *model.Merchant, name string) map[string]any {
	return map[string]any{
		"mch_name": name, "id_card_name": "张三", "id_card_number": "110101199001011234",
		"id_card_period": map[string]any{"begin": "2019-01-01", "end": "长期"},
		"id_card_copy":   e.upload(m, jpg),
		"scenes":         []any{"web"}, "web_domain": "shop.example.com", "category": "retail",
		"account_type": "personal", "account_bank": map[string]any{"value": "1001", "label": "示例银行"},
		"bank_region":    map[string]any{"codes": []any{"440000", "440300"}, "names": []any{"广东省", "深圳市"}},
		"account_number": "6225880000000000",
	}
}

func (e *env) create(m *model.Merchant, name string) *model.ApplyMerchant {
	e.t.Helper()
	a, err := e.s.Create(e.ctx, applyment.SaveInput{ApplyChannelID: e.ac.ID, MchType: apmock.TypePersonal, Info: e.info(m, name)}, m)
	if err != nil {
		e.t.Fatal(err)
	}
	return a
}

func wantStatus(t *testing.T, err error, status int) {
	t.Helper()
	be, ok := model.AsBizError(err)
	if !ok || be.HTTPStatus != status {
		t.Fatalf("期望 HTTP %d 的业务错误，得到 %v", status, err)
	}
}

// ---------------------------------------------------------------- 材料

func TestUploadEncryptsAndIsolates(t *testing.T) {
	e := newEnv(t)
	other := testutil.NewMerchant(t, e.a.Pool)
	f, err := e.s.Upload(e.ctx, applyment.UploadInput{MerchantID: e.m.ID, ApplyChannelID: e.ac.ID, Kind: "image", Name: `../../etc/"x".png`, Data: jpg})
	if err != nil {
		t.Fatal(err)
	}
	if f.Mime != "image/jpeg" || f.Name != "x.jpg" {
		t.Fatalf("类型应按内容判断、文件名应规整：%s %s", f.Mime, f.Name)
	}
	raw, err := store.ApplyFileGet(e.ctx, e.a.Pool, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw.Data, jpg[6:]) || bytes.Equal(raw.Data, jpg) {
		t.Fatal("材料必须加密存储")
	}
	got, data, err := e.s.File(e.ctx, f.ID, e.m.ID)
	if err != nil || !bytes.Equal(data, jpg) || got.ID != f.ID {
		t.Fatalf("应能读回原文：%v", err)
	}
	if _, _, err := e.s.File(e.ctx, f.ID, other.ID); err == nil {
		t.Fatal("其它商户不能读取")
	} else {
		wantStatus(t, err, http.StatusNotFound)
	}
	if _, _, err := e.s.File(e.ctx, f.ID, 0); err != nil {
		t.Fatalf("后台可以读取：%v", err)
	}
	dup, err := e.s.Upload(e.ctx, applyment.UploadInput{MerchantID: e.m.ID, ApplyChannelID: e.ac.ID, Kind: "image", Name: "a.jpg", Data: jpg})
	if err != nil || dup.ID != f.ID {
		t.Fatalf("相同内容应复用：%v", err)
	}
	for _, tc := range []struct {
		kind string
		data []byte
	}{
		{"image", []byte("%PDF-1.4 ...")},   // 图片位置不收 pdf
		{"image", []byte("<svg></svg>")},    // 不认识的类型
		{"file", []byte("GIF89a.........")}, // gif 不在白名单
		{"image", nil},
		{"image", make([]byte, applyment.MaxFileSize+1)},
	} {
		if _, err := e.s.Upload(e.ctx, applyment.UploadInput{MerchantID: e.m.ID, ApplyChannelID: e.ac.ID, Kind: tc.kind, Data: tc.data}); err == nil {
			t.Fatalf("应拒绝 %q", tc.data[:min(len(tc.data), 8)])
		}
	}
	if _, err := e.s.Upload(e.ctx, applyment.UploadInput{MerchantID: e.m.ID, ApplyChannelID: e.ac.ID, Kind: "file", Data: []byte("%PDF-1.4 ...")}); err != nil {
		t.Fatalf("文件位置可以上传 pdf：%v", err)
	}
}

// ---------------------------------------------------------------- 保存与校验

func TestSaveValidatesAndMasks(t *testing.T) {
	e := newEnv(t)
	other := testutil.NewMerchant(t, e.a.Pool)

	bad := e.info(e.m, "示例小店")
	bad["id_card_number"] = "12345"
	_, err := e.s.Create(e.ctx, applyment.SaveInput{ApplyChannelID: e.ac.ID, MchType: apmock.TypePersonal, Info: bad}, e.m)
	var fe *applyment.FieldError
	if !errors.As(err, &fe) || fe.Field != "id_card_number" {
		t.Fatalf("格式错误应指出字段：%v", err)
	}
	// 引用其它商户的材料
	stolen := e.info(e.m, "示例小店")
	stolen["id_card_copy"] = e.upload(other, append(append([]byte{}, jpg...), 'x'))
	_, err = e.s.Create(e.ctx, applyment.SaveInput{ApplyChannelID: e.ac.ID, MchType: apmock.TypePersonal, Info: stolen}, e.m)
	wantStatus(t, err, http.StatusBadRequest)

	// 草稿可以不完整
	a, err := e.s.Create(e.ctx, applyment.SaveInput{ApplyChannelID: e.ac.ID, MchType: apmock.TypePersonal,
		Info: map[string]any{"mch_name": "示例小店", "id_card_number": "110101199001011234", "unknown": "x", "_secrets": "x"}}, e.m)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != model.ApplyDraft || a.MchName != "示例小店" || len(a.ApplyNo) < 10 {
		t.Fatalf("草稿不对：%+v", a)
	}
	// 敏感字段只输出掩码；原样提交掩码 = 不修改
	v, err := e.s.View(e.ctx, a, true)
	if err != nil {
		t.Fatal(err)
	}
	masked, _ := v.Info["id_card_number"].(string)
	if masked == "" || masked == "110101199001011234" {
		t.Fatalf("身份证号应脱敏：%q", masked)
	}
	if _, ok := v.Info["unknown"]; ok {
		t.Fatal("未知字段应丢弃")
	}
	if _, ok := v.Info["_secrets"]; ok {
		t.Fatal("保留键不得由提交写入或输出")
	}
	full := e.info(e.m, "示例小店")
	full["id_card_number"] = masked
	if _, err := e.s.Update(e.ctx, a.ID, e.m.ID, applyment.SaveInput{Info: full}, e.m); err != nil {
		t.Fatal(err)
	}
	cur, _ := e.s.Get(e.ctx, a.ID, 0)
	if cur.Info == "" || bytes.Contains([]byte(cur.Info), []byte("110101199001011234")) {
		t.Fatal("资料必须加密存储")
	}
	// 提交时完整校验：缺少必填项
	empty, _ := e.s.Create(e.ctx, applyment.SaveInput{ApplyChannelID: e.ac.ID, MchType: apmock.TypePersonal, Info: map[string]any{"mch_name": "缺资料"}}, e.m)
	e.give(e.m, price)
	_, err = e.s.Submit(e.ctx, empty.ID, e.m.ID)
	if !errors.As(err, &fe) {
		t.Fatalf("缺少必填项应指出字段：%v", err)
	}
	if e.balance(e.m) != price {
		t.Fatal("校验失败不应扣费")
	}
}

// ---------------------------------------------------------------- 提交、收费、完成

func TestHappyPathChargesFeeAndCreatesSubChannel(t *testing.T) {
	e := newEnv(t)
	e.give(e.m, 5*price)
	a := e.create(e.m, "示例小店")

	a, err := e.s.Submit(e.ctx, a.ID, e.m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != model.ApplyAuditing || a.Submitting || !a.Paid || a.Fee != price || a.ThirdID == "" {
		t.Fatalf("提交后状态不对：%+v", a)
	}
	if got := e.balance(e.m); got != 4*price {
		t.Fatalf("应扣进件费，余额 %s", got)
	}
	// 审核中不可修改或重复提交
	if _, err := e.s.Submit(e.ctx, a.ID, e.m.ID); err == nil {
		t.Fatal("审核中不能再次提交")
	}
	a, err = e.s.Query(e.ctx, a.ID, e.m.ID)
	if err != nil || a.Status != model.ApplyToSign {
		t.Fatalf("应进入待签约：%+v %v", a, err)
	}
	v, _ := e.s.View(e.ctx, a, true)
	if v.Applyment.SignURL == "" || len(v.Operations) != 2 {
		t.Fatalf("待签约应给出签约链接与操作：%+v", v.Operations)
	}
	// 不在按钮列表里的操作被拒绝
	if _, err := e.s.Operate(e.ctx, a.ID, e.m.ID, "sign_link"); err == nil {
		t.Fatal("link 类型不能当作 action 执行")
	}
	op, err := e.s.Operate(e.ctx, a.ID, e.m.ID, "sign")
	if err != nil || op.Msg == "" {
		t.Fatal(err)
	}
	a = op.Row
	if a.Status != model.ApplyFinished || a.SubChannelID == nil || a.SubMchID == "" {
		t.Fatalf("签约后应完成并创建子通道：%+v", a)
	}
	sc, err := e.a.SubChannel.Get(e.ctx, *a.SubChannelID, e.m.ID)
	if err != nil || sc.ChannelID != e.ch.ID {
		t.Fatalf("子通道不对：%+v %v", sc, err)
	}
	view := e.a.SubChannel.View(e.ctx, sc, nil)
	if view.Config["sub_mchid"] != a.SubMchID {
		t.Fatalf("子通道应覆盖 sub_mchid：%v", view.Config)
	}
	if on := e.s.PayEnabled(e.ctx, a); on == nil || !*on {
		t.Fatal("新建的子通道应启用")
	}
	// 商户关闭支付，再打开
	if a, err = e.s.SetPayStatus(e.ctx, a.ID, e.m.ID, false); err != nil || *e.s.PayEnabled(e.ctx, a) {
		t.Fatalf("关闭支付失败：%v", err)
	}
	if a, err = e.s.SetPayStatus(e.ctx, a.ID, e.m.ID, true); err != nil || !*e.s.PayEnabled(e.ctx, a) {
		t.Fatalf("打开支付失败：%v", err)
	}
	// 后台冻结 → 子通道停用；商户不能自行打开
	if _, _, err := e.s.SetStatus(e.ctx, a.ID, model.ApplyFrozen, "违规"); err != nil {
		t.Fatal(err)
	}
	a, _ = e.s.Get(e.ctx, a.ID, 0)
	if *e.s.PayEnabled(e.ctx, a) {
		t.Fatal("冻结后子通道应停用")
	}
	if _, err := e.s.SetPayStatus(e.ctx, a.ID, e.m.ID, true); err == nil {
		t.Fatal("冻结的申请商户不能打开支付")
	}
	// 冻结后上游的「已完成」不会自动解冻
	if a, err = e.s.Query(e.ctx, a.ID, 0); err == nil && a.Status != model.ApplyFrozen {
		t.Fatalf("冻结状态不应被查询覆盖：%d", a.Status)
	}
	// 后台解冻
	if _, _, err := e.s.SetStatus(e.ctx, a.ID, model.ApplyFinished, ""); err != nil {
		t.Fatal(err)
	}
	a, _ = e.s.Get(e.ctx, a.ID, 0)
	if !*e.s.PayEnabled(e.ctx, a) {
		t.Fatal("解冻后子通道应恢复")
	}
	// 重复完成不会再建子通道
	n, _, err := store.SubChannelList(e.ctx, e.a.Pool, store.SubChannelFilter{MerchantID: e.m.ID}, store.Page{Page: 1, Size: 10})
	if err != nil || len(n) != 1 {
		t.Fatalf("应只有一个子通道：%d %v", len(n), err)
	}
	testutil.AssertLedger(t, e.a.Pool)
}

func TestRejectedSubmitRefundsFee(t *testing.T) {
	e := newEnv(t)
	e.give(e.m, price)
	a := e.create(e.m, "会被拒绝的店")
	row, err := e.s.Submit(e.ctx, a.ID, e.m.ID)
	wantStatus(t, err, http.StatusUnprocessableEntity)
	if row == nil || row.Status != model.ApplyDraft || row.Submitting || row.Paid || row.Reason == "" {
		t.Fatalf("明确拒绝后应回到草稿并记录原因：%+v", row)
	}
	if got := e.balance(e.m); got != price {
		t.Fatalf("进件费应退回，余额 %s", got)
	}
	recs, _, err := store.BalanceRecordList(e.ctx, e.a.Pool, store.BalanceRecordFilter{MerchantID: e.m.ID}, store.Page{Page: 1, Size: 10})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range recs {
		seen[r.BizType] = true
	}
	if !seen[model.BalApplyFee] || !seen[model.BalApplyFeeReturn] {
		t.Fatalf("应有扣费与退回两笔流水：%v", seen)
	}
	testutil.AssertLedger(t, e.a.Pool)
}

func TestInsufficientBalance(t *testing.T) {
	e := newEnv(t)
	a := e.create(e.m, "示例小店")
	row, err := e.s.Submit(e.ctx, a.ID, e.m.ID)
	be, ok := model.AsBizError(err)
	if !ok || be.Code != model.ErrInsufficientBalance.Code {
		t.Fatalf("余额不足应返回 %d：%v", model.ErrInsufficientBalance.Code, err)
	}
	cur, _ := e.s.Get(e.ctx, a.ID, 0)
	if cur.Status != model.ApplyDraft || cur.Submitting || cur.Paid || row == nil {
		t.Fatalf("余额不足时不应改变状态：%+v", cur)
	}
}

func TestUnknownSubmitIsNeverResubmitted(t *testing.T) {
	e := newEnv(t)
	e.give(e.m, 2*price)

	// 1. 结果未知 → 保持提交中；不得再次提交或修改；查询后收敛为已受理
	a := e.create(e.m, "结果未知的店")
	a, err := e.s.Submit(e.ctx, a.ID, e.m.ID)
	if err != nil || !a.Submitting || a.Status != model.ApplyAuditing || !a.Paid {
		t.Fatalf("结果未知应保持提交中且已扣费：%+v %v", a, err)
	}
	if _, err := e.s.Submit(e.ctx, a.ID, e.m.ID); err == nil {
		t.Fatal("结果未知时不能再次提交")
	}
	if _, err := e.s.Update(e.ctx, a.ID, e.m.ID, applyment.SaveInput{Info: e.info(e.m, "改名")}, e.m); err == nil {
		t.Fatal("结果未知时不能修改")
	}
	if _, _, err := e.s.SetStatus(e.ctx, a.ID, model.ApplyDraft, ""); err == nil {
		t.Fatal("结果未知时后台也不能改状态")
	}
	// 刷新任务：刚提交的跳过
	st, err := e.s.RunRefresh(e.ctx, 0, 10)
	if err != nil || st.Total != 0 {
		t.Fatalf("2 分钟内的申请不应刷新：%+v %v", st, err)
	}
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE apply_merchants SET updated_at = now() - interval '5 minutes' WHERE id = $1`, a.ID); err != nil {
		t.Fatal(err)
	}
	st, err = e.s.RunRefresh(e.ctx, 0, 10)
	if err != nil || st.Total != 1 || st.Changed != 1 {
		t.Fatalf("应刷新并收敛：%+v %v", st, err)
	}
	a, _ = e.s.Get(e.ctx, a.ID, 0)
	if a.Submitting || a.Status != model.ApplyToSign {
		t.Fatalf("查询后应收敛为待签约：%+v", a)
	}

	// 2. 结果未知且上游查无此单 → 回到草稿，重新提交不再收费
	b := e.create(e.m, "结果未知且丢失的店")
	b, err = e.s.Submit(e.ctx, b.ID, e.m.ID)
	if err != nil || !b.Submitting {
		t.Fatalf("应保持提交中：%v", err)
	}
	before := e.balance(e.m)
	b, err = e.s.Query(e.ctx, b.ID, e.m.ID)
	if err != nil || b.Status != model.ApplyDraft || b.Submitting || !b.Paid {
		t.Fatalf("查无此单应回到草稿并保留已付费用：%+v %v", b, err)
	}
	full := e.info(e.m, "示例小店")
	if _, err := e.s.Update(e.ctx, b.ID, e.m.ID, applyment.SaveInput{Info: full, Submit: true}, e.m); err != nil {
		t.Fatal(err)
	}
	if e.balance(e.m) != before {
		t.Fatal("重新提交不应再次收费")
	}
	testutil.AssertLedger(t, e.a.Pool)
}

func TestRejectedByAuditCanResubmit(t *testing.T) {
	e := newEnv(t)
	e.give(e.m, price)
	a := e.create(e.m, "会被驳回的店")
	a, _ = e.s.Submit(e.ctx, a.ID, e.m.ID)
	a, err := e.s.Query(e.ctx, a.ID, e.m.ID)
	if err != nil || a.Status != model.ApplyRejected || a.Reason == "" {
		t.Fatalf("应被驳回：%+v %v", a, err)
	}
	a, err = e.s.Update(e.ctx, a.ID, e.m.ID, applyment.SaveInput{Info: e.info(e.m, "示例小店"), Submit: true}, e.m)
	if err != nil || a.Status != model.ApplyAuditing {
		t.Fatalf("修改后应可重新提交：%+v %v", a, err)
	}
	if e.balance(e.m) != 0 {
		t.Fatal("驳回重提不再收费")
	}
}

func TestMerchantIsolation(t *testing.T) {
	e := newEnv(t)
	other := testutil.NewMerchant(t, e.a.Pool)
	a := e.create(e.m, "示例小店")
	if _, err := e.s.Get(e.ctx, a.ID, other.ID); err == nil {
		t.Fatal("其它商户不能查看")
	}
	if _, err := e.s.Update(e.ctx, a.ID, other.ID, applyment.SaveInput{Info: e.info(other, "x")}, other); err == nil {
		t.Fatal("其它商户不能修改")
	}
	if _, err := e.s.Submit(e.ctx, a.ID, other.ID); err == nil {
		t.Fatal("其它商户不能提交")
	}
	if _, err := e.s.Delete(e.ctx, a.ID, other.ID); err == nil {
		t.Fatal("其它商户不能删除")
	}
	items, total, _, err := e.s.List(e.ctx, store.ApplyMerchantFilter{MerchantID: other.ID}, store.Page{Page: 1, Size: 10})
	if err != nil || total != 0 || len(items) != 0 {
		t.Fatalf("其它商户的列表应为空：%d", total)
	}
	_, total, counts, err := e.s.List(e.ctx, store.ApplyMerchantFilter{MerchantID: e.m.ID}, store.Page{Page: 1, Size: 10})
	if err != nil || total != 1 || len(counts) != model.ApplyStatusCount || counts[model.ApplyDraft] != 1 {
		t.Fatalf("列表与状态计数不对：%d %v", total, counts)
	}
	// 停用的渠道商户看不到、不能新建
	if _, err := e.s.SetChannelStatus(e.ctx, e.ac.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Create(e.ctx, applyment.SaveInput{ApplyChannelID: e.ac.ID, MchType: apmock.TypePersonal, Info: map[string]any{}}, e.m); err == nil {
		t.Fatal("停用的渠道不能新建")
	}
	if _, err := e.s.Delete(e.ctx, a.ID, e.m.ID); err != nil {
		t.Fatalf("商户可以删除自己的草稿：%v", err)
	}
}

func TestNotifyRecordsRisk(t *testing.T) {
	e := newEnv(t)
	e.give(e.m, price)
	a := e.create(e.m, "示例小店")
	a, _ = e.s.Submit(e.ctx, a.ID, e.m.ID)
	a, _ = e.s.Query(e.ctx, a.ID, 0)
	op, err := e.s.Operate(e.ctx, a.ID, 0, "sign")
	if err != nil || op.Row.SubMchID == "" {
		t.Fatal(err)
	}
	a = op.Row
	body := []byte(`{"record_id":"RC1","sub_mchid":"` + a.SubMchID + `","mch_name":"示例小店","risk_type":"欺诈","punish_type":"关闭支付"}`)
	req := func(token string) *channel.NotifyRequest {
		h := http.Header{}
		h.Set("X-Mock-Token", token)
		return &channel.NotifyRequest{Method: http.MethodPost, Header: h, Body: body}
	}
	if ack := e.s.Notify(e.ctx, e.ac.ID, req("wrong")); ack.Status != http.StatusUnauthorized {
		t.Fatalf("令牌错误应拒绝：%d", ack.Status)
	}
	if ack := e.s.Notify(e.ctx, 999999, req("mock-token-0001")); ack.Status != http.StatusNotFound {
		t.Fatalf("不存在的渠道应 404：%d", ack.Status)
	}
	for range 2 { // 重复推送只记一条
		if ack := e.s.Notify(e.ctx, e.ac.ID, req("mock-token-0001")); ack.Status != http.StatusOK {
			t.Fatalf("应接受：%d %s", ack.Status, ack.Body)
		}
	}
	list, total, err := store.MchRiskList(e.ctx, e.a.Pool, store.MchRiskFilter{MerchantID: e.m.ID}, store.Page{Page: 1, Size: 10})
	if err != nil || total != 1 || list[0].ThirdID != "RC1" || list[0].Status != model.MchRiskOpen {
		t.Fatalf("应按子商户号匹配到商户并记录一条：%d %v", total, err)
	}
	if list[0].Raw == "" || bytes.Contains([]byte(list[0].Raw), []byte("欺诈")) {
		t.Fatal("原始通知应加密保存")
	}
	r, err := e.s.SetRiskStatus(e.ctx, list[0].ID, model.MchRiskResolved)
	if err != nil || r.Status != model.MchRiskResolved {
		t.Fatal(err)
	}
}

func TestChannelConfigIsSecret(t *testing.T) {
	e := newEnv(t)
	v := e.s.ViewChannel(e.ctx, e.ac)
	if v.Config["notify_token"] != "" || v.ConfigMasked["notify_token"] == "" || !v.ConfigSet["notify_token"] {
		t.Fatalf("密钥项只能输出掩码：%+v", v)
	}
	if v.NotifyURL != "http://pay.test.example/applyment/notify/"+idStr(e.ac.ID) {
		t.Fatalf("回调地址不对：%s", v.NotifyURL)
	}
	// 原样提交掩码 = 不修改
	_, changed, err := e.s.UpdateChannel(e.ctx, e.ac.ID, applyment.ChannelInput{Config: map[string]string{"auto_sign": "1", "notify_token": v.ConfigMasked["notify_token"]}})
	if err != nil || len(changed) != 0 {
		t.Fatalf("掩码不应视为修改：%v %v", changed, err)
	}
	if msg, err := e.s.RunChannelAction(e.ctx, e.ac.ID, "ping"); err != nil || msg == "" {
		t.Fatal(err)
	}
	// 已有申请的渠道不能删除
	e.create(e.m, "示例小店")
	if _, err := e.s.DeleteChannel(e.ctx, e.ac.ID); err == nil {
		t.Fatal("已有申请的渠道不能删除")
	}
}

// 回归（安全审查 D13）：进件材料加密后存在数据库里，每个商户有上传配额（24 小时新增与累计总量）。
// 修复前只有接口限速（每分钟 60 个 × 5 MiB），一个商户账号一天能往数据库写入几百 GB。
func TestUploadQuota(t *testing.T) {
	e := newEnv(t)
	file := func(i int) []byte {
		return append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, []byte(fmt.Sprintf("quota-file-%04d", i))...)
	}
	up := func(m *model.Merchant, i int) error {
		_, err := e.s.Upload(e.ctx, applyment.UploadInput{MerchantID: m.ID, ApplyChannelID: e.ac.ID, Kind: "image", Name: "a.jpg", Data: file(i)})
		return err
	}
	size := int64(len(file(0)))

	// 24 小时内的个数上限
	applyment.SetUploadQuotaForTest(t, 3, 1<<20, 100, 1<<20)
	for i := 0; i < 3; i++ {
		if err := up(e.m, i); err != nil {
			t.Fatalf("配额内的上传应成功：%v", err)
		}
	}
	if err := up(e.m, 3); err == nil {
		t.Fatal("超过 24 小时个数上限应拒绝")
	} else {
		wantStatus(t, err, http.StatusTooManyRequests)
	}
	// 内容相同的文件复用，不占配额；其它商户不受影响
	if err := up(e.m, 0); err != nil {
		t.Fatalf("重复内容应复用已有文件：%v", err)
	}
	other := testutil.NewMerchant(t, e.a.Pool)
	if err := up(other, 3); err != nil {
		t.Fatalf("其它商户不应受影响：%v", err)
	}
	// 后台代传可以不计配额
	if _, err := e.s.Upload(e.ctx, applyment.UploadInput{MerchantID: e.m.ID, ApplyChannelID: e.ac.ID, Kind: "image", Data: file(50), SkipQuota: true}); err != nil {
		t.Fatalf("SkipQuota 应跳过配额：%v", err)
	}

	// 24 小时内的字节上限
	applyment.SetUploadQuotaForTest(t, 100, 4*size, 100, 1<<20)
	if err := up(e.m, 4); err == nil {
		t.Fatal("超过 24 小时字节上限应拒绝")
	} else {
		wantStatus(t, err, http.StatusTooManyRequests)
	}

	// 一天之前上传的不计入当日额度，但计入累计总量
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE apply_files SET created_at = now() - interval '2 days' WHERE merchant_id = $1`, e.m.ID); err != nil {
		t.Fatal(err)
	}
	applyment.SetUploadQuotaForTest(t, 3, 1<<20, 5, 1<<20)
	if err := up(e.m, 5); err != nil {
		t.Fatalf("当日额度应已恢复：%v", err)
	}
	if err := up(e.m, 6); err == nil {
		t.Fatal("超过累计个数上限应拒绝")
	} else {
		wantStatus(t, err, http.StatusUnprocessableEntity)
	}
	applyment.SetUploadQuotaForTest(t, 3, 1<<20, 100, 5*size)
	if err := up(e.m, 7); err == nil {
		t.Fatal("超过累计字节上限应拒绝")
	} else {
		wantStatus(t, err, http.StatusUnprocessableEntity)
	}
}
