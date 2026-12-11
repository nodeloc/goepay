package admin_test

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 回归（安全审查 C1）：登录邮箱、手机号、签名方式属于商户安全设置。只有 merchant.edit 的管理员不能再把商户的
// 登录邮箱改成自己的（然后走公开的找回密码流程接管商户），也不能把「仅 RSA」降回允许 MD5 签名。
// 修复前 editor 的这三个请求全部成功。
func TestMerchantIdentityFieldsAreSecurity(t *testing.T) {
	e := setup(t)
	_, pub, err := sign.GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	phone := "13800000001"
	m := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) {
		m.Phone, m.PublicKey, m.KeyType = &phone, pub, model.KeyTypeRSAOnly
	})
	oldEmail := *m.Email
	base := "/merchants/" + id(m.ID)
	token, _, err := e.a.Auth.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: m.ID, Name: "m"})
	if err != nil {
		t.Fatal(err)
	}
	live := func() bool {
		_, err := e.a.Auth.GetSession(e.ctx, auth.KindMerchant, token)
		return err == nil
	}

	editor := e.as(e.newAdmin(model.PermMerchantView, model.PermMerchantEdit))
	for _, f := range []map[string]any{
		{"email": "attacker@example.net"}, {"phone": "13900000009"}, {"email": ""}, {"phone": ""}, {"key_type": model.KeyTypeAny},
	} {
		editor.put(base, f).fail(http.StatusForbidden, 0)
		f["admin_password"] = testPassword
		editor.put(base, f).fail(http.StatusForbidden, 0)
	}
	// 原样带上当前值（表单整体提交）、只是大小写不同都不算修改
	editor.put(base, map[string]any{"remark": "普通修改", "email": strings.ToUpper(oldEmail), "phone": phone, "key_type": model.KeyTypeRSAOnly}).ok()
	if got := e.merchant(m.ID); !strings.EqualFold(*got.Email, oldEmail) || *got.Phone != phone || got.KeyType != model.KeyTypeRSAOnly || !live() {
		t.Fatalf("被拒绝的修改不应生效、会话不应受影响：%+v", got)
	}

	// 有 merchant.security：还要本人密码
	secAdmin := e.newAdmin(model.PermMerchantView, model.PermMerchantEdit, model.PermMerchantSecurity)
	sec := e.as(secAdmin)
	sec.put(base, map[string]any{"email": "new-owner@example.net"}).fail(http.StatusUnprocessableEntity, model.CodeReauthFailed)
	sec.put(base, map[string]any{"email": "new-owner@example.net", "admin_password": "wrong-password"}).fail(http.StatusUnprocessableEntity, model.CodeReauthFailed)
	if got := e.merchant(m.ID); !strings.EqualFold(*got.Email, oldEmail) || !live() {
		t.Fatal("密码不对时不应修改")
	}

	// 签名方式降级：要密码；不下线会话（不是登录凭据）
	sec.put(base, map[string]any{"key_type": model.KeyTypeAny, "admin_password": testPassword}).ok()
	if e.merchant(m.ID).KeyType != model.KeyTypeAny || !live() {
		t.Fatal("带密码应能修改签名方式，且不影响商户会话")
	}

	// 改登录邮箱：生效、商户会话全部下线、审计记下打码后的新旧值、发安全告警
	sec.put(base, map[string]any{"email": "new-owner@example.net", "admin_password": testPassword}).ok()
	if got := e.merchant(m.ID); *got.Email != "new-owner@example.net" {
		t.Fatalf("邮箱应已修改：%v", *got.Email)
	}
	if live() {
		t.Fatal("管理员改了登录邮箱后，商户已登录的会话应全部下线")
	}
	sec.put(base, map[string]any{"phone": "13900000002", "admin_password": testPassword}).ok()

	logs := e.audits(secAdmin.ID, "merchant.update")
	if len(logs) != 3 {
		t.Fatalf("应有 3 条修改审计：%d", len(logs))
	}
	all := ""
	for _, l := range logs {
		all += string(l.Detail) + "\n"
	}
	for _, want := range []string{`"security_fields"`, `"key_type"`, `"new": "new****net"`, `"new": "139****002"`, `"old": "138****001"`} {
		if !strings.Contains(all, want) {
			t.Fatalf("审计应包含 %s：%s", want, all)
		}
	}
	for _, leak := range []string{"new-owner@example.net", oldEmail, "13900000002", phone} {
		if strings.Contains(all, leak) {
			t.Fatalf("审计不应出现完整的邮箱 / 手机号 %s：%s", leak, all)
		}
	}
	if ev := e.securityEvents(); len(ev) != 2 || !strings.Contains(ev[0], "登录邮箱") {
		t.Fatalf("改登录邮箱 / 手机号应各登记一条安全告警：%v", ev)
	}

	// 新建商户时由管理员代填邮箱、手机号属于正常业务，不需要安全权限
	editor.post("/merchants", map[string]any{"email": "brand-new@example.com", "phone": "13700000003"}).ok()
}

