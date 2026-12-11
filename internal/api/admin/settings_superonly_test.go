package admin_test

import (
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// 回归（安全审查 M1）：与密钥成对使用的地址 / 账号 / 公钥类配置只有超级管理员可以修改；
// 普通管理员整组保存时带上未改动的值不受影响。
func TestSettingsSuperOnly(t *testing.T) {
	e := setup(t)
	c, _ := e.super()
	conf := e.as(e.newAdmin(model.PermSystemConfig))

	keys := []string{
		sysconf.KeySMTPHost, sysconf.KeySMTPPort, sysconf.KeySMTPSSL, sysconf.KeySMTPUser,
		sysconf.KeySMSProvider, sysconf.KeySMSKeyID,
		sysconf.KeyOAuthWechatAccountID, sysconf.KeyOAuthAlipayAppID, sysconf.KeyOAuthAlipayPublicKey, sysconf.KeyOAuthAlipayGateway,
		sysconf.KeyNoticeTelegramBase,
	}
	for _, k := range keys {
		if d, ok := sysconf.Lookup(k); !ok || !d.SuperOnly {
			t.Fatalf("%s 应标记为 SuperOnly", k)
		}
	}
	evil := map[string]any{
		sysconf.KeySMTPHost:             "smtp.attacker.example.com",
		sysconf.KeySMTPPort:             25,
		sysconf.KeySMTPSSL:              false,
		sysconf.KeySMTPUser:             "someone@example.com",
		sysconf.KeySMSKeyID:             "attacker",
		sysconf.KeyOAuthAlipayGateway:   "https://gw.attacker.example.com/gateway.do",
		sysconf.KeyOAuthAlipayPublicKey: "MIIB-attacker",
		sysconf.KeyNoticeTelegramBase:   "https://tg.attacker.example.com",
	}
	for k, v := range evil {
		conf.put("/settings", map[string]any{"values": map[string]any{k: v}}).fail(http.StatusForbidden, 0)
		conf.del("/settings/"+k).fail(http.StatusForbidden, 0)
	}
	if e.a.Conf.GetString(e.ctx, sysconf.KeySMTPHost) != "" || e.a.Conf.GetString(e.ctx, sysconf.KeyNoticeTelegramBase) != "" {
		t.Fatal("被拒绝的修改不应生效")
	}
	// 超管可以改
	c.put("/settings", map[string]any{"values": map[string]any{sysconf.KeySMTPHost: "smtp.example.com"}}).ok()
	if e.a.Conf.GetString(e.ctx, sysconf.KeySMTPHost) != "smtp.example.com" {
		t.Fatal("超管应能修改")
	}
	// 普通管理员整组保存（带上未改动的超管项）不受影响
	conf.put("/settings", map[string]any{"values": map[string]any{
		sysconf.KeySMTPHost: "smtp.example.com", sysconf.KeySMTPPort: 465, sysconf.KeySMTPSSL: true, sysconf.KeySMTPFrom: "noreply@example.com",
	}}).ok()
	if e.a.Conf.GetString(e.ctx, sysconf.KeySMTPFrom) != "noreply@example.com" {
		t.Fatal("普通项应保存")
	}
	// 列表里标出 super_only
	g := c.get("/settings").ok()
	found := false
	for _, grp := range g.list("groups") {
		for _, it := range grp.(map[string]any)["items"].([]any) {
			row := it.(map[string]any)
			if row["key"] == sysconf.KeySMTPHost {
				found = row["super_only"] == true
			}
		}
	}
	if !found {
		t.Fatal("设置列表应给出 super_only 标记")
	}
}
