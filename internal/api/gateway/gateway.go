// Package gateway 是商户收单 API 与上游回调的 HTTP 适配层（兼容易支付协议）。
//
// 路由：
//
//	V1（MD5，也接受 RSA）
//	  GET|POST /submit.php                      页面跳转支付：验签 → 建单 → 302 到平台支付页
//	  POST     /mapi.php                        API 接口支付：返回 payurl / qrcode / urlscheme 之一
//	  GET|POST /api.php?act=query|settle|order|orders|refund   pid + key 明文接口（仅 RSA 的商户禁用，单独限速）
//	V2（RSA-SHA256，成功响应带平台签名；也接受带 timestamp 的 MD5 签名，资金接口除外）
//	  GET|POST /api/pay/submit                  页面跳转支付
//	  POST     /api/pay/create                  统一下单
//	  POST     /api/pay/query|refund|refundquery|close     其中 refund 默认只接受 RSA 签名
//	  POST     /api/merchant/info|orders
//	  POST     /api/transfer/submit|query|balance          默认只接受 RSA 签名（api_v2_funds_allow_md5 可放开）
//	  其余 /api/*                               {"code":-4,"msg":"No Route"}
//	上游异步通知
//	  ANY      /pay/notify/{trade_no}（结尾可带 /；验签失败按来源限速，超限 429）
//
// 本层只做：参数解析（表单与 JSON）、验签（sign 包）、限速、调用 service、按协议的形状序列化响应。
// 不写 SQL，不写业务规则。内部错误一律对外显示「系统繁忙」，细节写日志。
//
// 文件组织：gateway.go 路由与公共工具；verify.go 验签；v1.go / v2.go 两代接口；upstream.go 上游通知；
// present.go 订单等对象的输出形状；page.go 错误提示页。
package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
)

const (
	maxBody     = 1 << 20
	msgInternal = "系统繁忙，请稍后再试"
	msgTooMany  = "请求过于频繁，请稍后再试"
)

type handler struct {
	a *app.App

	inflightMu sync.Mutex
	inflight   map[string]int // 来源 → 正在处理的通道 Webhook 数，见 inflightGuard
}

