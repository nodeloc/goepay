package worker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/nodeloc/goepay/internal/httpx"
)

// 回归（安全审查 D8）：存进 notify_tasks.last_error 的失败原因商户能看到，只能是归类后的通用描述，
// 不得带出本机 DNS 服务器地址、解析出的 IP / 端口、内网域名或带签名的回调地址。
func TestNetErrTextIsGeneric(t *testing.T) {
	const signed = "https://shop.example.com/notify?pid=1001&sign=0123456789abcdef"
	wrap := func(err error) error { return &url.Error{Op: "Get", URL: signed, Err: err} }
	dial := func(err error) error {
		return &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 8), Port: 8443}, Err: err}
	}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"DNS 无此主机", wrap(dial(&net.DNSError{Err: "no such host", Name: "db.internal.corp", Server: "10.0.0.2:53", IsNotFound: true})), "域名解析失败"},
		{"DNS 服务器失败", wrap(&net.DNSError{Err: "server misbehaving", Name: "x.internal.corp", Server: "10.0.0.2:53"}), "域名解析失败"},
		{"连接被拒绝", wrap(dial(os.NewSyscallError("connect", syscall.ECONNREFUSED))), "连接被拒绝"},
		{"主机不可达", wrap(dial(os.NewSyscallError("connect", syscall.EHOSTUNREACH))), "无法连接到目标主机"},
		{"连接被重置", wrap(&net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}), "连接被对方中断"},
		{"对方直接关闭", wrap(io.EOF), "连接被对方中断"},
		{"超时", wrap(context.DeadlineExceeded), "请求超时"},
		{"拨号超时", wrap(dial(os.ErrDeadlineExceeded)), "请求超时"},
		{"证书不受信任", wrap(&tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}}), "TLS 握手失败（证书无效或协议不兼容）"},
		{"证书域名不符", wrap(x509.HostnameError{Certificate: &x509.Certificate{}, Host: "pay.internal.corp"}), "TLS 握手失败（证书无效或协议不兼容）"},
		{"不是 TLS", wrap(tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}), "TLS 握手失败（证书无效或协议不兼容）"},
		{"跳转过多", wrap(httpx.ErrTooManyRedirects), "跳转次数过多"},
		{"内网地址", wrap(fmt.Errorf("%w：10.0.0.8 不是公网地址", httpx.ErrBlockedAddress)), "通知地址指向内网或保留地址，已拒绝访问"},
		{"其它", wrap(errors.New("http: server gave HTTP response to HTTPS client 10.0.0.8:8443")), "请求失败"},
		{"裸错误", errors.New("read tcp 172.16.0.3:51234->203.0.113.7:443: i/o weird"), "请求失败"},
	}
	leaks := []string{"10.0.0", "172.16", "203.0.113", ":53", "8443", "internal.corp", "sign=", "shop.example.com", "lookup", "dial tcp"}
	for _, c := range cases {
		got := netErrText(c.err)
		if got != c.want {
			t.Errorf("%s：got %q want %q", c.name, got, c.want)
		}
		for _, l := range leaks {
			if strings.Contains(got, l) {
				t.Errorf("%s：结果里不应出现 %q：%s", c.name, l, got)
			}
		}
		// 服务端日志用的详情保留底层原因，但同样不带含签名的地址
		if d := netErrDetail(c.err); strings.Contains(d, "sign=") || d == "" {
			t.Errorf("%s：日志详情不应带签名且不应为空：%q", c.name, d)
		}
	}
}

// 响应体片段：只回显可打印的文本，最多 100 字节；二进制内容不回显。
func TestSnippetPrintableOnly(t *testing.T) {
	if got := snippet([]byte("  fail: order not found\r\n")); got != "fail: order not found" {
		t.Errorf("普通文本：%q", got)
	}
	if got := snippet(nil); got != "（空响应）" {
		t.Errorf("空响应：%q", got)
	}
	if got := snippet([]byte(" \n\t ")); got != "（空响应）" {
		t.Errorf("全空白：%q", got)
	}
	long := strings.Repeat("a", 300)
	if got := snippet([]byte(long)); got != strings.Repeat("a", 100)+"…" {
		t.Errorf("超长应截断到 100 字节：%d", len(got))
	}
	// 多字节字符不在中间截断，也不因截断被误判为二进制
	cjk := strings.Repeat("订单不存在", 20) // 每个字 3 字节
	got := snippet([]byte(cjk))
	if !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, "订单不存在") || len(got) > 100+len("…") || strings.ContainsRune(got, '�') {
		t.Errorf("中文截断：%q", got)
	}
	for name, bin := range map[string][]byte{
		"NUL":     []byte("ok\x00\x01\x02binary"),
		"ESC":     []byte("\x1b[31mred\x1b[0m"),
		"非 UTF-8": {0xff, 0xfe, 0x00, 0x41},
		"gzip 头":  {0x1f, 0x8b, 0x08, 0x00, 0x00},
		"长二进制":    append([]byte(strings.Repeat("a", 90)), 0x00, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x0b, 0x0c, 0x0e),
		"替换字符之外的": []byte("text​\u0085more"),
	} {
		if got := snippet(bin); got != "（非文本响应）" {
			t.Errorf("%s 不应回显：%q", name, got)
		}
	}
}