// ---------------------------------------------------------------- 通道参数

// trustPlugin 是带「接口地址 + 验签公钥 + 条件显示的密钥」的测试插件（mock 通道没有地址类参数）。
type trustPlugin struct{ *mock.Plugin }

func (p trustPlugin) Info() channel.Info {
	info := p.Plugin.Info()
	info.Name, info.Title = "trusttest", "测试通道（带接口地址与验签公钥）"
	info.Inputs = []channel.Input{
		{Key: "api_base", Label: "接口地址", Type: channel.InputText},
		{Key: "public_key", Label: "平台公钥", Type: channel.InputTextarea, Sub: true},
		{Key: "mchid", Label: "商户号", Type: channel.InputText, Sub: true},
		{Key: "sign_type", Label: "签名方式", Type: channel.InputRadio, Default: "0",
			Options: []channel.Option{{Value: "0", Label: "密钥"}, {Value: "1", Label: "证书"}}},
		{Key: "key", Label: "商户密钥", Type: channel.InputText, Required: true, Secret: true, Sub: true},
		{Key: "cert_key", Label: "证书私钥", Type: channel.InputTextarea, Secret: true, ShowIf: "sign_type=1"},
	}
	return info
}

var trustPluginOnce sync.Once

func registerTrustPlugin() {
	trustPluginOnce.Do(func() { channel.Register(trustPlugin{mock.New(channel.Deps{})}) })
}

