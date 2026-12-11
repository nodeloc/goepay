package store

import (
	"context"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

var merchantUpdatable = updatable[model.Merchant]("id", "balance", "created_at", "updated_at")

// MerchantGet 按 pid 查询商户。
func MerchantGet(ctx context.Context, q db.Querier, id int64) (*model.Merchant, error) {
	return getOne[model.Merchant](ctx, q, `SELECT `+cols[model.Merchant]()+` FROM merchants WHERE id = $1`, id)
}

// MerchantGetForUpdate 查询并锁定商户行（事务内使用；余额变更一律经 ledger）。
func MerchantGetForUpdate(ctx context.Context, q db.Querier, id int64) (*model.Merchant, error) {
	return getOne[model.Merchant](ctx, q, `SELECT `+cols[model.Merchant]()+` FROM merchants WHERE id = $1 FOR UPDATE`, id)
}

// MerchantGetByEmail 按邮箱查询（不区分大小写，命中 merchants_email_uq）。
func MerchantGetByEmail(ctx context.Context, q db.Querier, email string) (*model.Merchant, error) {
	return getOne[model.Merchant](ctx, q,
		`SELECT `+cols[model.Merchant]()+` FROM merchants WHERE lower(email) = lower($1) AND email IS NOT NULL AND email <> ''`, email)
}

// MerchantGetByPhone 按手机号查询（命中 merchants_phone_uq）。
func MerchantGetByPhone(ctx context.Context, q db.Querier, phone string) (*model.Merchant, error) {
	return getOne[model.Merchant](ctx, q,
		`SELECT `+cols[model.Merchant]()+` FROM merchants WHERE phone = $1 AND phone IS NOT NULL AND phone <> ''`, phone)
}

// MerchantGetByAccount 按登录账号查询：含 @ 视为邮箱，否则视为手机号。
func MerchantGetByAccount(ctx context.Context, q db.Querier, account string) (*model.Merchant, error) {
	if strings.Contains(account, "@") {
		return MerchantGetByEmail(ctx, q, account)
	}
	return MerchantGetByPhone(ctx, q, account)
}

// MerchantInsert 插入商户并回填 m（ID 为 0 时由序列分配；CreatedAt 为零值时取 now()）。
// 余额固定从 0 开始，初始余额必须经 ledger 记账。导入器按原 pid 写入后需调用 SyncIdentity。
func MerchantInsert(ctx context.Context, q db.Querier, m *model.Merchant) error {
	row, err := getOne[model.Merchant](ctx, q, `
		INSERT INTO merchants (
			id, group_id, parent_id, api_key, key_type, public_key, password_hash, email, phone, qq, site_url,
			settle_type, settle_account, settle_name, status, pay_status, settle_status,
			refund_enabled, transfer_enabled, key_login, fee_mode, pay_min, pay_max,
			totp_secret, totp_enabled, settings, remark, last_login_at, created_at, updated_at, email_unverified
		) VALUES (
			COALESCE($1, nextval(pg_get_serial_sequence('merchants', 'id'))), $2, $3, $4, $5, $6, $7, $8, $9, $10, $11,
			$12, $13, $14, $15, $16, $17,
			$18, $19, $20, $21, $22, $23,
			$24, $25, $26::jsonb, $27, $28, COALESCE($29, now()), COALESCE($29, now()), $30
		) RETURNING `+cols[model.Merchant](),
		nullID(m.ID), m.GroupID, m.ParentID, m.APIKey, m.KeyType, m.PublicKey, m.PasswordHash, m.Email, m.Phone, m.QQ, m.SiteURL,
		m.SettleType, m.SettleAccount, m.SettleName, m.Status, m.PayStatus, m.SettleStatus,
		m.RefundEnabled, m.TransferEnabled, m.KeyLogin, m.FeeMode, m.PayMin, m.PayMax,
		m.TOTPSecret, m.TOTPEnabled, jsonOr(m.Settings, "{}"), m.Remark, m.LastLoginAt, nullTime(m.CreatedAt), m.EmailUnverified)
	if err != nil {
		return err
	}
	*m = *row
	return nil
}

// MerchantUpdate 更新商户的若干列（不含 balance），同时刷新 updated_at。返回是否命中。
func MerchantUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "merchants", merchantUpdatable, f, "updated_at", "id = ?", id)
}

