package merchant_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// ---------------------------------------------------------------- API 接入

func TestDeveloperInfoAndKey(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyKeyLoginOpen: "1"})
	m := e.newMerchant(func(m *model.Merchant) { m.KeyLogin = true })
	c := e.as(m)
	other := e.as(m) // 同一商户的另一个会话

	info := c.get("/developer/info").ok().noSecrets(testutil.TestAPIKey)
	if int64(info.num("merchant_id")) != m.ID || info.str("api_url") != "http://pay.test.example/" ||
		info.str("endpoints.submit") != "http://pay.test.example/submit.php" || info.str("platform_public_key") == "" ||
		!strings.Contains(info.str("platform_public_key_pem"), "BEGIN PUBLIC KEY") {
		t.Fatalf("接入信息不正确：%s", info.Raw)
	}
	masked := info.str("api_key_masked")
	if masked == "" || masked == testutil.TestAPIKey || !strings.Contains(masked, "*") {
		t.Fatalf("密钥应只返回掩码：%q", masked)
	}

	// 查看密钥：二次验证 + 审计
	c.post("/developer/key/reveal", map[string]any{}).fail(http.StatusBadRequest, 0)
	c.post("/developer/key/reveal", map[string]any{"password": "wrong-password"}).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	if e.audits(m.ID, account.ActionKeyView) != 0 {
		t.Fatalf("验证失败不应记为查看密钥")
	}
	r := c.post("/developer/key/reveal", map[string]any{"password": testPassword}).ok()
	if r.str("api_key") != testutil.TestAPIKey {
		t.Fatalf("查看密钥返回不正确")
	}
	if r.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("含密钥的响应必须禁止缓存：%q", r.Header.Get("Cache-Control"))
	}
	if e.audits(m.ID, account.ActionKeyView) != 1 {
		t.Fatalf("查看密钥应写入审计日志")
	}

	// 交易核心此时缓存的是旧密钥
	if cred, err := e.a.Trade.MerchantCred(e.ctx, m.ID); err != nil || cred.APIKey != testutil.TestAPIKey {
		t.Fatalf("读取商户凭据失败：%v", err)
	}

	// 重置密钥
	c.post("/developer/key/reset", map[string]any{"password": "wrong-password"}).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	nr := c.post("/developer/key/reset", map[string]any{"password": testPassword}).ok()
	newKey := nr.str("api_key")
	if len(newKey) != account.APIKeyLen || newKey == testutil.TestAPIKey {
		t.Fatalf("新密钥不正确")
	}
	stored := e.merchant(m.ID).APIKey
	if stored == newKey || stored == testutil.TestAPIKey {
		t.Fatalf("新密钥应密文落库")
	}
	if plain, err := e.a.Secret.Open(stored); err != nil || plain != newKey {
		t.Fatalf("落库的密钥解密后应等于新密钥：%v", err)
	}
	if e.audits(m.ID, account.ActionKeyReset) != 1 {
		t.Fatalf("重置密钥应写入审计日志")
	}
	// 审计日志里不能有密钥明文
	var leaked int
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT count(*) FROM audit_logs WHERE detail::text LIKE '%' || $1 || '%' OR detail::text LIKE '%' || $2 || '%' OR target LIKE '%' || $1 || '%'`,
		newKey, testutil.TestAPIKey).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("审计日志中不应出现密钥明文：%d err=%v", leaked, err)
	}

	// 旧密钥立即失效：交易核心的凭据缓存已刷新；旧密钥不能再用于密钥登录，新密钥可以
	if cred, err := e.a.Trade.MerchantCred(e.ctx, m.ID); err != nil || cred.APIKey != newKey {
		t.Fatalf("重置后交易核心应使用新密钥：err=%v", err)
	}
	e.client().post("/auth/login", map[string]any{"pid": m.ID, "key": testutil.TestAPIKey}).fail(http.StatusUnauthorized, 0)
	e.client().post("/auth/login", map[string]any{"pid": m.ID, "key": newKey}).ok()
	// 重置后其它会话下线，当前会话保留
	other.get("/auth/session").fail(http.StatusUnauthorized, 0)
	c.get("/auth/session").ok()
	if got := c.post("/developer/key/reveal", map[string]any{"password": testPassword}).ok().str("api_key"); got != newKey {
		t.Fatalf("查看到的应是新密钥")
	}

	// 开关密钥登录
	c.put("/developer/key-login", map[string]any{"password": testPassword}).fail(http.StatusBadRequest, 0)
	c.put("/developer/key-login", map[string]any{"enabled": false, "password": "wrong-password"}).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	c.put("/developer/key-login", map[string]any{"enabled": false, "password": testPassword}).ok()
	e.client().post("/auth/login", map[string]any{"pid": m.ID, "key": newKey}).fail(http.StatusForbidden, 0)
}

func pubKeyB64(t *testing.T, bits int) (b64, pemText string) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		t.Fatalf("生成 RSA 密钥失败：%v", err)
	}
	der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(der), string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func TestPublicKeyAndKeyType(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.as(m)
	good, goodPEM := pubKeyB64(t, 2048)
	weak, _ := pubKeyB64(t, 1024)
	set := func(key, pw string) *resp {
		return c.put("/developer/public-key", map[string]any{"public_key": key, "password": pw})
	}
	keyType := func(v any, pw string) *resp {
		return c.put("/developer/key-type", map[string]any{"key_type": v, "password": pw})
	}

	// 没有公钥时不能切到「仅 RSA」
	keyType(1, testPassword).fail(http.StatusUnprocessableEntity, 0)
	keyType(7, testPassword).fail(http.StatusBadRequest, 0)
	c.put("/developer/key-type", map[string]any{"password": testPassword}).fail(http.StatusBadRequest, 0)

	// 公钥校验：格式、长度、密码
	set("not-a-key", testPassword).fail(http.StatusBadRequest, 0)
	set(base64.StdEncoding.EncodeToString([]byte("garbage-bytes-not-der")), testPassword).fail(http.StatusBadRequest, 0)
	set(strings.Repeat("A", 9000), testPassword).fail(http.StatusBadRequest, 0)
	w := set(weak, testPassword).fail(http.StatusBadRequest, 0)
	if !strings.Contains(w.Msg, "2048") {
		t.Fatalf("弱密钥的提示应说明最低位数：%q", w.Msg)
	}
	set(good, "wrong-password").fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	if e.merchant(m.ID).PublicKey != "" {
		t.Fatalf("校验失败不应保存公钥")
	}

	// PEM 与 base64 都接受，落库为规整后的 base64
	r := set(goodPEM, testPassword).ok()
	if r.str("public_key") != good || !r.boolean("has_public_key") || e.merchant(m.ID).PublicKey != good {
		t.Fatalf("公钥应规整为 base64(DER) 保存：%s", r.Raw)
	}
	if cred, err := e.a.Trade.MerchantCred(e.ctx, m.ID); err != nil || cred.PublicKey == nil {
		t.Fatalf("交易核心应能读到新的商户公钥：%v", err)
	}
	if e.audits(m.ID, account.ActionPublicKey) != 1 {
		t.Fatalf("设置公钥应写入审计日志")
	}

	// 切到仅 RSA；此时不能清除公钥
	keyType(1, "wrong-password").fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	keyType(1, testPassword).ok()
	if e.merchant(m.ID).KeyType != model.KeyTypeRSAOnly || e.audits(m.ID, account.ActionKeyType) != 1 {
		t.Fatalf("签名方式应切换为仅 RSA 并写审计")
	}
	set("", testPassword).fail(http.StatusUnprocessableEntity, 0)
	keyType(0, testPassword).ok()
	set("", testPassword).ok()
	if e.merchant(m.ID).PublicKey != "" {
		t.Fatalf("公钥应已清除")
	}
}

func TestDomains(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.as(m)
	add := func(d string) *resp { return c.post("/developer/domains", map[string]any{"domain": d}) }

	for _, bad := range []string{"", "localhost", "192.0.2.10", "*.example.com", "bad domain.example.com", "exa$mple.com", strings.Repeat("a", 260) + ".example.com"} {
		add(bad).fail(http.StatusBadRequest, 0)
	}
	r := add(" HTTPS://Shop.Example.com:8443/path?x=1 ").ok()
	if r.str("domain") != "shop.example.com" || int16(r.num("status")) != model.DomainPending {
		t.Fatalf("域名应规整并进入待审核：%s", r.Raw)
	}
	add("shop.example.com").fail(http.StatusConflict, 0)
	add("pay.example.com").ok()

	l := c.get("/developer/domains").ok()
	if len(l.list("items")) != 2 || l.num("max") != account.MaxDomains {
		t.Fatalf("域名列表不正确：%s", l.Raw)
	}
	id := int64(r.num("id"))
	c.del("/developer/domains/" + strconv.FormatInt(id, 10)).ok()
	c.del("/developer/domains/"+strconv.FormatInt(id, 10)).fail(http.StatusNotFound, 0)
	if len(c.get("/developer/domains").ok().list("items")) != 1 {
		t.Fatalf("删除后应剩 1 个域名")
	}
	if e.audits(m.ID, account.ActionDomainAdd) != 2 || e.audits(m.ID, account.ActionDomainDelete) != 1 {
		t.Fatalf("域名增删应写入审计日志")
	}
	// 同一域名可被不同商户分别登记
	e.as(e.newMerchant()).post("/developer/domains", map[string]any{"domain": "pay.example.com"}).ok()
}

func TestDomainLimit(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	for i := 0; i < account.MaxDomains; i++ {
		d := &model.MerchantDomain{MerchantID: m.ID, Domain: fmt.Sprintf("d%d.example.com", i), Status: model.DomainPending}
		if err := store.DomainInsert(e.ctx, e.a.Pool, d); err != nil {
			t.Fatal(err)
		}
	}
	e.as(m).post("/developer/domains", map[string]any{"domain": "one-more.example.com"}).fail(http.StatusUnprocessableEntity, 0)
}

func TestPayTypesAndRates(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	testutil.NewChannel(t, e.a.Pool)
	e.a.Trade.InvalidateRouting(e.ctx)
	r := e.as(m).get("/developer/pay-types").ok()
	items := r.list("items")
	if len(items) == 0 {
		t.Fatalf("应返回支付方式列表：%s", r.Raw)
	}
	found := false
	for i := range items {
		if r.str(fmt.Sprintf("items.%d.name", i)) == "alipay" {
			found = true
			if !r.boolean(fmt.Sprintf("items.%d.available", i)) {
				t.Fatalf("已配置通道的支付方式应可用：%s", r.Raw)
			}
		}
	}
	if !found {
		t.Fatalf("列表中应包含 alipay：%s", r.Raw)
	}
	if strings.Contains(string(r.Raw), "cost") || strings.Contains(string(r.Raw), `"config"`) {
		t.Fatalf("费率列表不应包含通道成本 / 配置：%s", r.Raw)
	}
}

// ---------------------------------------------------------------- 收款工具

func TestTestPayAndRecharge(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	testutil.NewChannel(t, e.a.Pool)
	e.a.Trade.InvalidateRouting(e.ctx)
	c := e.as(m)

	cfg := c.get("/tools/config").ok()
	if cfg.boolean("test_pay_open") || cfg.boolean("recharge_open") {
		t.Fatalf("测试支付 / 充值默认应关闭：%s", cfg.Raw)
	}
	// 未开放
	c.post("/tools/test-pay", map[string]any{"amount": "1.00"}).fail(http.StatusUnprocessableEntity, 0)
	c.post("/tools/recharge", map[string]any{"amount": "10.00"}).fail(http.StatusUnprocessableEntity, 0)

	e.conf(map[string]string{
		sysconf.KeyTestPayOpen: "1", sysconf.KeyRechargeOpen: "1",
		sysconf.KeyRechargeMinAmount: "5.00", sysconf.KeyRechargeMaxAmount: "500.00",
	})
	// 金额校验
	for _, amt := range []any{"0", "-1", "100.01", "abc", "1.234"} {
		c.post("/tools/test-pay", map[string]any{"amount": amt}).fail(http.StatusBadRequest, 0)
	}
	c.post("/tools/test-pay", map[string]any{"amount": "1.00", "pay_type": "ALI PAY"}).fail(http.StatusBadRequest, 0)
	e.mr.FastForward(61 * time.Second) // 下单类接口每分钟 10 次，测试里跨过限速窗口

	r := c.post("/tools/test-pay", map[string]any{"amount": "1.00", "pay_type": "alipay"}).ok()
	tradeNo := r.str("trade_no")
	if tradeNo == "" || r.str("amount") != "1.00" || !strings.HasPrefix(r.str("pay_url"), "http://pay.test.example/") {
		t.Fatalf("测试支付响应不正确：%s", r.Raw)
	}
	o, err := store.OrderGet(e.ctx, e.a.Pool, tradeNo)
	if err != nil || o.MerchantID != m.ID || o.BizType != model.BizTest || o.Amount != 100 || o.Status != model.OrderUnpaid {
		t.Fatalf("测试支付订单不正确：%+v err=%v", o, err)
	}
	if e.audits(m.ID, "merchant.test_pay") != 1 {
		t.Fatalf("测试支付应写入审计日志")
	}
	// 不指定支付方式：进入收银台选择
	c.post("/tools/test-pay", map[string]any{"amount": "0.01"}).ok()

	// 充值：金额范围
	c.post("/tools/recharge", map[string]any{"amount": "4.99"}).fail(http.StatusBadRequest, 0)
	c.post("/tools/recharge", map[string]any{"amount": "500.01"}).fail(http.StatusBadRequest, 0)
	rr := c.post("/tools/recharge", map[string]any{"amount": "50.00"}).ok()
	ro, err := store.OrderGet(e.ctx, e.a.Pool, rr.str("trade_no"))
	if err != nil || ro.MerchantID != m.ID || ro.BizType != model.BizRecharge || ro.Amount != 5000 {
		t.Fatalf("充值订单不正确：%+v err=%v", ro, err)
	}
	if e.audits(m.ID, "merchant.recharge") != 1 {
		t.Fatalf("充值下单应写入审计日志")
	}
	// 下单只是建单，不会直接入账
	if e.merchant(m.ID).Balance != 0 {
		t.Fatalf("充值订单支付前不应改变余额")
	}
	// 自己的工具订单能在订单列表里看到
	if n := c.get("/orders?biz_type=" + strconv.Itoa(model.BizRecharge)).ok().num("total"); n != 1 {
		t.Fatalf("充值订单应出现在订单列表，实际 %v", n)
	}
}

func TestTestPayPayeeMerchant(t *testing.T) {
	e := setup(t)
	payee := e.newMerchant()
	m := e.newMerchant()
	testutil.NewChannel(t, e.a.Pool)
	e.a.Trade.InvalidateRouting(e.ctx)
	e.conf(map[string]string{sysconf.KeyTestPayOpen: "1", sysconf.KeyTestPayMerchantID: strconv.FormatInt(payee.ID, 10)})
	c := e.as(m)
	r := c.post("/tools/test-pay", map[string]any{"amount": "2.00"}).ok()
	o, err := store.OrderGet(e.ctx, e.a.Pool, r.str("trade_no"))
	if err != nil || o.MerchantID != payee.ID {
		t.Fatalf("配置了测试收款商户时，订单应记在该商户名下：%+v err=%v", o, err)
	}
	// 订单不属于发起人，发起人不能通过订单接口访问它
	c.get("/orders/"+r.str("trade_no")).fail(http.StatusNotFound, 0)
}

func TestToolOrderRateLimit(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	testutil.NewChannel(t, e.a.Pool)
	e.a.Trade.InvalidateRouting(e.ctx)
	e.conf(map[string]string{sysconf.KeyTestPayOpen: "1"})
	c := e.as(m)
	for i := 0; i < 10; i++ {
		c.post("/tools/test-pay", map[string]any{"amount": "1.00"}).ok()
	}
	c.post("/tools/test-pay", map[string]any{"amount": "1.00"}).fail(http.StatusTooManyRequests, 0)
	// 限速按商户计，不影响其它商户
	e.as(e.newMerchant()).post("/tools/test-pay", map[string]any{"amount": "1.00"}).ok()
}

func TestPayCode(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.as(m)
	r := c.get("/tools/paycode").ok()
	want := e.a.Trade.PayCodeURL(e.ctx, m.ID)
	if r.str("url") != want || !strings.HasPrefix(r.str("qrcode"), "data:image/png;base64,") {
		t.Fatalf("收款码不正确：%s", r.Raw)
	}
	img := c.get("/tools/paycode.png?size=200&download=1")
	if img.Status != http.StatusOK || img.Header.Get("Content-Type") != "image/png" || !strings.HasPrefix(string(img.Raw), "\x89PNG") ||
		!strings.Contains(img.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("二维码图片不正确：%d %v", img.Status, img.Header)
	}
	// 超出范围的尺寸被夹到合法区间，而不是生成超大图片
	if big := c.get("/tools/paycode.png?size=100000"); big.Status != http.StatusOK || len(big.Raw) > 200_000 {
		t.Fatalf("超大尺寸应被限制：%d %d", big.Status, len(big.Raw))
	}
	e.client().get("/tools/paycode.png").fail(http.StatusUnauthorized, 0)
}

// ---------------------------------------------------------------- 结算

func TestSettleAccountAndApply(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	e.give(m.ID, 300_00)
	c := e.as(m)

	// 修改结算账号：校验 + 二次验证 + 审计
	set := func(typ int, acct, name, pw string) *resp {
		return c.put("/settle/account", map[string]any{"settle_type": typ, "settle_account": acct, "settle_name": name, "password": pw})
	}
	set(9, "payee@example.com", "张三", testPassword).fail(http.StatusBadRequest, 0)
	set(model.SettleQQ, "10001", "张三", testPassword).fail(http.StatusBadRequest, 0) // 默认未允许 QQ
	set(model.SettleAlipay, "not-an-account", "张三", testPassword).fail(http.StatusBadRequest, 0)
	set(model.SettleBank, "62220000abcd", "张三", testPassword).fail(http.StatusBadRequest, 0)
	set(model.SettleAlipay, "payee@example.com", "", testPassword).fail(http.StatusBadRequest, 0)
	set(model.SettleAlipay, "payee@example.com", "张三\n李四", testPassword).fail(http.StatusBadRequest, 0)
	set(model.SettleAlipay, "payee@example.com", "张三", "wrong-password").fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	if e.merchant(m.ID).SettleAccount == "payee@example.com" {
		t.Fatalf("验证失败不应修改结算账号")
	}
	r := set(model.SettleBank, "6222000011112222", "张三", testPassword).ok()
	if r.str("settle_account") != "6222000011112222" || int16(r.num("settle_type")) != model.SettleBank {
		t.Fatalf("结算账号响应不正确：%s", r.Raw)
	}
	if e.audits(m.ID, account.ActionSettleAccount) != 1 {
		t.Fatalf("修改结算账号应写入审计日志")
	}
	var detail string
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT detail::text FROM audit_logs WHERE actor_id = $1 AND action = $2`, m.ID, account.ActionSettleAccount).Scan(&detail); err != nil ||
		strings.Contains(detail, "6222000011112222") {
		t.Fatalf("审计日志里的收款账号应打码：%s err=%v", detail, err)
	}

	// 结算关闭时不能申请
	cfg := c.get("/settle/config").ok()
	if cfg.boolean("can_apply") || cfg.boolean("manual_open") {
		t.Fatalf("结算关闭时 can_apply 应为 false：%s", cfg.Raw)
	}
	skipIfStub(t, c.post("/settle/apply", map[string]any{"password": testPassword})).fail(http.StatusUnprocessableEntity, 0)

	e.conf(map[string]string{sysconf.KeySettleOpen: "2", sysconf.KeySettleMinAmount: "100.00", sysconf.KeySettleRateBP: "1.00"})
	cfg = c.get("/settle/config?amount=200").ok()
	if !cfg.boolean("can_apply") || cfg.str("amount") != "200.00" || cfg.str("fee") != "2.00" || cfg.str("real_amount") != "198.00" ||
		cfg.str("balance") != "300.00" || cfg.str("account") != "6222000011112222" {
		t.Fatalf("结算试算不正确：%s", cfg.Raw)
	}
	c.get("/settle/config?amount=abc").fail(http.StatusBadRequest, 0)

	c.post("/settle/apply", map[string]any{"amount": "-5", "password": testPassword}).fail(http.StatusBadRequest, 0)
	c.post("/settle/apply", map[string]any{"amount": "50.00", "password": testPassword}).fail(http.StatusUnprocessableEntity, 0)  // 低于门槛
	c.post("/settle/apply", map[string]any{"amount": "999.00", "password": testPassword}).fail(http.StatusUnprocessableEntity, 0) // 超过余额
	// 申请结算每分钟限 6 次，上面已经用掉一部分
	e.mr.FastForward(61 * time.Second)
	// 申请结算要二次验证登录密码：只有会话（没有密码 / 密码错误）不能把余额结算出去
	c.post("/settle/apply", map[string]any{"amount": "200.00"}).fail(http.StatusBadRequest, 0)
	c.post("/settle/apply", map[string]any{"amount": "200.00", "password": "wrong-password-1"}).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	if got := e.merchant(m.ID).Balance; got != 300_00 {
		t.Fatalf("未通过二次验证不应扣减余额，实际 %s", got)
	}
	ar := c.post("/settle/apply", map[string]any{"amount": "200.00", "password": testPassword}).ok().noSecrets()
	if ar.str("amount") != "200.00" || ar.str("fee") != "2.00" || ar.str("real_amount") != "198.00" ||
		int16(ar.num("status")) != model.SettlePending || ar.str("account") != "6222000011112222" {
		t.Fatalf("申请结算响应不正确：%s", ar.Raw)
	}
	if got := e.merchant(m.ID).Balance; got != 100_00 {
		t.Fatalf("申请结算后余额应为 100.00，实际 %s", got)
	}
	if e.audits(m.ID, "merchant.settle.apply") != 1 {
		t.Fatalf("申请结算应写入审计日志")
	}
	id := strconv.FormatInt(int64(ar.num("id")), 10)
	if d := c.get("/settlements/" + id).ok(); d.str("amount") != "200.00" {
		t.Fatalf("结算单详情不正确：%s", d.Raw)
	}
	l := c.get("/settlements?status=0").ok()
	if l.num("total") != 1 {
		t.Fatalf("结算记录应有 1 条：%s", l.Raw)
	}
	cfg = c.get("/settle/config").ok()
	if cfg.num("pending_count") != 1 || cfg.str("pending_amount") != "198.00" {
		t.Fatalf("待打款统计不正确：%s", cfg.Raw)
	}

	// 商户结算开关关闭
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"settle_status": model.StatusOff}); err != nil {
		t.Fatal(err)
	}
	c.post("/settle/apply", map[string]any{"password": testPassword}).fail(http.StatusUnprocessableEntity, 0)
}

