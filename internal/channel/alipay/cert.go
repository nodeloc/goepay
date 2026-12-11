package alipay

import (
	"crypto/md5"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"math/big"
	"strings"

	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// certHead 只解析计算证书序列号所需的字段。
//
// 不用 x509.ParseCertificate 有两个原因：支付宝根证书文件里夹带国密 SM2 证书，标准库解析会直接报错；
// pkix.Name 会按固定顺序重排 DN，无法保证与证书内的原始顺序一致。
type certHead struct {
	TBS struct {
		Version      int `asn1:"optional,explicit,default:0,tag:0"`
		SerialNumber *big.Int
		SigAlg       pkix.AlgorithmIdentifier
		Issuer       asn1.RawValue
	}
	SigAlg pkix.AlgorithmIdentifier
}

// 属性类型的短名称（RFC 2253）；未收录的按点分 OID 输出。
var attrShortNames = map[string]string{
	"2.5.4.3":                    "CN",
	"2.5.4.6":                    "C",
	"2.5.4.7":                    "L",
	"2.5.4.8":                    "ST",
	"2.5.4.9":                    "STREET",
	"2.5.4.10":                   "O",
	"2.5.4.11":                   "OU",
	"0.9.2342.19200300.100.1.25": "DC",
	"0.9.2342.19200300.100.1.1":  "UID",
}

// issuerString 生成颁发者 DN 字符串：按证书内 RDN 的**逆序**以逗号连接（即 CN=..,OU=..,O=..,C=..），
// 这是支付宝约定的格式（等价于 RFC 2253 的 DN 文本表示）。
func issuerString(rawIssuer []byte) (string, error) {
	var rdns pkix.RDNSequence
	if rest, err := asn1.Unmarshal(rawIssuer, &rdns); err != nil || len(rest) != 0 {
		return "", errors.New("bad issuer")
	}
	parts := make([]string, 0, len(rdns))
	for i := len(rdns) - 1; i >= 0; i-- {
		var sub []string
		for _, atv := range rdns[i] {
			name, ok := attrShortNames[atv.Type.String()]
			if !ok {
				name = atv.Type.String()
			}
			val, _ := atv.Value.(string)
			sub = append(sub, name+"="+val)
		}
		parts = append(parts, strings.Join(sub, "+"))
	}
	return strings.Join(parts, ","), nil
}

func parseCertHead(der []byte) (*certHead, error) {
	var h certHead
	if _, err := asn1.Unmarshal(der, &h); err != nil {
		return nil, err
	}
	if h.TBS.SerialNumber == nil {
		return nil, errors.New("bad certificate")
	}
	return &h, nil
}

// certSNOf 计算单张证书的序列号：MD5(颁发者 DN 字符串 + 十进制 serialNumber)，小写十六进制。
func certSNOf(der []byte) (string, error) {
	h, err := parseCertHead(der)
	if err != nil {
		return "", err
	}
	issuer, err := issuerString(h.TBS.Issuer.FullBytes)
	if err != nil {
		return "", err
	}
	sum := md5.Sum([]byte(issuer + h.TBS.SerialNumber.String()))
	return hex.EncodeToString(sum[:]), nil
}

// appCertSN 计算应用公钥证书的 app_cert_sn（取文件中的第一张证书）。
func appCertSN(certPEM string) (string, error) {
	ders := chutil.PEMCertificates(certPEM)
	if len(ders) == 0 {
		return "", errors.New("no certificate")
	}
	return certSNOf(ders[0])
}

// rsaSigOIDPrefix 是 PKCS#1 签名算法族（sha1WithRSA / sha256WithRSA …）的 OID 前缀。
const rsaSigOIDPrefix = "1.2.840.113549.1.1."

// rootCertSN 计算 alipay_root_cert_sn：根证书文件含多张证书，只取签名算法为 RSA 的，
// 各自计算序列号后用下划线连接（国密 SM2 证书被跳过）。
func rootCertSN(certPEM string) (string, error) {
	ders := chutil.PEMCertificates(certPEM)
	if len(ders) == 0 {
		return "", errors.New("no certificate")
	}
	var sns []string
	for _, der := range ders {
		h, err := parseCertHead(der)
		if err != nil {
			return "", err
		}
		if !strings.HasPrefix(h.SigAlg.Algorithm.String(), rsaSigOIDPrefix) {
			continue
		}
		sn, err := certSNOf(der)
		if err != nil {
			return "", err
		}
		sns = append(sns, sn)
	}
	if len(sns) == 0 {
		return "", errors.New("no RSA certificate")
	}
	return strings.Join(sns, "_"), nil
}
