package gateway

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"
	"time"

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
// defaultType 是未传 sign_type 时采用的算法：V1 接口为 MD5，V2 接口为 RSA。
// 仅 RSA 的商户（key_type=1）拒绝 MD5。RSA 请求必须带 timestamp 且与服务器时间相差不超过 300 秒。
// 比较签名用常数时间（sign 包内实现）。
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
	if signType == sign.TypeRSA {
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
	if !h.allowPID(r, pid) {
		return nil, apiErr(-1, msgTooMany)
	}
	return v, nil
}

// once 给 V2 写操作加上防重放：验签通过后，以「商户 + 签名」为键在 Redis 里登记（有效期为时间戳允许偏差的两倍，
// 覆盖整个可接受的时间窗），同一个签名第二次出现时按签名错误（-3）拒绝。
// 商户重试同一请求时应重新生成 timestamp 并重新签名；业务上的幂等仍由商户单号（out_trade_no / out_refund_no 等）保证。
// Redis 故障时放行（与限速一致），并记日志。
func (h *handler) once(fn v2Func) v2Func {
	return func(r *http.Request, v *verified) (obj, error) {
		if h.a.Cache != nil {
			sum := sha256.Sum256([]byte(v.Params["sign"]))
			key := "gw:v2sign:" + strconv.FormatInt(v.PID, 10) + ":" + hex.EncodeToString(sum[:16])
			ok, err := h.a.Cache.SetNX(r.Context(), key, "1", 2*timestampSkew*time.Second)
			switch {
			case err != nil:
				h.log().WarnContext(r.Context(), "gateway: 登记请求签名失败，跳过防重放检查", "pid", v.PID, "err", err)
			case !ok:
				return nil, apiErr(-3, "签名已被使用（重复的请求），请更新 timestamp 后重新签名")
			}
		}
		return fn(r, v)
	}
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
