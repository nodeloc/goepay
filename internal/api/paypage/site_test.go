package paypage_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/api/paypage"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/testutil"
)

var (
	externalRe = regexp.MustCompile(`(?i)<(?:script|link|img|iframe|source|video|audio)\b[^>]*\b(?:src|href)\s*=\s*["']?(?:https?:)?//`)
	assetRe    = regexp.MustCompile(`/static/pay/[a-z0-9/._-]+\?v=[0-9a-f]+`)
)

// 首页、文档、协议：能打开、严格 CSP、不引用任何站外资源。
func TestSitePages(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	ctx := testutil.Ctx(t)

	rec := e.get("/")
	wantStatus(t, rec, http.StatusOK)
	wantStrictCSP(t, rec)
	wantContains(t, rec, `href="/merchant/"`, `href="/doc"`, `href="/agreement"`, "商户登录", "开发文档")
	if externalRe.MatchString(rec.Body.String()) {
		t.Error("首页不应引用站外资源")
	}
	if strings.Contains(rec.Header().Get("X-Robots-Tag"), "noindex") {
		t.Error("首页应允许收录")
	}

	// 注册入口跟随系统设置
	hasReg := strings.Contains(rec.Body.String(), `href="/merchant/register"`)
	if want := e.a.Conf.GetBool(ctx, sysconf.KeyRegOpen); hasReg != want {
		t.Errorf("注册入口 = %v，系统设置 = %v", hasReg, want)
	}
	flip := "1"
	if hasReg {
		flip = "0"
	}
	if err := e.a.Conf.Set(ctx, sysconf.KeyRegOpen, flip); err != nil {
		t.Fatal(err)
	}
	if got := strings.Contains(e.get("/").Body.String(), `href="/merchant/register"`); got == hasReg {
		t.Error("修改「开放注册」后首页的注册入口应随之变化")
	}

	// 文档：目录里的每一页都能打开，示例地址使用站点自身地址
	pages := []string{"", "sign", "submit", "create", "notify", "query", "refund", "refundquery", "close", "merchant", "transfer", "enums", "errors", "examples", "v1"}
	for _, p := range pages {
		target := "/doc"
		if p != "" {
			target += "/" + p
		}
		rec := e.get(target)
		wantStatus(t, rec, http.StatusOK)
		wantStrictCSP(t, rec)
		body := rec.Body.String()
		if externalRe.MatchString(body) {
			t.Errorf("%s 不应引用站外资源", target)
		}
		if !strings.Contains(body, `aria-current="page"`) || !strings.Contains(body, "<h1") {
			t.Errorf("%s 缺少标题或当前目录项标记", target)
		}
		// 目录里其它各页的链接都在
		for _, q := range pages {
			if q != "" && !strings.Contains(body, `href="/doc/`+q+`"`) {
				t.Errorf("%s 的目录缺少 /doc/%s", target, q)
			}
		}
		for _, bad := range []string{"{{", "}}", "%!", "<no value>", "ZgotmplZ"} {
			if strings.Contains(body, bad) {
				t.Errorf("%s 中出现了未渲染的模板痕迹 %q", target, bad)
			}
		}
	}
	for _, p := range []string{"submit", "create", "examples"} {
		wantContains(t, e.get("/doc/"+p), "http://pay.test.example/")
	}
	rec = e.get("/doc/enums")
	wantContains(t, rec, "alipay", "wxpay", "qrcode", "jsapi", "urlscheme")
	wantContains(t, e.get("/doc/sign"), sign.MD5(docExample, "DocsExampleKey000000000000000001"))

	rec = e.get("/doc/nope")
	wantStatus(t, rec, http.StatusNotFound)
	wantContains(t, rec, "文档不存在")
	wantStatus(t, e.get("/doc/..%2f..%2flayout"), http.StatusNotFound)

	// 服务协议：未配置时给出提示；配置后按段落与小标题输出，内容被转义
	rec = e.get("/agreement")
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, "服务协议", "尚未发布")
	if err := e.a.Conf.Set(ctx, paypage.KeySiteAgreement, "# 第一条 总则\r\n本协议适用于全部商户。\n\n<script>alert(1)</script> 第二段"); err != nil {
		t.Fatal(err)
	}
	rec = e.get("/agreement")
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, "<h2>第一条 总则</h2>", "<p>本协议适用于全部商户。</p>", "&lt;script&gt;alert(1)&lt;/script&gt; 第二段")
	wantNotContains(t, rec, "尚未发布", "<script>alert(1)")
}

// 文档里签名示例用的参数（与 templates/doc/sign.html 一致）。
var docExample = map[string]string{
	"pid": "1001", "type": "alipay", "out_trade_no": "20260101120000001",
	"notify_url": "https://shop.example.com/pay/notify", "return_url": "https://shop.example.com/pay/return",
	"name": "VIP会员", "money": "1.00",
}

