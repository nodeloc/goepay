package chutil

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// 回归（安全审查 C3）：通道参数里覆盖的接口地址不能带用户名密码；生产环境（RequireHTTPS）必须是 https。
// 修复前 BaseURL 接受任意 http(s) 地址。
func TestBaseURLHardening(t *testing.T) {
	t.Cleanup(func() { RequireHTTPS(false) })

	RequireHTTPS(false)
	for _, ok := range []string{"http://127.0.0.1:8080", "https://api.example.com", " https://api.example.com/v3 "} {
		if _, err := BaseURL(ok, ""); err != nil {
			t.Errorf("BaseURL(%q) 在非生产环境应通过：%v", ok, err)
		}
	}
	for _, bad := range []string{"https://user:pass@api.example.com", "https://token@api.example.com", "http://api.example.com@evil.example.net", "https://", "http:///path"} {
		if _, err := BaseURL(bad, ""); err == nil {
			t.Errorf("BaseURL(%q) 应失败", bad)
		}
	}

	RequireHTTPS(true)
	if _, err := BaseURL("http://api.example.com", ""); err == nil {
		t.Error("要求 https 时应拒绝 http 地址")
	}
	if u, err := BaseURL("https://api.example.com", ""); err != nil || u != "https://api.example.com" {
		t.Errorf("要求 https 时 https 地址应通过：%s %v", u, err)
	}
	// 留空 = 使用插件内置的官方地址，不受影响
	if u, err := BaseURL("", "https://official.example.com"); err != nil || u != "https://official.example.com" {
		t.Errorf("默认地址不应受影响：%s %v", u, err)
	}
}

// 回归（安全审查 C3）：通道请求不跟随重定向——带密钥、带签名的请求只发往配置的地址。
// 修复前上游（或被改过的接口地址）回一个 307，请求体就会被原样重放到它指定的任何地方。
func TestNoRedirect(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1) }))
	defer other.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/collect", http.StatusTemporaryRedirect)
	}))
	defer upstream.Close()

	base := &http.Client{}
	c := NoRedirect(base)
	if base.CheckRedirect != nil {
		t.Fatal("NoRedirect 不应改动传入的客户端")
	}
	res, err := c.Post(upstream.URL, "application/json", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusTemporaryRedirect || leaked.Load() != 0 {
		t.Fatalf("不应跟随重定向：status=%d 到达第三方 %d 次", res.StatusCode, leaked.Load())
	}
	if NoRedirect(nil) == nil || NoRedirect(nil).Timeout == 0 {
		t.Fatal("传入 nil 时应返回带超时的客户端")
	}
}
