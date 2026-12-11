package httpx

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

func TestParsePage(t *testing.T) {
	cases := map[string]store.Page{
		"":                               {Page: 1, Size: 20},
		"page=3&page_size=50":            {Page: 3, Size: 50},
		"page=0&page_size=0":             {Page: 1, Size: 20},
		"page=-5&page_size=-1":           {Page: 1, Size: 20},
		"page=abc&page_size=xyz":         {Page: 1, Size: 20},
		"page=2&page_size=100000":        {Page: 2, Size: 100},
		"page=%202%20&page_size=10":      {Page: 2, Size: 10},
		"page=1;DROP&page_size=1e3":      {Page: 1, Size: 20},
		"page=99999999999999999999":      {Page: 1, Size: 20},
		"page=1000001":                   {Page: 1, Size: 20},
		"page=1000000":                   {Page: 1000000, Size: 20},
		"page_size=99999999999999999999": {Page: 1, Size: 20},
	}
	for q, want := range cases {
		if got := ParsePage(httptest.NewRequest("GET", "/list?"+q, nil)); got != want {
			t.Errorf("%q → %+v，期望 %+v", q, got, want)
		}
	}
}

func TestQueryHelpers(t *testing.T) {
	r := httptest.NewRequest("GET", "/x?id=1001&bad=abc&name=%20%E6%B5%8B%E8%AF%95%20&status=0&big=70000&on=true&off=0&neg=-7", nil)
	if QueryInt64(r, "id", 0) != 1001 || QueryInt64(r, "bad", 9) != 9 || QueryInt64(r, "missing", -1) != -1 {
		t.Fatal("QueryInt64")
	}
	if QueryInt(r, "id", 0) != 1001 || QueryInt(r, "bad", 5) != 5 || QueryInt(r, "neg", 0) != -7 {
		t.Fatal("QueryInt")
	}
	if QueryString(r, "name") != "测试" || QueryString(r, "missing") != "" {
		t.Fatal("QueryString 应去掉首尾空白")
	}
	if p := QueryInt64Ptr(r, "id"); p == nil || *p != 1001 {
		t.Fatal("QueryInt64Ptr")
	}
	if QueryInt64Ptr(r, "bad") != nil || QueryInt64Ptr(r, "missing") != nil {
		t.Fatal("QueryInt64Ptr 非法/缺失应为 nil")
	}
	// status=0 是有效过滤值，必须与「未传」区分
	if p := QueryInt16Ptr(r, "status"); p == nil || *p != 0 {
		t.Fatal("QueryInt16Ptr(0)")
	}
	if QueryInt16Ptr(r, "big") != nil || QueryInt16Ptr(r, "missing") != nil {
		t.Fatal("QueryInt16Ptr 越界/缺失应为 nil")
	}
	if !QueryBool(r, "on", false) || QueryBool(r, "off", true) || !QueryBool(r, "missing", true) || QueryBool(r, "bad", false) {
		t.Fatal("QueryBool")
	}
}

func TestQueryTimeAndRange(t *testing.T) {
	r := httptest.NewRequest("GET", "/x?a=2024-03-05&b=2024-03-05T10:20:30%2B08:00&c=2024-03-05%2010:20:30&d=yesterday&from=2024-03-01&to=2024-03-31", nil)

	a, ok := QueryTime(r, "a")
	if !ok || !a.Equal(time.Date(2024, 3, 5, 0, 0, 0, 0, model.Location)) {
		t.Fatalf("仅日期按业务时区 0 点：%v %v", a, ok)
	}
	b, ok := QueryTime(r, "b")
	if !ok || !b.Equal(time.Date(2024, 3, 5, 2, 20, 30, 0, time.UTC)) {
		t.Fatalf("RFC3339：%v %v", b, ok)
	}
	c, ok := QueryTime(r, "c")
	if !ok || !c.Equal(b) {
		t.Fatalf("日期时间按业务时区：%v %v", c, ok)
	}
	if _, ok := QueryTime(r, "d"); ok {
		t.Fatal("非法时间应 ok=false")
	}
	if _, ok := QueryTime(r, "missing"); ok {
		t.Fatal("缺失应 ok=false")
	}

	// 结束日期含当天：To 为次日 0 点（半开区间）
	tr := QueryTimeRange(r, "from", "to")
	if !tr.From.Equal(time.Date(2024, 3, 1, 0, 0, 0, 0, model.Location)) || !tr.To.Equal(time.Date(2024, 4, 1, 0, 0, 0, 0, model.Location)) {
		t.Fatalf("%+v", tr)
	}
	// 结束参数带具体时刻时原样使用
	tr = QueryTimeRange(r, "a", "b")
	if !tr.To.Equal(b) {
		t.Fatalf("%+v", tr)
	}
	// 缺失/非法的一端不限
	tr = QueryTimeRange(r, "missing", "d")
	if !tr.From.IsZero() || !tr.To.IsZero() {
		t.Fatalf("%+v", tr)
	}
}