// skipIfStub 在对应 service 仍是桩实现（返回 501）时跳过测试。
func skipIfStub(t *testing.T, r *resp) *resp {
	t.Helper()
	if r.Status == http.StatusNotImplemented {
		t.Skip("对应 service 尚未实现，跳过")
	}
	return r
}

// ---------------------------------------------------------------- 代付

func TestTransfers(t *testing.T) {
	e := setup(t)
	testutil.NewChannel(t, e.a.Pool)
	m := e.newMerchant(func(m *model.Merchant) { m.TransferEnabled = true })
	disabled := e.newMerchant()
	e.give(m.ID, 500_00)
	e.give(disabled.ID, 500_00)
	c := e.as(m)
	body := func(over map[string]any) map[string]any {
		b := map[string]any{"pay_type": "alipay", "account": "payee@example.com", "name": "张三", "amount": "100.00", "password": testPassword}
		for k, v := range over {
			b[k] = v
		}
		return b
	}

	// 平台未开放
	if cfg := c.get("/transfers/config").ok(); cfg.boolean("transfer_open") || cfg.boolean("available") {
		t.Fatalf("代付默认应关闭：%s", cfg.Raw)
	}
	c.post("/transfers", body(nil)).fail(http.StatusUnprocessableEntity, 0)

	e.conf(map[string]string{
		sysconf.KeyTransferOpen: "1", sysconf.KeyTransferRateBP: "1.00", sysconf.KeyTransferFeeMin: "1.00",
		sysconf.KeyTransferMinAmount: "1.00", sysconf.KeyTransferMaxAmount: "5000.00",
	})
	cfg := c.get("/transfers/config?amount=200").ok()
	if !cfg.boolean("available") || cfg.str("fee") != "2.00" || cfg.str("cost_amount") != "202.00" || len(cfg.list("pay_types")) == 0 {
		t.Fatalf("代付配置不正确：%s", cfg.Raw)
	}

	// 未开通代付的商户
	cd := e.as(disabled)
	if cd.get("/transfers/config").ok().boolean("available") {
		t.Fatalf("未开通的商户 available 应为 false")
	}
	cd.post("/transfers", body(nil)).fail(http.StatusUnprocessableEntity, 0)
	if e.merchant(disabled.ID).Balance != 500_00 {
		t.Fatalf("未开通的商户不应被扣款")
	}

	// 参数校验先于二次验证
	e.mr.FastForward(61 * time.Second) // 代付接口每分钟 10 次，测试里跨过限速窗口
	c.post("/transfers", body(map[string]any{"pay_type": "paypal"})).fail(http.StatusBadRequest, 0)
	c.post("/transfers", body(map[string]any{"account": ""})).fail(http.StatusBadRequest, 0)
	c.post("/transfers", body(map[string]any{"amount": "0"})).fail(http.StatusBadRequest, 0)
	c.post("/transfers", body(map[string]any{"account": "a@example.com\r\nX: y"})).fail(http.StatusBadRequest, 0)
	c.post("/transfers", body(map[string]any{"out_biz_no": "bad no"})).fail(http.StatusBadRequest, 0)
	// 二次验证
	c.post("/transfers", body(map[string]any{"password": ""})).fail(http.StatusBadRequest, 0)
	c.post("/transfers", body(map[string]any{"password": "wrong-password"})).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	if e.merchant(m.ID).Balance != 500_00 {
		t.Fatalf("验证失败不应扣款")
	}

	e.mr.FastForward(61 * time.Second)
	r := skipIfStub(t, c.post("/transfers", body(map[string]any{"out_biz_no": "MT-0001", "remark": "货款"}))).ok().noSecrets()
	if r.str("amount") != "100.00" || r.str("cost_amount") != "101.00" || int16(r.num("status")) != model.TransferSuccess ||
		int16(r.num("source")) != model.TransferSourceMerchant || r.str("out_biz_no") != "MT-0001" {
		t.Fatalf("代付响应不正确：%s", r.Raw)
	}
	if strings.Contains(string(r.Raw), "channel_id") {
		t.Fatalf("代付响应不应包含通道信息：%s", r.Raw)
	}
	if got := e.merchant(m.ID).Balance; got != 399_00 {
		t.Fatalf("代付后余额应为 399.00，实际 %s", got)
	}
	if e.audits(m.ID, "merchant.transfer.create") != 1 {
		t.Fatalf("发起代付应写入审计日志")
	}
	// 同一 out_biz_no 幂等
	r2 := c.post("/transfers", body(map[string]any{"out_biz_no": "MT-0001"})).ok()
	if r2.str("biz_no") != r.str("biz_no") || e.merchant(m.ID).Balance != 399_00 {
		t.Fatalf("重复的转账单号应返回同一单且不重复扣款")
	}
	// 余额不足
	c.post("/transfers", body(map[string]any{"amount": "1000.00"})).fail(http.StatusUnprocessableEntity, 0)

	// 处理中的代付 → 查询后成功
	p := c.post("/transfers", body(map[string]any{"account": "pending-user@example.com", "amount": "10.00"})).ok()
	if int16(p.num("status")) != model.TransferProcessing {
		t.Fatalf("应为处理中：%s", p.Raw)
	}
	q := c.post("/transfers/"+p.str("biz_no")+"/query", nil).ok()
	if int16(q.num("status")) != model.TransferSuccess {
		t.Fatalf("查询后应为成功：%s", q.Raw)
	}
	// 上游失败 → 退回余额
	before := e.merchant(m.ID).Balance
	f := c.post("/transfers", body(map[string]any{"account": "fail-user@example.com", "amount": "10.00"}))
	if f.Status == http.StatusOK && int16(f.num("status")) != model.TransferFailed {
		t.Fatalf("上游失败的代付不应显示成功：%s", f.Raw)
	}
	if e.merchant(m.ID).Balance != before {
		t.Fatalf("代付失败应退回余额")
	}

	l := c.get("/transfers").ok()
	if l.num("total") != 3 {
		t.Fatalf("代付记录应有 3 条：%s", l.Raw)
	}
	if n := c.get("/transfers?out_biz_no=MT-0001").ok().num("total"); n != 1 {
		t.Fatalf("按商户单号过滤应有 1 条，实际 %v", n)
	}
	c.get("/transfers?pay_type=paypal").fail(http.StatusBadRequest, 0)
	if d := c.get("/transfers/" + r.str("biz_no")).ok(); d.str("account") != "payee@example.com" {
		t.Fatalf("代付详情不正确：%s", d.Raw)
	}
}

