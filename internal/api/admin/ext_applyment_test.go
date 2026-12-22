package admin_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/api/admin"
	ap "github.com/nodeloc/goepay/internal/applyment"
	apmock "github.com/nodeloc/goepay/internal/applyment/mock"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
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

const applyToken = "apply-notify-token-0123456789"

// applyUpload 以 multipart 上传一份材料（后台需指定商户）。
func (c *client) applyUpload(acID, merchantID int64, data []byte) *resp {
	c.e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("apply_channel_id", strconv.FormatInt(acID, 10))
	_ = mw.WriteField("merchant_id", strconv.FormatInt(merchantID, 10))
	_ = mw.WriteField("kind", "image")
	fw, _ := mw.CreateFormFile("file", "photo.jpg")
	_, _ = fw.Write(data)
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, c.e.srv.URL+admin.Prefix+"/applyments/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-CSRF-Token", c.csrf)
	res, err := c.hc.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := &resp{t: c.e.t, Status: res.StatusCode, Raw: raw, Header: res.Header}
	if err := json.Unmarshal(raw, out); err != nil {
		c.e.t.Fatalf("响应不是合法信封：%s", raw)
	}
	return out
}

func TestAdminApplyments(t *testing.T) {
	registerApplyMock()
	e := setup(t)
	c, a := e.super()
	viewer := e.as(e.newAdmin(model.PermApplymentView))
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Mode = model.ChannelModeDirect })

	plugins := c.get("/applyment-plugins").ok()
	if !strings.Contains(string(plugins.Raw), `"name":"mock"`) {
		t.Fatalf("应列出 mock 插件：%s", plugins.Raw)
	}
	// 只读管理员不能配置
	viewer.post("/apply-channels", map[string]any{"plugin": "mock", "channel_id": ch.ID, "name": "x"}).fail(http.StatusForbidden, 0)
	// 插件与通道不匹配
	epayCh := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Plugin = "nosuch" })
	c.post("/apply-channels", map[string]any{"plugin": "mock", "channel_id": epayCh.ID, "name": "x"}).fail(http.StatusBadRequest, 0)

	r := c.post("/apply-channels", map[string]any{"plugin": "mock", "channel_id": ch.ID, "name": "测试进件", "price": "0",
		"status": model.ApplyChannelOn, "config": map[string]string{"notify_token": applyToken}}).ok().lacks(applyToken)
	acID := int64(r.num("apply_channel.id"))
	if r.str("config_masked.notify_token") == "" || r.str("notify_url") == "" || r.str("apply_channel.plugin_title") == "" ||
		r.str("apply_channel.channel_name") == "" || len(r.list("actions")) != 1 {
		t.Fatalf("渠道详情不符：%s", r.Raw)
	}
	logs := e.audits(a.ID, "applyment.channel_create")
	if len(logs) != 1 || strings.Contains(string(logs[0].Detail), applyToken) {
		t.Fatal("审计缺失或包含密钥")
	}
	viewer.get("/apply-channels").ok().lacks(applyToken)
	if act := c.post("/apply-channels/"+id(acID)+"/action", map[string]any{"action": "ping"}).ok(); act.str("msg") == "" {
		t.Fatalf("渠道操作不符：%s", act.Raw)
	}

	// 代商户上传与填写
	jpg := []byte{0xFF, 0xD8, 0xFF, 0xE0, 'a', 'd', 'm', 'i', 'n'}
	viewer.applyUpload(acID, m.ID, jpg).fail(http.StatusForbidden, 0)
	up := c.applyUpload(acID, m.ID, jpg).ok()
	info := map[string]any{
		"mch_name": "示例小店", "id_card_name": "李四", "id_card_number": "110101199001011234",
		"id_card_period": map[string]any{"begin": "2019-01-01", "end": "长期"}, "id_card_copy": up.str("id"),
		"scenes": []string{"store"}, "category": "food", "account_type": "personal",
		"account_bank":   map[string]any{"value": "1001", "label": "示例银行"},
		"bank_region":    map[string]any{"codes": []string{"110000", "110000"}, "names": []string{"北京市", "北京市"}},
		"account_number": "6225880000000000",
	}
	cr := c.post("/applyments", map[string]any{"apply_channel_id": acID, "merchant_id": m.ID, "mch_type": apmock.TypePersonal,
		"info": info, "submit": true}).ok().lacks("110101199001011234", "6225880000000000")
	aid := id(int64(cr.num("applyment.id")))
	if cr.num("applyment.status") != model.ApplyAuditing || cr.str("applyment.merchant_name") == "" || cr.str("applyment.mch_type_text") != "个人" {
		t.Fatalf("代填结果不符：%s", cr.Raw)
	}
	if logs := e.audits(a.ID, "applyment.create"); len(logs) != 1 || strings.Contains(string(logs[0].Detail), "李四") {
		t.Fatal("审计缺失或包含表单内容")
	}
	// 只读管理员可以查看材料，读取会留审计
	img := viewer.get("/applyments/files/" + up.str("id"))
	if img.Status != http.StatusOK || !bytes.Equal(img.Raw, jpg) {
		t.Fatalf("读取材料失败：%d", img.Status)
	}
	viewer.post("/applyments/"+aid+"/query", map[string]any{}).fail(http.StatusForbidden, 0)

	list := viewer.get("/applyments?merchant_id=" + id(m.ID)).ok().lacks("110101199001011234")
	if list.num("total") != 1 || len(list.list("status_counts")) != model.ApplyStatusCount {
		t.Fatalf("列表不符：%s", list.Raw)
	}
	c.put("/applyments/"+aid+"/remark", map[string]any{"remark": "加急"}).ok()
	st := c.put("/applyments/"+aid+"/status", map[string]any{"status": model.ApplyFinished}).ok()
	if st.num("applyment.status") != model.ApplyFinished || st.str("applyment.remark") != "加急" {
		t.Fatalf("改状态不符：%s", st.Raw)
	}
	if st.at("applyment.sub_channel_id") != nil {
		// mock 插件在审核中被后台直接改为已完成时没有子商户参数：不建子通道，但记录原因
		t.Fatalf("没有子商户参数时不应创建子通道：%s", st.Raw)
	}
	c.put("/applyments/"+aid+"/status", map[string]any{"status": 99}).fail(http.StatusBadRequest, 0)

	// 管控通知（公开回调经插件校验令牌）→ 后台列表与处理
	ack := e.a.Applyment.Notify(e.ctx, acID, mockRiskNotify(`{"record_id":"RC9","mch_name":"示例小店","risk_type":"欺诈"}`))
	if ack.Status != http.StatusOK {
		t.Fatalf("回调未被接受：%d %s", ack.Status, ack.Body)
	}
	risks := viewer.get("/mch-risks").ok()
	if risks.num("total") != 1 || risks.str("items.0.channel_name") != "测试进件" || risks.str("items.0.status_text") != "处理中" {
		t.Fatalf("管控记录不符：%s", risks.Raw)
	}
	rid := id(int64(risks.num("items.0.id")))
	viewer.post("/mch-risks/"+rid+"/status", map[string]any{"status": 1}).fail(http.StatusForbidden, 0)
	if rs := c.post("/mch-risks/"+rid+"/status", map[string]any{"status": 1}).ok(); rs.num("status") != model.MchRiskResolved {
		t.Fatalf("处理管控记录不符：%s", rs.Raw)
	}

	// 有申请的渠道不能删除；删除申请后可以
	c.del("/apply-channels/"+id(acID)).fail(http.StatusUnprocessableEntity, 0)
	c.del("/applyments/" + aid).ok()
	c.del("/apply-channels/" + id(acID)).ok()
}

func mockRiskNotify(body string) *channel.NotifyRequest {
	h := http.Header{}
	h.Set("X-Mock-Token", applyToken)
	return &channel.NotifyRequest{Method: http.MethodPost, Header: h, Body: []byte(body)}
}