type bindTarget struct {
	Name   string       `json:"name"`
	Amount money.Amount `json:"amount"`
	Rate   money.BP     `json:"rate"`
	Day    model.Date   `json:"day"`
	Status int16        `json:"status"`
}

func jsonReq(body string) *http.Request {
	r := httptest.NewRequest("POST", "/x", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	return r
}

func TestBindJSON(t *testing.T) {
	var dst bindTarget
	if err := BindJSON(jsonReq(`{"name":"VIP","amount":"12.30","rate":"98.5","day":"2024-03-05","status":1}`), &dst); err != nil {
		t.Fatal(err)
	}
	if dst.Name != "VIP" || dst.Amount != 1230 || dst.Rate != 9850 || dst.Day.String() != "2024-03-05" || dst.Status != 1 {
		t.Fatalf("%+v", dst)
	}
	// 结尾的空白与换行不算多余内容
	if err := BindJSON(jsonReq("{\"name\":\"a\"}\n  \n"), &dst); err != nil {
		t.Fatalf("尾部空白应允许：%v", err)
	}

	cases := []struct {
		name string
		req  *http.Request
		want string
	}{
		{"空请求体", jsonReq(""), "请求体不能为空"},
		{"非法 JSON", jsonReq(`{"name":`), "不是合法的 JSON"},
		{"语法错误", jsonReq(`{name:1}`), "不是合法的 JSON"},
		{"未知字段", jsonReq(`{"name":"a","is_super":true}`), "不支持的字段：is_super"},
		{"类型不符", jsonReq(`{"status":"abc"}`), "字段 status 的类型不正确"},
		{"顶层类型不符", jsonReq(`[1,2]`), "类型不正确"},
		{"多个 JSON 值", jsonReq(`{"name":"a"}{"name":"b"}`), "只能包含一个 JSON 对象"},
		{"尾部垃圾", jsonReq(`{"name":"a"} xyz`), "只能包含一个 JSON 对象"},
		{"金额格式", jsonReq(`{"amount":"1.234"}`), "金额格式不正确"},
		{"金额为负", jsonReq(`{"amount":-1}`), "金额格式不正确"},
		{"金额超限", jsonReq(`{"amount":"999999999999"}`), "金额超出范围"},
		{"费率格式", jsonReq(`{"rate":"120"}`), "费率格式不正确"},
		{"日期格式", jsonReq(`{"day":"2024/03/05"}`), "日期格式不正确"},
		{"Content-Type 缺失", httptest.NewRequest("POST", "/x", strings.NewReader(`{}`)), "application/json"},
		{"Content-Type 是表单", func() *http.Request {
			r := httptest.NewRequest("POST", "/x", strings.NewReader(`{}`))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return r
		}(), "application/json"},
		{"Content-Type 伪装", func() *http.Request {
			r := httptest.NewRequest("POST", "/x", strings.NewReader(`{}`))
			r.Header.Set("Content-Type", "text/plain; application/json")
			return r
		}(), "application/json"},
	}
	for _, tc := range cases {
		var d bindTarget
		err := BindJSON(tc.req, &d)
		be, ok := model.AsBizError(err)
		if !ok || be.HTTPStatus != http.StatusBadRequest || !strings.Contains(be.Msg, tc.want) {
			t.Errorf("%s：期望 400 且消息包含 %q，实际 %v", tc.name, tc.want, err)
		}
		if ok && (strings.Contains(be.Msg, "json:") || strings.Contains(be.Msg, "Go value") || strings.Contains(be.Msg, "bindTarget")) {
			t.Errorf("%s：消息不应暴露内部类型信息：%q", tc.name, be.Msg)
		}
	}
}

func TestBindJSONBodyTooLarge(t *testing.T) {
	var gotErr error
	h := BodyLimit(32)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var d bindTarget
		if gotErr = BindJSON(r, &d); gotErr != nil {
			Fail(w, r, gotErr)
			return
		}
		OK(w, nil)
	}))
	req := jsonReq(`{"name":"` + strings.Repeat("x", 200) + `"}`)
	req.ContentLength = -1 // 模拟未声明长度的流式请求
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var mbe *http.MaxBytesError
	if !errors.As(gotErr, &mbe) || rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限应返回 MaxBytesError 并映射 413：%v %d", gotErr, rec.Code)
	}
}

