package wxpayn

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/channel/chutil"
)

const (
	// certTTL 是平台证书公钥在进程内的缓存时长。平台证书有效期以年计、更换前会提前下发新证书，
	// 一小时的缓存足够及时，又不必每次验签都下载。
	certTTL = time.Hour
	// certRetryGap 限制「缓存里没有某个序列号」时重新下载的频率：伪造的回调可以携带任意序列号，
	// 不能让它们各自触发一次对上游的请求。
	//
	// 下载失败之后同样要等这么久才再试：否则证书下载不下来时，每个回调都会各自触发一次请求，
	// 并在等待期间把同一商户号的其它回调一起堵住。
	certRetryGap = time.Minute
)

// certStore 缓存各商户号的微信支付平台证书公钥。
//
// 这是插件里唯一的进程内缓存，缓存的是**上游的平台公钥**：它由微信下发、用于验证微信的签名，
// 泄露不会造成任何损失，与「插件不得缓存商户密钥」的约定不冲突。APIv3 密钥与商户私钥从不进入缓存。
// 缓存按「接口地址 + 商户号」隔离，进程重启后重新下载。
type certStore struct {
	mu    sync.Mutex
	items map[string]*certEntry
}

type certEntry struct {
	mu        sync.Mutex // 串行化同一商户号的下载，避免并发回调重复请求
	keys      map[string]*rsa.PublicKey
	newest    string // 最新生效证书的序列号，用于加密敏感字段
	fetchedAt time.Time

	// 最近一次下载失败的时间、原因与当时所用凭证的指纹（改了密钥之后不必等待，立即重试）
	failedAt  time.Time
	failedErr error
	failedBy  [sha256.Size]byte
}

// credFingerprint 是下载证书所用凭证的指纹，只用来判断凭证是否变过。
func (c *config) credFingerprint() [sha256.Size]byte {
	h := sha256.New()
	for _, s := range []string{string(c.apiKey), c.serialNo, c.privText} {
		h.Write([]byte(s))
		h.Write([]byte{0})
	}
	var out [sha256.Size]byte
	copy(out[:], h.Sum(nil))
	return out
}

func newCertStore() *certStore { return &certStore{items: map[string]*certEntry{}} }

func (s *certStore) entry(c *config) *certEntry {
	key := c.apiBase + "\x00" + c.mchID
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.items[key]
	if !ok {
		e = &certEntry{}
		s.items[key] = e
	}
	return e
}

// pick 从已缓存的证书里取公钥；serial 为空取最新生效的一张。
func (e *certEntry) pick(serial string) (*rsa.PublicKey, string, bool) {
	if serial == "" {
		serial = e.newest
	}
	k, ok := e.keys[normalizeSerial(serial)]
	return k, serial, ok
}

// normalizeSerial 统一序列号写法（大写十六进制、去前导 0），避免大小写差异导致匹配不上。
func normalizeSerial(s string) string {
	return strings.TrimLeft(strings.ToUpper(strings.TrimSpace(s)), "0")
}

// lookup 返回序列号为 serial 的平台证书公钥；serial 为空表示取最新生效的一张（加密敏感字段用）。
// 缓存未命中或已过期时向微信下载（GET /v3/certificates）。
func (s *certStore) lookup(ctx context.Context, p *Plugin, c *config, serial string) (*rsa.PublicKey, string, error) {
	e := s.entry(c)
	e.mu.Lock()
	defer e.mu.Unlock()
	now := p.deps.Now()
	if age := now.Sub(e.fetchedAt); !e.fetchedAt.IsZero() && age >= 0 && age < certTTL {
		if k, sn, ok := e.pick(serial); ok {
			return k, sn, nil
		}
		if age < certRetryGap {
			return nil, "", errors.New("微信支付平台证书中没有该序列号的证书")
		}
	}
	fp := c.credFingerprint()
	if age := now.Sub(e.failedAt); e.failedErr != nil && e.failedBy == fp && age >= 0 && age < certRetryGap {
		return nil, "", e.failedErr
	}
	if err := p.downloadCerts(ctx, c, e, now); err != nil {
		if !errors.Is(ctx.Err(), context.Canceled) { // 调用方自己取消的不算下载失败
			e.failedAt, e.failedErr, e.failedBy = now, err, fp
		}
		return nil, "", err
	}
	e.failedErr = nil
	if k, sn, ok := e.pick(serial); ok {
		return k, sn, nil
	}
	return nil, "", errors.New("微信支付平台证书中没有该序列号的证书")
}

