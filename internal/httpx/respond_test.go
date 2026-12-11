package httpx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

func TestOKAndJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	OK(rec, map[string]any{"amount": money.Amount(1230), "name": "测试"})
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"code":0,"msg":"ok","data":{"amount":"12.30","name":"测试"}}` {
		t.Fatalf("body=%s", got)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("API 响应默认不缓存")
	}

	// data 为 nil：固定输出 "data":null
	rec = httptest.NewRecorder()
	OK(rec, nil)
	if got := strings.TrimSpace(rec.Body.String()); got != `{"code":0,"msg":"ok","data":null}` {
		t.Fatalf("body=%s", got)
	}

	// JSON 默认转义 HTML 特殊字符，防止被当成 HTML 解析
	rec = httptest.NewRecorder()
	JSON(rec, http.StatusCreated, map[string]string{"x": "<script>"})
	if rec.Code != 201 || strings.Contains(rec.Body.String(), "<script>") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestPaged(t *testing.T) {
	rec := httptest.NewRecorder()
	Paged(rec, []model.PayType{{ID: 1, Name: "alipay"}}, 41, store.Page{Page: 3, Size: 20})
	env := decodeEnvelope(t, rec.Body)
	data := env["data"].(map[string]any)
	if env["code"].(float64) != 0 || data["total"].(float64) != 41 || data["page"].(float64) != 3 || data["page_size"].(float64) != 20 || len(data["items"].([]any)) != 1 {
		t.Fatalf("%v", env)
	}

	// nil 切片 / nil 输出 []；分页参数被规整
	var none []model.Order
	for _, items := range []any{none, nil} {
		rec = httptest.NewRecorder()
		Paged(rec, items, 0, store.Page{})
		if got := strings.TrimSpace(rec.Body.String()); got != `{"code":0,"msg":"ok","data":{"items":[],"total":0,"page":1,"page_size":20}}` {
			t.Fatalf("body=%s", got)
		}
	}
}

func TestFail(t *testing.T) {
	// 捕获默认 logger 的输出
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(old)

	do := func(err error) (*httptest.ResponseRecorder, map[string]any) {
		var captured *http.Request
		h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { captured = r; Fail(w, r, err) }))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/admin/api/orders?sign=SIGNVALUE", nil))
		_ = captured
		body := rec.Body.String()
		return rec, decodeEnvelope(t, strings.NewReader(body))
	}

	cases := []struct {
		name   string
		err    error
		status int
		code   float64
		msg    string
	}{
		{"参数错误", model.BadRequest("金额格式不正确"), 400, 400, "金额格式不正确"},
		{"未登录", model.ErrUnauthorized, 401, 401, "请先登录"},
		{"无权限", model.ErrForbidden, 403, 403, "没有操作权限"},
		{"冲突", model.Conflict("订单号重复"), 409, 409, "订单号重复"},
		{"业务拒绝（特定业务码）", model.ErrInsufficientBalance, 422, model.CodeInsufficientBalance, "商户余额不足"},
		{"被包装的 BizError", fmt.Errorf("ledger: %w", model.ErrInsufficientBalance), 422, model.CodeInsufficientBalance, "商户余额不足"},
		{"限速", model.TooMany("操作过于频繁"), 429, 429, "操作过于频繁"},
		{"未实现", model.ErrNotImplemented, 501, model.CodeNotImplemented, "功能尚未实现"},
		{"记录不存在", fmt.Errorf("查询订单：%w", store.ErrNotFound), 404, 404, "记录不存在"},
		{"请求体过大", &http.MaxBytesError{Limit: 10}, 413, 413, "请求体过大"},
		{"客户端断开", fmt.Errorf("query: %w", context.Canceled), 499, 499, "请求已取消"},
		{"状态码非法的 BizError 回落 422", &model.BizError{Code: 7, Msg: "自定义", HTTPStatus: 200}, 422, 7, "自定义"},
		{"业务码为 0 时用状态码", &model.BizError{Msg: "缺业务码", HTTPStatus: 409}, 409, 409, "缺业务码"},
	}
	for _, tc := range cases {
		buf.Reset()
		rec, env := do(tc.err)
		if rec.Code != tc.status || env["code"].(float64) != tc.code || env["msg"] != tc.msg {
			t.Errorf("%s：status=%d env=%v", tc.name, rec.Code, env)
		}
		if _, has := env["data"]; has {
			t.Errorf("%s：失败信封不应带 data", tc.name)
		}
		if buf.Len() != 0 {
			t.Errorf("%s：不应记录错误日志：%s", tc.name, buf.String())
		}
	}

	// 内部错误：对外只显示通用提示，细节进日志
	buf.Reset()
	internal := errors.New(`pq: password authentication failed for user "goepay" (host 10.0.0.5)`)
	rec, env := do(fmt.Errorf("加载商户失败：%w", internal))
	if rec.Code != 500 || env["code"].(float64) != 500 || env["msg"] != "系统繁忙，请稍后再试" {
		t.Fatalf("内部错误：%d %v", rec.Code, env)
	}
	logged := buf.String()
	if !strings.Contains(logged, "password authentication failed") || !strings.Contains(logged, `"request_id":"`) || !strings.Contains(logged, `"path":"/admin/api/orders"`) {
		t.Fatalf("内部错误应连同 request_id 写入日志：%s", logged)
	}
	if strings.Contains(logged, "SIGNVALUE") {
		t.Fatal("日志不得包含查询串")
	}

	// 5xx 的 BizError 也要留日志，但消息是可展示的
	buf.Reset()
	rec, env = do(model.Internal("上游通道暂不可用"))
	if rec.Code != 500 || env["msg"] != "上游通道暂不可用" || buf.Len() == 0 {
		t.Fatalf("%d %v log=%q", rec.Code, env, buf.String())
	}

	// nil 错误与 nil 请求都不 panic
	w := httptest.NewRecorder()
	Fail(w, nil, nil)
	if w.Code != 500 {
		t.Fatalf("nil 错误按内部错误处理：%d", w.Code)
	}
}

// 逐个核对：任何非 BizError 的错误文本都不会出现在响应体里。
func TestFailNeverLeaksInternalText(t *testing.T) {
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)))
	defer slog.SetDefault(old)

	secrets := []error{
		errors.New("dial tcp 10.1.2.3:5432: connection refused"),
		errors.New("ERROR: relation \"merchants\" does not exist (SQLSTATE 42P01)"),
		errors.New("secret: 解密失败（密文损坏或主密钥不匹配）"),
		fmt.Errorf("wrap: %w", context.DeadlineExceeded),
	}
	for _, err := range secrets {
		rec := httptest.NewRecorder()
		Fail(rec, httptest.NewRequest("GET", "/", nil), err)
		if rec.Code != 500 || strings.Contains(rec.Body.String(), err.Error()) {
			t.Errorf("内部错误泄露：%d %s", rec.Code, rec.Body.String())
		}
	}
}
