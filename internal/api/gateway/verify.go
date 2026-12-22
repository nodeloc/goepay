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
	"github.com/nodeloc/goepay/internal/service/sysconf"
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

	once string // 防重放登记用的 Redis 键（见 onceKey），首次使用时计算并固定下来
}

// 时间戳允许的最大偏差（秒）。
const timestampSkew = 300

// verifyOpt 是各接口的验签要求。
type verifyOpt struct {
	DefaultType string // 没有传 sign_type 时的签名类型
	ForceRSA    bool   // 只接受 RSA（资金接口）
	Order       bool   // 下单接口：允许出现 notify_url / return_url
	Browser     bool   // 请求来自买家浏览器（页面跳转支付），限速单独计数
}

// verify 校验商户请求的签名（docs/architecture.md 4.1 第 1 步）。
//
// 检查顺序与错误码兼容易支付：
//
//	没有任何参数              -4 未传入任何参数
//	缺 pid / 商户不存在 / 封禁  -1
//	签名相关                  -3
//
// defaultType 是未传 sign_type 时采用的算法：V1 接口为 MD5，V2 接口为 RSA（因此 defaultType 也用来区分两代接口）。
// 仅 RSA 的商户（key_type=1）拒绝 MD5。forceRSA 为 true 的接口（V2 的退款与代付，见 fundsForceRSA）只接受 RSA 签名。
// timestamp：RSA 请求、以及 V2 接口的全部请求（不论签名类型）必须带 timestamp，且与服务器时间相差不超过 300 秒——
// V2 写接口的防重放依赖这个时间窗（见 once）。V1 接口用 MD5 时保持易支付的行为，不要求 timestamp。
// 比较签名用常数时间（sign 包内实现）。验签通过后标记 channel.MarkVerified（入口只对验签失败的请求按来源限流）。
//
// 「商户已被封禁」在验签通过之后才返回：封禁与否不是公开信息，验签之前就返回会让任何人凭商户号探测出哪些商户被封禁。
// 被封禁的商户与正常商户走完全相同的验签步骤（同样的查库、同样的签名计算），签名不对时得到的是同样的签名错误，
// 响应内容与耗时都不区分两者。（「商户不存在」沿用易支付的行为，仍在验签前返回。）
//
// 签名只覆盖参数、不覆盖接口路径，待签名串又不转义，所以验签通过后还要排除两种「签名有效但不是商户本意」的请求：
// 重新切分的参数（resplitRisk），以及拿下单请求的签名来调用别的接口（foreignOrderParams）。
func (h *handler) verify(r *http.Request, p map[string]string, opt verifyOpt) (*verified, *apiError) {
	defaultType := opt.DefaultType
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

	signType := strings.ToUpper(trim(p, "sign_type"))
	if signType == "" {
		signType = defaultType
	}
	if signType != sign.TypeMD5 && signType != sign.TypeRSA {
		return nil, apiErr(-3, "不支持的签名类型(sign_type)")
	}
	if opt.ForceRSA && signType != sign.TypeRSA {
		// 与商户无关的接口级规则（文案同易支付的 forceRsa 分支），在验签前返回不泄露任何商户信息
		return nil, apiErr(-3, "该接口只能使用RSA签名类型")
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
	if m.Status == model.MerchantBanned {
		return nil, apiErr(-1, "商户已被封禁")
	}
	if msg := resplitRisk(p); msg != "" {
		return nil, apiErr(-1, msg)
	}
	if !opt.Order && foreignOrderParams(p) {
		return nil, apiErr(-1, "该接口不接受下单参数(notify_url / return_url)")
	}
	// 下单参数里没有 clientip 的，是页面跳转支付的签名（接口下单必传 clientip）：不论打到哪个入口都按浏览器请求计数
	if !h.allowPID(r, pid, opt.Browser || opt.Order && trim(p, "clientip") == "") {
		return nil, apiErr(-1, msgTooMany)
	}
	return v, nil
}

// fundsForceRSA 判断 V2 的资金接口（退款 /api/pay/refund、代付 /api/transfer/*）此刻是否只接受 RSA 签名。
//
// 易支付的 V2 接口同时接受 MD5 与 RSA（sign_type 缺省即 MD5）。但 MD5 密钥是一个对称密钥：它同时用于 V1 下单、
// 回调验签、/api.php 的明文鉴权，商户常把它配置在多处（建站程序、插件、发卡系统），泄露面远大于只留在商户
// 服务器上的 RSA 私钥——拿到这一个密钥就能把商户余额代付出去，或发起退款。因此默认要求这些接口使用 RSA；
// 确有只会 MD5 的存量对接时，超级管理员可以打开「V2 退款 / 代付接口允许 MD5 签名」（api_v2_funds_allow_md5）恢复易支付的行为。
func (h *handler) fundsForceRSA(ctx context.Context) bool {
	return !h.a.Conf.GetBool(ctx, sysconf.KeyAPIV2FundsAllowMD5)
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

// onceKey 返回这次请求在防重放登记里的键：商户号 + 待签名串（即签名覆盖的全部内容）的散列。
//
// 不能用请求里的 sign 原文做键：同一份签名有很多种等价写法——MD5 签名大小写都接受（2^n 种），RSA 签名的 base64
// 可以带首尾空白、中间换行、把 + 写成空格——每换一种写法就是一个新键，截获的请求在时间窗内可以被反复重放。
// 待签名串是规范化之后的内容：参数按名排序、去掉 sign / sign_type / 空值，任何能通过验签的写法得到的都是同一个串
// （不在签名范围内的参数不存在：非空参数全部参与签名）。MD5 与 RSA-PKCS#1 v1.5 都是确定性签名，
// 所以对正常的商户请求来说，「内容相同」与此前的「签名相同」是同一件事，行为没有变化。
//
// 键在首次使用时算好并记在 v 上：处理函数可能改写 v.Params（如付款码支付补上 type），不能在收尾时重新计算。
func onceKey(v *verified) string {
	if v.once == "" {
		sum := sha256.Sum256([]byte(sign.Content(v.Params)))
		v.once = "gw:v2once:" + strconv.FormatInt(v.PID, 10) + ":" + hex.EncodeToString(sum[:16])
	}
	return v.once
}

// onceBegin 是 V2 写操作（下单、退款、关单、代付提交）的防重放：以「商户 + 签名覆盖的内容」为键在 Redis 里登记。
//
//   - 首次出现：登记为「处理中」，返回一个缓冲响应的 writer，处理完由 onceFinish 把响应存起来再写给客户端；
//   - 同一份已签名的内容再次出现（商户 SDK 原样重试、网络重放，签名换一种等价写法也一样）：不再执行业务，原样返回首次的响应（含当时的平台签名），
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
	if !h.allowPID(r, pid, false) {
		return nil, apiErr(-1, msgTooMany)
	}
	return cred, nil
}
