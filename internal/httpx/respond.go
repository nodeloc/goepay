package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// 对外的通用提示。内部错误一律用 msgInternal，细节只写日志。
const (
	msgInternal = "系统繁忙，请稍后再试"
	msgTooLarge = "请求体过大"
	msgNotFound = "记录不存在"
)

// StatusClientClosed 是客户端主动断开时使用的状态码（沿用 nginx 的 499，仅用于日志区分）。
const StatusClientClosed = 499

// Envelope 是控制台 API 的统一响应信封：成功 {"code":0,"msg":"ok","data":...}，失败 {"code":<非0>,"msg":"..."}。
type Envelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data,omitempty"`
}

// okEnvelope 的 data 不带 omitempty：成功响应始终有 data 字段（无数据时为 null）。
type okEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data"`
}

// PageData 是列表接口 data 的形状。
type PageData struct {
	Items    any   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

// JSON 以指定状态码输出任意 JSON。
func JSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json; charset=utf-8")
	if h.Get("Cache-Control") == "" {
		h.Set("Cache-Control", "no-store")
	}
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("httpx: 响应序列化失败", "err", err)
	}
}

// OK 输出成功信封 {"code":0,"msg":"ok","data":...}；data 为 nil 时输出 "data":null。
func OK(w http.ResponseWriter, data any) {
	JSON(w, http.StatusOK, okEnvelope{Code: 0, Msg: "ok", Data: data})
}

// Paged 输出列表信封：data 为 {"items":[...],"total":n,"page":1,"page_size":20}；items 为 nil 时输出 []。
func Paged(w http.ResponseWriter, items any, total int64, p store.Page) {
	p = p.Normalize()
	if items == nil {
		items = []any{}
	} else if rv := reflect.ValueOf(items); rv.Kind() == reflect.Slice && rv.IsNil() {
		items = []any{}
	}
	OK(w, PageData{Items: items, Total: total, Page: p.Page, PageSize: p.Size})
}

func writeEnvelope(w http.ResponseWriter, status, code int, msg string) {
	JSON(w, status, Envelope{Code: code, Msg: msg})
}

// Fail 把错误映射为状态码与失败信封：
//
//   - *model.BizError：使用其 HTTPStatus / Code / Msg；
//   - store.ErrNotFound：404「记录不存在」；
//   - *http.MaxBytesError：413；
//   - context.Canceled（客户端断开）：499，不记错误日志；
//   - 其它：500「系统繁忙，请稍后再试」，原始错误连同 request_id 写入日志，绝不返回给客户端。
func Fail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		ctx    = context.Background()
		method string
		path   string
	)
	if r != nil {
		ctx, method, path = r.Context(), r.Method, r.URL.Path
	}
	if err == nil {
		err = errors.New("httpx: Fail 收到 nil 错误")
	}

	var be *model.BizError
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &be):
		status := be.HTTPStatus
		if status < 400 || status > 599 {
			status = http.StatusUnprocessableEntity
		}
		code := be.Code
		if code == 0 {
			code = status
		}
		if status >= 500 && status != http.StatusNotImplemented {
			slog.LogAttrs(ctx, slog.LevelError, "http error",
				slog.String("err", err.Error()), slog.String("method", method), slog.String("path", path),
				slog.String("request_id", GetRequestID(ctx)))
		}
		writeEnvelope(w, status, code, be.Msg)
	case errors.Is(err, store.ErrNotFound):
		writeEnvelope(w, http.StatusNotFound, http.StatusNotFound, msgNotFound)
	case errors.As(err, &tooLarge):
		writeEnvelope(w, http.StatusRequestEntityTooLarge, http.StatusRequestEntityTooLarge, msgTooLarge)
	case errors.Is(err, context.Canceled):
		writeEnvelope(w, StatusClientClosed, StatusClientClosed, "请求已取消")
	default:
		slog.LogAttrs(ctx, slog.LevelError, "http error",
			slog.String("err", err.Error()), slog.String("method", method), slog.String("path", path),
			slog.String("request_id", GetRequestID(ctx)))
		writeEnvelope(w, http.StatusInternalServerError, http.StatusInternalServerError, msgInternal)
	}
}
