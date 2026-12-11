package alipay

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// 支付宝公钥证书轮换（证书模式）。
//
// 支付宝公钥证书到期前会换新：证书模式下同步响应顶层带 alipay_cert_sn，表示签名所用的支付宝公钥证书。
// 它与通道配置的支付宝公钥证书不一致时，按官方做法调用 alipay.open.app.alipaycert.download 下载该序列号的证书，
// 用配置的支付宝根证书校验签发链与有效期，通过后用新证书的公钥验签本次响应，并缓存在插件实例内
// （支付宝公钥证书是公开信息，可以缓存；商户密钥仍然不缓存）。同时以 Warn 日志提醒管理员到后台更新通道配置。
//
// 参考：支付宝开放平台「公钥证书方式」与「支付宝公钥证书更换」说明、alipay.open.app.alipaycert.download 接口；
// 官方 Java SDK（alipay-sdk-java-all）DefaultAlipayClient 证书模式下的同一流程。

const alipayCertDownload = "alipay.open.app.alipaycert.download"

// certCacheMax 是缓存的证书数量上限（每个应用通常只有一张新证书，留足余量即可）。
const certCacheMax = 64

type cachedCert struct {
	pub      *rsa.PublicKey
	notAfter time.Time
}

// certCache 缓存校验通过的轮换后支付宝公钥证书，键为 appid + 证书序列号。
type certCache struct {
	mu    sync.Mutex
	items map[string]cachedCert
}

func newCertCache() *certCache { return &certCache{items: map[string]cachedCert{}} }

func certCacheKey(appID, sn string) string { return appID + "|" + sn }

func (c *certCache) get(appID, sn string, now time.Time) *rsa.PublicKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := certCacheKey(appID, sn)
	e, ok := c.items[k]
	if !ok {
		return nil
	}
	if now.After(e.notAfter) {
		delete(c.items, k)
		return nil
	}
	return e.pub
}

func (c *certCache) put(appID, sn string, pub *rsa.PublicKey, notAfter time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := certCacheKey(appID, sn)
	if _, ok := c.items[k]; !ok && len(c.items) >= certCacheMax {
		// 满了先淘汰最早过期的一张。
		var victim string
		var earliest time.Time
		for key, e := range c.items {
			if victim == "" || e.notAfter.Before(earliest) {
				victim, earliest = key, e.notAfter
			}
		}
		delete(c.items, victim)
	}
	c.items[k] = cachedCert{pub: pub, notAfter: notAfter}
}

// keys 返回某个应用缓存的、仍在有效期内的公钥。
func (c *certCache) keys(appID string, now time.Time) []*rsa.PublicKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := appID + "|"
	var out []*rsa.PublicKey
	for k, e := range c.items {
		if strings.HasPrefix(k, prefix) && !now.After(e.notAfter) {
			out = append(out, e.pub)
		}
	}
	return out
}

