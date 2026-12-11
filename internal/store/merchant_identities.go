package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// IdentityInsert 绑定一个外部身份并回填 i。
// 外部身份已被其它商户绑定、或该商户已绑定同类身份时返回唯一冲突错误（db.IsUniqueViolation）。
func IdentityInsert(ctx context.Context, q db.Querier, i *model.MerchantIdentity) error {
	row, err := getOne[model.MerchantIdentity](ctx, q, `
		INSERT INTO merchant_identities (merchant_id, provider, app_id, open_id, nickname)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING `+cols[model.MerchantIdentity](),
		i.MerchantID, i.Provider, i.AppID, i.OpenID, truncate(i.Nickname, 64))
	if err != nil {
		return err
	}
	*i = *row
	return nil
}

// IdentityGet 按外部身份查询绑定关系。
func IdentityGet(ctx context.Context, q db.Querier, provider, appID, openID string) (*model.MerchantIdentity, error) {
	return getOne[model.MerchantIdentity](ctx, q, `
		SELECT `+cols[model.MerchantIdentity]()+` FROM merchant_identities
		WHERE provider = $1 AND app_id = $2 AND open_id = $3`, provider, appID, openID)
}

// IdentityOfMerchant 查询商户绑定的某类身份。
func IdentityOfMerchant(ctx context.Context, q db.Querier, merchantID int64, provider string) (*model.MerchantIdentity, error) {
	return getOne[model.MerchantIdentity](ctx, q, `
		SELECT `+cols[model.MerchantIdentity]()+` FROM merchant_identities
		WHERE merchant_id = $1 AND provider = $2`, merchantID, provider)
}

// IdentitiesOfMerchant 返回商户的全部身份绑定，按 id 升序。
func IdentitiesOfMerchant(ctx context.Context, q db.Querier, merchantID int64) ([]model.MerchantIdentity, error) {
	return getAll[model.MerchantIdentity](ctx, q, `
		SELECT `+cols[model.MerchantIdentity]()+` FROM merchant_identities WHERE merchant_id = $1 ORDER BY id`, merchantID)
}

// IdentityDelete 解除商户的某类身份绑定，返回是否命中。
func IdentityDelete(ctx context.Context, q db.Querier, merchantID int64, provider string) (bool, error) {
	return hit(ctx, q, `DELETE FROM merchant_identities WHERE merchant_id = $1 AND provider = $2`, merchantID, provider)
}

// IdentityDeleteAll 解除商户的全部身份绑定（第三方账号与手机号验证记录），返回删除的条数。
func IdentityDeleteAll(ctx context.Context, q db.Querier, merchantID int64) (int64, error) {
	tag, err := q.Exec(ctx, `DELETE FROM merchant_identities WHERE merchant_id = $1`, merchantID)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// IdentityPhoneVerified 判断手机号是否为该商户「当前且已验证」的手机号：
// merchants.phone 等于它，并且存在同号码的 phone 身份记录。
func IdentityPhoneVerified(ctx context.Context, q db.Querier, merchantID int64, phone string) (bool, error) {
	if phone == "" {
		return false, nil
	}
	return scalar[bool](ctx, q, `
		SELECT EXISTS (
			SELECT 1 FROM merchant_identities i JOIN merchants m ON m.id = i.merchant_id
			WHERE i.merchant_id = $1 AND i.provider = 'phone' AND i.open_id = $2 AND m.phone = $2)`, merchantID, phone)
}

// IdentityPhoneMerchant 返回以 phone 为「当前且已验证」手机号的商户 ID；没有则返回 ErrNotFound。
func IdentityPhoneMerchant(ctx context.Context, q db.Querier, phone string) (int64, error) {
	return scalar[int64](ctx, q, `
		SELECT m.id FROM merchant_identities i JOIN merchants m ON m.id = i.merchant_id
		WHERE i.provider = 'phone' AND i.app_id = '' AND i.open_id = $1 AND m.phone = $1`, phone)
}

// IdentitySetPhone 把 phone 记为商户已验证的手机号（在与写入 merchants.phone 相同的事务内调用）：
// 先清掉该号码上已经失效的验证记录（原主人已换号）与本商户旧号码的记录，再写入新记录。
func IdentitySetPhone(ctx context.Context, q db.Querier, merchantID int64, phone string) error {
	if _, err := q.Exec(ctx, `
		DELETE FROM merchant_identities i
		WHERE i.provider = 'phone' AND (
			i.merchant_id = $1
			OR (i.open_id = $2 AND NOT EXISTS (SELECT 1 FROM merchants m WHERE m.id = i.merchant_id AND m.phone = $2)))`,
		merchantID, phone); err != nil {
		return err
	}
	_, err := q.Exec(ctx, `
		INSERT INTO merchant_identities (merchant_id, provider, app_id, open_id) VALUES ($1, 'phone', '', $2)`,
		merchantID, phone)
	return err
}
