package importer_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/importer"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 以下全部是虚构数据：用内存里的 MemSource 充当源库，驱动完整的导入流程。

var testNow = time.Date(2026, 6, 1, 12, 0, 0, 0, model.Location)

var testPlugins = []channel.Info{
	{
		Name: "alipay",
		Inputs: []channel.Input{
			{Key: "sign_type", Required: true, Default: "0"},
			{Key: "appid", Required: true},
			{Key: "appsecret", Required: true, Secret: true},
			{Key: "appkey", Required: true, ShowIf: "sign_type=0"},
		},
		AppTypes: []channel.Option{{Value: "1"}, {Value: "2"}},
	},
	{
		Name: "wxpay",
		Inputs: []channel.Input{
			{Key: "appid", Required: true}, {Key: "appmchid", Required: true}, {Key: "appkey", Required: true, Secret: true},
			{Key: "sslcert", Secret: true}, {Key: "sslkey", Secret: true},
		},
		AppTypes: []channel.Option{{Value: "1"}, {Value: "2"}},
	},
}

type env struct {
	pool   *pgxpool.Pool
	box    *secret.Box
	deps   importer.Deps
	cert   string
	priv   string
	pub    string
	bcrypt string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := testutil.NewDB(t)
	box := testutil.NewSecret(t)
	e := &env{pool: pool, box: box}
	e.deps = importer.Deps{
		Pool: pool, Secret: box, Ledger: ledger.New(ledger.Deps{Pool: pool, Secret: box}),
		Now: func() time.Time { return testNow },
	}
	e.cert = t.TempDir()
	for name, body := range map[string]string{
		"apiclient_cert.pem": "-----BEGIN CERTIFICATE-----\nRkFLRQ==\n-----END CERTIFICATE-----\n",
		"apiclient_key.pem":  "-----BEGIN PRIVATE KEY-----\nRkFLRQ==\n-----END PRIVATE KEY-----\n",
	} {
		if err := os.WriteFile(filepath.Join(e.cert, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if e.priv, e.pub, err = sign.GenerateKeyPair(2048); err != nil {
		t.Fatal(err)
	}
	h, err := bcrypt.GenerateFromPassword([]byte("admin-pass-1"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	e.bcrypt = "$2y$" + strings.TrimPrefix(string(h), "$2a$")
	return e
}

func (e *env) opts() importer.Options {
	return importer.Options{CertDir: e.cert, Plugins: testPlugins}
}

func (e *env) count(t *testing.T, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (e *env) text(t *testing.T, sql string, args ...any) string {
	t.Helper()
	var s *string
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	if s == nil {
		return "<NULL>"
	}
	return *s
}

func row(pairs ...any) importer.Row { return importer.RowOf(pairs...) }

// fixture 构造一个小而完整的源库。
func (e *env) fixture() importer.MemSource {
	order := func(tradeNo, out string, uid int, status int, money, get string, extra ...any) importer.Row {
		r := row("trade_no", tradeNo, "out_trade_no", out, "api_trade_no", "", "uid", uid, "tid", 0, "type", 1, "channel", 1,
			"name", "测试商品", "money", money, "realmoney", nil, "getmoney", nil, "profitmoney", nil, "refundmoney", nil,
			"notify_url", "https://shop.example.com/notify", "return_url", "https://shop.example.com/return", "param", "",
			"addtime", "2026-05-20 10:00:00", "endtime", nil, "date", "2026-05-20", "domain", "shop.example.com",
			"ip", "192.0.2.10", "buyer", "", "status", status, "notify", 0, "version", 0)
		if status != 0 {
			r["realmoney"], r["getmoney"] = r["money"], strPtr(get)
			r["endtime"] = strPtr("2026-05-20 10:01:00")
			r["api_trade_no"] = strPtr("UP" + tradeNo)
		}
		for k, v := range importer.RowOf(extra...) {
			r[k] = v
		}
		return r
	}
	record := func(id, uid, action int, amount, before, after, typ, tradeNo string) importer.Row {
		return row("id", id, "uid", uid, "action", action, "money", amount, "oldmoney", before, "newmoney", after,
			"type", typ, "trade_no", tradeNo, "date", "2026-05-20 10:01:00")
	}
	user := func(uid int, money string, extra ...any) importer.Row {
		r := row("uid", uid, "gid", 0, "upid", 0, "key", "key-of-"+itoa(uid), "pwd", nil, "account", "", "username", "",
			"settle_id", 1, "money", money, "email", nil, "phone", nil, "qq", "", "url", "",
			"addtime", "2026-01-01 08:00:00", "lasttime", nil, "pay", 1, "settle", 1, "keylogin", 1, "mode", 0,
			"status", 1, "refund", 1, "transfer", 0, "keytype", 0, "publickey", nil)
		for k, v := range importer.RowOf(extra...) {
			r[k] = v
		}
		return r
	}
	return importer.MemSource{
		"config": {
			row("k", "sitename", "v", "示例支付"),
			row("k", "siteurl", "v", "https://pay.example.com/"),
			row("k", "settle_open", "v", "1"),
			row("k", "settle_money", "v", "30"),
			row("k", "settle_rate", "v", "0.5"),
			row("k", "mail_cloud", "v", "0"),
			row("k", "mail_smtp", "v", "smtp.example.com"),
			row("k", "mail_port", "v", "465"),
			row("k", "mail_name", "v", "noreply@example.com"),
			row("k", "mail_pwd", "v", "smtp-password-1"),
			row("k", "private_key", "v", e.priv),
			row("k", "public_key", "v", e.pub),
			row("k", "template", "v", "default"),
			row("k", "cronkey", "v", "000000"),
		},
		"adminuser": {
			row("uid", 1, "username", "root", "password", e.bcrypt, "totp", 1, "totp_secret", "JBSWY3DPEHPK3PXP",
				"status", 1, "super", 1, "permission", nil, "addtime", "2026-01-01 00:00:00", "lasttime", nil),
			row("uid", 2, "username", "ops", "password", e.bcrypt, "totp", 0, "totp_secret", nil,
				"status", 1, "super", 0, "permission", "OrderList", "addtime", "2026-01-02 00:00:00", "lasttime", nil),
		},
		"type": {
			row("id", 1, "name", "alipay", "device", 0, "showname", "支付宝", "status", 1),
			row("id", 2, "name", "wxpay", "device", 0, "showname", "微信支付", "status", 1),
			row("id", 5, "name", "jdpay", "device", 0, "showname", "京东支付", "status", 0),
			row("id", 6, "name", "paypal", "device", 0, "showname", "PayPal", "status", 0),
		},
		"weixin": {
			row("id", 1, "type", 0, "name", "测试公众号", "appid", "wx0000000000000001", "appsecret", "wx-app-secret-1", "status", 1),
		},
		"channel": {
			row("id", 1, "mode", 0, "type", 1, "plugin", "alipay", "name", "支付宝主通道", "rate", "99.00", "costrate", "0.60",
				"status", 1, "apptype", "1,2,9", "daytop", 5000, "paymin", "1.00", "paymax", nil,
				"config", `{"appid":"2021000000000001","appkey":"alipay-public-key","appsecret":"alipay-private-key","app_cert_path":"","mystery":"x"}`),
			row("id", 2, "mode", 0, "type", 2, "plugin", "wxpay", "name", "微信主通道", "rate", "98.50", "status", 1, "apptype", "1",
				"appwxmp", 1, "appwxa", 7,
				"config", `{"appid":"wx0000000000000001","appmchid":"1900000001","appkey":"wx-api-key-1","sslcert_path":"apiclient_cert.pem","sslkey_path":"apiclient_key.pem"}`),
			row("id", 3, "mode", 1, "type", 5, "plugin", "jdpay", "name", "京东通道", "rate", "100", "status", 1, "apptype", "",
				"config", `{"appid":"jd-1","appkey":"jd-key-1"}`),
			row("id", 4, "mode", 0, "type", 9, "plugin", "alipay", "name", "类型不存在", "rate", "100", "status", 1, "config", "{}"),
		},
		"roll": {
			row("id", 1, "type", 1, "name", "支付宝轮询", "kind", 1, "info", "1:3,8:1", "status", 1),
		},
		"group": {
			row("gid", 0, "name", "默认用户组", "info", `{"1":{"type":"","channel":"-1","rate":""}}`, "config", nil, "sort", 0),
			row("gid", 1, "name", "VIP", "sort", 1, "config", `{"settle_rate":"0.2","settle_open":"0"}`,
				"info", `{"1":{"type":"roll","channel":"1","rate":"99.5"},"2":{"type":"","channel":"2","rate":""},"5":{"type":"","channel":"0","rate":""}}`),
		},
		"user": {
			user(1000, "89.00", "gid", 1, "pwd", auth.LegacyMD5Hash("pass1234", "1000"), "email", "Owner@Example.com",
				"phone", "13800000000", "account", "payee@example.com", "username", "张三", "mode", 1),
			user(1001, "150.00", "keytype", 1, "publickey", e.pub),
			user(1002, "20.00"),
			user(1003, "30.00"),
			user(1004, "0.00", "email", "owner@example.com", "phone", "", "status", 0),
		},
		"domain": {
			row("id", 1, "uid", 1000, "domain", "Shop.Example.com", "status", 1, "addtime", "2026-01-01 09:00:00"),
			row("id", 2, "uid", 4242, "domain", "ghost.example.com", "status", 1),
		},
		"invitecode": {
			row("id", 1, "code", "INVITE01", "status", 1, "uid", 1001, "addtime", "2026-01-01 00:00:00", "usetime", "2026-01-01 08:00:00"),
			row("id", 2, "code", "INVITE02", "status", 0, "uid", 0, "addtime", "2026-01-01 00:00:00"),
		},
		"order": {
			order("T001", "M1", 1000, 1, "100.00", "99.00", "refundmoney", "10.00"),
			order("T002", "M2", 1000, 0, "50.00", ""),
			order("T003", "M3", 1000, 1, "20.00", "19.80"),
			order("T004", "M3", 1000, 0, "20.00", ""),
			order("T005", "M4", 1000, 0, "5.00", "", "addtime", "2026-05-20 10:00:00"),
			order("T006", "M4", 1000, 0, "5.00", "", "addtime", "2026-05-20 10:00:09"),
			order("T007", "M5", 1000, 1, "8.00", "7.92"),
			order("T008", "M5", 1000, 1, "8.00", "7.92", "addtime", "2026-05-20 10:00:30"),
			order("T009", "N1", 1001, 1, "100.00", "100.00", "notify", 3, "channel", 2, "type", 2, "version", 1),
			order("T010", "N2", 1001, 1, "0.00", "0.00"),
			order("T011", "T011", 1003, 1, "10.00", "10.00", "tid", 2, "notify_url", ""),
			order("T012", "N3", 1001, 0, "66.00", "", "addtime", "2026-06-01 11:55:00", "date", "2026-06-01", "type", 0, "channel", 0),
		},
		"refundorder": {
			row("refund_no", "R001", "out_refund_no", "MR1", "trade_no", "T001", "uid", 1000, "money", "10.00", "reducemoney", "10.00",
				"status", 1, "addtime", "2026-05-21 09:00:00", "endtime", "2026-05-21 09:00:02"),
			row("refund_no", "R002", "out_refund_no", "MR2", "trade_no", "T999", "uid", 1000, "money", "3.00", "reducemoney", "3.00",
				"status", 1, "addtime", "2026-05-21 09:00:00", "endtime", "2026-05-21 09:00:02"),
		},
		"record": {
			record(1, 1000, 1, "99.00", "0.00", "99.00", "订单收入", "T001"),
			record(2, 1001, 1, "100.00", "50.00", "150.00", "订单收入", "T009"),
			record(3, 1000, 2, "10.00", "99.00", "89.00", "订单退款", "T001"),
			record(4, 1003, 1, "10.00", "0.00", "10.00", "余额充值", "T011"),
			record(5, 1003, 1, "15.00", "15.00", "30.00", "神秘类型", ""),
			record(6, 1003, 9, "1.00", "30.00", "31.00", "订单收入", ""),
		},
		"batch": {
			row("batch", "B20260501", "allmoney", "100.00", "count", 1, "time", "2026-05-01 00:00:00", "status", 1),
		},
		"settle": {
			row("id", 1, "uid", 1001, "batch", "B20260501", "auto", 1, "type", 1, "account", "payee@example.com", "username", "李四",
				"money", "100.00", "realmoney", "99.50", "addtime", "2026-05-01 00:00:00", "endtime", "2026-05-01 10:00:00", "status", 1),
		},
		"transfer": {
			row("biz_no", "X001", "out_biz_no", "", "pay_order_no", "UPX1", "uid", 0, "type", "alipay", "channel", 1,
				"account", "payee@example.com", "username", "李四", "money", "12.00", "costmoney", "12.00",
				"addtime", "2026-05-02 00:00:00", "paytime", "2026-05-02 00:00:03", "status", 1, "api", 0),
			row("biz_no", "X002", "uid", 0, "type", "paypal", "channel", 1, "money", "1.00", "status", 0),
		},
		"blacklist": {
			row("id", 1, "type", 0, "content", "buyer-9", "addtime", "2026-01-01 00:00:00", "endtime", nil, "remark", "恶意投诉"),
			row("id", 2, "type", 1, "content", "192.0.2.99", "addtime", "2026-01-01 00:00:00", "endtime", "2030-01-01 00:00:00"),
			row("id", 3, "type", 1, "content", "192.0.2.99"),
		},
		"risk": {
			row("id", 1, "uid", 1000, "type", 0, "url", "shop.example.com", "content", "违禁词", "date", "2026-05-01 00:00:00"),
		},
		"anounce": {
			row("id", 1, "content", "系统维护通知", "color", "#ff0000", "sort", 1, "addtime", "2026-05-01 00:00:00", "status", 1),
		},
		"log": {
			row("id", 1, "uid", 1, "type", "登录后台", "date", "2026-05-01 00:00:00", "ip", "192.0.2.1", "city", "", "data", nil),
			row("id", 2, "uid", 0, "type", "登录失败", "date", "2026-05-01 00:01:00", "ip", "192.0.2.2", "city", "", "data", "用户名或密码错误"),
			row("id", 3, "uid", 1000, "type", "普通登录", "date", "2026-05-01 00:02:00", "ip", "192.0.2.3"),
		},
		"complain": {
			row("id", 1, "paytype", 1, "channel", 1, "uid", 1000, "trade_no", "T001", "thirdid", "C-1", "type", "交易投诉",
				"title", "未收到货", "content", "买家投诉", "status", 1, "phone", "", "money", "100.00",
				"addtime", "2026-05-22 00:00:00", "edittime", "2026-05-22 01:00:00", "info", `{"a":1}`),
		},
		// 不迁移但有数据的表：应出现在报告里
		"crontab": {row("id", 1, "name", "x")},
	}
}

func strPtr(s string) *string { return &s }

// isStatus 判断 err 是否为指定 HTTP 状态码的业务错误。
func isStatus(err error, status int) bool {
	be, ok := model.AsBizError(err)
	return ok && be.HTTPStatus == status
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func mustImport(t *testing.T, e *env, src importer.Source, opts importer.Options) *importer.Report {
	t.Helper()
	rep, err := importer.Import(testutil.Ctx(t), e.deps, src, opts)
	if err != nil {
		var buf bytes.Buffer
		if rep != nil {
			rep.WriteText(&buf)
		}
		t.Fatalf("导入失败：%v\n%s", err, buf.String())
	}
	return rep
}

func TestImportFullFlow(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)
	rep := mustImport(t, e, e.fixture(), e.opts())
	if !rep.Committed || rep.DryRun {
		t.Fatalf("应已提交：%+v", rep)
	}
	if p := rep.Problems(); len(p) != 0 {
		t.Fatalf("不应有校验问题：%v", p)
	}

	// ---- 行数：报告与目标库一致
	wantTables := map[string][3]int64{ // 源表 → 读取 / 导入 / 跳过
		"adminuser": {2, 2, 0}, "type": {4, 4, 0}, "weixin": {1, 1, 0}, "channel": {4, 3, 1}, "roll": {1, 1, 0},
		"group": {2, 2, 0}, "user": {5, 5, 0}, "domain": {2, 1, 1}, "invitecode": {2, 2, 0},
		"order": {12, 9, 3}, "refundorder": {2, 1, 1}, "record": {6, 5, 1}, "batch": {1, 1, 0}, "settle": {1, 1, 0},
		"transfer": {2, 1, 1}, "blacklist": {3, 2, 1}, "risk": {1, 1, 0}, "anounce": {1, 1, 0}, "log": {3, 3, 0}, "complain": {1, 1, 0},
	}
	for name, want := range wantTables {
		st := rep.Table(name)
		if st == nil {
			t.Errorf("报告里没有 %s", name)
			continue
		}
		if st.Read != want[0] || st.Imported != want[1] || st.Skipped != want[2] || st.Mismatch {
			t.Errorf("%s：读取 %d / 导入 %d / 跳过 %d / 不一致 %v；期望 %v", name, st.Read, st.Imported, st.Skipped, st.Mismatch, want)
		}
	}
	for table, want := range map[string]int64{
		"merchants": 5, "orders": 9, "refunds": 1, "balance_records": 5 + 2, "channels": 3, "wx_accounts": 1, "channel_rolls": 1,
		"merchant_domains": 1, "invite_codes": 2, "settlements": 1, "settle_batches": 1, "transfers": 1, "blacklist": 2,
		"risk_events": 1, "announcements": 1, "audit_logs": 3, "complaints": 1, "notify_tasks": 5, "group_pay_rules": 4,
	} {
		if got := e.count(t, "SELECT count(*) FROM "+table); got != want {
			t.Errorf("%s 有 %d 行，期望 %d", table, got, want)
		}
	}

	// ---- 金额合计
	wantMoney := map[string][3]money.Amount{ // 源 / 跳过 / 目标
		"商户余额合计":     {28900, 0, 28900},
		"订单金额（全部订单）": {39200, 2500, 36700},
		"已支付订单的买家实付": {24600, 0, 24600},
		"已支付订单的商户应得": {24464, 0, 24464},
		"订单累计退款":     {1000, 0, 1000},
		"退款单金额":      {1300, 300, 1000},
		"退款扣减的商户余额":  {1300, 300, 1000},
		"余额流水收入":     {22400, 0, 22400},
		"余额流水支出":     {1000, 0, 1000},
		"结算单金额":      {10000, 0, 10000},
		"代付金额":       {1300, 100, 1200},
	}
	seenMoney := map[string]bool{}
	for _, m := range rep.Money {
		seenMoney[m.Name] = true
		if !m.OK() {
			t.Errorf("金额「%s」不一致：%+v", m.Name, m)
		}
		want, ok := wantMoney[m.Name]
		if !ok {
			t.Errorf("报告里多出了金额项「%s」", m.Name)
		} else if m.Source != want[0] || m.Skipped != want[1] || m.Target != want[2] {
			t.Errorf("金额「%s」= 源 %d / 跳过 %d / 目标 %d；期望 %v", m.Name, m.Source, m.Skipped, m.Target, want)
		}
	}
	for name := range wantMoney {
		if !seenMoney[name] {
			t.Errorf("报告里没有金额项「%s」", name)
		}
	}

	// ---- 商户
	var (
		apiKey, pwHash, email, phone string
		balance                      int64
		feeMode, keyType             int16
		groupID                      int64
	)
	err := e.pool.QueryRow(ctx, `SELECT api_key, password_hash, COALESCE(email, ''), COALESCE(phone, ''), balance, fee_mode, key_type, group_id
		FROM merchants WHERE id = 1000`).Scan(&apiKey, &pwHash, &email, &phone, &balance, &feeMode, &keyType, &groupID)
	if err != nil {
		t.Fatal(err)
	}
	if !secret.IsSealed(apiKey) {
		t.Error("商户密钥应以密文保存")
	} else if plain, err := e.box.Open(apiKey); err != nil || plain != "key-of-1000" {
		t.Errorf("商户密钥解密后不对：%v", err)
	}
	if ok, rehash := auth.VerifyPassword(pwHash, "pass1234", "1000"); !ok || !rehash {
		t.Errorf("迁移来的口令应能通过校验并提示升级哈希：ok=%v rehash=%v", ok, rehash)
	}
	if ok, _ := auth.VerifyPassword(pwHash, "wrong", "1000"); ok {
		t.Error("错误口令不应通过")
	}
	if email != "Owner@Example.com" || phone != "13800000000" || balance != 8900 || feeMode != model.FeeModeBuyer || groupID != 1 {
		t.Errorf("商户 1000 字段不对：%s %s %d %d %d", email, phone, balance, feeMode, groupID)
	}
	if got := e.text(t, `SELECT email FROM merchants WHERE id = 1004`); got != "<NULL>" {
		t.Errorf("重复邮箱应置空，得到 %s", got)
	}
	if got := e.count(t, `SELECT count(*) FROM merchants WHERE id = 1001 AND key_type = $1 AND public_key <> ''`, model.KeyTypeRSAOnly); got != 1 {
		t.Error("商户 1001 的 RSA 公钥应被带入")
	}
	// 自增序列已推进：新商户的 ID 接在最大 ID 之后
	m := testutil.NewMerchant(t, e.pool)
	if m.ID != 1005 {
		t.Errorf("新商户 ID = %d，期望 1005", m.ID)
	}

	// ---- 账本
	byID := map[int64]importer.MerchantCheck{}
	for _, mc := range rep.Merchants {
		byID[mc.ID] = mc
		if mc.SourceBalance != mc.TargetBalance {
			t.Errorf("商户 %d 余额不一致：%d / %d", mc.ID, mc.SourceBalance, mc.TargetBalance)
		}
	}
	if mc := byID[1000]; mc.LedgerErr != "" || mc.Opening || mc.Records != 2 {
		t.Errorf("商户 1000 的账本应自洽：%+v", mc)
	}
	if mc := byID[1001]; mc.LedgerErr != "" || !mc.Opening || mc.Records != 2 {
		t.Errorf("商户 1001 应补记期初流水后自洽：%+v", mc)
	}
	if mc := byID[1002]; mc.LedgerErr != "" || !mc.Opening || mc.Records != 1 {
		t.Errorf("商户 1002（有余额无流水）应补记期初流水：%+v", mc)
	}
	if mc := byID[1003]; mc.LedgerErr == "" || mc.Opening {
		t.Errorf("商户 1003 的流水中途断档，应如实报告而不是补平：%+v", mc)
	}
	if mc := byID[1004]; mc.LedgerErr != "" || mc.Records != 0 {
		t.Errorf("商户 1004 没有流水也没有余额，应通过：%+v", mc)
	}
	if rep.LedgerFailures() != 1 {
		t.Errorf("账本不自洽的商户应为 1 个，得到 %d", rep.LedgerFailures())
	}
	if err := e.deps.Ledger.Verify(ctx, e.pool, 1001); err != nil {
		t.Errorf("提交后再校验商户 1001：%v", err)
	}
	if got := e.count(t, `SELECT count(*) FROM balance_records WHERE merchant_id = 1003 AND biz_type = $1 AND remark LIKE '%神秘类型%'`, model.BalAdjust); got != 1 {
		t.Error("未知流水类型应归为调账并在备注里保留原文")
	}

	// ---- 订单
	if got := e.count(t, `SELECT count(*) FROM orders WHERE trade_no IN ('T004', 'T005', 'T010')`); got != 0 {
		t.Error("重复的未支付订单与金额为 0 的订单不应导入")
	}
	if got := e.text(t, `SELECT out_trade_no FROM orders WHERE trade_no = 'T008'`); got != "M5#dup1" {
		t.Errorf("第二张已支付的重复订单应加后缀，得到 %s", got)
	}
	if got := e.text(t, `SELECT out_trade_no FROM orders WHERE trade_no = 'T007'`); got != "M5" {
		t.Errorf("最早的一张保持原单号，得到 %s", got)
	}
	var (
		amount, payAmount, merchantAmount, refunded int64
		rateBP                                      int32
		createdAt                                   time.Time
		paidAt, closedAt                            *time.Time
		tradeDate                                   time.Time
	)
	if err := e.pool.QueryRow(ctx, `SELECT amount, pay_amount, merchant_amount, refunded, rate_bp, created_at, paid_at, closed_at, trade_date
		FROM orders WHERE trade_no = 'T001'`).Scan(&amount, &payAmount, &merchantAmount, &refunded, &rateBP, &createdAt, &paidAt, &closedAt, &tradeDate); err != nil {
		t.Fatal(err)
	}
	if amount != 10000 || payAmount != 10000 || merchantAmount != 9900 || refunded != 1000 || rateBP != 9900 {
		t.Errorf("订单 T001 金额不对：%d %d %d %d %d", amount, payAmount, merchantAmount, refunded, rateBP)
	}
	if !createdAt.Equal(time.Date(2026, 5, 20, 2, 0, 0, 0, time.UTC)) || paidAt == nil || closedAt != nil || tradeDate.Format("2006-01-02") != "2026-05-20" {
		t.Errorf("订单 T001 时间不对：%s %v %v %s", createdAt.UTC(), paidAt, closedAt, tradeDate)
	}
	if got := e.count(t, `SELECT count(*) FROM orders WHERE status = 0 AND closed_at IS NOT NULL`); got != 2 {
		t.Errorf("过期的未支付订单应直接记为已关闭（T002、T006），得到 %d", got)
	}
	if got := e.count(t, `SELECT count(*) FROM orders WHERE trade_no = 'T012' AND closed_at IS NULL AND expire_at > $1`, testNow); got != 1 {
		t.Error("刚创建的未支付订单应保持可支付")
	}
	if got := e.count(t, `SELECT count(*) FROM orders WHERE trade_no = 'T011' AND biz_type = $1`, model.BizRecharge); got != 1 {
		t.Error("充值订单的业务类型不对")
	}

	// ---- 回调：历史订单只留记录，绝不进入待发送队列
	if got := e.count(t, `SELECT count(*) FROM notify_tasks WHERE status = $1`, model.NotifySuccess); got != 4 {
		t.Errorf("成功的回调记录应为 4 条，得到 %d", got)
	}
	if got := e.count(t, `SELECT count(*) FROM notify_tasks WHERE status = $1 AND trade_no = 'T009'`, model.NotifyAbandoned); got != 1 {
		t.Error("原系统未通知成功的订单应记为放弃")
	}
	if got := e.count(t, `SELECT count(*) FROM notify_tasks WHERE status NOT IN ($1, $2)`, model.NotifySuccess, model.NotifyAbandoned); got != 0 {
		t.Errorf("不应有待发送的历史回调，得到 %d 条", got)
	}

	// ---- 退款
	if got := e.count(t, `SELECT count(*) FROM refunds WHERE refund_no = 'R001' AND amount = 1000 AND deduct_amount = 1000 AND status = $1`, model.RefundSuccess); got != 1 {
		t.Error("退款单 R001 不对")
	}

	// ---- 统计
	if got := e.count(t, `SELECT COALESCE(sum(paid_amount), 0) FROM stats_daily`); got != 24600 {
		t.Errorf("按日统计的支付金额合计 = %d，期望 24600", got)
	}
	if got := e.count(t, `SELECT COALESCE(sum(order_count), 0) FROM stats_daily`); got != 9 {
		t.Errorf("按日统计的订单数合计 = %d，期望 9", got)
	}
	if got := e.count(t, `SELECT COALESCE(sum(refund_amount), 0) FROM stats_daily`); got != 1000 {
		t.Errorf("按日统计的退款金额合计 = %d，期望 1000", got)
	}

	// ---- 通道
	var (
		plugin, sealedConf string
		status             int16
		appTypes           []string
		chRate, chCost     int32
		dayLimit           int64
		payMin             *int64
	)
	if err := e.pool.QueryRow(ctx, `SELECT plugin, config, status, app_types, rate_bp, cost_bp, day_limit, pay_min FROM channels WHERE id = 1`).
		Scan(&plugin, &sealedConf, &status, &appTypes, &chRate, &chCost, &dayLimit, &payMin); err != nil {
		t.Fatal(err)
	}
	conf := map[string]string{}
	if err := e.box.OpenJSON(sealedConf, &conf); err != nil {
		t.Fatalf("通道参数应是密文 JSON：%v", err)
	}
	if conf["appid"] != "2021000000000001" || conf["appsecret"] != "alipay-private-key" || conf["sign_type"] != "0" || conf["mystery"] != "" {
		t.Errorf("支付宝通道参数不对：%v", keysOf(conf))
	}
	if status != model.StatusOn || strings.Join(appTypes, ",") != "1,2" || chRate != 9900 || chCost != 60 || dayLimit != 500000 || payMin == nil || *payMin != 100 {
		t.Errorf("支付宝通道字段不对：%d %v %d %d %d %v", status, appTypes, chRate, chCost, dayLimit, payMin)
	}
	if got := rep.UnmappedChannel[1]; len(got) != 1 || got[0] != "mystery" {
		t.Errorf("通道 1 无法映射的参数应只有 mystery：%v", got)
	}
	if err := e.pool.QueryRow(ctx, `SELECT config FROM channels WHERE id = 2`).Scan(&sealedConf); err != nil {
		t.Fatal(err)
	}
	conf = map[string]string{}
	if err := e.box.OpenJSON(sealedConf, &conf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conf["sslcert"], "BEGIN CERTIFICATE") || !strings.Contains(conf["sslkey"], "BEGIN PRIVATE KEY") || conf["sslcert_path"] != "" {
		t.Errorf("微信通道应带入证书内容而不是文件名：%v", keysOf(conf))
	}
	if got := e.count(t, `SELECT count(*) FROM channels WHERE id = 2 AND wx_mp_id = 1 AND wx_mini_id IS NULL`); got != 1 {
		t.Error("微信通道的公众号绑定应保留，不存在的小程序绑定应解除")
	}
	if got := e.count(t, `SELECT count(*) FROM channels WHERE id = 3 AND status = 0 AND mode = $1`, model.ChannelModeDirect); got != 1 {
		t.Error("没有对应插件的通道应导入为关闭")
	}
	if got := e.text(t, `SELECT items::text FROM channel_rolls WHERE id = 1`); !strings.Contains(got, `"channel_id": 1`) || strings.Contains(got, `"channel_id": 8`) {
		t.Errorf("轮询组成员不对：%s", got)
	}
	if got := e.text(t, `SELECT appsecret FROM wx_accounts WHERE id = 1`); !secret.IsSealed(got) {
		t.Error("公众号密钥应以密文保存")
	}

	// ---- 支付方式：源库的按原 ID；目标库内置而源库没有的（ID 冲突）换新 ID 保留
	if got := e.text(t, `SELECT name FROM pay_types WHERE id = 5`); got != "jdpay" {
		t.Errorf("支付方式 5 应是源库的 jdpay，得到 %s", got)
	}
	if got := e.text(t, `SELECT name FROM pay_types WHERE id = 6`); got != "paypal" {
		t.Errorf("支付方式 6 应是源库的 paypal，得到 %s", got)
	}
	if got := e.count(t, `SELECT count(*) FROM pay_types WHERE name = 'paypal'`); got != 1 {
		t.Errorf("paypal 应只有一行，得到 %d", got)
	}
	if got := e.count(t, `SELECT count(*) FROM pay_types WHERE name = 'stripe' AND id > 100`); got != 1 {
		t.Errorf("内置的 stripe 应换用新 ID 保留，得到 %d 行", got)
	}
	if got := e.count(t, `SELECT count(*) FROM pay_types WHERE name IN ('qqpay', 'bank')`); got != 2 {
		t.Errorf("源库没有、ID 也不冲突的内置支付方式应原样保留，得到 %d 行", got)
	}

	// ---- 用户组
	if got := e.text(t, `SELECT settings::text FROM merchant_groups WHERE id = 1`); !strings.Contains(got, sysconf.KeySettleRateBP) || strings.Contains(got, sysconf.KeySettleOpen) {
		t.Errorf("用户组覆盖配置不对：%s", got)
	}
	if got := e.count(t, `SELECT count(*) FROM group_pay_rules WHERE group_id = 1 AND pay_type_id = 1 AND mode = $1 AND roll_id = 1 AND rate_bp = 9950`, model.RuleRoll); got != 1 {
		t.Error("用户组 1 的支付宝规则应指向轮询组 1")
	}
	if got := e.count(t, `SELECT count(*) FROM group_pay_rules WHERE group_id = 1 AND pay_type_id = 5 AND mode = $1`, model.RuleOff); got != 1 {
		t.Error("用户组 1 的京东规则应为关闭")
	}

	// ---- 系统配置与平台密钥
	if got := e.text(t, `SELECT v FROM sys_config WHERE k = $1`, sysconf.KeySiteName); got != "示例支付" {
		t.Errorf("站点名称 = %s", got)
	}
	if got := e.text(t, `SELECT v FROM sys_config WHERE k = $1`, sysconf.KeySettleMinAmount); got != "30.00" {
		t.Errorf("最低结算金额 = %s", got)
	}
	sealedPriv := e.text(t, `SELECT v FROM sys_config WHERE k = $1`, sysconf.KeyPlatformPrivateKey)
	if plain, err := e.box.Open(sealedPriv); err != nil || !secret.IsSealed(sealedPriv) || strings.TrimSpace(plain) != strings.TrimSpace(e.priv) {
		t.Errorf("平台私钥应加密保存且内容不变：%v", err)
	}
	pk, err1 := sign.ParsePrivateKey(e.priv)
	pubKey, err2 := sign.ParsePublicKey(e.text(t, `SELECT v FROM sys_config WHERE k = $1`, sysconf.KeyPlatformPublicKey))
	if err1 != nil || err2 != nil || !pk.PublicKey.Equal(pubKey) {
		t.Errorf("平台公钥应与私钥匹配：%v %v", err1, err2)
	}
	if got := e.text(t, `SELECT v FROM sys_config WHERE k = $1`, sysconf.KeySMTPPass); !secret.IsSealed(got) {
		t.Error("SMTP 口令应以密文保存")
	}
	if strings.Join(rep.UnmappedConfig, ",") != "cronkey,template" {
		t.Errorf("无法映射的配置 key：%v", rep.UnmappedConfig)
	}

	// ---- 管理员
	var (
		adminHash  string
		totpSecret *string
		totpOn     bool
		isSuper    bool
	)
	if err := e.pool.QueryRow(ctx, `SELECT password_hash, totp_secret, totp_enabled, is_super FROM admin_users WHERE username = 'root'`).
		Scan(&adminHash, &totpSecret, &totpOn, &isSuper); err != nil {
		t.Fatal(err)
	}
	if ok, _ := auth.VerifyPassword(adminHash, "admin-pass-1", ""); !ok || !isSuper {
		t.Error("管理员口令（bcrypt）应原样可用")
	}
	if !totpOn || totpSecret == nil || !secret.IsSealed(*totpSecret) {
		t.Error("管理员的两步验证应保持开启，密钥加密保存")
	} else if plain, _ := e.box.Open(*totpSecret); plain != "JBSWY3DPEHPK3PXP" {
		t.Error("两步验证密钥解密后不对")
	}
	if got := e.count(t, `SELECT count(*) FROM admin_users WHERE username = 'ops' AND NOT is_super AND permissions = $1`, []string{model.PermOrderView}); got != 1 {
		t.Error("普通管理员应只得到查看类权限")
	}
	if got := e.count(t, `SELECT count(*) FROM audit_logs a JOIN admin_users u ON u.id = a.actor_id
		WHERE a.actor_type = $1 AND a.action = 'login' AND u.username = 'root'`, model.ActorAdmin); got != 1 {
		t.Error("管理员登录日志应关联到导入后的管理员 ID")
	}

	// ---- 其它
	if got := e.text(t, `SELECT domain FROM merchant_domains`); got != "shop.example.com" {
		t.Errorf("域名应转成小写：%s", got)
	}
	if got := e.count(t, `SELECT count(*) FROM settlements WHERE merchant_id = 1001 AND amount = 10000 AND fee = 50 AND real_amount = 9950 AND status = $1`, model.SettleDone); got != 1 {
		t.Error("结算记录不对")
	}
	if rep.NotMigratedTable["crontab"] != 1 {
		t.Errorf("不迁移但有数据的表应列在报告里：%v", rep.NotMigratedTable)
	}

	// ---- 报告文本：只含计数、金额与标识，不含任何密钥 / 口令 / 配置值
	var buf bytes.Buffer
	rep.WriteText(&buf)
	text := buf.String()
	for _, secretValue := range []string{"key-of-1000", "alipay-private-key", "wx-api-key-1", "wx-app-secret-1", "smtp-password-1",
		"JBSWY3DPEHPK3PXP", e.bcrypt, "BEGIN CERTIFICATE", "PRIVATE KEY", "Owner@Example.com", "13800000000", e.cert} {
		if strings.Contains(text, secretValue) {
			t.Errorf("报告里出现了不该出现的内容：%q", secretValue)
		}
	}
	for _, want := range []string{"mystery", "template", "T004", "T008", "#dup1", "1003"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里应提到 %q", want)
		}
	}
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestImportDryRunWritesNothing(t *testing.T) {
	e := newEnv(t)
	opts := e.opts()
	opts.DryRun = true
	before := e.count(t, `SELECT count(*) FROM sys_config`)
	rep := mustImport(t, e, e.fixture(), opts)
	if rep.Committed || !rep.DryRun {
		t.Fatalf("演练不应提交：%+v", rep)
	}
	if st := rep.Table("order"); st == nil || st.Imported != 9 || st.InTarget != 9 {
		t.Errorf("演练的报告应与真实导入一致：%+v", st)
	}
	if len(rep.Merchants) != 5 || len(rep.Money) == 0 {
		t.Errorf("演练也应给出余额与金额校验：%d %d", len(rep.Merchants), len(rep.Money))
	}
	for _, table := range []string{"merchants", "orders", "refunds", "balance_records", "channels", "admin_users", "notify_tasks", "stats_daily", "audit_logs"} {
		if n := e.count(t, "SELECT count(*) FROM "+table); n != 0 {
			t.Errorf("演练后 %s 不应有数据，得到 %d 行", table, n)
		}
	}
	if after := e.count(t, `SELECT count(*) FROM sys_config`); after != before {
		t.Errorf("演练不应改动系统配置：%d → %d", before, after)
	}
	if got := e.text(t, `SELECT name FROM pay_types WHERE id = 6`); got != "stripe" {
		t.Errorf("演练不应改动支付方式：%s", got)
	}
	// 演练之后可以直接正式导入；这里顺带验证 DisableChannels：通道全部关闭，参数照常带入
	opts = e.opts()
	opts.DisableChannels = true
	rep = mustImport(t, e, e.fixture(), opts)
	if n := e.count(t, `SELECT count(*) FROM channels WHERE status <> 0`); n != 0 {
		t.Errorf("DisableChannels 时不应有开启的通道：%d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM channels WHERE config <> ''`); n != 3 {
		t.Errorf("通道参数应照常带入：%d", n)
	}
	found := false
	for _, w := range rep.Warnings {
		found = found || strings.Contains(w.Msg, "--disable-channels")
	}
	if !found {
		t.Error("报告里应说明通道被统一关闭")
	}
}

func TestImportRefusesNonEmptyTargetUnlessTruncate(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)
	first := mustImport(t, e, e.fixture(), e.opts())

	// 再次导入：目标库已有业务数据，明确拒绝，且什么都不改
	rep, err := importer.Import(ctx, e.deps, e.fixture(), e.opts())
	if !isStatus(err, 409) {
		t.Fatalf("应拒绝导入到已有数据的库，得到 %v", err)
	}
	if rep == nil || rep.Committed {
		t.Error("被拒绝时不应提交")
	}
	if n := e.count(t, `SELECT count(*) FROM orders`); n != 9 {
		t.Errorf("被拒绝后数据不应变化：%d", n)
	}

	// --truncate 需要二次确认（演练除外）
	opts := e.opts()
	opts.Truncate = true
	if _, err := importer.Import(ctx, e.deps, e.fixture(), opts); !isStatus(err, 400) {
		t.Fatalf("没有 --yes 时应拒绝 --truncate，得到 %v", err)
	}
	opts.DryRun = true
	if rep := mustImport(t, e, e.fixture(), opts); rep.Committed {
		t.Error("演练不应提交")
	}
	if n := e.count(t, `SELECT count(*) FROM orders`); n != 9 {
		t.Errorf("带 --truncate 的演练不应清空数据：%d", n)
	}

	// 确认后：清空业务表并重新导入，结果与第一次一致；系统配置按 key 覆盖，管理员按用户名合并
	admin := testutil.NewAdmin(t, e.pool)
	opts.DryRun, opts.Yes = false, true
	second := mustImport(t, e, e.fixture(), opts)
	for _, st := range first.Tables {
		st2 := second.Table(st.Source)
		if st2 == nil || st2.Imported != st.Imported || st2.Skipped != st.Skipped || st2.Mismatch {
			if st.Source == "adminuser" && st2 != nil && st2.Imported == 0 && st2.Skipped == 2 && !st2.Mismatch {
				continue // 第二次：两个管理员都已存在，保留现有账号
			}
			t.Errorf("重新导入后 %s 的结果与第一次不同：%+v → %+v", st.Source, st, st2)
		}
	}
	for table, want := range map[string]int64{"merchants": 5, "orders": 9, "balance_records": 7, "notify_tasks": 5, "audit_logs": 3, "group_pay_rules": 4} {
		if got := e.count(t, "SELECT count(*) FROM "+table); got != want {
			t.Errorf("重新导入后 %s 有 %d 行，期望 %d", table, got, want)
		}
	}
	if got := e.count(t, `SELECT count(*) FROM admin_users`); got != 3 {
		t.Errorf("管理员应为 3 个（导入的 2 个 + 已有的 1 个），得到 %d", got)
	}
	if got := e.count(t, `SELECT count(*) FROM admin_users WHERE id = $1`, admin.ID); got != 1 {
		t.Error("--truncate 不应删除已有的管理员")
	}
	if got := e.count(t, `SELECT count(*) FROM pay_types WHERE name = 'stripe'`); got != 1 {
		t.Errorf("重新导入后内置的 stripe 仍应只有一行，得到 %d", got)
	}
	if second.LedgerFailures() != 1 {
		t.Errorf("重新导入后的账本校验结果应与第一次一致，得到 %d", second.LedgerFailures())
	}
}

// failingSource 在读到指定的表时返回错误，用来验证「任何一步失败都整体回滚」。
type failingSource struct {
	importer.MemSource
	failOn string
}

var errBoom = errors.New("模拟的源库读取失败")

func (f failingSource) Each(ctx context.Context, table, orderBy string, fn func(importer.Row) error) error {
	if table == f.failOn {
		n := 0
		return f.MemSource.Each(ctx, table, orderBy, func(r importer.Row) error {
			if n++; n > 1 {
				return errBoom
			}
			return fn(r)
		})
	}
	return f.MemSource.Each(ctx, table, orderBy, fn)
}

func TestImportRollsBackEverythingOnFailure(t *testing.T) {
	e := newEnv(t)
	before := e.count(t, `SELECT count(*) FROM sys_config`)
	for _, table := range []string{"user", "record", "log"} {
		rep, err := importer.Import(testutil.Ctx(t), e.deps, failingSource{MemSource: e.fixture(), failOn: table}, e.opts())
		if !errors.Is(err, errBoom) {
			t.Fatalf("在 %s 处失败时应返回原始错误，得到 %v", table, err)
		}
		if rep == nil || rep.Committed {
			t.Errorf("失败时不应提交")
		}
		for _, tbl := range []string{"merchants", "orders", "balance_records", "channels", "admin_users", "wx_accounts", "notify_tasks", "stats_daily"} {
			if n := e.count(t, "SELECT count(*) FROM "+tbl); n != 0 {
				t.Errorf("在 %s 处失败后 %s 不应有数据，得到 %d 行", table, tbl, n)
			}
		}
		if after := e.count(t, `SELECT count(*) FROM sys_config`); after != before {
			t.Errorf("失败后系统配置不应变化：%d → %d", before, after)
		}
	}
	// 失败之后可以直接重跑
	mustImport(t, e, e.fixture(), e.opts())
}

func TestImportOnlySelectedSteps(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)

	opts := e.opts()
	opts.Only = []string{"nonsense"}
	if _, err := importer.Import(ctx, e.deps, e.fixture(), opts); !isStatus(err, 400) {
		t.Fatalf("不认识的 --only 应报错，得到 %v", err)
	}

	// 第一批：基础数据
	opts.Only = []string{"config", "pay_type", "weixin", "channel", "pay_roll", "group", "user"}
	rep := mustImport(t, e, e.fixture(), opts)
	if rep.Table("order") != nil {
		t.Error("没有选择的数据不应出现在报告里")
	}
	if n := e.count(t, `SELECT count(*) FROM merchants`); n != 5 {
		t.Errorf("商户应已导入：%d", n)
	}
	if n := e.count(t, `SELECT count(*) FROM orders`) + e.count(t, `SELECT count(*) FROM admin_users`); n != 0 {
		t.Errorf("没有选择的数据不应被导入：%d", n)
	}
	for _, mc := range rep.Merchants {
		if mc.SourceBalance != mc.TargetBalance {
			t.Errorf("商户 %d 余额不一致", mc.ID)
		}
	}

	// 第二批：交易数据（引用第一批已在库里的商户与通道）
	opts.Only = []string{"orders", "refunds", "records"}
	rep = mustImport(t, e, e.fixture(), opts)
	if st := rep.Table("order"); st == nil || st.Imported != 9 || st.Mismatch {
		t.Errorf("订单导入结果不对：%+v", st)
	}
	if got := e.count(t, `SELECT rate_bp FROM orders WHERE trade_no = 'T001'`); got != 9900 {
		t.Errorf("分批导入时也应能取到通道费率：%d", got)
	}

	// 同一批再来一次：这些表已有数据，拒绝
	if _, err := importer.Import(ctx, e.deps, e.fixture(), opts); !isStatus(err, 409) {
		t.Fatalf("重复导入同一批应被拒绝，得到 %v", err)
	}
}

func TestImportSourceWithoutOptionalTables(t *testing.T) {
	// 开源版的表更少（没有管理员表、用户组、轮询、代付等），列也更少：应当照常导入
	e := newEnv(t)
	src := importer.MemSource{
		"config": {row("k", "sitename", "v", "小站"), row("k", "admin_user", "v", "admin"), row("k", "admin_pwd", "v", "plain-admin-pass")},
		"type":   {row("id", 1, "name", "alipay", "device", 0, "showname", "支付宝", "status", 1)},
		"channel": {row("id", 1, "type", 1, "plugin", "alipay", "name", "老通道", "rate", "100", "status", 1,
			"appid", "2021000000000009", "appkey", "pub", "appsecret", "priv")},
		"user": {row("uid", 1000, "key", "k", "money", "0.00", "pay", 1, "settle", 1, "status", 1)},
		"order": {row("trade_no", "T1", "out_trade_no", "M1", "uid", 1000, "type", 1, "channel", 1, "name", "x", "money", "1.00",
			"realmoney", "1.00", "getmoney", "1.00", "addtime", "2026-05-01 00:00:00", "endtime", "2026-05-01 00:00:10", "status", 1)},
	}
	rep := mustImport(t, e, src, e.opts())
	if st := rep.Table("adminuser"); st != nil && st.Present {
		t.Error("源库没有管理员表")
	}
	if n := e.count(t, `SELECT count(*) FROM admin_users`); n != 0 {
		t.Errorf("没有管理员表时不应创建管理员：%d", n)
	}
	var buf bytes.Buffer
	rep.WriteText(&buf)
	if strings.Contains(buf.String(), "plain-admin-pass") {
		t.Error("报告里不应出现配置值")
	}
	if !strings.Contains(buf.String(), "admin create") {
		t.Error("没有管理员表时应提示手工创建管理员")
	}
	// 早期版本把通道参数放在列里
	conf := map[string]string{}
	if err := e.box.OpenJSON(e.text(t, `SELECT config FROM channels WHERE id = 1`), &conf); err != nil || conf["appid"] != "2021000000000009" {
		t.Errorf("列里的通道参数应被带入：%v %v", err, keysOf(conf))
	}
	if n := e.count(t, `SELECT count(*) FROM orders WHERE trade_no = 'T1' AND sign_version = $1 AND biz_type = $2`, model.SignV1, model.BizAPI); n != 1 {
		t.Error("缺少的列应取默认值")
	}
	// 商户 1000 有一笔已支付订单但没有任何流水、余额为 0：账本仍然自洽
	if rep.LedgerFailures() != 0 {
		t.Errorf("账本应自洽：%+v", rep.Merchants)
	}
}

// TestImportFromLocalMySQL 是集成测试：只有显式设置了 GOEPAY_IMPORT_TEST_MYSQL_DSN 才运行，
// 用真实的 MySQL 源库走一遍演练（不写入任何数据），并把报告里的源合计与直接查询源库得到的合计对比。
func TestImportFromLocalMySQL(t *testing.T) {
	dsn := os.Getenv("GOEPAY_IMPORT_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("未设置 GOEPAY_IMPORT_TEST_MYSQL_DSN，跳过 MySQL 集成测试")
	}
	prefix := os.Getenv("GOEPAY_IMPORT_TEST_PREFIX")
	if prefix == "" {
		prefix = "pay_"
	}
	e := newEnv(t)
	ctx := testutil.Ctx(t)
	src, err := importer.OpenMySQL(ctx, dsn, prefix)
	if err != nil {
		t.Fatalf("连接源库失败：%v", err)
	}
	defer src.Close()

	counts, err := src.Tables(ctx)
	if err != nil {
		t.Fatal(err)
	}
	opts := importer.Options{DryRun: true, CertDir: os.Getenv("GOEPAY_IMPORT_TEST_CERT_DIR")}
	rep, err := importer.Import(ctx, e.deps, src, opts)
	if err != nil {
		t.Fatalf("演练失败：%v", err)
	}
	if rep.Committed {
		t.Fatal("演练不应提交")
	}
	if p := rep.Problems(); len(p) != 0 {
		t.Errorf("校验问题：%v", p)
	}
	for _, st := range rep.Tables {
		if !st.Present {
			continue
		}
		if want, ok := counts[st.Source]; ok && st.Read != want {
			t.Errorf("%s：读取 %d 行，源库实际 %d 行", st.Source, st.Read, want)
		}
		if st.Read != st.Imported+st.Skipped && st.Source != "config" {
			t.Errorf("%s：读取 %d ≠ 导入 %d + 跳过 %d", st.Source, st.Read, st.Imported, st.Skipped)
		}
		if st.Mismatch {
			t.Errorf("%s：目标行数 %d 与预期不符", st.Source, st.InTarget)
		}
	}
	for _, m := range rep.Money {
		if !m.OK() {
			t.Errorf("金额「%s」不一致：源 %s − 跳过 %s ≠ 目标 %s", m.Name, m.Source, m.Skipped, m.Target)
		}
	}
	for _, mc := range rep.Merchants {
		if mc.SourceBalance != mc.TargetBalance {
			t.Errorf("商户 %d 余额不一致", mc.ID)
		}
	}
	t.Logf("源表 %d 张；订单 读取 %d / 导入 %d / 跳过 %d；账本不自洽的商户 %d 个",
		len(counts), rep.Table("order").Read, rep.Table("order").Imported, rep.Table("order").Skipped, rep.LedgerFailures())
	if n := e.count(t, `SELECT count(*) FROM merchants`) + e.count(t, `SELECT count(*) FROM orders`); n != 0 {
		t.Errorf("演练不应写入数据：%d", n)
	}
}