// downloadCerts 下载并解密平台证书，成功后替换 e 的内容。
//
// 信任链：证书密文用 APIv3 密钥做 AES-256-GCM 加密，能解开即证明出自微信（只有微信与商户持有该密钥）；
// 随后再用解密出的证书校验这份应答自身的签名，两者都通过才写入缓存。
func (p *Plugin) downloadCerts(ctx context.Context, c *config, e *certEntry, now time.Time) error {
	resp, err := p.do(ctx, c, request{method: http.MethodGet, path: "/v3/certificates"})
	if err != nil {
		return err
	}
	if resp.Status < 200 || resp.Status > 299 {
		return parseAPIError(resp)
	}
	var list struct {
		Data []struct {
			SerialNo string `json:"serial_no"`
			Enc      struct {
				Algorithm      string `json:"algorithm"`
				Nonce          string `json:"nonce"`
				AssociatedData string `json:"associated_data"`
				Ciphertext     string `json:"ciphertext"`
			} `json:"encrypt_certificate"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp.Body, &list); err != nil {
		return &chutil.NetError{Err: errors.New("微信支付平台证书列表解析失败")}
	}
	keys := make(map[string]*rsa.PublicKey, len(list.Data))
	var (
		newest, first string // 原始写法的序列号（要原样放进 Wechatpay-Serial 头）
		newestStart   time.Time
	)
	for _, item := range list.Data {
		if item.Enc.Algorithm != "" && item.Enc.Algorithm != "AEAD_AES_256_GCM" {
			return errors.New("微信支付平台证书使用了不支持的加密算法")
		}
		plain, err := aesGCMDecrypt(c.apiKey, item.Enc.Nonce, item.Enc.AssociatedData, item.Enc.Ciphertext)
		if err != nil {
			return errors.New("微信支付平台证书解密失败，请检查商户APIv3密钥")
		}
		ders := chutil.PEMCertificates(string(plain))
		if len(ders) == 0 {
			return errors.New("微信支付平台证书格式不正确")
		}
		cert, err := x509.ParseCertificate(ders[0])
		if err != nil {
			return errors.New("微信支付平台证书格式不正确")
		}
		pub, ok := cert.PublicKey.(*rsa.PublicKey)
		if !ok {
			return errors.New("微信支付平台证书不是 RSA 证书")
		}
		// 列表里声明的序列号必须与证书内容一致。
		if sn, ok := new(big.Int).SetString(strings.TrimSpace(item.SerialNo), 16); !ok || sn.Cmp(cert.SerialNumber) != 0 {
			return errors.New("微信支付平台证书的序列号与证书内容不一致")
		}
		if now.After(cert.NotAfter) {
			continue // 已过期的证书不再使用
		}
		raw := strings.TrimSpace(item.SerialNo)
		keys[normalizeSerial(raw)] = pub
		if first == "" {
			first = raw
		}
		if !now.Before(cert.NotBefore) && (newest == "" || cert.NotBefore.After(newestStart)) {
			newest, newestStart = raw, cert.NotBefore
		}
	}
	if len(keys) == 0 {
		return errors.New("微信支付未返回可用的平台证书")
	}
	err = verifySigned(resp.Header, resp.Body, now, func(serial string) (*rsa.PublicKey, error) {
		if k, ok := keys[normalizeSerial(serial)]; ok {
			return k, nil
		}
		return nil, errors.New("平台证书列表的签名证书不在列表内")
	})
	if err != nil {
		return errors.New("微信支付平台证书列表验签失败：" + err.Error())
	}
	if newest == "" {
		newest = first // 都尚未生效（刚轮换）：取列表中的第一张，保证加密可用
	}
	e.keys, e.newest, e.fetchedAt = keys, newest, now
	return nil
}