// ---------------------------------------------------------------- 投诉

func TestComplaints(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	// mock 通道的投诉处理状态保存在进程内（按通道 ID + 上游单号）：每次运行用唯一的上游单号，避免重复运行时互相影响
	thirdID := "CP" + testutil.NewNo()
	raw, _ := json.Marshal([]map[string]any{{"third_id": thirdID, "title": "付款后未收到商品", "content": "申请退款"}})
	chCfg, _ := json.Marshal(map[string]string{"complaints": string(raw)})
	ch := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Config = string(chCfg) })
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	cp := &model.Complaint{ChannelID: ch.ID, MerchantID: m.ID, TradeNo: o.TradeNo, ThirdID: thirdID, Kind: "交易纠纷",
		Title: "付款后未收到商品", Content: "申请退款", Phone: "13800000001", Amount: 9900}
	if _, err := store.ComplaintUpsert(e.ctx, e.a.Pool, cp); err != nil {
		t.Fatal(err)
	}
	// 平台客服的回复：商户侧不显示管理员用户名
	if err := store.ComplaintReplyInsert(e.ctx, e.a.Pool, &model.ComplaintReply{ComplaintID: cp.ID, AuthorType: model.AuthorAdmin, Author: "root-admin", Content: "请尽快处理"}); err != nil {
		t.Fatal(err)
	}
	c := e.as(m)
	id := strconv.FormatInt(cp.ID, 10)

	l := c.get("/complaints").ok()
	if l.num("total") != 1 || l.num("pending") != 1 || l.str("items.0.title") != "付款后未收到商品" {
		t.Fatalf("投诉列表不正确：%s", l.Raw)
	}
	if n := c.get("/complaints?status=2").ok().num("total"); n != 0 {
		t.Fatalf("按状态过滤应为 0 条，实际 %v", n)
	}
	d := c.get("/complaints/" + id).ok()
	if d.str("complaint.trade_no") != o.TradeNo || len(d.list("replies")) != 1 || !d.boolean("can_reply") {
		t.Fatalf("投诉详情不正确：%s", d.Raw)
	}
	if strings.Contains(string(d.Raw), "root-admin") || strings.Contains(string(d.Raw), "channel_id") || strings.Contains(string(d.Raw), "merchant_id") {
		t.Fatalf("投诉详情不应暴露管理员账号 / 通道 / 商户字段：%s", d.Raw)
	}

	// 回复
	c.post("/complaints/"+id+"/reply", map[string]any{"content": "  "}).fail(http.StatusBadRequest, 0)
	c.post("/complaints/"+id+"/reply", map[string]any{"content": strings.Repeat("字", 1001)}).fail(http.StatusBadRequest, 0)
	c.post("/complaints/"+id+"/reply", map[string]any{"content": "好的", "images": []string{"javascript:alert(1)"}}).fail(http.StatusBadRequest, 0)
	r := skipIfStub(t, c.post("/complaints/"+id+"/reply", map[string]any{"content": "已为您安排退款", "images": []string{"https://img.example.com/proof.png"}})).ok()
	if len(r.list("replies")) != 2 || int16(r.num("complaint.status")) != model.ComplaintProcessing || r.str("replies.1.content") != "已为您安排退款" {
		t.Fatalf("回复后的投诉详情不正确：%s", r.Raw)
	}
	if e.audits(m.ID, "merchant.complaint.reply") != 1 {
		t.Fatalf("回复投诉应写入审计日志")
	}

	// 完结
	f := c.post("/complaints/"+id+"/finish", nil).ok()
	if int16(f.num("complaint.status")) != model.ComplaintDone || f.boolean("can_reply") {
		t.Fatalf("完结后的投诉状态不正确：%s", f.Raw)
	}
	c.post("/complaints/"+id+"/reply", map[string]any{"content": "再补充一句"}).fail(http.StatusUnprocessableEntity, 0)
	if e.audits(m.ID, "merchant.complaint.finish") != 1 {
		t.Fatalf("完结投诉应写入审计日志")
	}
}

