package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/sign"
)

// apiError 是验签 / 参数阶段的协议错误（code 为协议里的负数码）。
type apiError struct {
	Code int
	Msg  string
}

func (e *apiError) Error() string { return e.Msg }

func apiErr(code int, msg string) *apiError { return &apiError{Code: code, Msg: msg} }

// verified 是通过验签的请求上下文。
type verified struct {
	Params      map[string]string
	Cred        *trade.MerchantCred
	PID         int64
	SignVersion int16 // 订单回调用哪种签名：请求用 RSA 验签 → V2（平台 RSA 私钥），用 MD5 → V1（商户密钥）
}

// 时间戳允许的最大偏差（秒）。
const timestampSkew = 300

// verify 校验商户请求的签名（docs/architecture.md 4.1 第 1 步）。
//
// 检查顺序与错误码兼容易支付：
//
//	没有任何参数              -4 未传入任何参数
//	缺 pid / 商户不存在 / 封禁  -1
//	签名相关                  -3
//
// defaultType 是未传 sign_type 时采用的算法：V1 接口为 MD5，V2 接口为 RSA（因此 defaultType 也用来区分两代接口）。
// 仅 RSA 的商户（key_type=1）拒绝 MD5。
// timestamp：RSA 请求、以及 V2 接口的全部请求（不论签名类型）必须带 timestamp，且与服务器时间相差不超过 300 秒——
// V2 写接口的防重放依赖这个时间窗（见 once）。V1 接口用 MD5 时保持易支付的行为，不要求 timestamp。
// 比较签名用常数时间（sign 包内实现）。验签通过后标记 channel.MarkVerified（入口只对验签失败的请求按来源限流）。
func (h *handler) verify(r *http.Request, p map[string]string, defaultType string) (*verified, *apiError) {
	if len(p) == 0 {
		return nil, apiErr(-4, "未传入任何参数")
	}
	pidStr := trim(p, "pid")
	if pidStr == "" {
		return nil, apiErr(-1, "商户ID不能为空")
	}
	pid, err := strconv.ParseInt(pidStr, 10, 64)
	if err != nil || pid <= 0 {
		return nil, apiErr(-1, "商户不存在！")
	}
	cred, err := h.a.Trade.MerchantCred(r.Context(), pid)
	if err != nil {
		if be, ok := model.AsBizError(err); ok && be.HTTPStatus == http.StatusNotFound {
			return nil, apiErr(-1, "商户不存在！")
		}
		h.log().ErrorContext(r.Context(), "gateway: 读取商户失败", "pid", pid, "err", err)
		return nil, apiErr(-1, msgInternal)
	}
	m := cred.Merchant
	if m.Status == model.MerchantBanned {
		return nil, apiErr(-1, "商户已被封禁")
	}

	signType := strings.ToUpper(trim(p, "sign_type"))
	if signType == "" {
		signType = defaultType
	}
	if signType != sign.TypeMD5 && signType != sign.TypeRSA {
		return nil, apiErr(-3, "不支持的签名类型(sign_type)")
	}
	if m.KeyType == model.KeyTypeRSAOnly && signType != sign.TypeRSA {
		return nil, apiErr(-3, "该商户只能使用RSA签名类型")
	}
	sig := p["sign"]

	v := &verified{Params: p, Cred: cred, PID: pid}
	if signType == sign.TypeRSA || defaultType == sign.TypeRSA {
		ts := trim(p, "timestamp")
		if ts == "" {
			return nil, apiErr(-3, "时间戳(timestamp)字段不能为空")
		}
		sec, err := strconv.ParseInt(ts, 10, 64)
		if err != nil {
			return nil, apiErr(-3, "时间戳字段不正确，请检查服务器时间")
		}
		if d := h.a.Now().Unix() - sec; d > timestampSkew || d < -timestampSkew {
			return nil, apiErr(-3, "时间戳字段不正确，请检查服务器时间")
		}
	}
	if signType == sign.TypeRSA {
		if sig == "" {
			return nil, apiErr(-3, "缺少签名参数")
		}
		if cred.PublicKey == nil {
			return nil, apiErr(-3, "签名校验失败，商户公钥错误")
		}
		if !sign.VerifyRSA(p, cred.PublicKey, sig) {
			return nil, apiErr(-3, "RSA签名校验失败")
		}
		v.SignVersion = model.SignV2
	} else {
		if sig == "" {
			return nil, apiErr(-3, "缺少签名参数")
		}
		if cred.APIKey == "" || !sign.VerifyMD5(p, cred.APIKey, strings.ToLower(sig)) {
			return nil, apiErr(-3, "MD5签名校验失败")
		}
		v.SignVersion = model.SignV1
	}
	channel.MarkVerified(r.Context())
	if !h.allowPID(r, pid) {
		return nil, apiErr(-1, msgTooMany)
	}
	return v, nil
}

