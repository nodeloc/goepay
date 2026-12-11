package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBizError(t *testing.T) {
	e := Rejected("余额不足，还差 %s 元", "1.00")
	if e.HTTPStatus != http.StatusUnprocessableEntity || e.Code != 422 || e.Error() != "余额不足，还差 1.00 元" {
		t.Fatalf("%+v", e)
	}
	// 不带参数时不做格式化（消息里可以有 %）
	if BadRequest("费率 100% 无效").Msg != "费率 100% 无效" {
		t.Fatal("无参数时不应格式化")
	}
	wrapped := fmt.Errorf("ledger: %w", ErrInsufficientBalance.WithMsg("商户余额不足，无法退款"))
	be, ok := AsBizError(wrapped)
	if !ok || be.Code != CodeInsufficientBalance || be.Msg != "商户余额不足，无法退款" {
		t.Fatalf("%+v %v", be, ok)
	}
	if !errors.Is(wrapped, ErrInsufficientBalance) {
		t.Fatal("errors.Is 应按业务码匹配")
	}
	if errors.Is(wrapped, ErrNotImplemented) || errors.Is(errors.New("x"), ErrInsufficientBalance) {
		t.Fatal("不同业务码不应匹配")
	}
	if ErrInsufficientBalance.Msg != "商户余额不足" {
		t.Fatal("WithMsg 不得修改原值")
	}
	if _, ok := AsBizError(errors.New("db down")); ok {
		t.Fatal("普通错误不是 BizError")
	}
	if ErrMsg(errors.New("pq: secret detail"), "系统繁忙") != "系统繁忙" || ErrMsg(NotFound("订单不存在"), "x") != "订单不存在" {
		t.Fatal("ErrMsg 行为不符")
	}
	for name, c := range map[string]struct {
		e      *BizError
		status int
	}{
		"400": {BadRequest("x"), 400}, "401": {Unauthorized("x"), 401}, "403": {Forbidden("x"), 403},
		"404": {NotFound("x"), 404}, "409": {Conflict("x"), 409}, "429": {TooMany("x"), 429}, "500": {Internal("x"), 500},
		"501": {ErrNotImplemented, 501},
	} {
		if c.e.HTTPStatus != c.status || c.e.Code == 0 {
			t.Errorf("%s: %+v", name, c.e)
		}
	}
}

func TestPerms(t *testing.T) {
	all := AllPerms()
	if len(all) < 19 {
		t.Fatalf("权限点数量 %d", len(all))
	}
	seen := map[string]bool{}
	for _, p := range all {
		if p.Key == "" || p.Group == "" || p.Title == "" || !strings.Contains(p.Key, ".") {
			t.Errorf("权限点定义不完整：%+v", p)
		}
		if seen[p.Key] {
			t.Errorf("重复：%s", p.Key)
		}
		seen[p.Key] = true
	}
	for _, k := range []string{PermOrderView, PermOrderRefund, PermMerchantBalance, PermChannelEdit, PermSettleOperate, PermTransferOperate, PermComplaintOperate, PermRiskManage, PermSystemConfig, PermSystemAdmin, PermSystemLog} {
		if !ValidPerm(k) {
			t.Errorf("%s 应已注册", k)
		}
	}
	if ValidPerm("order.delete") {
		t.Fatal("未定义的权限点")
	}
	if bad := InvalidPerms([]string{PermOrderView, "x.y", "z"}); len(bad) != 2 {
		t.Fatalf("InvalidPerms=%v", bad)
	}
	if !HasPerms(true, nil, PermSystemAdmin) {
		t.Fatal("超管拥有全部权限")
	}
	owned := []string{PermOrderView, PermOrderRefund}
	if !HasPerms(false, owned, PermOrderView) || !HasPerms(false, owned, PermOrderView, PermOrderRefund) || !HasPerms(false, owned) {
		t.Fatal("应通过")
	}
	if HasPerms(false, owned, PermOrderView, PermMerchantEdit) || HasPerms(false, nil, PermOrderView) {
		t.Fatal("缺少权限时应拒绝")
	}

	// 可追加；重复注册 panic
	if !ValidPerm("test.extra") { // 注册表是进程级的：-count 重复运行时只追加一次
		RegisterPerms(PermDef{"test.extra", "测试", "追加的权限点"})
		if !ValidPerm("test.extra") || len(AllPerms()) != len(all)+1 {
			t.Fatal("追加失败")
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("重复注册应 panic")
		}
	}()
	RegisterPerms(PermDef{"test.extra", "测试", "重复"})
}