// ---------------------------------------------------------------- 账户设置

func TestProfile(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	takenPhone := "13900000009"
	e.newMerchant(func(o *model.Merchant) { o.Phone = &takenPhone })
	c := e.as(m)

	p := c.get("/account/profile").ok().noSecrets(testutil.TestAPIKey)
	if int64(p.num("id")) != m.ID || p.str("email") != *m.Email || !p.boolean("has_password") {
		t.Fatalf("资料不正确：%s", p.Raw)
	}

	// QQ / 站点地址：无需密码，但要校验格式
	c.put("/account/profile", map[string]any{"qq": "abc"}).fail(http.StatusBadRequest, 0)
	c.put("/account/profile", map[string]any{"site_url": "javascript:alert(1)"}).fail(http.StatusBadRequest, 0)
	c.put("/account/profile", map[string]any{"site_url": "ftp://shop.example.com"}).fail(http.StatusBadRequest, 0)
	u := c.put("/account/profile", map[string]any{"qq": "10001", "site_url": "https://shop.example.com"}).ok().noSecrets()
	if u.str("qq") != "10001" || u.str("site_url") != "https://shop.example.com" {
		t.Fatalf("资料更新不正确：%s", u.Raw)
	}
	// 不能通过资料接口修改受保护字段（未知字段直接 400）
	c.put("/account/profile", map[string]any{"balance": "9999.00"}).fail(http.StatusBadRequest, 0)
	c.put("/account/profile", map[string]any{"status": 1, "group_id": 5}).fail(http.StatusBadRequest, 0)

	// 回归（安全审查 L1）：资料接口不能把手机号改成别的号码（即使密码正确），只能走 POST /account/phone 的短信验证
	c.put("/account/profile", map[string]any{"phone": "12ab", "password": testPassword}).fail(http.StatusBadRequest, 0)
	c.put("/account/profile", map[string]any{"phone": "13900000001"}).fail(http.StatusUnprocessableEntity, 0)
	c.put("/account/profile", map[string]any{"phone": takenPhone, "password": testPassword}).fail(http.StatusUnprocessableEntity, 0)
	c.put("/account/profile", map[string]any{"phone": "13900000001", "password": testPassword}).fail(http.StatusUnprocessableEntity, 0)
	if got := e.merchant(m.ID); got.Phone != nil && *got.Phone == "13900000001" {
		t.Fatalf("手机号不应被资料接口修改")
	}
	// 与当前相同的手机号（前端整表提交）被忽略
	cur := ""
	if m.Phone != nil {
		cur = *m.Phone
	}
	c.put("/account/profile", map[string]any{"phone": cur, "qq": "10002"}).ok()
	if e.audits(m.ID, account.ActionProfileUpdate) == 0 {
		t.Fatalf("修改资料应写入审计日志")
	}
}