// onceTTL 是 V2 写操作「签名 → 首次响应」缓存的有效期：覆盖整个可接受的时间戳窗口（前后各 timestampSkew 秒），
// 再留一分钟余量。过了这个时间，同一签名会因为 timestamp 超出范围被拒绝。
const onceTTL = (2*timestampSkew + 60) * time.Second

// onceEntry 是缓存的首次响应。Pending 表示首次请求还在处理中。
type onceEntry struct {
	Pending bool   `json:"pending,omitempty"`
	Path    string `json:"path"`
	Status  int    `json:"status,omitempty"`
	Body    string `json:"body,omitempty"`
}

func onceKey(v *verified) string {
	sum := sha256.Sum256([]byte(v.Params["sign"]))
	return "gw:v2once:" + strconv.FormatInt(v.PID, 10) + ":" + hex.EncodeToString(sum[:16])
}

// onceBegin 是 V2 写操作（下单、退款、关单、代付提交）的防重放：以「商户 + 签名」为键在 Redis 里登记。
//
//   - 首次出现：登记为「处理中」，返回一个缓冲响应的 writer，处理完由 onceFinish 把响应存起来再写给客户端；
//   - 同一签名再次出现（商户 SDK 原样重试、网络重放）：不再执行业务，原样返回首次的响应（含当时的平台签名），
//     首次还在处理中时提示稍后重试；签名被拿到别的写接口上使用时按签名错误（-3）拒绝。
//
// 业务上的幂等仍由商户单号（out_trade_no / out_refund_no / out_biz_no）保证。Redis 故障时放行（与限速一致），并记日志。
// 返回 done=true 表示响应已经写出，调用方直接返回。
func (h *handler) onceBegin(w http.ResponseWriter, r *http.Request, v *verified) (bw *bufferedWriter, done bool) {
	if h.a.Cache == nil {
		return nil, false
	}
	ctx := r.Context()
	key := onceKey(v)
	pending, _ := json.Marshal(onceEntry{Pending: true, Path: r.URL.Path})
	ok, err := h.a.Cache.SetNX(ctx, key, string(pending), onceTTL)
	if err != nil {
		h.log().WarnContext(ctx, "gateway: 登记请求签名失败，跳过防重放检查", "pid", v.PID, "err", err)
		return nil, false
	}
	if ok {
		return newBufferedWriter(), false
	}
	raw, found, err := h.a.Cache.Get(ctx, key)
	var e onceEntry
	if err != nil || !found || json.Unmarshal([]byte(raw), &e) != nil {
		// 首次请求的记录刚好过期或读取失败：保守处理为「处理中」，让商户稍后重试
		fail(w, -1, "请求正在处理中，请稍后重试")
		return nil, true
	}
	switch {
	case e.Path != r.URL.Path:
		fail(w, -3, "签名已被使用（重复的请求），请更新 timestamp 后重新签名")
	case e.Pending:
		fail(w, -1, "请求正在处理中，请稍后重试")
	default:
		hd := w.Header()
		hd.Set("Content-Type", "application/json; charset=utf-8")
		hd.Set("Cache-Control", "no-store")
		hd.Set("X-GoePay-Replayed", "1")
		w.WriteHeader(e.Status)
		_, _ = w.Write([]byte(e.Body))
	}
	return nil, true
}