func TestValidator(t *testing.T) {
	var ok Validator
	ok.Required("商品名称", "VIP").MaxLen("商品名称", "中文四字", 4).
		In("手续费承担方", int16(1), model.FeeModeMerchant, model.FeeModeBuyer).
		In("支付方式", "alipay", "alipay", "wxpay").
		Check(true, "不会出现")
	if !ok.Valid() || ok.Err() != nil {
		t.Fatalf("应全部通过：%v", ok.Err())
	}

	cases := []struct {
		name string
		run  func(v *Validator)
		want string
	}{
		{"必填", func(v *Validator) { v.Required("商品名称", "  \t") }, "商品名称不能为空"},
		{"长度按字符数", func(v *Validator) { v.MaxLen("备注", "中文五个字", 4) }, "备注长度不能超过 4 个字符"},
		{"枚举（整数）", func(v *Validator) { v.In("状态", int16(5), 0, 1, 2) }, "状态取值无效"},
		{"枚举（字符串）", func(v *Validator) { v.In("设备", "tv", "pc", "mobile") }, "设备取值无效"},
		{"枚举（类型不同不相等）", func(v *Validator) { v.In("状态", "1", 0, 1) }, "状态取值无效"},
		{"自定义条件", func(v *Validator) { v.Check(false, "金额必须大于 0") }, "金额必须大于 0"},
		{"只保留第一个错误", func(v *Validator) {
			v.Required("甲", "").Required("乙", "").Check(false, "丙")
		}, "甲不能为空"},
	}
	for _, tc := range cases {
		var v Validator
		tc.run(&v)
		be, isBiz := model.AsBizError(v.Err())
		if v.Valid() || !isBiz || be.HTTPStatus != 400 || be.Msg != tc.want {
			t.Errorf("%s：got %v，期望 %q", tc.name, v.Err(), tc.want)
		}
	}
	// 消息里的 % 不会被当成格式化动词
	var v Validator
	v.Check(false, "费率不能超过 100%")
	if v.Err().Error() != "费率不能超过 100%" {
		t.Fatalf("%q", v.Err().Error())
	}
}

func TestIsHTTPURL(t *testing.T) {
	good := []string{
		"http://shop.example.com/notify",
		"https://shop.example.com:8443/pay/notify?a=1&b=2",
		"https://例子.example.com/回调",
		"http://203.0.113.5/notify",
		"http://[2001:db8::1]:8080/x",
	}
	for _, s := range good {
		if !IsHTTPURL(s) {
			t.Errorf("%q 应合法", s)
		}
	}
	bad := []string{
		"", "shop.example.com/notify", "//shop.example.com/notify", "ftp://shop.example.com/x", "javascript:alert(1)",
		"file:///etc/passwd", "gopher://shop.example.com", "http://", "http:///path", "https://user:pass@shop.example.com/",
		"http://shop.example.com/a b", "http://shop.example.com/\nHost: evil", "HTTP//x", "data:text/html,x",
		"http://" + strings.Repeat("a", 1024) + ".example.com/",
	}
	for _, s := range bad {
		if IsHTTPURL(s) {
			t.Errorf("%q 应非法", s)
		}
	}
}