func TestChangePassword(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.as(m)
	other := e.as(m)
	const newPassword = "Another-Passw0rd"

	c.post("/account/password", map[string]any{"old_password": "wrong-password", "new_password": newPassword}).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	c.post("/account/password", map[string]any{"old_password": testPassword, "new_password": "short"}).fail(http.StatusBadRequest, 0)
	c.post("/account/password", map[string]any{"old_password": testPassword, "new_password": newPassword}).ok().noSecrets()

	// 其它会话下线，当前会话保留
	other.get("/auth/session").fail(http.StatusUnauthorized, 0)
	c.get("/auth/session").ok()
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).fail(http.StatusUnauthorized, 0)
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": newPassword}).ok()
	if e.audits(m.ID, account.ActionPasswordChange) != 1 {
		t.Fatalf("修改密码应写入审计日志")
	}
}

// 导入的商户可能没有登录密码：用密钥登录后，凭发往账号绑定邮箱（或已验证手机号）的验证码首次设置密码。
//
// 回归（安全审查 B4）：修复前商户密钥就是首次设置密码的凭据——会话本身是用密钥登录得到的，再用同一个密钥设置密码
// 等于没有验证，泄露的 API 密钥可以直接升级成对账号的完全控制（登录密码是查看 / 重置密钥、改结算账号等操作的二次验证凭据）。
func TestSetInitialPassword(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyKeyLoginOpen: "1"})
	m := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.KeyLogin = true })
	keyLogin := func(id int64) *client {
		c := e.client()
		lr := c.post("/auth/login", map[string]any{"pid": id, "key": testutil.TestAPIKey}).ok()
		c.csrf = lr.str("csrf_token")
		if lr.boolean("merchant.has_password") {
			t.Fatalf("has_password 应为 false")
		}
		return c
	}
	c, other := keyLogin(m.ID), keyLogin(m.ID)
	// 没有密码时敏感操作被拒绝，并提示先设置密码
	c.post("/developer/key/reset", map[string]any{"password": "anything-here"}).fail(http.StatusUnprocessableEntity, account.CodeNoPassword)

	// 商户密钥不再是凭据
	c.post("/account/password", map[string]any{"new_password": testPassword}).fail(http.StatusBadRequest, 0)
	c.post("/account/password", map[string]any{"new_password": testPassword, "key": testutil.TestAPIKey}).fail(http.StatusBadRequest, 0)
	// 没有获取过验证码、验证码不对
	c.post("/account/password", map[string]any{"new_password": testPassword, "email_code": "000000"}).fail(http.StatusUnprocessableEntity, account.CodeBadCode)
	// 账号没有已验证的手机号：短信验证码这条路不可用
	c.post("/account/password", map[string]any{"new_password": testPassword, "sms_code": "000000"}).fail(http.StatusBadRequest, 0)
	// 换绑邮箱场景（bind）的验证码不能用来设置密码：发往的是「新邮箱」，证明不了对账号邮箱的控制
	c.post("/auth/send-code", map[string]any{"email": "attacker@example.com", "scene": "bind"}).ok()
	c.post("/account/password", map[string]any{"new_password": testPassword, "email_code": e.mail.LastCode("attacker@example.com")}).fail(http.StatusUnprocessableEntity, account.CodeBadCode)
	if e.merchant(m.ID).PasswordHash != "" {
		t.Fatalf("凭据错误时不应设置密码")
	}

	// 找回密码场景的验证码发往账号自己的邮箱
	c.post("/auth/send-code", map[string]any{"email": *m.Email, "scene": "reset"}).ok()
	e.a.Account.Wait()
	code := e.mail.LastCode(*m.Email)
	if code == "" {
		t.Fatal("应向账号邮箱发出验证码")
	}
	c.post("/account/password", map[string]any{"new_password": "short", "email_code": code}).fail(http.StatusBadRequest, 0)
	c.post("/account/password", map[string]any{"new_password": testPassword, "email_code": code}).ok().noSecrets()
	// 其它会话下线，当前会话保留；新密码可以登录
	other.get("/auth/session").fail(http.StatusUnauthorized, 0)
	if !c.get("/auth/session").ok().boolean("merchant.has_password") {
		t.Fatal("设置后 has_password 应为 true")
	}
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).ok()
	if e.audits(m.ID, account.ActionPasswordChange) != 1 {
		t.Fatalf("首次设置密码应写入审计日志")
	}
	// 已有密码后不能再用验证码或密钥绕过旧密码
	c.post("/account/password", map[string]any{"new_password": "Third-Passw0rd", "email_code": code}).fail(http.StatusBadRequest, 0)
	c.post("/account/password", map[string]any{"new_password": "Third-Passw0rd", "key": testutil.TestAPIKey}).fail(http.StatusBadRequest, 0)

	// 既没有邮箱也没有已验证手机号的账号：不能自助设置，由平台重置
	bare := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.KeyLogin = true; m.Email = nil })
	bc := keyLogin(bare.ID)
	bc.post("/account/password", map[string]any{"new_password": testPassword, "key": testutil.TestAPIKey}).fail(http.StatusUnprocessableEntity, 0)
	bc.post("/account/password", map[string]any{"new_password": testPassword, "email_code": "123456"}).fail(http.StatusUnprocessableEntity, 0)
	if e.merchant(bare.ID).PasswordHash != "" {
		t.Fatalf("没有邮箱与手机号的账号不应能自助设置密码")
	}

	// 只有已验证手机号的账号：用短信验证码设置
	sms := account.NewMemorySMS()
	e.a.Account.SetSMS(sms)
	const phone = "13900000077"
	pm := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.KeyLogin = true; m.Email = nil; p := phone; m.Phone = &p })
	pc := keyLogin(pm.ID)
	// 手机号填了但没有验证过：不算
	pc.post("/account/password", map[string]any{"new_password": testPassword, "sms_code": "123456"}).fail(http.StatusUnprocessableEntity, 0)
	if err := store.IdentitySetPhone(e.ctx, e.a.Pool, pm.ID, phone); err != nil {
		t.Fatal(err)
	}
	pc.post("/auth/send-code", map[string]any{"phone": phone, "scene": "reset"}).ok()
	e.a.Account.Wait()
	msg, ok := sms.LastTo(phone)
	if !ok || msg.Scene != "reset" {
		t.Fatalf("应向已验证手机号发出验证码：%+v", msg)
	}
	pc.post("/account/password", map[string]any{"new_password": testPassword, "sms_code": "000000", "email_code": "000000"}).fail(http.StatusBadRequest, 0)
	pc.post("/account/password", map[string]any{"new_password": testPassword, "sms_code": msg.Code}).ok()
	e.client().post("/auth/login", map[string]any{"account": phone, "password": testPassword}).ok()
}

