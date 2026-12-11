package store

import (
	"context"
	"strings"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// DomainInsert 登记一个授权域名并回填 d。同一商户重复登记返回唯一冲突错误。
// 域名的规范化（小写、去端口）由 service 完成，本层按原值存取与比较。
func DomainInsert(ctx context.Context, q db.Querier, d *model.MerchantDomain) error {
	row, err := getOne[model.MerchantDomain](ctx, q, `
		INSERT INTO merchant_domains (merchant_id, domain, status) VALUES ($1, $2, $3)
		RETURNING `+cols[model.MerchantDomain](), d.MerchantID, d.Domain, d.Status)
	if err != nil {
		return err
	}
	*d = *row
	return nil
}

// DomainGet 按 ID 查询授权域名。
func DomainGet(ctx context.Context, q db.Querier, id int64) (*model.MerchantDomain, error) {
	return getOne[model.MerchantDomain](ctx, q, `SELECT `+cols[model.MerchantDomain]()+` FROM merchant_domains WHERE id = $1`, id)
}

// DomainApproved 判断域名是否为该商户已审核通过的授权域名（命中 (merchant_id, domain) 唯一索引）。
func DomainApproved(ctx context.Context, q db.Querier, merchantID int64, domain string) (bool, error) {
	if domain == "" {
		return false, nil
	}
	return scalar[bool](ctx, q, `
		SELECT EXISTS (SELECT 1 FROM merchant_domains WHERE merchant_id = $1 AND domain = $2 AND status = 1)`, merchantID, domain)
}

// DomainsOfMerchant 返回某商户的全部授权域名，按 id 升序。
func DomainsOfMerchant(ctx context.Context, q db.Querier, merchantID int64) ([]model.MerchantDomain, error) {
	return getAll[model.MerchantDomain](ctx, q,
		`SELECT `+cols[model.MerchantDomain]()+` FROM merchant_domains WHERE merchant_id = $1 ORDER BY id`, merchantID)
}

// DomainSetStatus 审核域名（0 待审核 1 通过 2 拒绝）。返回是否命中。
func DomainSetStatus(ctx context.Context, q db.Querier, id int64, status int16) (bool, error) {
	return hit(ctx, q, `UPDATE merchant_domains SET status = $2 WHERE id = $1`, id, status)
}

// DomainDelete 删除授权域名，返回是否命中。merchantID 非 0 时要求域名属于该商户（商户中心用），为 0 时不限（后台用）。
func DomainDelete(ctx context.Context, q db.Querier, id, merchantID int64) (bool, error) {
	if merchantID != 0 {
		return hit(ctx, q, `DELETE FROM merchant_domains WHERE id = $1 AND merchant_id = $2`, id, merchantID)
	}
	return hit(ctx, q, `DELETE FROM merchant_domains WHERE id = $1`, id)
}

// DomainFilter 是域名审核列表的过滤条件。
type DomainFilter struct {
	MerchantID int64
	Status     *int16
	Keyword    string // 模糊匹配域名
}

// DomainList 分页查询授权域名，按 id 倒序。
func DomainList(ctx context.Context, q db.Querier, f DomainFilter, p Page) ([]model.MerchantDomain, int64, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		w.add("domain ILIKE ?", likePattern(kw))
	}
	return listPage[model.MerchantDomain](ctx, q, cols[model.MerchantDomain](), "merchant_domains", &w, " ORDER BY id DESC", p)
}
