package logctx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/logctx"
)

func newLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(logctx.NewHandler(slog.NewJSONHandler(buf, nil)))
}

func decode(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("%v: %s", err, buf)
	}
	buf.Reset()
	return m
}

func TestHandlerAddsContextFields(t *testing.T) {
	var buf bytes.Buffer
	log := newLogger(&buf).With("svc", "trade")
	ctx := logctx.WithMerchantID(logctx.WithTradeNo(logctx.WithRequestID(context.Background(), "rid-1"), "T1"), 1001)

	log.WarnContext(ctx, "x", "k", "v")
	m := decode(t, &buf)
	if m["request_id"] != "rid-1" || m["trade_no"] != "T1" || m["merchant_id"] != float64(1001) || m["svc"] != "trade" || m["k"] != "v" {
		t.Fatalf("缺少关联字段：%v", m)
	}
	// 调用方显式给了同名字段：不重复追加
	log.InfoContext(ctx, "y", "trade_no", "T2")
	if m := decode(t, &buf); m["trade_no"] != "T2" {
		t.Fatalf("显式字段应保留：%v", m)
	}
	// 没有关联字段时原样输出
	log.Info("z")
	if m := decode(t, &buf); m["request_id"] != nil {
		t.Fatalf("不应凭空出现 request_id：%v", m)
	}
}

// 修复前 service 层日志拿不到请求号：httpx.RequestID 只放在 httpx 私有的 ctx key 里。
func TestRequestIDMiddlewareFeedsLogs(t *testing.T) {
	var buf bytes.Buffer
	log := newLogger(&buf)
	h := httpx.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.ErrorContext(r.Context(), "service failed")
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set(httpx.HeaderRequestID, "abc-123")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if m := decode(t, &buf); m["request_id"] != "abc-123" {
		t.Fatalf("service 层日志应带 request_id：%v", m)
	}
}