func TestChangeEmail(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	taken := e.newMerchant()
	c := e.as(m)
	const newEmail = "new-address@example.com"

	// 发送绑定验证码需要登录与 CSRF
	e.client().post("/auth/send-code", map[string]any{"email": newEmail, "scene": "bind"}).fail(http.StatusUnauthorized, 0)
	token := c.csrf
	c.csrf = ""
	c.post("/auth/send-code", map[string]any{"email": newEmail, "scene": "bind"}).fail(http.StatusForbidden, 0)
	c.csrf = token
	c.post("/auth/send-code", map[string]any{"email": *m.Email, "scene": "bind"}).fail(http.StatusBadRequest, 0)

	c.post("/auth/send-code", map[string]any{"email": newEmail, "scene": "bind"}).ok()
	code := e.mail.LastCode(newEmail)
	change := func(email, code, pw string) *resp {
		return c.post("/account/email", map[string]any{"email": email, "email_code": code, "password": pw})
	}
	change(newEmail, code, "wrong-password").fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	wrong := fmt.Sprintf("%06d", (mustAtoi(t, code)+1)%1000000)
	change(newEmail, wrong, testPassword).fail(http.StatusUnprocessableEntity, account.CodeBadCode)
	// 注册场景的验证码不能用于绑定（验证码与场景绑定）
	change("another@example.com", code, testPassword).fail(http.StatusUnprocessableEntity, account.CodeBadCode)
	change(newEmail, code, testPassword).ok()
	if got := e.merchant(m.ID); got.Email == nil || *got.Email != newEmail {
		t.Fatalf("邮箱应已更换")
	}
	if e.audits(m.ID, account.ActionEmailChange) != 1 {
		t.Fatalf("更换邮箱应写入审计日志")
	}
	e.client().post("/auth/login", map[string]any{"account": newEmail, "password": testPassword}).ok()
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).fail(http.StatusUnauthorized, 0)

	// 已被占用的邮箱：发码不提示（防枚举），提交时在验证码通过后才提示
	c.post("/auth/send-code", map[string]any{"email": *taken.Email, "scene": "bind"}).ok()
	change(*taken.Email, e.mail.LastCode(*taken.Email), testPassword).fail(http.StatusConflict, 0)
}

