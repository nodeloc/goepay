package paypage

import (
	"strings"
	"testing"
)

func TestMaskName(t *testing.T) {
	cases := map[string]string{
		"":            "",
		"张":           "*",
		"张三":          "*三",
		"欧阳娜":         "**娜",
		"欧阳娜娜":        "欧**娜",
		"  张三  ":      "*三",
		"示例科技有限公司":    "示例**公司",
		"Example Ltd": "Ex**td",
	}
	for in, want := range cases {
		if got := maskName(in); got != want {
			t.Errorf("maskName(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestCleanRemark(t *testing.T) {
	if got := cleanRemark("  午餐\t费用\r\n第二行  "); got != "午餐 费用 第二行" {
		t.Errorf("控制字符与空白应被压缩：%q", got)
	}
	long := strings.Repeat("备", 80)
	if got := cleanRemark(long); len([]rune(got)) != payCodeRemarkMax {
		t.Errorf("备注应截到 %d 个字符，实际 %d", payCodeRemarkMax, len([]rune(got)))
	}
}

func TestFormTarget(t *testing.T) {
	cases := []struct{ html, want string }{
		{`<form id="paysubmit" action="https://gateway.example.com/pay?charset=UTF-8" method="POST"></form>`, "https:"},
		{`<FORM method=post ACTION='http://up.example.com/submit.php'></FORM>`, "http: https:"},
		{`<form action="/pay/mock/2026?from=form"></form>`, ""},
		{`<form action="javascript:alert(1)"></form>`, ""},
		{`<form method="post"></form>`, ""},
		{`<p>没有表单</p>`, ""},
	}
	for _, c := range cases {
		if got := formTarget(c.html); got != c.want {
			t.Errorf("formTarget(%q) = %q，期望 %q", c.html, got, c.want)
		}
	}
}

func TestScriptStripping(t *testing.T) {
	in := `<form id="f" action="/x"></form><script>document.getElementById("f").submit();</script><SCRIPT src="//evil.example.com/a.js"></SCRIPT><script>未闭合`
	out := scriptRe.ReplaceAllString(in, "")
	if strings.Contains(strings.ToLower(out), "script") || !strings.Contains(out, `<form id="f"`) {
		t.Fatalf("脚本应被全部去掉且保留表单：%q", out)
	}
}

func TestURLAllowlist(t *testing.T) {
	for _, u := range []string{"https://pay.example.com/a?b=1", "http://192.0.2.1/x"} {
		if !isHTTPURL(u) {
			t.Errorf("%q 应被视为 http(s) 地址", u)
		}
	}
	for _, u := range []string{"", "/relative", "//host.example.com/x", "javascript:alert(1)", "weixin://dl/business", "https:///nohost", "data:text/html,x"} {
		if isHTTPURL(u) {
			t.Errorf("%q 不应被视为 http(s) 地址", u)
		}
	}
	for _, u := range []string{"weixin://dl/business/?t=abc", "alipays://platformapi/startapp?appId=1", "WEIXIN://wxpay/bizpayurl?pr=x"} {
		if !isAppURL(u) {
			t.Errorf("%q 应在 App 协议白名单内", u)
		}
	}
	for _, u := range []string{"javascript:alert(1)", "data:text/html,<script>", "vbscript:x", "file:///etc/passwd", "https://example.com", "intent://x", ""} {
		if isAppURL(u) {
			t.Errorf("%q 不应在 App 协议白名单内", u)
		}
	}
}

func TestQRSVG(t *testing.T) {
	svg, err := qrSVG("https://pay.example.com/pay/submit/2026010112000012345/abcdef")
	if err != nil {
		t.Fatal(err)
	}
	s := string(svg)
	if !strings.HasPrefix(s, "<svg ") || !strings.HasSuffix(s, "</svg>") || !strings.Contains(s, `fill="#fff"`) || !strings.Contains(s, "M") {
		t.Fatalf("二维码 SVG 结构不正确：%.120s", s)
	}
	if strings.Contains(s, "pay.example.com") {
		t.Fatal("SVG 中不应出现二维码的原始内容")
	}
	if _, err := qrSVG(""); err == nil {
		t.Fatal("空内容应报错")
	}
}

func TestDocTable(t *testing.T) {
	out := string(docTable("字段|变量名|说明", "\n商户 ID|pid|见 ^sign^ <b>\n只有一列\n"))
	for _, want := range []string{
		`<th scope="col">变量名</th>`, `<td class="nw"><code>pid</code></td>`, `见 <code>sign</code> &lt;b&gt;`, `<td>只有一列</td><td class="nw"></td><td></td>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("表格输出缺少 %q：\n%s", want, out)
		}
	}
	if got := inlineCode("a ^ b"); got != "a ^ b" {
		t.Errorf("不成对的标记应原样输出：%q", got)
	}
}

func TestBuildCSP(t *testing.T) {
	csp := buildCSP("abc123", "")
	for _, want := range []string{"default-src 'none'", "script-src 'self' 'nonce-abc123'", "style-src 'self'", "form-action 'self';", "frame-ancestors 'none'", "base-uri 'none'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP 缺少 %q：%s", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") || strings.Contains(csp, "*") {
		t.Errorf("CSP 不应包含宽松指令：%s", csp)
	}
	if csp := buildCSP("n", "https:"); !strings.Contains(csp, "form-action 'self' https:;") {
		t.Errorf("表单页应追加 form-action：%s", csp)
	}
}

func TestTemplatesParse(t *testing.T) {
	tpl := loadTemplates()
	for _, name := range []string{"message", "forward", "cashier", "qrcode", "form", "jsapi", "scheme", "pending", "result", "mock", "paycode", "home", "agreement"} {
		if tpl.pages[name] == nil {
			t.Errorf("缺少页面模板 %s", name)
		}
	}
	for _, p := range docPages {
		if tpl.docs[p.Slug] == nil {
			t.Errorf("目录中的文档 %s 没有对应模板", p.Slug)
		}
	}
	if len(tpl.docs) != len(docPages) {
		t.Errorf("文档模板 %d 个，目录 %d 项，应一一对应", len(tpl.docs), len(docPages))
	}
	for name := range payIcons {
		if _, err := embedded.ReadFile("static/icons/" + name + ".svg"); err != nil {
			t.Errorf("缺少支付方式图标 %s", name)
		}
	}
	if _, err := embedded.ReadFile("static/icons/generic.svg"); err != nil {
		t.Error("缺少通用图标")
	}
}

// 「币种.网络」形式的调用值（BEpusdt 的交易类型）按币种取图标；其余未知调用值用通用图标。
func TestPayIconURL(t *testing.T) {
	cases := map[string]string{
		"alipay": "icons/alipay.svg", "douyinpay": "icons/douyinpay.svg", "stripe": "icons/stripe.svg", "usdt": "icons/usdt.svg", "usdt.trc20": "icons/usdt.svg", "usdt.bep20": "icons/usdt.svg",
		"usdc.polygon": "icons/generic.svg", "tron.trx": "icons/generic.svg", "custom": "icons/generic.svg", "": "icons/generic.svg",
		"../x.usdt": "icons/generic.svg",
	}
	for name, want := range cases {
		if got := payIconURL(name); !strings.Contains(got, want) {
			t.Errorf("payIconURL(%q) = %s，期望含 %s", name, got, want)
		}
	}
}