// 静态资源：内嵌、带版本号时长缓存、不列目录。
func TestStaticAssets(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	home := e.get("/").Body.String()
	refs := assetRe.FindAllString(home, -1)
	if len(refs) < 3 {
		t.Fatalf("首页应引用带版本号的样式、脚本与图标：%v", refs)
	}
	for _, ref := range refs {
		rec := e.get(ref)
		wantStatus(t, rec, http.StatusOK)
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") || !strings.Contains(cc, "max-age=31536000") {
			t.Errorf("%s 带版本号时应长期缓存：%q", ref, cc)
		}
	}
	for path, typ := range map[string]string{
		"/static/pay/pay.css": "text/css", "/static/pay/pay.js": "javascript", "/static/pay/favicon.svg": "image/svg+xml",
		"/static/pay/icons/alipay.svg": "image/svg+xml", "/static/pay/icons/wxpay.svg": "image/svg+xml", "/static/pay/icons/generic.svg": "image/svg+xml",
	} {
		rec := e.get(path)
		wantStatus(t, rec, http.StatusOK)
		if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, typ) {
			t.Errorf("%s 的 Content-Type = %q", path, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=3600" {
			t.Errorf("%s 不带版本号时只短期缓存：%q", path, cc)
		}
		if rec.Body.Len() == 0 {
			t.Errorf("%s 内容为空", path)
		}
		head := e.do(http.MethodHead, path, nil)
		wantStatus(t, head, http.StatusOK)
	}
	// 旧版本号（升级后浏览器里残留的地址）不能被长期缓存
	if cc := e.get("/static/pay/pay.css?v=0000000000").Header().Get("Cache-Control"); strings.Contains(cc, "immutable") {
		t.Errorf("版本号不匹配时不应长期缓存：%q", cc)
	}
	for _, p := range []string{"/static/pay/", "/static/pay/icons/", "/static/pay/nope.css", "/static/pay/../render.go", "/static/pay/%2e%2e/templates/layout.html"} {
		if rec := e.get(p); rec.Code != http.StatusNotFound && rec.Code != http.StatusMovedPermanently {
			t.Errorf("%s 应为 404，实际 %d", p, rec.Code)
		} else if strings.Contains(rec.Body.String(), "{{define") || strings.Contains(rec.Body.String(), "package paypage") {
			t.Errorf("%s 泄露了源文件", p)
		}
	}
	// 样式与脚本里不引用站外资源
	for _, p := range []string{"/static/pay/pay.css", "/static/pay/pay.js"} {
		body := e.get(p).Body.String()
		if regexp.MustCompile(`(?i)(url\(\s*['"]?(https?:)?//|@import|https?://[a-z0-9.-]+/[^\s'"]*\.(js|css|woff2?|ttf))`).MatchString(body) {
			t.Errorf("%s 不应引用站外资源", p)
		}
	}
}

// 全站 404：浏览器导航得到 HTML 提示页，接口调用保持 JSON。
func TestNotFoundNegotiation(t *testing.T) {
	e := newEnv(t, paypage.Options{})

	rec := e.get("/no/such/page")
	wantStatus(t, rec, http.StatusNotFound)
	wantStrictCSP(t, rec)
	wantContains(t, rec, "页面不存在", `href="/"`)

	isJSON := func(name string, rec interface {
		Result() *http.Response
	}, body []byte) {
		t.Helper()
		res := rec.Result()
		if res.StatusCode != http.StatusNotFound || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") || !json.Valid(body) {
			t.Errorf("%s：应返回 JSON 404，实际 %d %q", name, res.StatusCode, res.Header.Get("Content-Type"))
		}
	}
	r1 := e.get("/no/such/api", withHeader("Accept", "application/json"))
	isJSON("Accept: json", r1, r1.Body.Bytes())
	r2 := e.get("/nope.php")
	isJSON(".php 接口", r2, r2.Body.Bytes())
	r3 := e.get("/api/nope")
	isJSON("/api/", r3, r3.Body.Bytes())
	r4 := e.do(http.MethodPost, "/no/such/page", nil)
	isJSON("POST", r4, r4.Body.Bytes())
}

