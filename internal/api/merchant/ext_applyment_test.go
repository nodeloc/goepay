package merchant_test

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"strconv"
	"sync"
	"testing"

	ap "github.com/nodeloc/goepay/internal/applyment"
	apmock "github.com/nodeloc/goepay/internal/applyment/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/applyment"
	"github.com/nodeloc/goepay/internal/testutil"
)

var applyPluginOnce sync.Once

func registerApplyMock() {
	applyPluginOnce.Do(func() {
		if _, ok := ap.Get("mock"); !ok {
			ap.Register(apmock.New())
		}
	})
}

// newApplyChannel 创建一个启用的 mock 进件渠道（进件费 10 元）。
func (e *env) newApplyChannel() *model.ApplyChannel {
	e.t.Helper()
	registerApplyMock()
	chID := testutil.NewChannel(e.t, e.a.Pool, func(c *model.Channel) { c.Mode = model.ChannelModeDirect }).ID
	name, price, on := "测试进件", money.Amount(1000), int16(model.ApplyChannelOn)
	ac, _, err := e.a.Applyment.CreateChannel(e.ctx, applyment.ChannelInput{Plugin: "mock", ChannelID: &chID, Name: &name, Price: &price, Status: &on})
	if err != nil {
		e.t.Fatal(err)
	}
	return ac
}

// upload 以 multipart 上传一份材料。
func (c *client) upload(acID int64, kind string, data []byte) *resp {
	c.e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("apply_channel_id", strconv.FormatInt(acID, 10))
	_ = mw.WriteField("kind", kind)
	fw, _ := mw.CreateFormFile("file", "身份证.jpg")
	_, _ = fw.Write(data)
	_ = mw.Close()
	return c.doWith(http.MethodPost, "/applyments/upload", buf.String(), map[string]string{"Content-Type": mw.FormDataContentType()})
}

var testJPG = []byte{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10, 'J', 'F', 'I', 'F', 0, 1, 1, 0, 0, 1}