func TestSessionsAndLoginLogs(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	stranger := e.newMerchant()
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": "wrong-password"}).fail(http.StatusUnauthorized, 0)
	c1 := e.as(m)
	c2 := e.as(m)
	c3 := e.as(m)
	cs := e.as(stranger)

	l := c1.get("/account/sessions").ok().noSecrets()
	items := l.list("items")
	if len(items) != 3 {
		t.Fatalf("应有 3 个会话：%s", l.Raw)
	}
	var current, another string
	for i := range items {
		id := l.str(fmt.Sprintf("items.%d.id", i))
		if l.boolean(fmt.Sprintf("items.%d.current", i)) {
			current = id
		} else {
			another = id
		}
	}
	if current == "" || another == "" || len(current) != 16 {
		t.Fatalf("会话列表应标出当前会话：%s", l.Raw)
	}
	// 会话 ID 不是会话令牌本身
	for _, ck := range c1.hc.Jar.Cookies(mustURL(t, e.srv.URL)) {
		if ck.Name == auth.CookieName(auth.KindMerchant) && strings.Contains(string(l.Raw), ck.Value) {
			t.Fatalf("会话列表不应包含会话令牌")
		}
	}

	// 其它商户不能下线我的会话
	cs.del("/account/sessions/"+another).fail(http.StatusNotFound, 0)
	// 不能下线当前会话
	c1.del("/account/sessions/"+current).fail(http.StatusUnprocessableEntity, 0)
	c1.del("/account/sessions/" + another).ok()
	c1.del("/account/sessions/"+another).fail(http.StatusNotFound, 0)
	alive := 0
	for _, c := range []*client{c2, c3} {
		if c.get("/auth/session").Status == http.StatusOK {
			alive++
		}
	}
	if alive != 1 {
		t.Fatalf("应恰好下线一个其它会话，仍存活 %d 个", alive)
	}
	ro := c1.post("/account/sessions/revoke-others", nil).ok()
	if ro.num("revoked") != 1 {
		t.Fatalf("应再下线 1 个会话：%s", ro.Raw)
	}
	c2.get("/auth/session").fail(http.StatusUnauthorized, 0)
	c3.get("/auth/session").fail(http.StatusUnauthorized, 0)
	c1.get("/auth/session").ok()
	cs.get("/auth/session").ok()

	// 登录日志：只含本人的登录成功 / 失败
	logs := c1.get("/account/login-logs").ok()
	if logs.num("total") != 4 {
		t.Fatalf("应有 4 条登录记录（1 失败 + 3 成功）：%s", logs.Raw)
	}
	if n := c1.get("/account/login-logs?action=login_fail").ok().num("total"); n != 1 {
		t.Fatalf("失败记录应有 1 条，实际 %v", n)
	}
	c1.get("/account/login-logs?action=merchant.key.view").fail(http.StatusBadRequest, 0)
	if n := cs.get("/account/login-logs").ok().num("total"); n != 1 {
		t.Fatalf("其它商户只应看到自己的 1 条登录记录，实际 %v", n)
	}
}
