package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
)

// LegacyPassword 是一条仍为易支付旧格式（epaymd5$）的商户口令哈希。
type LegacyPassword struct {
	ID           int64  `db:"id"`
	PasswordHash string `db:"password_hash"`
}

// MerchantLegacyPasswords 按 ID 升序取 afterID 之后、口令哈希以 prefix 开头的商户（最多 limit 条）。
func MerchantLegacyPasswords(ctx context.Context, q db.Querier, prefix string, afterID int64, limit int) ([]LegacyPassword, error) {
	return getAll[LegacyPassword](ctx, q, `
		SELECT id, password_hash FROM merchants
		WHERE id > $1 AND starts_with(password_hash, $2)
		ORDER BY id LIMIT $3`, afterID, prefix, limit)
}

// MerchantReplacePasswordHash 在口令哈希仍等于 old 时替换为 hash（期间商户改过密码或登录升级过则不动）。返回是否替换。
func MerchantReplacePasswordHash(ctx context.Context, q db.Querier, id int64, old, hash string) (bool, error) {
	return hit(ctx, q, `UPDATE merchants SET password_hash = $3, updated_at = now() WHERE id = $1 AND password_hash = $2`, id, old, hash)
}
