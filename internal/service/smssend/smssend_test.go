package smssend_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/smssend"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

type env struct {
	t    *testing.T
	ctx  context.Context
	conf *sysconf.Service
	svc  *smssend.Service
	cfg  *config.Config

	mu    sync.Mutex
	reply string
	reqs  []string // 假服务商收到的短信内容（c 参数）
}

func setup(t *testing.T) *env {
	t.Helper()
	pool := testutil.NewDB(t)
	c := testutil.NewRedis(t)
	box := testutil.NewSecret(t)
	conf := sysconf.New(sysconf.Deps{Pool: pool, Cache: c, Secret: box})
	e := &env{t: t, ctx: testutil.Ctx(t), conf: conf, cfg: &config.Config{Env: config.EnvTest}, reply: "0"}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		e.reqs = append(e.reqs, r.URL.Query().Get("m")+"|"+r.URL.Query().Get("c"))
		reply := e.reply
		e.mu.Unlock()
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	e.svc = smssend.New(smssend.Deps{Pool: pool, Cache: c, Secret: box, Conf: conf, Cfg: e.cfg, HTTP: srv.Client()})
	e.svc.SetEndpoint(srv.URL + "/sms")
	return e
}

func (e *env) set(kv map[string]string) {
	e.t.Helper()
	if err := e.conf.SetMany(e.ctx, kv); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) configure() {
	e.set(map[string]string{
		sysconf.KeySMSProvider: "smsbao", sysconf.KeySMSKeyID: "demo-user", sysconf.KeySMSKeySecret: "demo-secret",
		sysconf.KeySMSSignName: "示例支付", sysconf.KeySMSTplCode: "您的验证码是{code}，5 分钟内有效。",
		sysconf.KeySMSTplLogin: "登录验证码{code}。",
	})
}

func (e *env) sent() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.reqs...)
}

func status(err error) int {
	if be, ok := model.AsBizError(err); ok {
		return be.HTTPStatus
	}
	return 0
}

// 未配置：非生产环境可用（验证码写日志、不外呼）；生产环境拒绝。
func TestNotConfigured(t *testing.T) {
	e := setup(t)
	if e.svc.Ready(e.ctx) {
		t.Fatal("未配置时 Ready 应为 false")
	}
	if err := e.svc.Available(e.ctx); err != nil {
		t.Fatalf("非生产环境未配置时应当可用（写日志）：%v", err)
	}
	if err := e.svc.SendCode(e.ctx, smssend.CodeInput{Phone: "13800000001", Scene: smssend.SceneRegister, Code: "123456"}); err != nil {
		t.Fatal(err)
	}
	if len(e.sent()) != 0 {
		t.Fatal("未配置时不应外呼")
	}
	if _, err := e.svc.Test(e.ctx, "13800000001", "", "192.0.2.1"); status(err) != 422 {
		t.Fatalf("未配置时测试发送应被拒绝：%v", err)
	}
	e.cfg.Env = config.EnvProd
	if err := e.svc.Available(e.ctx); status(err) != 503 {
		t.Fatalf("生产环境未配置应返回 503：%v", err)
	}
	if err := e.svc.SendCode(e.ctx, smssend.CodeInput{Phone: "13800000001", Scene: smssend.SceneRegister, Code: "123456"}); status(err) != 503 {
		t.Fatalf("生产环境未配置应返回 503：%v", err)
	}
	// 配置了服务商但没有模板：同样不可用
	e.set(map[string]string{sysconf.KeySMSProvider: "smsbao", sysconf.KeySMSKeyID: "u", sysconf.KeySMSKeySecret: "p"})
	if err := e.svc.Available(e.ctx); status(err) != 503 {
		t.Fatalf("缺少模板应返回 503：%v", err)
	}
}

