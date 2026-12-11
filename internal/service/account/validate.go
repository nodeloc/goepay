package account

import (
	"net"
	"net/mail"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/model"
)

// 输入长度上限。
const (
	maxEmailLen   = 120
	maxSiteURLLen = 255
	maxDomainLen  = 253
)

var (
	emailRe = regexp.MustCompile(`^[A-Za-z0-9.!#$%&'*+/=?^_{|}~-]{1,64}@[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)+$`)
	phoneRe = regexp.MustCompile(`^\+?[0-9]{6,15}$`)
	qqRe    = regexp.MustCompile(`^[1-9][0-9]{4,11}$`)
	labelRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
)

// NormalizeEmail 去空白并转小写，校验格式；非法时返回 400。
func NormalizeEmail(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "", model.BadRequest("请输入邮箱地址")
	}
	if len(s) > maxEmailLen || !emailRe.MatchString(s) {
		return "", model.BadRequest("邮箱地址格式不正确")
	}
	if _, err := mail.ParseAddress(s); err != nil {
		return "", model.BadRequest("邮箱地址格式不正确")
	}
	return s, nil
}

// NormalizePhone 校验手机号（6~15 位数字，可带国际区号前缀 +）；空串原样返回。
func NormalizePhone(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !phoneRe.MatchString(s) {
		return "", model.BadRequest("手机号格式不正确")
	}
	return s, nil
}

// normalizeAccount 规整登录账号：含 @ 视为邮箱（转小写），否则视为手机号。只做基本的形状检查，
// 不通过时返回 ok=false（调用方按「账号或密码错误」处理，不提示具体原因）。
func normalizeAccount(s string) (acct string, ok bool) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > maxEmailLen {
		return "", false
	}
	if strings.Contains(s, "@") {
		s = strings.ToLower(s)
		return s, emailRe.MatchString(s)
	}
	return s, phoneRe.MatchString(s)
}

// NormalizeDomain 把用户输入规整为授权域名：允许粘贴带协议、端口、路径的地址，结果为小写主机名。
// 不接受 IP、单标签主机名与通配符。
func NormalizeDomain(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "", model.BadRequest("请输入域名")
	}
	if len(s) > 1024 || strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", model.BadRequest("域名格式不正确")
	}
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndexByte(s, '@'); i >= 0 {
		return "", model.BadRequest("域名格式不正确")
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > maxDomainLen || net.ParseIP(s) != nil {
		return "", model.BadRequest("请输入正确的域名（不支持 IP 地址）")
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return "", model.BadRequest("请输入完整的域名，例如 shop.example.com")
	}
	for _, l := range labels {
		if !labelRe.MatchString(l) {
			return "", model.BadRequest("域名格式不正确")
		}
	}
	// 顶级域不能是纯数字（避免把形似 IP 的串当作域名）
	if tld := labels[len(labels)-1]; strings.Trim(tld, "0123456789") == "" {
		return "", model.BadRequest("域名格式不正确")
	}
	return s, nil
}

// printable 判断字符串是否只含可见字符与普通空格（不含控制字符、换行）。
func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return false
		}
	}
	return true
}