// Mount 把商户 API 与上游回调路由挂到 r 上。
//
// 入口限流（见 failGuard / limitIP / allowPID）：
//   - 验签失败按来源计数：商户接口、密钥明文接口、上游通知入口都只统计「没有通过验签」的请求，
//     超限后该来源本分钟内直接拒绝（不再读库、不再验签）；真实回调与商户的合法请求不计数，不会因为量大被挡；
//   - 验签通过后按商户限速（allowPID）；
//   - 验签前按来源的总量限速（limitIP，api_limit_ip_per_minute）默认关闭，需要时可在后台打开。
//
// 来源指 IPv4 地址或 IPv6 的 /64 网段（httpx.ClientKey）。
func Mount(r chi.Router, a *app.App) {
	h := &handler{a: a}
	apiGuard := func(limited limitedFunc) []func(http.Handler) http.Handler {
		return []func(http.Handler) http.Handler{
			h.limitIP("api", sysconf.KeyAPILimitIPPerMinute, limited),
			h.failGuard("api", sysconf.KeyAPIFailLimitIPPerMinute, limited),
		}
	}

	// V1
	r.Group(func(r chi.Router) {
		r.Use(apiGuard(jsonLimited)...)
		r.HandleFunc("/mapi.php", h.v1MAPI)
	})
	r.Group(func(r chi.Router) {
		r.Use(apiGuard(h.pageLimited)...)
		r.Get("/submit.php", h.v1Submit)
		r.Post("/submit.php", h.v1Submit)
		r.Get("/api/pay/submit", h.v2Submit)
		r.Post("/api/pay/submit", h.v2Submit)
	})
	r.Group(func(r chi.Router) {
		// pid + key 明文接口：按来源统计密钥错误，降低被用来撞密钥的价值
		r.Use(h.failGuard("apikey", sysconf.KeyAPIKeyLimitIPPerMinute, jsonLimited))
		r.Get("/api.php", h.v1API)
		r.Post("/api.php", h.v1API)
	})

	// V2
	r.Group(func(r chi.Router) {
		r.Use(apiGuard(jsonLimited)...)
		// 写操作（下单、退款、关单、代付提交）：同一签名在时间窗内只执行一次，重复到达时返回首次的响应（防重放）
		r.HandleFunc("/api/pay/create", h.v2OnceOrder(h.v2Create))
		r.HandleFunc("/api/pay/query", h.v2(h.v2Query))
		r.HandleFunc("/api/pay/refund", h.v2OnceFunds(h.v2Refund)) // 资金接口：默认只接受 RSA 签名
		r.HandleFunc("/api/pay/refundquery", h.v2(h.v2RefundQuery))
		r.HandleFunc("/api/pay/close", h.v2Once(h.v2Close))
		r.HandleFunc("/api/merchant/info", h.v2(h.v2MerchantInfo))
		r.HandleFunc("/api/merchant/orders", h.v2(h.v2MerchantOrders))
		r.HandleFunc("/api/transfer/submit", h.v2OnceFunds(h.v2TransferSubmit))
		r.HandleFunc("/api/transfer/query", h.v2Funds(h.v2TransferQuery))
		r.HandleFunc("/api/transfer/balance", h.v2Funds(h.v2TransferBalance))
	})
	noRoute := func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, obj{{"code", -4}, {"msg", "No Route"}})
	}
	r.HandleFunc("/api", noRoute)
	r.HandleFunc("/api/*", noRoute)

	// 上游异步通知：真实性由插件验签保证。只对验签失败（含订单不存在）的请求按来源计数（默认每分钟 120 次），
	// 防止伪造请求放大成数据库读与上游验签调用；真实回调不计数。新增的通知入口请挂在这个分组里，
	// 并在验签通过后调用 channel.MarkVerified。
	r.Group(func(r chi.Router) {
		r.Use(h.failGuard("notify", sysconf.KeyNotifyLimitIPPerMinute, notifyLimited))
		r.HandleFunc("/pay/notify/{trade_no}", h.upstreamNotify)
		r.HandleFunc("/pay/notify/{trade_no}/", h.upstreamNotify)
		// 按通道登记的 Webhook（Stripe / PayPal 等）：PayPal 的每次验签都要请求上游，另限在途的未验签请求数
		r.With(h.inflightGuard(notifyLimited)).HandleFunc("/pay/notify/ch/{channel_id}", h.channelNotify)
		r.With(h.inflightGuard(notifyLimited)).HandleFunc("/pay/notify/ch/{channel_id}/", h.channelNotify)
		r.HandleFunc("/applyment/notify/{id}", h.applymentNotify) // 进件回调（见 applyment.go）
	})
}

func (h *handler) log() *slog.Logger { return h.a.Logger }

// ---------------------------------------------------------------- 有序 JSON

// kv / obj 是保持字段顺序的 JSON 对象（响应字段顺序与易支付一致，便于人工比对）。
type kv struct {
	K string
	V any
}

type obj []kv

func (o obj) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := json.Marshal(f.K)
		b.Write(k)
		b.WriteByte(':')
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(f.V); err != nil {
			return nil, err
		}
		b.Truncate(b.Len() - 1) // Encode 末尾的换行
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// signMap 取出参与签名的字段：标量转成字符串，数组 / 对象 / null 不参与（与协议的签名规则一致）。
func (o obj) signMap() map[string]string {
	m := make(map[string]string, len(o)+3)
	for _, f := range o {
		switch v := f.V.(type) {
		case string:
			m[f.K] = v
		case int:
			m[f.K] = strconv.Itoa(v)
		case int64:
			m[f.K] = strconv.FormatInt(v, 10)
		case int16:
			m[f.K] = strconv.Itoa(int(v))
		}
	}
	return m
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		slog.Error("gateway: 响应序列化失败", "err", err)
		status, b = http.StatusOK, *bytes.NewBufferString(`{"code":-1,"msg":"` + msgInternal + `"}`)
	}
	hd := w.Header()
	hd.Set("Content-Type", "application/json; charset=utf-8")
	hd.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

// fail 输出协议形状的错误：{"code":<负数>,"msg":"..."}，HTTP 状态码固定 200（与易支付一致）。
func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, http.StatusOK, obj{{"code", code}, {"msg", msg}})
}

// errInfo 把 service 返回的错误映射为协议的 code / msg：
// 业务错误取其消息（上游通道错误为 -2，其余 -1）；内部错误只写日志，对外是通用提示。
func (h *handler) errInfo(r *http.Request, err error) (int, string) {
	if be, ok := model.AsBizError(err); ok {
		if be.Code == model.CodeUpstream {
			return -2, be.Msg
		}
		if be.HTTPStatus >= 500 && be.Code != model.CodeNotImplemented {
			h.log().ErrorContext(r.Context(), "gateway: 接口内部错误", "path", r.URL.Path, "err", err)
		}
		return -1, be.Msg
	}
	h.log().ErrorContext(r.Context(), "gateway: 接口内部错误", "path", r.URL.Path,
		"request_id", httpx.GetRequestID(r.Context()), "err", err)
	return -1, msgInternal
}