func (c *certCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

// rotatedKey 在配置的支付宝公钥证书验签不通过时调用，按响应的 alipay_cert_sn 给出轮换后的公钥：
// 序列号与配置一致说明不是轮换（原样返回配置的公钥，由调用方报验签失败）；否则先查缓存，没有再下载并校验。
func (p *Plugin) rotatedKey(ctx context.Context, c *config, certSN string) (*rsa.PublicKey, error) {
	if certSN == c.alipayCertSN {
		return c.alipayPub, nil
	}
	if pub := p.alipayCerts.get(c.appID, certSN, p.deps.Now()); pub != nil {
		return pub, nil
	}
	return p.downloadAlipayCert(ctx, c, certSN)
}

// rotationError 是下载或校验新证书失败：本次响应无法验签，结果未知。
func rotationError(msg string) error {
	return &chutil.NetError{Err: errors.New("支付宝公钥证书已轮换，" + msg + "，请到后台更新通道的支付宝公钥证书")}
}

// downloadAlipayCert 下载序列号为 sn 的支付宝公钥证书，校验后缓存并返回其公钥。
func (p *Plugin) downloadAlipayCert(ctx context.Context, c *config, sn string) (*rsa.PublicKey, error) {
	params, err := p.buildParams(c, alipayCertDownload, map[string]any{"alipay_cert_sn": sn}, nil)
	if err != nil {
		return nil, err
	}
	status, body, err := chutil.PostForm(ctx, p.deps.HTTP, c.gateway+"?charset=UTF-8", params)
	if err != nil {
		return nil, rotationError("下载新证书失败（" + err.Error() + "）")
	}
	if status != http.StatusOK {
		return nil, rotationError("下载新证书失败（HTTP " + http.StatusText(status) + "）")
	}
	r, err := splitResponse(alipayCertDownload, body)
	if err != nil {
		return nil, rotationError("下载新证书失败（应答无法解析）")
	}
	if r.node.str("code") != "10000" {
		return nil, rotationError("下载新证书失败（" + nodeError(r.node).Error() + "）")
	}
	content, err := base64.StdEncoding.DecodeString(strings.TrimSpace(r.node.str("alipay_cert_content")))
	if err != nil {
		return nil, rotationError("下载的新证书格式不正确")
	}
	leaf, err := verifyAlipayCert(string(content), c.rootPEM, sn, p.deps.Now())
	if err != nil {
		return nil, rotationError("新证书校验失败（" + err.Error() + "）")
	}
	pub := leaf.PublicKey.(*rsa.PublicKey)
	// 下载接口的应答同样要验签：签名证书应当就是刚下载并通过校验的这张（或仍是配置的旧证书）。
	key := pub
	switch r.certSN {
	case sn, "":
	case c.alipayCertSN:
		key = c.alipayPub
	default:
		return nil, rotationError("下载应答的证书序列号不一致")
	}
	if r.sign == "" || !r.verifiedBy(key) {
		return nil, rotationError("下载应答验签失败")
	}
	p.alipayCerts.put(c.appID, sn, pub, leaf.NotAfter)
	p.deps.Logger.WarnContext(ctx, "alipay: 支付宝公钥证书已轮换，请到后台更新通道的支付宝公钥证书",
		"app_id", c.appID, "alipay_cert_sn", sn, "configured_sn", c.alipayCertSN,
		"not_after", leaf.NotAfter.Format(time.RFC3339))
	return pub, nil
}

// verifyAlipayCert 从证书文本（可能含中间证书）中找出序列号为 wantSN 的证书，校验它由 rootPEM 中的根证书签发、
// 在 now 时有效且是 RSA 证书。rootPEM 是支付宝根证书文件，含多张证书（其中的国密证书标准库无法解析，跳过即可）。
func verifyAlipayCert(certPEM, rootPEM, wantSN string, now time.Time) (*x509.Certificate, error) {
	var leaf *x509.Certificate
	inter := x509.NewCertPool()
	for _, der := range chutil.PEMCertificates(certPEM) {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			continue
		}
		if sn, err := certSNOf(der); err == nil && sn == wantSN && leaf == nil {
			leaf = cert
			continue
		}
		inter.AddCert(cert)
	}
	if leaf == nil {
		return nil, errors.New("证书序列号与应答不一致")
	}
	if _, ok := leaf.PublicKey.(*rsa.PublicKey); !ok {
		return nil, errors.New("不是 RSA 证书")
	}
	roots := x509.NewCertPool()
	n := 0
	for _, der := range chutil.PEMCertificates(rootPEM) {
		if cert, err := x509.ParseCertificate(der); err == nil {
			roots.AddCert(cert)
			n++
		}
	}
	if n == 0 {
		return nil, errors.New("未配置可用的支付宝根证书")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{
		Roots:         roots,
		Intermediates: inter,
		CurrentTime:   now,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageAny},
	}); err != nil {
		return nil, errors.New("不是支付宝根证书签发的有效证书")
	}
	return leaf, nil
}

// verifyWithRotated 用缓存的、该应用轮换后的支付宝公钥证书校验异步通知 / 同步跳转参数的签名。
// 供通知验签在配置的支付宝公钥证书验签失败时再试；只有同步接口已经下载并校验过新证书时才可能成功。
func (p *Plugin) verifyWithRotated(appID string, params url.Values) error {
	for _, pub := range p.alipayCerts.keys(appID, p.deps.Now()) {
		if verifyParams(pub, params) == nil {
			return nil
		}
	}
	return errors.New("签名验证失败")
}
