package admin_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/api/admin"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestMerchantStatusCountsAndExport(t *testing.T) {
	e := setup(t)
	const settleAcc = "6222000011112222333"
	m := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) {
		m.SettleAccount = settleAcc
		m.SettleName = "测试收款人"
		m.Remark = "导出备注"
	})
	testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.Status = model.MerchantPending })
	testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.Status = model.MerchantPending })

	viewer := e.as(e.newAdmin(model.PermMerchantView))
	l := viewer.get("/merchants?status=1").ok()
	counts := l.list("status_counts")
	if len(counts) != 3 || counts[1].(float64) != 1 || counts[2].(float64) != 2 || counts[0].(float64) != 0 {
		t.Fatalf("status_counts 不符：%s", l.Raw)
	}

	// 只有 merchant.view 不能导出
	viewer.get("/merchants/export").fail(http.StatusForbidden, 0)

	exporter := e.newAdmin(model.PermMerchantView, admin.PermMerchantExport)
	body := e.as(exporter).get("/merchants/export?id=" + id(m.ID)).csv()
	lines := strings.Split(strings.TrimSpace(body), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[1], id(m.ID)+",") || !strings.Contains(body, "导出备注") {
		t.Fatalf("导出内容不符：%s", body)
	}
	// 敏感字段不导出，邮箱遮挡
	if strings.Contains(body, settleAcc) || strings.Contains(body, "测试收款人") || strings.Contains(body, *m.Email) || strings.Contains(body, testutil.TestAPIKey) {
		t.Fatalf("导出里不应出现敏感字段：%s", body)
	}
	if !strings.Contains(body, "***@example.com") {
		t.Fatalf("邮箱应遮挡导出：%s", body)
	}
	if len(e.audits(exporter.ID, "merchant.export")) != 1 {
		t.Fatal("缺少导出审计")
	}
}

func TestRefundExport(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID)
	rd := testutil.NewRefund(t, e.a.Pool, o, 1_00)
	other := testutil.NewPaidOrder(t, e.a.Pool, testutil.NewMerchant(t, e.a.Pool).ID)
	rd2 := testutil.NewRefund(t, e.a.Pool, other, 2_00)

	e.as(e.newAdmin(model.PermMerchantView)).get("/refunds/export").fail(http.StatusForbidden, 0)
	a := e.newAdmin(model.PermOrderView)
	body := e.as(a).get("/refunds/export?merchant_id=" + id(m.ID)).csv()
	if !strings.Contains(body, rd.RefundNo) || strings.Contains(body, rd2.RefundNo) || strings.Count(body, "\n") != 2 {
		t.Fatalf("退款导出不符：%s", body)
	}
	if len(e.audits(a.ID, "refund.export")) != 1 {
		t.Fatal("缺少导出审计")
	}
}

func TestComplaintListDefaultSortByTime(t *testing.T) {
	e := setup(t)
	ch := testutil.NewChannel(t, e.a.Pool)
	now := time.Now()
	// 先入库的投诉时间更晚：默认应排在前面
	newer := &model.Complaint{ChannelID: ch.ID, ThirdID: "T-NEWER", Title: "newer", CreatedAt: now.Add(-time.Hour)}
	older := &model.Complaint{ChannelID: ch.ID, ThirdID: "T-OLDER", Title: "older", CreatedAt: now.Add(-48 * time.Hour)}
	for _, c := range []*model.Complaint{newer, older} {
		if _, err := store.ComplaintUpsert(e.ctx, e.a.Pool, c); err != nil {
			t.Fatal(err)
		}
	}
	c := e.as(e.newAdmin(model.PermComplaintView))
	l := c.get("/complaints").ok()
	if l.str("items.0.third_id") != "T-NEWER" || l.str("items.1.third_id") != "T-OLDER" {
		t.Fatalf("默认应按投诉时间倒序：%s", l.Raw)
	}
	if l := c.get("/complaints?sort=-id").ok(); l.str("items.0.third_id") != "T-OLDER" {
		t.Fatalf("sort=-id 应按入库顺序倒序：%s", l.Raw)
	}
}

func TestChannelCreateAndCopyWithFeatures(t *testing.T) {
	e := setup(t)
	c, a := e.super()
	base := map[string]any{"pay_type_id": testutil.PayTypeAlipay, "plugin": "mock", "name": "带开关的通道", "rate_bp": "99.00", "cost_bp": "0.38",
		"config": map[string]string{"secret": "notify-secret-CCCCCCCCCCCCCCCC"}}

	// 平台代收通道不能开启商户自助子通道：整笔拒绝，不留下通道
	bad := map[string]any{"sub_self_service": true}
	for k, v := range base {
		bad[k] = v
	}
	before := c.get("/channels").ok().num("total")
	c.post("/channels", bad).fail(http.StatusUnprocessableEntity, 0)
	if c.get("/channels").ok().num("total") != before {
		t.Fatal("校验失败时不应创建通道")
	}

	in := map[string]any{"profit_sharing": true, "sub_required": true}
	for k, v := range base {
		in[k] = v
	}
	r := c.post("/channels", in).ok()
	cid := int64(r.num("channel.id"))
	if !r.boolean("channel.profit_sharing") || !r.boolean("channel.sub_required") || r.boolean("channel.sub_self_service") {
		t.Fatalf("新增时应写入开关：%s", r.Raw)
	}
	logs := e.audits(a.ID, "channel.create")
	if len(logs) != 1 || !strings.Contains(strings.ReplaceAll(string(logs[0].Detail), " ", ""), `"profit_sharing":true`) {
		t.Fatalf("新增审计应记录开关：%+v", logs)
	}

	// 复制：照抄开关
	cp := c.post("/channels/"+id(cid)+"/copy", nil).ok()
	if !cp.boolean("channel.profit_sharing") || !cp.boolean("channel.sub_required") || cp.boolean("channel.sub_self_service") || cp.num("channel.status") != 0 {
		t.Fatalf("复制应照抄开关：%s", cp.Raw)
	}
	got, err := store.ChannelGet(e.ctx, e.a.Pool, int64(cp.num("channel.id")))
	if err != nil || !got.ProfitSharing || !got.SubRequired {
		t.Fatalf("副本开关未落库：%v %+v", err, got)
	}

	// 不带开关的新增与以前一致（全部关闭）
	plain := c.post("/channels", base).ok()
	if plain.boolean("channel.profit_sharing") || plain.boolean("channel.sub_required") {
		t.Fatalf("未提供开关时应保持关闭：%s", plain.Raw)
	}
}