func (h *handler) failErr(w http.ResponseWriter, r *http.Request, err error) {
	code, msg := h.errInfo(r, err)
	fail(w, code, msg)
}

// ---------------------------------------------------------------- 参数解析

// readParams 读取请求参数。
//
// 与易支付一致：POST 带了请求体参数时只取请求体（表单或 JSON），否则取查询串——两者不合并，
// 因为签名覆盖的是「一次请求里的那一组参数」。mergeQuery 为 true 时把查询串里请求体没有的参数补进来
// （/api.php 的 act 常写在地址上）。数组型参数不参与（与签名规则一致）。
func readParams(w http.ResponseWriter, r *http.Request, mergeQuery bool) (map[string]string, error) {
	query := sign.FromValues(r.URL.Query())
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Body == nil {
		return query, nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, model.BadRequest("请求体过大或读取失败")
	}
	body := map[string]string{}
	ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	trimmed := bytes.TrimSpace(raw)
	switch {
	case len(trimmed) == 0:
	case ct == "application/json" || (ct != "application/x-www-form-urlencoded" && ct != "multipart/form-data" && trimmed[0] == '{'):
		if body, err = parseJSONParams(trimmed); err != nil {
			return nil, err
		}
	case ct == "multipart/form-data":
		r.Body = io.NopCloser(bytes.NewReader(raw))
		if err := r.ParseMultipartForm(maxBody); err != nil {
			return nil, model.BadRequest("请求参数格式不正确")
		}
		if r.MultipartForm != nil {
			body = sign.FromValues(url.Values(r.MultipartForm.Value))
		}
	default:
		vals, err := url.ParseQuery(string(raw))
		if err != nil {
			return nil, model.BadRequest("请求参数格式不正确")
		}
		body = sign.FromValues(vals)
	}
	if len(body) == 0 {
		return query, nil
	}
	if mergeQuery {
		for k, v := range query {
			if _, ok := body[k]; !ok {
				body[k] = v
			}
		}
	}
	return body, nil
}

// parseJSONParams 把 JSON 对象拍平成参数表：字符串原样，数字保留原文，布尔转 1/0；嵌套的数组 / 对象与 null 忽略。
func parseJSONParams(raw []byte) (map[string]string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, model.BadRequest("请求体不是合法的 JSON 对象")
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		switch t := v.(type) {
		case string:
			out[k] = t
		case json.Number:
			out[k] = t.String()
		case bool:
			if t {
				out[k] = "1"
			} else {
				out[k] = "0"
			}
		}
	}
	return out, nil
}

func trim(p map[string]string, k string) string { return strings.TrimSpace(p[k]) }

// ---------------------------------------------------------------- 限速

type limitedFunc func(w http.ResponseWriter, r *http.Request)

func jsonLimited(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusTooManyRequests, obj{{"code", -1}, {"msg", msgTooMany}})
}

// notifyLimited 是上游通知入口超限时的应答：纯文本 fail + 429，上游会按自己的策略重发。
func notifyLimited(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusTooManyRequests)
	_, _ = w.Write([]byte("fail"))
}