// onceFinish 保存首次响应并写给客户端。transient=true（内部错误，业务未必执行）时不保存而是删除登记，
// 让商户原样重试时重新执行（由商户单号保证幂等）。
func (h *handler) onceFinish(w http.ResponseWriter, r *http.Request, v *verified, bw *bufferedWriter, transient bool) {
	ctx := context.WithoutCancel(r.Context())
	key := onceKey(v)
	if transient {
		if err := h.a.Cache.Del(ctx, key); err != nil {
			h.log().WarnContext(ctx, "gateway: 清除请求签名登记失败", "pid", v.PID, "err", err)
		}
	} else {
		raw, _ := json.Marshal(onceEntry{Path: r.URL.Path, Status: bw.status, Body: bw.buf.String()})
		if err := h.a.Cache.Set(ctx, key, string(raw), onceTTL); err != nil {
			h.log().WarnContext(ctx, "gateway: 保存首次响应失败", "pid", v.PID, "err", err)
		}
	}
	bw.flushTo(w)
}

// bufferedWriter 先把响应缓存在内存里（V2 写接口的响应都很小）。
type bufferedWriter struct {
	hdr    http.Header
	status int
	buf    bytes.Buffer
}

func newBufferedWriter() *bufferedWriter {
	return &bufferedWriter{hdr: http.Header{}, status: http.StatusOK}
}

func (b *bufferedWriter) Header() http.Header         { return b.hdr }
func (b *bufferedWriter) WriteHeader(status int)      { b.status = status }
func (b *bufferedWriter) Write(p []byte) (int, error) { return b.buf.Write(p) }

func (b *bufferedWriter) flushTo(w http.ResponseWriter) {
	for k, vs := range b.hdr {
		w.Header()[k] = vs
	}
	w.WriteHeader(b.status)
	_, _ = w.Write(b.buf.Bytes())
}

// checkKey 校验 /api.php 的 pid + key 明文凭据（常数时间比较）。仅 RSA 的商户禁用这组接口。
func (h *handler) checkKey(r *http.Request, p map[string]string) (*trade.MerchantCred, *apiError) {
	pid, err := strconv.ParseInt(trim(p, "pid"), 10, 64)
	if err != nil || pid <= 0 {
		return nil, apiErr(-3, "商户ID不存在")
	}
	cred, err := h.a.Trade.MerchantCred(r.Context(), pid)
	if err != nil {
		if be, ok := model.AsBizError(err); ok && be.HTTPStatus == http.StatusNotFound {
			return nil, apiErr(-3, "商户ID不存在")
		}
		h.log().ErrorContext(r.Context(), "gateway: 读取商户失败", "pid", pid, "err", err)
		return nil, apiErr(-1, msgInternal)
	}
	key := p["key"]
	// 无论商户是否允许使用密钥接口，都先做一次常数时间比较，避免从响应差异或耗时推断密钥
	okKey := cred.APIKey != "" && subtle.ConstantTimeCompare([]byte(key), []byte(cred.APIKey)) == 1
	if !okKey {
		return nil, apiErr(-3, "商户密钥错误")
	}
	channel.MarkVerified(r.Context())
	if cred.Merchant.KeyType == model.KeyTypeRSAOnly {
		return nil, apiErr(-3, "该商户已设置为仅RSA签名，不能使用密钥接口")
	}
	if cred.Merchant.Status == model.MerchantBanned {
		return nil, apiErr(-1, "商户已被封禁")
	}
	if !h.allowPID(r, pid) {
		return nil, apiErr(-1, msgTooMany)
	}
	return cred, nil
}