func TestMerchantApplyments(t *testing.T) {
	e := setup(t)
	ac := e.newApplyChannel()
	m, other := e.newMerchant(), e.newMerchant()
	c, oc := e.as(m), e.as(other)

	ch := c.get("/applyments/channels").ok()
	if len(ch.list("items")) != 1 || ch.str("items.0.price") != "10.00" || len(ch.list("items.0.mch_types")) != 2 {
		t.Fatalf("可用渠道不符：%s", ch.Raw)
	}
	form := c.get("/applyments/form?apply_channel_id=" + strconv.FormatInt(ac.ID, 10)).ok()
	if form.str("mch_type") != apmock.TypePersonal || len(form.list("form.steps")) != 3 || form.str("info.account_type") != "personal" {
		t.Fatalf("表单不符：%s", form.Raw)
	}
	regions := c.get("/applyments/regions?apply_channel_id=" + strconv.FormatInt(ac.ID, 10)).ok()
	if len(regions.list("items")) != 34 {
		t.Fatalf("省份数量不符：%s", regions.Raw)
	}

	// 上传：没有 CSRF 令牌被拒绝；按内容判断类型
	noCSRF := *c
	noCSRF.csrf = ""
	noCSRF.upload(ac.ID, "image", testJPG).fail(http.StatusForbidden, 0)
	c.upload(ac.ID, "image", []byte("<svg/>")).fail(http.StatusBadRequest, 0)
	up := c.upload(ac.ID, "image", testJPG).ok()
	fileID := up.str("id")
	if fileID == "" || up.str("mime") != "image/jpeg" {
		t.Fatalf("上传结果不符：%s", up.Raw)
	}
	if e.audits(m.ID, "merchant.applyment.upload") != 1 {
		t.Fatal("上传缺少审计")
	}
	img := c.get("/applyments/files/" + fileID)
	if img.Status != http.StatusOK || !bytes.Equal(img.Raw, testJPG) || img.Header.Get("Content-Type") != "image/jpeg" ||
		img.Header.Get("X-Content-Type-Options") != "nosniff" || img.Header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("读取材料不符：%d %v", img.Status, img.Header)
	}
	oc.get("/applyments/files/"+fileID).fail(http.StatusNotFound, 0)

	info := map[string]any{
		"mch_name": "示例小店", "id_card_name": "张三", "id_card_number": "110101199001011234",
		"id_card_period": map[string]any{"begin": "2019-01-01", "end": "长期"}, "id_card_copy": fileID,
		"scenes": []string{"web"}, "web_domain": "shop.example.com", "category": "retail", "account_type": "personal",
		"account_bank":   map[string]any{"value": "1001", "label": "示例银行"},
		"bank_region":    map[string]any{"codes": []string{"440000", "440300"}, "names": []string{"广东省", "深圳市"}},
		"account_number": "6225880000000000",
	}
	// 其它商户不能引用这份材料
	oc.post("/applyments", map[string]any{"apply_channel_id": ac.ID, "mch_type": apmock.TypePersonal, "info": info}).fail(http.StatusBadRequest, 0)

	// 回归（控制台审查 3）：提交进件决定货款进谁的账户，没有登录密码时什么都不保存
	submit := map[string]any{"apply_channel_id": ac.ID, "mch_type": apmock.TypePersonal, "info": info, "submit": true}
	c.post("/applyments", submit).fail(http.StatusBadRequest, 0)
	submit["password"] = "wrong-password-1"
	c.post("/applyments", submit).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	if n := c.get("/applyments").ok().num("total"); n != 0 {
		t.Fatalf("密码不对时不应保存申请：%v", n)
	}

	// 保存并提交：余额不足 → 保存成功但提交失败，失败信封带申请 ID
	r := c.post("/applyments", map[string]any{"apply_channel_id": ac.ID, "mch_type": apmock.TypePersonal, "info": info, "submit": true, "password": testPassword})
	r.fail(http.StatusUnprocessableEntity, model.ErrInsufficientBalance.Code)
	var data struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(r.Data, &data); err != nil || data.ID == 0 {
		t.Fatalf("失败信封应带申请 ID：%s", r.Raw)
	}
	id := strconv.FormatInt(data.ID, 10)
	if e.audits(m.ID, "merchant.applyment.create") != 1 {
		t.Fatal("新建缺少审计")
	}
	// 字段错误：带出错字段
	bad := map[string]any{"mch_name": "x", "id_card_number": "123"}
	fr := c.put("/applyments/"+id, map[string]any{"info": bad})
	fr.fail(http.StatusBadRequest, 0)
	if !bytes.Contains(fr.Data, []byte(`"field":"id_card_number"`)) {
		t.Fatalf("应指出出错字段：%s", fr.Raw)
	}

	e.give(m.ID, 1000)
	c.post("/applyments/"+id+"/submit", nil).fail(http.StatusBadRequest, 0)
	c.put("/applyments/"+id, map[string]any{"info": info, "submit": true}).fail(http.StatusBadRequest, 0)
	s := c.post("/applyments/"+id+"/submit", map[string]any{"password": testPassword}).ok().noSecrets("110101199001011234", "6225880000000000")
	if s.num("applyment.status") != model.ApplyAuditing || !s.boolean("applyment.paid") || s.str("applyment.status_text") != "审核中" {
		t.Fatalf("提交结果不符：%s", s.Raw)
	}
	if s.str("info.id_card_number") == "" || s.at("applyment.remark") != "" {
		t.Fatalf("应输出脱敏值、隐藏后台备注：%s", s.Raw)
	}
	q := c.post("/applyments/"+id+"/query", nil).ok()
	if q.num("applyment.status") != model.ApplyToSign || q.str("applyment.sign_url") == "" {
		t.Fatalf("查询结果不符：%s", q.Raw)
	}
	c.post("/applyments/"+id+"/op", map[string]any{"op": "sign"}).fail(http.StatusBadRequest, 0)
	c.post("/applyments/"+id+"/pay-status", map[string]any{"enabled": true}).fail(http.StatusBadRequest, 0)
	op := c.post("/applyments/"+id+"/op", map[string]any{"op": "sign", "password": testPassword}).ok()
	if op.num("applyment.status") != model.ApplyFinished || op.at("applyment.sub_channel_id") == nil || !op.boolean("applyment.pay_enabled") {
		t.Fatalf("签约结果不符：%s", op.Raw)
	}
	if ps := c.post("/applyments/"+id+"/pay-status", map[string]any{"enabled": false, "password": testPassword}).ok(); ps.boolean("applyment.pay_enabled") {
		t.Fatalf("关闭支付不符：%s", ps.Raw)
	}
	list := c.get("/applyments").ok().noSecrets("110101199001011234")
	if list.num("total") != 1 || len(list.list("status_counts")) != model.ApplyStatusCount {
		t.Fatalf("列表不符：%s", list.Raw)
	}
	// 隔离
	oc.get("/applyments/"+id).fail(http.StatusNotFound, 0)
	oc.post("/applyments/"+id+"/query", nil).fail(http.StatusNotFound, 0)
	if ol := oc.get("/applyments").ok(); ol.num("total") != 0 {
		t.Fatalf("其它商户不应看到：%s", ol.Raw)
	}
	// 已完成的申请商户不能删除
	c.del("/applyments/"+id).fail(http.StatusUnprocessableEntity, 0)
	c.get("/mch-risks").ok()
}