func TestDate(t *testing.T) {
	// UTC 2024-12-31 16:00 = 北京时间 2025-01-01 00:00
	d := DateOf(time.Date(2024, 12, 31, 16, 0, 0, 0, time.UTC))
	if d.String() != "2025-01-01" {
		t.Fatalf("业务日应按北京时间：%s", d)
	}
	if DateOf(time.Date(2024, 12, 31, 15, 59, 59, 0, time.UTC)).String() != "2024-12-31" {
		t.Fatal("边界前一秒应为前一天")
	}
	if d.AddDays(-1).String() != "2024-12-31" || d.AddDays(31).String() != "2025-02-01" {
		t.Fatal("AddDays 错误")
	}
	if !d.AddDays(-1).Before(d) || d.Before(d) {
		t.Fatal("Before 错误")
	}
	if !d.Time().Equal(time.Date(2024, 12, 31, 16, 0, 0, 0, time.UTC)) {
		t.Fatalf("Time()=%v", d.Time())
	}
	b, _ := json.Marshal(struct {
		D Date `json:"d"`
	}{d})
	if string(b) != `{"d":"2025-01-01"}` {
		t.Fatalf("json=%s", b)
	}
	var back struct {
		D Date `json:"d"`
	}
	if err := json.Unmarshal(b, &back); err != nil || back.D != d {
		t.Fatalf("%v %v", back, err)
	}
	if err := json.Unmarshal([]byte(`{"d":"2025/01/01"}`), &back); err == nil {
		t.Fatal("非法格式应报错")
	}
	if _, err := ParseDate("2025-02-30"); err == nil {
		t.Fatal("不存在的日期应报错")
	}
	v, _ := d.DateValue()
	var scanned Date
	if err := scanned.ScanDate(v); err != nil || scanned != d {
		t.Fatalf("pg 往返：%v %v", scanned, err)
	}
	if z, _ := (Date{}).DateValue(); z.Valid {
		t.Fatal("零值应写入 NULL")
	}
}

func TestEnumNames(t *testing.T) {
	if OrderStatusName(OrderPaid) != "已支付" || OrderStatusName(99) != "未知" {
		t.Fatal("订单状态名")
	}
	if SettleStatusName(SettleRejected) != "已驳回" || RefundStatusName(RefundProcessing) != "处理中" {
		t.Fatal("状态名")
	}
	if BalanceBizName(BalOrderIncome) != "订单收入" || BalanceBizName("custom") != "custom" {
		t.Fatal("流水类型名")
	}
	if !ValidSettleType(SettleBank) || ValidSettleType(0) || ValidSettleType(5) {
		t.Fatal("ValidSettleType")
	}
}

// 敏感列永远不能被 JSON 序列化；其余字段的 json tag 必须等于 db tag（即列名）。
func TestStructTags(t *testing.T) {
	secretCols := map[string]bool{"api_key": true, "password_hash": true, "totp_secret": true, "config": true, "appsecret": true}
	types := []any{
		SysConfig{}, AdminUser{}, AuditLog{}, Announcement{}, Job{}, PayType{}, WxAccount{}, Channel{}, ChannelRoll{},
		MerchantGroup{}, GroupPayRule{}, Merchant{}, MerchantDomain{}, InviteCode{}, Order{}, Refund{}, NotifyTask{},
		BalanceRecord{}, SettleBatch{}, Settlement{}, Transfer{}, Blacklist{}, RiskEvent{}, Complaint{}, ComplaintReply{}, StatsDaily{},
	}
	for _, v := range types {
		rt := reflect.TypeOf(v)
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			col, js := f.Tag.Get("db"), f.Tag.Get("json")
			if col == "" {
				t.Errorf("%s.%s 缺少 db tag", rt.Name(), f.Name)
				continue
			}
			if secretCols[col] {
				if js != "-" {
					t.Errorf("%s.%s 是敏感列，json tag 必须为 \"-\"", rt.Name(), f.Name)
				}
				continue
			}
			if js != col {
				t.Errorf("%s.%s json tag %q 应等于列名 %q", rt.Name(), f.Name, js, col)
			}
		}
	}
	m := Merchant{ID: 1001, APIKey: "enc:v1:xxx", PasswordHash: "argon2id$..."}
	b, _ := json.Marshal(m)
	if strings.Contains(string(b), "enc:v1") || strings.Contains(string(b), "argon2id") {
		t.Fatalf("敏感字段泄露：%s", b)
	}
	if !strings.Contains(string(b), `"balance":"0.00"`) {
		t.Fatalf("金额应为元字符串：%s", b)
	}
}