// MerchantSetBalance 把余额从 before 改为 after。
//
// 仅供 ledger.Change 调用：调用前必须已用 MerchantGetForUpdate 锁行；WHERE 中的 balance = before 是防御性校验，
// 返回 false 说明余额被未加锁的路径改动过（属于 bug）。其它任何地方都不得调用本函数。
func MerchantSetBalance(ctx context.Context, q db.Querier, id int64, before, after money.Amount) (bool, error) {
	return hit(ctx, q, `UPDATE merchants SET balance = $3, updated_at = now() WHERE id = $1 AND balance = $2`, id, before, after)
}

// MerchantTouchLogin 记录最近登录时间。
func MerchantTouchLogin(ctx context.Context, q db.Querier, id int64, at time.Time) error {
	_, err := q.Exec(ctx, `UPDATE merchants SET last_login_at = $2 WHERE id = $1`, id, at)
	return err
}

// MerchantFilter 是商户列表的过滤条件；零值字段不参与过滤。
type MerchantFilter struct {
	ID       int64
	GroupID  *int64
	ParentID *int64
	Status   *int16
	Keyword  string    // 模糊匹配 邮箱 / 手机 / QQ / 网址 / 结算账号 / 备注；纯数字时同时精确匹配 pid
	Created  TimeRange // 注册时间
	Sort     string    // id / balance / created_at / last_login_at，前缀 - 为降序；默认 -id
}

var merchantSorts = map[string]string{"id": "id", "balance": "balance", "created_at": "created_at", "last_login_at": "last_login_at"}

// MerchantList 分页查询商户。
func MerchantList(ctx context.Context, q db.Querier, f MerchantFilter, p Page) ([]model.Merchant, int64, error) {
	var w where
	if f.ID != 0 {
		w.add("id = ?", f.ID)
	}
	if f.GroupID != nil {
		w.add("group_id = ?", *f.GroupID)
	}
	if f.ParentID != nil {
		w.add("parent_id = ?", *f.ParentID)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		pat := likePattern(kw)
		w.add("(id::text = ? OR email ILIKE ? OR phone ILIKE ? OR qq ILIKE ? OR site_url ILIKE ? OR settle_account ILIKE ? OR remark ILIKE ?)",
			kw, pat, pat, pat, pat, pat, pat)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.Merchant](ctx, q, cols[model.Merchant](), "merchants", &w, orderBy(f.Sort, merchantSorts, "id DESC"), p)
}

// MerchantSettleCandidates 返回可自动结算的商户：状态正常、允许结算、已填写结算账号、余额 ≥ minBalance。
// 按 id 升序、从 afterID 之后取 limit 个（键集分页，供定时任务分批处理）。
func MerchantSettleCandidates(ctx context.Context, q db.Querier, minBalance money.Amount, afterID int64, limit int) ([]model.Merchant, error) {
	return getAll[model.Merchant](ctx, q, `
		SELECT `+cols[model.Merchant]()+` FROM merchants
		WHERE id > $1 AND status = 1 AND settle_status = 1 AND settle_account <> '' AND balance >= $2 AND balance > 0
		ORDER BY id LIMIT $3`, afterID, minBalance, limit)
}

// MerchantTotals 是商户总览数字。
type MerchantTotals struct {
	Count        int64        `db:"count" json:"count"`
	BalanceTotal money.Amount `db:"balance_total" json:"balance_total"`
}

// MerchantSummary 返回商户总数与余额合计（仪表盘用；商户表规模小，直接聚合）。
func MerchantSummary(ctx context.Context, q db.Querier) (*MerchantTotals, error) {
	return getOne[MerchantTotals](ctx, q, `SELECT count(*) AS count, COALESCE(sum(balance), 0)::bigint AS balance_total FROM merchants`)
}
