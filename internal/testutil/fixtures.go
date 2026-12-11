package testutil

import (
	"fmt"
	"testing"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// TestAPIKey 是造数函数给商户设置的 MD5 密钥（明文写入；secret.Box.Open 对明文原样返回）。
const TestAPIKey = "0123456789abcdef0123456789abcdef"

// NewMerchant 插入一个状态正常的商户。可用 opts 在插入前修改字段：
//
//	m := testutil.NewMerchant(t, pool, func(m *model.Merchant) { m.FeeMode = model.FeeModeBuyer })
//
// 余额固定为 0；需要余额请调用 ledger.Change（或 testutil.GiveBalance）。
func NewMerchant(t testing.TB, q db.Querier, opts ...func(*model.Merchant)) *model.Merchant {
	t.Helper()
	n := Seq()
	email := fmt.Sprintf("merchant%d-%s@example.com", n, randHex(3))
	m := &model.Merchant{
		APIKey:        TestAPIKey,
		Email:         &email,
		Status:        model.MerchantNormal,
		PayStatus:     model.StatusOn,
		SettleStatus:  model.StatusOn,
		SettleType:    model.SettleAlipay,
		SettleAccount: fmt.Sprintf("settle%d@example.com", n),
		SettleName:    "测试商户",
		RefundEnabled: true,
	}
	for _, o := range opts {
		o(m)
	}
	if err := store.MerchantInsert(Ctx(t), q, m); err != nil {
		t.Fatalf("NewMerchant: %v", err)
	}
	return m
}

// NewAdmin 插入一个管理员（默认超管）。password_hash 为占位值，需要登录的测试请自行用 auth.HashPassword 设置。
func NewAdmin(t testing.TB, q db.Querier, opts ...func(*model.AdminUser)) *model.AdminUser {
	t.Helper()
	a := &model.AdminUser{
		Username:     fmt.Sprintf("admin%d_%s", Seq(), randHex(2)),
		PasswordHash: "!",
		IsSuper:      true,
		Status:       model.StatusOn,
	}
	for _, o := range opts {
		o(a)
	}
	if err := store.AdminInsert(Ctx(t), q, a); err != nil {
		t.Fatalf("NewAdmin: %v", err)
	}
	return a
}