// 回归（安全审查 C3）：只改接口地址或验签公钥、密钥留空时，不再沿用已保存的密钥——否则有 channel.edit 的人
// 把地址指向自己的服务器，下一笔订单就把上游密钥送了过去；换掉验签公钥则可以伪造支付成功通知。
// 修复前第一个 PUT 直接成功。
func TestChannelSecretReentry(t *testing.T) {
	registerTrustPlugin()
	e := setup(t)
	admin := e.newAdmin(model.PermChannelView, model.PermChannelEdit, model.PermSubChannelView, model.PermSubChannelEdit)
	c := e.as(admin)
	const key1, cert1, key2 = "key-AAAAAAAAAAAAAAAAAAAA", "cert-BBBBBBBBBBBBBBBBBBBB", "key-CCCCCCCCCCCCCCCCCCCC"

	r := c.post("/channels", map[string]any{"pay_type_id": testutil.PayTypeAlipay, "plugin": "trusttest", "name": "带地址的通道", "config": map[string]string{
		"api_base": "https://api.example.com", "public_key": "PUB-1", "mchid": "1900000001", "sign_type": "1", "key": key1, "cert_key": cert1,
	}}).ok().lacks(key1, cert1)
	cid := int64(r.num("channel.id"))
	path := "/channels/" + id(cid)
	if got := r.list("trust_inputs"); len(got) != 2 || got[0] != "api_base" || got[1] != "public_key" {
		t.Fatalf("通道详情应标出信任类输入：%s", r.Raw)
	}
	stored := func() map[string]string {
		cur, err := store.ChannelGet(e.ctx, e.a.Pool, cid)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		if err := e.a.Secret.OpenJSON(cur.Config, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	put := func(cfg map[string]string) *resp { t.Helper(); return c.put(path, map[string]any{"config": cfg}) }

	// 只改地址 / 只改公钥、密钥留空或原样提交掩码：拒绝，并说明要重填哪些
	bad := put(map[string]string{"api_base": "https://evil.example.net"})
	bad.fail(http.StatusBadRequest, 0)
	for _, want := range []string{"接口地址", "商户密钥", "证书私钥"} {
		if !strings.Contains(bad.Msg, want) {
			t.Fatalf("提示应列出改动项与要重填的密钥（缺 %s）：%s", want, bad.Msg)
		}
	}
	put(map[string]string{"public_key": "PUB-EVIL", "key": r.str("config_masked.key")}).fail(http.StatusBadRequest, 0)
	put(map[string]string{"api_base": "https://evil.example.net", "key": key1}).fail(http.StatusBadRequest, 0) // 还差证书私钥
	put(map[string]string{"public_key": ""}).fail(http.StatusBadRequest, 0)                                    // 清空验签公钥也算
	if got := stored(); got["api_base"] != "https://api.example.com" || got["public_key"] != "PUB-1" || got["key"] != key1 || got["cert_key"] != cert1 {
		t.Fatalf("被拒绝的修改不应生效：%v", got)
	}

	// 与地址、公钥无关的修改照旧：密钥留空表示不变
	put(map[string]string{"mchid": "1900000002", "api_base": "https://api.example.com", "public_key": "PUB-1"}).ok()
	put(map[string]string{"api_base": ""}).ok() // 清空地址 = 回到插件内置的官方地址，不需要重填
	put(map[string]string{"api_base": "https://api.example.com", "key": key1, "cert_key": cert1}).ok()

	// 把密钥一并重填：可以改
	put(map[string]string{"api_base": "https://api2.example.com", "public_key": "PUB-2", "key": key2, "cert_key": cert1}).ok().lacks(key2, cert1)
	if got := stored(); got["api_base"] != "https://api2.example.com" || got["public_key"] != "PUB-2" || got["key"] != key2 || got["cert_key"] != cert1 || got["mchid"] != "1900000002" {
		t.Fatalf("重填密钥后的修改应生效：%v", got)
	}
	// 当前不显示的密钥（签名方式改成「密钥」后证书私钥不再显示）没法重填：直接清掉，而不是悄悄留着
	put(map[string]string{"sign_type": "0", "public_key": "PUB-3", "key": key2}).ok()
	if got := stored(); got["public_key"] != "PUB-3" || got["key"] != key2 || got["cert_key"] != "" {
		t.Fatalf("不显示的密钥应被清除：%v", got)
	}

	// 地址格式：必须是 http(s) 完整地址，不能带用户名密码；生产环境必须 https
	put(map[string]string{"api_base": "api.example.com", "key": key2}).fail(http.StatusBadRequest, 0)
	put(map[string]string{"api_base": "https://user:pass@api.example.com", "key": key2}).fail(http.StatusBadRequest, 0)
	put(map[string]string{"api_base": "http://127.0.0.1:18080", "key": key2}).ok() // 开发 / 测试环境允许 http
	e.a.Cfg.Env = config.EnvProd
	put(map[string]string{"api_base": "http://api.example.com", "key": key2}).fail(http.StatusBadRequest, 0)
	put(map[string]string{"mchid": "1900000003"}).fail(http.StatusBadRequest, 0) // 已保存的 http 地址在生产环境保存时同样被拦下
	put(map[string]string{"api_base": "https://api.example.com", "key": key2}).ok()
	e.a.Cfg.Env = config.EnvTest

	// 子通道：商户自有的验签公钥变化时，同样要重填子通道里已保存的密钥。
	// 只有商户直清通道的子通道能填商户自己的收款凭证（平台代收通道下只能填标识，见 trade 包 TestSubChannelCredentialOverride*）
	c.put(path, map[string]any{"mode": model.ChannelModeDirect}).ok()
	m := testutil.NewMerchant(t, e.a.Pool)
	const subKey = "sub-key-DDDDDDDDDDDDDDDD"
	s := c.post("/sub-channels", map[string]any{"channel_id": cid, "merchant_id": m.ID, "name": "自有商户号",
		"config": map[string]string{"public_key": "SUB-PUB-1", "mchid": "1900000009", "key": subKey}}).ok().lacks(subKey)
	sub := "/sub-channels/" + id(int64(s.num("sub_channel.id")))
	c.put(sub, map[string]any{"config": map[string]string{"public_key": "SUB-PUB-EVIL"}}).fail(http.StatusBadRequest, 0)
	c.put(sub, map[string]any{"config": map[string]string{"mchid": "1900000010"}}).ok()
	if got := c.put(sub, map[string]any{"config": map[string]string{"public_key": "SUB-PUB-2", "key": subKey}}).ok(); got.str("sub_channel.config.public_key") != "SUB-PUB-2" {
		t.Fatalf("重填密钥后子通道的公钥应可修改：%s", got.Raw)
	}
}

// 回归（安全审查 C3）：微信公众号 / 小程序换 AppID 时不能沿用旧的 AppSecret。
func TestWxAccountAppIDNeedsSecret(t *testing.T) {
	e := setup(t)
	c := e.as(e.newAdmin(model.PermChannelView, model.PermChannelEdit))
	const secret = "wx-secret-AAAAAAAAAAAAAAAAAAAA"
	r := c.post("/wx-accounts", map[string]any{"kind": 0, "name": "公众号", "appid": "wx0000000000000001", "appsecret": secret, "status": 1}).ok().lacks(secret)
	path := "/wx-accounts/" + id(int64(r.num("id")))
	c.put(path, map[string]any{"name": "公众号 B"}).ok()
	c.put(path, map[string]any{"appid": "wx0000000000000001"}).ok() // 原样提交
	bad := c.put(path, map[string]any{"appid": "wx0000000000000002"})
	bad.fail(http.StatusBadRequest, 0)
	if !strings.Contains(bad.Msg, "AppSecret") {
		t.Fatalf("应提示重新填写 AppSecret：%s", bad.Msg)
	}
	c.put(path, map[string]any{"appid": "wx0000000000000002", "appsecret": "wx-secret-BBBBBBBBBBBBBBBBBBBB"}).ok()
}

// 回归（安全审查 C3）：测试订单付成功后会给收款商户入账，收款商户不能由 channel.edit 随便指定。
// 修复前任何有 channel.edit 的管理员都能指定任意商户、最高 1000 元。
func TestChannelTestMerchantRestricted(t *testing.T) {
	e := setup(t)
	testM, other := testutil.NewMerchant(t, e.a.Pool), testutil.NewMerchant(t, e.a.Pool)
	ch := e.mockChannel(map[string]string{"secret": "notify-secret-EEEEEEEEEEEEEEEE"})
	path := "/channels/" + id(ch.ID) + "/test"
	su, _ := e.super()
	op := e.as(e.newAdmin(model.PermChannelView, model.PermChannelEdit))

	// 没有配置测试商户：普通管理员不能发起；超管必须明确指定
	op.post(path, map[string]any{"merchant_id": other.ID}).fail(http.StatusUnprocessableEntity, 0)
	op.post(path, nil).fail(http.StatusUnprocessableEntity, 0)
	su.post(path, nil).fail(http.StatusUnprocessableEntity, 0)
	if r := su.post(path, map[string]any{"merchant_id": other.ID, "amount": "0.10"}).ok(); e.order(r.str("trade_no")).MerchantID != other.ID {
		t.Fatalf("超管指定商户的测试订单不符：%s", r.Raw)
	}

	// 配置了测试商户（仅超管可改）：只能记到它名下，超管也不例外
	if d, _ := sysconf.Lookup(sysconf.KeyTestPayMerchantID); !d.SuperOnly {
		t.Fatal("测试支付收款商户应为仅超管可改")
	}
	e.conf(map[string]string{sysconf.KeyTestPayMerchantID: id(testM.ID)})
	op.post(path, map[string]any{"merchant_id": other.ID}).fail(http.StatusUnprocessableEntity, 0)
	su.post(path, map[string]any{"merchant_id": other.ID}).fail(http.StatusUnprocessableEntity, 0)
	for _, body := range []map[string]any{nil, {"merchant_id": testM.ID}} {
		if r := op.post(path, body).ok(); e.order(r.str("trade_no")).MerchantID != testM.ID {
			t.Fatalf("测试订单应记到测试商户名下：%s", r.Raw)
		}
	}
	op.post(path, map[string]any{"amount": "1000.01"}).fail(http.StatusBadRequest, 0)
}

// ---------------------------------------------------------------- 系统设置与定时任务

// 回归（安全审查 C4）：站点地址、发件人、审计保留期、资金与登录方式开关只有超级管理员能改；站点地址按 URL 校验；
// 操作日志至少保留 90 天。修复前有 system.config 的普通管理员可以把 site_url 指到任意地址、把日志保留期改成 1 天。
func TestSettingsHardening(t *testing.T) {
	e := setup(t)
	su, suAdmin := e.super()
	conf := e.as(e.newAdmin(model.PermSystemConfig))
	save := func(c *client, k string, v any) *resp {
		t.Helper()
		return c.put("/settings", map[string]any{"values": map[string]any{k: v}})
	}

	superOnly := []string{
		sysconf.KeySiteURL, sysconf.KeySMTPFrom, sysconf.KeyCleanupLogDays, sysconf.KeyTransferOpen, sysconf.KeyKeyLoginOpen,
		sysconf.KeyTestPayOpen, sysconf.KeyTestPayMerchantID,
		"transfer_channel_alipay", "transfer_channel_wxpay", "transfer_channel_bank",
		"inner_transfer_open", "invite_open", "invite_rate_bp", "invite_base", "invite_cap_profit", "invite_cap_amount", "invite_group_rate_bp",
		"ps_max_rate", "ps_merchant_receiver", "ps_refund_on_return_fail",
	}
	for _, k := range superOnly {
		d, ok := sysconf.Lookup(k)
		if !ok || !d.SuperOnly {
			t.Errorf("%s 应标记为 SuperOnly（%v）", k, ok)
		}
	}
	for k, v := range map[string]any{
		sysconf.KeySiteURL: "https://pay.attacker.example.net", sysconf.KeySMTPFrom: "attacker@example.net", sysconf.KeyCleanupLogDays: 3650,
		sysconf.KeyTransferOpen: true, sysconf.KeyKeyLoginOpen: true, sysconf.KeyTestPayMerchantID: 1, "ps_max_rate": 100, "invite_rate_bp": "50.00",
	} {
		save(conf, k, v).fail(http.StatusForbidden, 0)
		conf.del("/settings/"+k).fail(http.StatusForbidden, 0)
	}
	if e.a.Conf.GetString(e.ctx, sysconf.KeySiteURL) != "" || e.a.Conf.GetString(e.ctx, sysconf.KeySMTPFrom) != "" {
		t.Fatal("被拒绝的修改不应生效")
	}
	save(conf, sysconf.KeySiteName, "示例支付").ok() // 普通项不受影响

	// 站点地址：必须是完整的 http(s) 地址，不能带用户名密码、查询参数、片段
	for _, bad := range []string{
		"pay.example.com", "//pay.example.com", "javascript:alert(1)", "ftp://pay.example.com", "https://", "https://user:pw@pay.example.com",
		"https://pay.example.com/?next=1", "https://pay.example.com/#x", "https://pay.example.com//evil", "https://pay .example.com", `https://pay.example.com\@evil.example.net`,
	} {
		if r := save(su, sysconf.KeySiteURL, bad); r.Status != http.StatusBadRequest {
			t.Errorf("站点地址 %q 应被拒绝：HTTP %d %s", bad, r.Status, r.Msg)
		}
	}
	save(su, sysconf.KeySiteURL, "http://pay.example.com:8080/base/").ok()
	if got := e.a.Conf.GetString(e.ctx, sysconf.KeySiteURL); got != "http://pay.example.com:8080/base" {
		t.Fatalf("站点地址应去掉结尾的斜杠后保存：%q", got)
	}
	// 生产环境必须 https
	e.a.Cfg.Env = config.EnvProd
	save(su, sysconf.KeySiteURL, "http://pay.example.com").fail(http.StatusBadRequest, 0)
	save(su, sysconf.KeySiteURL, "https://pay.example.com").ok()
	e.a.Cfg.Env = config.EnvTest
	// 改站点地址通知全体管理员；审计记下新值
	if ev := e.securityEvents(); len(ev) != 2 || !strings.Contains(ev[0], "站点地址") {
		t.Fatalf("修改站点地址应登记安全告警：%v", ev)
	}
	if logs := e.audits(suAdmin.ID, "system.config.update"); len(logs) != 2 || !strings.Contains(string(logs[1].Detail), "https://pay.example.com") {
		t.Fatalf("修改站点地址应写审计：%+v", logs)
	}

	// 操作日志保留期：下限 90 天；其它清理项不变
	save(su, sysconf.KeyCleanupLogDays, 30).fail(http.StatusBadRequest, 0)
	save(su, sysconf.KeyCleanupLogDays, 90).ok()
	save(su, sysconf.KeyCleanupNotifyDays, 7).ok()
	save(conf, sysconf.KeyCleanupNotifyDays, 14).ok()
	// 以前（或导入、直接改库）存下的更小的值按 90 天执行，设置页显示的也是实际生效的值
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE sys_config SET v = '1' WHERE k = $1`, sysconf.KeyCleanupLogDays); err != nil {
		t.Fatal(err)
	}
	e.a.Conf.Invalidate(e.ctx)
	if got := e.a.Conf.GetInt(e.ctx, sysconf.KeyCleanupLogDays); got != 90 {
		t.Fatalf("存量的过小保留期应按下限执行：%d", got)
	}
	shown := ""
	for _, grp := range conf.get("/settings").ok().list("groups") {
		for _, it := range grp.(map[string]any)["items"].([]any) {
			if row := it.(map[string]any); row["key"] == sysconf.KeyCleanupLogDays {
				shown, _ = row["value"].(string)
				if row["super_only"] != true {
					t.Fatal("设置列表应给出 super_only 标记")
				}
			}
		}
	}
	if shown != "90" {
		t.Fatalf("设置页应显示实际生效的保留期：%q", shown)
	}
}

// 回归（安全审查 C4）：停用任务、改间隔仅超级管理员；清理类任务（会删数据）的手动运行同样仅超管且要二次验证。
// 修复前有 system.config 的管理员可以停掉对账 / 清理任务，或把日志保留期调低后立刻手动跑一次清理。
func TestJobsSuperOnlyAndDestructiveRun(t *testing.T) {
	e := setup(t)
	for _, name := range []string{"cleanup", "messaging_clean", "reconcile"} {
		if err := store.JobEnsure(e.ctx, e.a.Pool, name, "测试任务 "+name, 3600); err != nil {
			t.Fatal(err)
		}
	}
	su, suAdmin := e.super()
	conf := e.as(e.newAdmin(model.PermSystemConfig))

	conf.get("/jobs").ok()
	conf.put("/jobs/reconcile", map[string]any{"enabled": false}).fail(http.StatusForbidden, 0)
	conf.put("/jobs/cleanup", map[string]any{"interval_seconds": 5}).fail(http.StatusForbidden, 0)
	conf.post("/jobs/cleanup/run", nil).fail(http.StatusForbidden, 0)
	conf.post("/jobs/messaging_clean/run", nil).fail(http.StatusForbidden, 0)
	conf.sudo().post("/jobs/cleanup/run", nil).fail(http.StatusForbidden, 0)
	conf.post("/jobs/reconcile/run", nil).ok() // 非清理类任务照旧
	if j, err := store.JobGet(e.ctx, e.a.Pool, "reconcile"); err != nil || !j.Enabled {
		t.Fatalf("被拒绝的停用不应生效：%v", err)
	}

	e.dropGrace()
	su.put("/jobs/reconcile", map[string]any{"enabled": false}).needReauth()
	su.post("/jobs/cleanup/run", nil).needReauth()
	su.post("/jobs/reconcile/run", nil).ok()
	su.sudo().post("/jobs/cleanup/run", nil).ok()
	su.put("/jobs/reconcile", map[string]any{"enabled": false}).ok() // 宽限期内
	if len(e.audits(suAdmin.ID, "job.run")) != 2 || len(e.audits(suAdmin.ID, "job.update")) != 1 {
		t.Fatal("任务操作应写审计")
	}
}

// ---------------------------------------------------------------- 审计与字典

// 回归（安全审查 C6）：审计写不进去时，高危操作不再「悄悄成功」。
//   - 处理函数自己写库的（管理员管理、商户资料）：审计与改动同一事务，审计失败则改动回滚；
//   - 由 service 在自己的事务里完成的（调账、系统设置等）：动作已发生，但接口返回 500 并明确告知，
//     不会给操作者一个看不出异常的成功响应。
//
// 修复前这些请求全部返回成功，只在服务器日志里留一行告警。
func TestAuditFailClosed(t *testing.T) {
	e := setup(t)
	c, _ := e.super()
	m := testutil.NewMerchant(t, e.a.Pool)
	target := e.newAdmin(model.PermOrderView)
	// 让审计表写不进去（只影响本测试的独立 schema）
	if _, err := e.a.Pool.Exec(e.ctx, `ALTER TABLE audit_logs RENAME TO audit_logs_broken`); err != nil {
		t.Fatal(err)
	}

	// 同事务：不生效
	r := c.sudo().post("/admins", map[string]any{"username": "ops_user", "password": "Passw0rd-new-1"})
	r.fail(http.StatusInternalServerError, 0)
	if !strings.Contains(r.Msg, "未生效") {
		t.Fatalf("应说明操作未生效：%s", r.Msg)
	}
	if n, err := store.AdminCount(e.ctx, e.a.Pool, false); err != nil || n != 2 {
		t.Fatalf("审计失败时不应新增管理员：%d %v", n, err)
	}
	c.sudo().put("/admins/"+id(target.ID), map[string]any{"is_super": true}).fail(http.StatusInternalServerError, 0)
	c.sudo().post("/admins/"+id(target.ID)+"/reset-password", map[string]any{"password": "Passw0rd-new-2"}).fail(http.StatusInternalServerError, 0)
	c.sudo().post("/admins/"+id(target.ID)+"/reset-totp", nil).fail(http.StatusInternalServerError, 0)
	c.sudo().del("/admins/"+id(target.ID)).fail(http.StatusInternalServerError, 0)
	if got, err := store.AdminGet(e.ctx, e.a.Pool, target.ID); err != nil || got.IsSuper || got.PasswordHash != target.PasswordHash {
		t.Fatalf("审计失败时不应改动 / 删除管理员：%+v %v", got, err)
	}
	c.put("/merchants/"+id(m.ID), map[string]any{"remark": "没有审计就不改"}).fail(http.StatusInternalServerError, 0)
	if e.merchant(m.ID).Remark != "" {
		t.Fatal("审计失败时商户资料不应被修改")
	}

	// 兜底：动作在 service 的事务里已经完成，但不报成功
	r = c.post("/merchants/"+id(m.ID)+"/balance", map[string]any{"direction": model.DirIncome, "amount": "1.00", "remark": "x"})
	r.fail(http.StatusInternalServerError, 0)
	if !strings.Contains(r.Msg, "操作日志写入失败") || strings.Contains(string(r.Raw), `"balance"`) {
		t.Fatalf("应明确告知审计失败，且不带成功响应的内容：%s", r.Raw)
	}
	c.put("/settings", map[string]any{"values": map[string]any{sysconf.KeySiteName: "示例支付"}}).fail(http.StatusInternalServerError, 0)

	// 恢复后一切照常
	if _, err := e.a.Pool.Exec(e.ctx, `ALTER TABLE audit_logs_broken RENAME TO audit_logs`); err != nil {
		t.Fatal(err)
	}
	c.sudo().post("/admins", map[string]any{"username": "ops_user", "password": "Passw0rd-new-1"}).ok()
	c.put("/merchants/"+id(m.ID), map[string]any{"remark": "有审计"}).ok()
}

// 回归（安全审查 C6）：商户下拉字典只给确实需要选商户的权限；只有风控、投诉、仪表盘之类权限的管理员拿不到。
func TestDictMerchantsPermission(t *testing.T) {
	e := setup(t)
	testutil.NewMerchant(t, e.a.Pool)
	for _, p := range []string{model.PermMerchantView, model.PermOrderView, model.PermMerchantBalance, model.PermSettleView, model.PermTransferView} {
		if r := e.as(e.newAdmin(p)).get("/dict/merchants").ok(); len(r.list("items")) != 1 {
			t.Errorf("%s 应能读取商户字典：%s", p, r.Raw)
		}
	}
	for _, p := range []string{model.PermRiskManage, model.PermDashboardView, model.PermComplaintView, model.PermSystemConfig, model.PermChannelView, model.PermSystemLog} {
		if r := e.as(e.newAdmin(p)).get("/dict/merchants"); r.Status != http.StatusForbidden {
			t.Errorf("只有 %s 的管理员不应读取商户字典：HTTP %d %s", p, r.Status, r.Raw)
		}
	}
}