// limitIP 按来源（IPv4 地址 / IPv6 的 /64）限速；上限取自系统设置（可在后台调整，0 = 不限）。Redis 故障时放行。
func (h *handler) limitIP(name, confKey string, limited limitedFunc) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !h.allow(r, "gw:"+name+":ip:"+httpx.ClientKey(r), confKey) {
				w.Header().Set("Retry-After", "60")
				limited(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// failGuard 只对没有通过验签的请求按来源计数（每分钟上限取自系统设置 confKey，0 = 不限）：
// 进入时该来源本分钟的失败数已达上限则直接拒绝（不再读库、不再验签）；处理结束后如果本次没有任何一层
// 调用 channel.MarkVerified，计数加一。上游的真实回调与商户的合法请求不计数。Redis 故障时放行。
func (h *handler) failGuard(name, confKey string, limited limitedFunc) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h.a.Cache == nil || h.a.Conf == nil {
				next.ServeHTTP(w, r)
				return
			}
			limit := h.a.Conf.GetInt(r.Context(), confKey)
			if limit <= 0 {
				next.ServeHTTP(w, r)
				return
			}
			key := "gw:" + name + ":fail:" + httpx.ClientKey(r)
			if n, err := h.a.Cache.Count(r.Context(), key); err == nil && n >= limit {
				retry := 60
				if ttl, err := h.a.Cache.TTL(r.Context(), key); err == nil && ttl > 0 {
					retry = max(1, int(ttl.Round(time.Second)/time.Second))
				}
				w.Header().Set("Retry-After", strconv.Itoa(retry))
				limited(w, r)
				return
			}
			ctx, mark := channel.WithVerifyMark(r.Context())
			next.ServeHTTP(w, r.WithContext(ctx))
			if !mark.Verified() {
				if _, err := h.a.Cache.Incr(context.WithoutCancel(ctx), key, 1, time.Minute); err != nil {
					h.log().WarnContext(ctx, "gateway: 登记验签失败次数出错", "err", err)
				}
			}
		})
	}
}

// maxInflightPerSource 是同一来源同时在处理的通道 Webhook 数上限。failGuard 在处理结束后才计数，
// 挡不住一瞬间并发涌入的伪造请求；这里限住并发，超出的返回 429，真实的上游会稍后重发。
const maxInflightPerSource = 20

func (h *handler) inflightGuard(limited limitedFunc) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := httpx.ClientKey(r)
			h.inflightMu.Lock()
			if h.inflight == nil {
				h.inflight = map[string]int{}
			}
			if h.inflight[key] >= maxInflightPerSource {
				h.inflightMu.Unlock()
				w.Header().Set("Retry-After", "5")
				limited(w, r)
				return
			}
			h.inflight[key]++
			h.inflightMu.Unlock()
			defer func() {
				h.inflightMu.Lock()
				defer h.inflightMu.Unlock()
				if h.inflight[key]--; h.inflight[key] <= 0 {
					delete(h.inflight, key)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// allowPID 按商户限速。只在验签（或密钥校验）通过之后调用：否则任何人都能用伪造请求耗尽某个商户的额度。
//
// browser 表示这是页面跳转支付的请求：地址经过买家的浏览器，V1 的签名又不会过期，买家可以反复重放。
// 这类请求按「商户 + 来源」单独计数，重放只会耗尽重放者自己的额度，不影响商户服务器调用接口。
func (h *handler) allowPID(r *http.Request, pid int64, browser bool) bool {
	if browser {
		return h.allow(r, "gw:page:"+strconv.FormatInt(pid, 10)+":"+httpx.ClientKey(r), sysconf.KeyAPILimitPIDPerMinute)
	}
	return h.allow(r, "gw:pid:"+strconv.FormatInt(pid, 10), sysconf.KeyAPILimitPIDPerMinute)
}

func (h *handler) allow(r *http.Request, key, confKey string) bool {
	if h.a.Cache == nil || h.a.Conf == nil {
		return true
	}
	limit := int(h.a.Conf.GetInt(r.Context(), confKey))
	if limit <= 0 {
		return true
	}
	res, err := h.a.Cache.AllowFixed(r.Context(), key, limit, time.Minute)
	if err != nil {
		return true
	}
	return res.Allowed
}

// ---------------------------------------------------------------- 设备

// deviceFromUA 根据浏览器 UA 判断买家设备。
func deviceFromUA(ua string) string {
	l := strings.ToLower(ua)
	switch {
	case strings.Contains(l, "micromessenger"):
		return string(channel.DeviceWechat)
	case strings.Contains(l, "alipayclient"):
		return string(channel.DeviceAlipay)
	case strings.Contains(l, "qq/"):
		return string(channel.DeviceQQ)
	case strings.Contains(l, "mobile"), strings.Contains(l, "android"), strings.Contains(l, "iphone"),
		strings.Contains(l, "ipad"), strings.Contains(l, "harmonyos"):
		return string(channel.DeviceMobile)
	}
	return string(channel.DevicePC)
}

// normalizeDevice 规整商户传入的 device 参数；未知值按电脑处理，抖音等未单独适配的 App 按手机浏览器处理。
func normalizeDevice(d string) string {
	switch d = strings.ToLower(strings.TrimSpace(d)); d {
	case "pc", "mobile", "qq", "wechat", "alipay":
		return d
	case "douyin":
		return "mobile"
	}
	return "pc"
}