// 文档中的示例代码真的能算出文档里写的签名（本机没有对应解释器时跳过该语言）。
func TestDocSamplesProduceDocumentedSign(t *testing.T) {
	want := sign.MD5(docExample, "DocsExampleKey000000000000000001")
	dir := t.TempDir()
	run := func(lang, src, dst string, cmd ...string) {
		t.Run(lang, func(t *testing.T) {
			bin, err := exec.LookPath(cmd[0])
			if err != nil {
				t.Skipf("本机没有 %s，跳过", cmd[0])
			}
			code, err := os.ReadFile(filepath.Join("templates", "samples", src))
			if err != nil {
				t.Fatal(err)
			}
			sub := filepath.Join(dir, lang)
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(sub, dst)
			if err := os.WriteFile(file, code, 0o644); err != nil {
				t.Fatal(err)
			}
			c := exec.Command(bin, append(cmd[1:], file)...)
			c.Dir = sub
			c.Env = append(os.Environ(), "GO111MODULE=off", "GOFLAGS=")
			out, err := c.CombinedOutput()
			if err != nil {
				t.Fatalf("运行示例失败：%v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != want {
				t.Fatalf("示例输出 %q，文档里的签名是 %q", got, want)
			}
		})
	}
	run("go", "sign.go.txt", "main.go", "go", "run")
	run("python", "sign.py.txt", "sign_example.py", "python3")
	run("node", "sign.js.txt", "sign_example.js", "node")
	run("php", "sign.php.txt", "sign_example.php", "php")
}

// 示例代码里的 RSA 签名 / 验签与平台的实现互通：示例签的名平台能验，平台签的名示例能验，被改过的内容验不过。
func TestDocSamplesRSAInterop(t *testing.T) {
	priv, pub, err := sign.GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	privKey, err := sign.ParsePrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pubKey, err := sign.ParsePublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	platformSign, err := sign.RSA(docExample, privKey)
	if err != nil {
		t.Fatal(err)
	}

	harness := map[string]struct {
		src, dst, runner string
		file, code       string
		args             []string
	}{
		"go": {src: "sign.go.txt", dst: "main.go", runner: "go", file: "harness.go", args: []string{"run", "."}, code: `package main

import (
	"fmt"
	"os"
)

func init() {
	p := map[string]string{"pid": "1001", "type": "alipay", "out_trade_no": "20260101120000001",
		"notify_url": "https://shop.example.com/pay/notify", "return_url": "https://shop.example.com/pay/return",
		"name": "VIP会员", "money": "1.00"}
	s, err := RSASign(p, os.Getenv("GP_PRIV"))
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	fmt.Println(s)
	p["sign"] = os.Getenv("GP_SIGN")
	fmt.Println(RSAVerify(p, os.Getenv("GP_PUB")))
	p["money"] = "100.00"
	fmt.Println(RSAVerify(p, os.Getenv("GP_PUB")))
	os.Exit(0)
}
`},
		"python": {src: "sign.py.txt", dst: "sign_example.py", runner: "python3", file: "harness.py", args: []string{"harness.py"}, code: `import os
import sign_example as s

p = {"pid": "1001", "type": "alipay", "out_trade_no": "20260101120000001",
     "notify_url": "https://shop.example.com/pay/notify", "return_url": "https://shop.example.com/pay/return",
     "name": "VIP会员", "money": "1.00"}
print(s.rsa_sign(p, os.environ["GP_PRIV"]))
p["sign"] = os.environ["GP_SIGN"]
print(str(s.rsa_verify(p, os.environ["GP_PUB"])).lower())
p["money"] = "100.00"
print(str(s.rsa_verify(p, os.environ["GP_PUB"])).lower())
`},
		"node": {src: "sign.js.txt", dst: "sign_example.js", runner: "node", file: "harness.js", args: []string{"harness.js"}, code: `const s = require('./sign_example.js');
const p = { pid: '1001', type: 'alipay', out_trade_no: '20260101120000001',
  notify_url: 'https://shop.example.com/pay/notify', return_url: 'https://shop.example.com/pay/return',
  name: 'VIP会员', money: '1.00' };
console.log(s.rsaSign(p, process.env.GP_PRIV));
p.sign = process.env.GP_SIGN;
console.log(s.rsaVerify(p, process.env.GP_PUB));
p.money = '100.00';
console.log(s.rsaVerify(p, process.env.GP_PUB));
`},
	}
	for lang, h := range harness {
		t.Run(lang, func(t *testing.T) {
			bin, err := exec.LookPath(h.runner)
			if err != nil {
				t.Skipf("本机没有 %s，跳过", h.runner)
			}
			if lang == "python" {
				if err := exec.Command(bin, "-c", "import cryptography").Run(); err != nil {
					t.Skip("本机的 Python 没有安装 cryptography，跳过")
				}
			}
			dir := t.TempDir()
			code, err := os.ReadFile(filepath.Join("templates", "samples", h.src))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, h.dst), code, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, h.file), []byte(h.code), 0o644); err != nil {
				t.Fatal(err)
			}
			c := exec.Command(bin, h.args...)
			c.Dir = dir
			c.Env = append(os.Environ(), "GO111MODULE=off", "GOFLAGS=", "GP_PRIV="+priv, "GP_PUB="+pub, "GP_SIGN="+platformSign)
			out, err := c.CombinedOutput()
			if err != nil {
				t.Fatalf("运行示例失败：%v\n%s", err, out)
			}
			lines := strings.Fields(string(out))
			if len(lines) != 3 {
				t.Fatalf("示例输出不符合预期：%s", out)
			}
			if !sign.VerifyRSA(docExample, pubKey, lines[0]) {
				t.Error("示例生成的 RSA 签名平台验不过")
			}
			if lines[1] != "true" {
				t.Error("平台生成的 RSA 签名示例验不过")
			}
			if lines[2] != "false" {
				t.Error("内容被改动后示例仍然验签通过")
			}
		})
	}
}
