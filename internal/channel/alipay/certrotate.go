package alipay

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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
// 两条安全约束：
//   - 只认「支付宝自己的」证书。支付宝根证书同样签发商户的应用公钥证书，只校验签发链的话，任何一张
//     应用证书都会被当成支付宝公钥证书。因此新证书必须是非 CA 的 RSA 证书，且主体（国家 / 组织 / 部门）
//     与通道里配置的那张支付宝公钥证书一致（见 verifyAlipayCert）；主体对不上时拒绝轮换、结果按未知处理，
//     管理员手动更新通道的支付宝公钥证书即可恢复。
//   - 缓存按「信任依据」隔离（见 config.certScope）：键里含 appid、配置的支付宝公钥证书序列号与根证书内容的摘要。
//     只按 appid 隔离的话，另一个填了相同 appid、但根证书与网关地址由自己控制的通道（商户直连通道、子通道）
//     可以把自己签发的证书塞进缓存，再被平台通道的通知验签用上。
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

// certCache 缓存校验通过的轮换后支付宝公钥证书，键为 信任范围（config.certScope）+ 证书序列号。
type certCache struct {
	mu    sync.Mutex
	items map[string]cachedCert
}

func newCertCache() *certCache { return &certCache{items: map[string]cachedCert{}} }

func certCacheKey(scope, sn string) string { return scope + "|" + sn }

func (c *certCache) get(scope, sn string, now time.Time) *rsa.PublicKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := certCacheKey(scope, sn)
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

func (c *certCache) put(scope, sn string, pub *rsa.PublicKey, notAfter time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := certCacheKey(scope, sn)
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

// keys 返回某个信任范围内缓存的、仍在有效期内的公钥。
func (c *certCache) keys(scope string, now time.Time) []*rsa.PublicKey {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := scope + "|"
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

// certScope 是轮换证书缓存的信任范围：appid、配置的支付宝公钥证书序列号、根证书内容三者的摘要。
// 三者任何一个不同（另一个应用、换过证书的通道、根证书不同的通道）都互不可见，
// 缓存的证书只会被「按同一份信任依据校验过它」的配置用到。
func (c *config) certScope() string {
	h := sha256.New()
	for _, v := range []string{c.appID, c.alipayCertSN, c.rootPEM} {
		h.Write([]byte(strconv.Itoa(len(v))))
		h.Write([]byte{0})
		h.Write([]byte(v))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// rotatedKey 在配置的支付宝公钥证书验签不通过时调用，按响应的 alipay_cert_sn 给出轮换后的公钥：
// 序列号与配置一致说明不是轮换（原样返回配置的公钥，由调用方报验签失败）；否则先查缓存，没有再下载并校验。
func (p *Plugin) rotatedKey(ctx context.Context, c *config, certSN string) (*rsa.PublicKey, error) {
	if certSN == c.alipayCertSN {
		return c.alipayPub, nil
	}
	if pub := p.alipayCerts.get(c.certScope(), certSN, p.deps.Now()); pub != nil {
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
	leaf, err := verifyAlipayCert(string(content), c.rootPEM, sn, c.alipayCert, p.deps.Now())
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
	p.alipayCerts.put(c.certScope(), sn, pub, leaf.NotAfter)
	p.deps.Logger.WarnContext(ctx, "alipay: 支付宝公钥证书已轮换，请到后台更新通道的支付宝公钥证书",
		"app_id", c.appID, "alipay_cert_sn", sn, "configured_sn", c.alipayCertSN,
		"not_after", leaf.NotAfter.Format(time.RFC3339))
	return pub, nil
}

// verifyAlipayCert 从证书文本（可能含中间证书）中找出序列号为 wantSN 的证书，校验它：
//   - 是 RSA 证书、不是 CA 证书；
//   - 主体的国家 / 组织 / 部门与 pinned（通道配置的支付宝公钥证书）一致，即确实是签给支付宝的证书，
//     而不是同一个根下签给别的主体的证书（例如商户的应用公钥证书）；
//   - 由 rootPEM 中的根证书签发、在 now 时有效。
//
// rootPEM 是支付宝根证书文件，含多张证书（其中的国密证书标准库无法解析，跳过即可）。
// 主体里的通用名（CN）与颁发者不参与比对：换证时它们可能随证书变化，组织信息才是「签给谁」。
func verifyAlipayCert(certPEM, rootPEM, wantSN string, pinned *x509.Certificate, now time.Time) (*x509.Certificate, error) {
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
	if leaf.IsCA {
		return nil, errors.New("不是支付宝公钥证书")
	}
	if err := sameCertSubject(leaf, pinned); err != nil {
		return nil, err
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

// sameCertSubject 确认 leaf 与 pinned 是签给同一个主体的证书（比对国家、组织、部门）。
// pinned 没有组织信息时无从比对，按不一致处理。
func sameCertSubject(leaf, pinned *x509.Certificate) error {
	if pinned == nil || len(pinned.Subject.Organization) == 0 {
		return errors.New("配置的支付宝公钥证书缺少主体信息，无法确认新证书")
	}
	a, b := leaf.Subject, pinned.Subject
	if !slices.Equal(a.Country, b.Country) || !slices.Equal(a.Organization, b.Organization) ||
		!slices.Equal(a.OrganizationalUnit, b.OrganizationalUnit) {
		return errors.New("证书主体与配置的支付宝公钥证书不一致，不是支付宝公钥证书")
	}
	return nil
}

// verifyWithRotated 用缓存的、同一信任范围内轮换后的支付宝公钥证书校验异步通知 / 同步跳转参数的签名。
// 供通知验签在配置的支付宝公钥证书验签失败时再试；只有同步接口已经下载并校验过新证书时才可能成功。
func (p *Plugin) verifyWithRotated(c *config, params url.Values) error {
	for _, pub := range p.alipayCerts.keys(c.certScope(), p.deps.Now()) {
		if verifyParams(pub, params) == nil {
			return nil
		}
	}
	return errors.New("签名验证失败")
}
