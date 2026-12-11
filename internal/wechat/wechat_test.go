package wechat

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	testAppID  = "wx0000000000000001"
	testSecret = "0123456789abcdef0123456789abcdef"
)

func TestAuthorizeURL(t *testing.T) {
	got := AuthorizeURL(testAppID, "https://pay.example.com/pay/oauth?trade_no=1&a=b", "st ate/1")
	want := "https://open.weixin.qq.com/connect/oauth2/authorize?appid=wx0000000000000001" +
		"&redirect_uri=https%3A%2F%2Fpay.example.com%2Fpay%2Foauth%3Ftrade_no%3D1%26a%3Db" +
		"&response_type=code&scope=snsapi_base&state=st+ate%2F1#wechat_redirect"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// 微信要求的参数顺序。
	order := []string{"appid=", "&redirect_uri=", "&response_type=", "&scope=", "&state="}
	pos := -1
	for _, k := range order {
		i := strings.Index(got, k)
		if i <= pos {
			t.Fatalf("参数 %s 的顺序不正确", k)
		}
		pos = i
	}
	u, err := url.Parse(got)
	if err != nil || u.Fragment != "wechat_redirect" || u.Query().Get("redirect_uri") != "https://pay.example.com/pay/oauth?trade_no=1&a=b" {
		t.Errorf("链接解析结果不正确: %v %v", u, err)
	}
	custom := Client{OpenBase: "https://wx-proxy.example.com/"}.AuthorizeURL(testAppID, "https://pay.example.com/", "s")
	if !strings.HasPrefix(custom, "https://wx-proxy.example.com/connect/oauth2/authorize?") {
		t.Errorf("自定义地址未生效: %s", custom)
	}
}

func server(t *testing.T, h http.HandlerFunc) (Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return Client{APIBase: srv.URL}, srv
}

func TestCodeToOpenID(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		status   int
		want     string
		wantCode int
		wantErr  string
	}{
		{name: "成功", body: `{"access_token":"at","expires_in":7200,"refresh_token":"rt","openid":"oTestOpenid0001","scope":"snsapi_base"}`, want: "oTestOpenid0001"},
		{name: "code 无效", body: `{"errcode":40029,"errmsg":"invalid code"}`, wantCode: 40029},
		{name: "code 已使用", body: `{"errcode":40163,"errmsg":"code been used"}`, wantCode: 40163},
		{name: "没有 openid", body: `{}`, wantErr: "未返回 openid"},
		{name: "非 JSON", body: `<html>`, wantErr: "解析失败"},
		{name: "HTTP 错误", body: `oops`, status: http.StatusBadGateway, wantErr: "HTTP 502"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotQuery url.Values
			var gotPath string
			c, srv := server(t, func(w http.ResponseWriter, r *http.Request) {
				gotQuery, gotPath = r.URL.Query(), r.URL.Path
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				io.WriteString(w, tc.body)
			})
			openid, err := c.CodeToOpenID(context.Background(), srv.Client(), testAppID, testSecret, "CODE123")
			if gotPath != "/sns/oauth2/access_token" || gotQuery.Get("appid") != testAppID || gotQuery.Get("secret") != testSecret ||
				gotQuery.Get("code") != "CODE123" || gotQuery.Get("grant_type") != "authorization_code" {
				t.Errorf("请求不正确: %s %v", gotPath, gotQuery)
			}
			switch {
			case tc.wantCode != 0:
				var we *Error
				if !errors.As(err, &we) || we.Code != tc.wantCode {
					t.Fatalf("err = %v", err)
				}
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v", err)
				}
			default:
				if err != nil || openid != tc.want {
					t.Fatalf("openid = %q err = %v", openid, err)
				}
			}
			if err != nil && strings.Contains(err.Error(), testSecret) {
				t.Errorf("错误信息泄露了 appsecret: %v", err)
			}
		})
	}
}

func TestCode2Session(t *testing.T) {
	c, srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/sns/jscode2session" || q.Get("js_code") == "" || q.Get("secret") != testSecret {
			t.Errorf("请求不正确: %s %v", r.URL.Path, q)
		}
		if q.Get("js_code") == "bad" {
			io.WriteString(w, `{"errcode":40029,"errmsg":"invalid code"}`)
			return
		}
		io.WriteString(w, `{"openid":"oMiniOpenid0001","session_key":"c2Vzc2lvbmtleQ==","unionid":"uTest0001"}`)
	})
	s, err := c.Code2Session(context.Background(), srv.Client(), testAppID, testSecret, "JSCODE")
	if err != nil || s.OpenID != "oMiniOpenid0001" || s.SessionKey != "c2Vzc2lvbmtleQ==" || s.UnionID != "uTest0001" {
		t.Fatalf("s = %+v err = %v", s, err)
	}
	var we *Error
	if _, err := c.Code2Session(context.Background(), srv.Client(), testAppID, testSecret, "bad"); !errors.As(err, &we) || we.Code != 40029 {
		t.Fatalf("err = %v", err)
	}
}

func TestInputValidation(t *testing.T) {
	ctx := context.Background()
	if _, err := CodeToOpenID(ctx, nil, "", testSecret, "c"); err == nil {
		t.Error("缺 appid 应报错")
	}
	if _, err := CodeToOpenID(ctx, nil, testAppID, testSecret, ""); err == nil {
		t.Error("缺 code 应报错")
	}
	if _, err := Code2Session(ctx, nil, testAppID, "", "c"); err == nil {
		t.Error("缺 secret 应报错")
	}
}

func TestErrorsNeverLeakSecret(t *testing.T) {
	// 超时：标准库的错误文本带完整 URL（含 secret），必须被剥掉。
	c, srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(300 * time.Millisecond):
		case <-r.Context().Done():
		}
	})
	hc := srv.Client()
	hc.Timeout = 30 * time.Millisecond
	_, err := c.CodeToOpenID(context.Background(), hc, testAppID, testSecret, "CODE")
	if err == nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("应为超时错误: %v", err)
	}
	if strings.Contains(err.Error(), testSecret) || strings.Contains(err.Error(), "secret=") {
		t.Errorf("超时错误泄露了 appsecret: %v", err)
	}

	// 连接被拒绝。
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	_, err = Client{APIBase: deadURL}.Code2Session(context.Background(), nil, testAppID, testSecret, "CODE")
	if err == nil || strings.Contains(err.Error(), testSecret) {
		t.Errorf("err = %v", err)
	}

	// context 取消。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c.CodeToOpenID(ctx, srv.Client(), testAppID, testSecret, "CODE")
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), testSecret) {
		t.Errorf("err = %v", err)
	}
}

func TestOversizedResponse(t *testing.T) {
	c, srv := server(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"openid":"`+strings.Repeat("a", maxBody)+`"}`)
	})
	if _, err := c.CodeToOpenID(context.Background(), srv.Client(), testAppID, testSecret, "CODE"); err == nil || !strings.Contains(err.Error(), "过大") {
		t.Fatalf("err = %v", err)
	}
}