// 发送成功 / 失败都写发送记录：手机号遮挡，可按完整手机号检索，记录里没有验证码。
func TestSendAndLogs(t *testing.T) {
	e := setup(t)
	e.configure()
	if !e.svc.Ready(e.ctx) {
		t.Fatal("配置完成后 Ready 应为 true")
	}
	if err := e.svc.SendCode(e.ctx, smssend.CodeInput{Phone: "13800000001", Scene: smssend.SceneLogin, Code: "246810", IP: "192.0.2.1", MerchantID: 7}); err != nil {
		t.Fatalf("发送失败：%v", err)
	}
	if err := e.svc.SendCode(e.ctx, smssend.CodeInput{Phone: "13800000002", Scene: smssend.SceneReset, Code: "135790"}); err != nil {
		t.Fatalf("发送失败：%v", err)
	}
	got := e.sent()
	if len(got) != 2 || got[0] != "13800000001|【示例支付】登录验证码246810。" || got[1] != "13800000002|【示例支付】您的验证码是135790，5 分钟内有效。" {
		t.Fatalf("外呼内容不符（场景模板优先，其次通用模板）：%q", got)
	}
	// 服务商拒绝
	e.mu.Lock()
	e.reply = "41"
	e.mu.Unlock()
	if err := e.svc.SendCode(e.ctx, smssend.CodeInput{Phone: "13800000001", Scene: smssend.SceneBind, Code: "111222"}); status(err) != 502 {
		t.Fatalf("服务商拒绝应返回 502：%v", err)
	}
	if err := e.svc.SendCode(e.ctx, smssend.CodeInput{Phone: "12345", Scene: smssend.SceneBind, Code: "111222"}); status(err) != 400 {
		t.Fatalf("非法手机号应返回 400：%v", err)
	}

	logs, total, err := e.svc.Logs(e.ctx, smssend.LogFilter{}, store.Page{})
	if err != nil || total != 3 {
		t.Fatalf("发送记录数量不符：%d %v", total, err)
	}
	for _, l := range logs {
		if strings.Contains(l.PhoneMask, "0000000") || !strings.Contains(l.PhoneMask, "****") {
			t.Fatalf("手机号没有遮挡：%q", l.PhoneMask)
		}
		for _, code := range []string{"246810", "135790", "111222"} {
			if strings.Contains(l.Error+l.TemplateID+l.RequestID, code) {
				t.Fatalf("发送记录里出现了验证码：%+v", l)
			}
		}
	}
	byPhone, n, err := e.svc.Logs(e.ctx, smssend.LogFilter{Phone: "13800000001"}, store.Page{})
	if err != nil || n != 2 {
		t.Fatalf("按手机号检索不符：%d %v", n, err)
	}
	var failed int
	for _, l := range byPhone {
		if l.Status == model.SMSFailed {
			failed++
			if l.Error == "" || l.Scene != smssend.SceneBind {
				t.Fatalf("失败记录不完整：%+v", l)
			}
		}
	}
	if failed != 1 {
		t.Fatalf("应有 1 条失败记录，实际 %d", failed)
	}
	if st := e.svc.GetStatus(e.ctx); st.TodaySent != 2 || st.Provider != "smsbao" || !st.Ready || len(st.Providers) < 3 {
		t.Fatalf("状态不符：%+v", st)
	}

	// 后台测试发送：服务商拒绝时也返回记录（带原因）
	l, err := e.svc.Test(e.ctx, "13800000003", smssend.SceneLogin, "192.0.2.9")
	if err != nil || l == nil || l.Status != model.SMSFailed || l.Scene != smssend.SceneTest {
		t.Fatalf("测试发送结果不符：%+v %v", l, err)
	}
	e.mu.Lock()
	e.reply = "0"
	e.mu.Unlock()
	l, err = e.svc.Test(e.ctx, "13800000003", "", "192.0.2.9")
	if err != nil || l.Status != model.SMSSent {
		t.Fatalf("测试发送失败：%+v %v", l, err)
	}
}

// 日上限：同一手机号、同一 IP、全站。
func TestReserveQuota(t *testing.T) {
	e := setup(t)
	e.configure()
	e.set(map[string]string{sysconf.KeySMSPhoneDailyLimit: "2", sysconf.KeySMSIPDailyLimit: "3", sysconf.KeySMSDailyLimit: "2"})

	// 手机号上限 2
	for i := 0; i < 2; i++ {
		if err := e.svc.Reserve(e.ctx, "13800000001", ""); err != nil {
			t.Fatalf("第 %d 次不应被拒绝：%v", i+1, err)
		}
	}
	if err := e.svc.Reserve(e.ctx, "13800000001", ""); status(err) != 429 {
		t.Fatalf("超过手机号日上限应返回 429：%v", err)
	}
	// IP 上限 3（换不同号码）
	for i, p := range []string{"13800000011", "13800000012", "13800000013"} {
		if err := e.svc.Reserve(e.ctx, p, "192.0.2.50"); err != nil {
			t.Fatalf("第 %d 次不应被拒绝：%v", i+1, err)
		}
	}
	if err := e.svc.Reserve(e.ctx, "13800000014", "192.0.2.50"); status(err) != 429 {
		t.Fatalf("超过 IP 日上限应返回 429：%v", err)
	}
	// 全站上限 2：真正发出 2 条之后拒绝
	for _, p := range []string{"13800000021", "13800000022"} {
		if err := e.svc.SendCode(e.ctx, smssend.CodeInput{Phone: p, Scene: smssend.SceneRegister, Code: "123456"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.Reserve(e.ctx, "13800000023", "192.0.2.51"); status(err) != 429 {
		t.Fatalf("超过全站日上限应返回 429：%v", err)
	}
}
