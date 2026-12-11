package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// ---------------------------------------------------------------- realname_applications

// RealnameInsert 写入一条实名申请并回填 a。同一商户已有待审核申请时返回唯一冲突错误。
// IDNo / CorpNo 必须已由 service 层加密。
func RealnameInsert(ctx context.Context, q db.Querier, a *model.RealnameApplication) error {
	row, err := getOne[model.RealnameApplication](ctx, q, `
		INSERT INTO realname_applications (merchant_id, kind, name, id_type, id_no, id_no_mask, id_no_hash,
			corp_name, corp_no, corp_no_mask, corp_no_hash, status, reason, reviewer, reviewed_at, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, COALESCE($16, now()))
		RETURNING `+cols[model.RealnameApplication](),
		a.MerchantID, a.Kind, a.Name, a.IDType, a.IDNo, a.IDNoMask, a.IDNoHash,
		a.CorpName, a.CorpNo, a.CorpNoMask, a.CorpNoHash, a.Status, a.Reason, a.Reviewer, a.ReviewedAt, nullTime(a.CreatedAt))
	if err != nil {
		return err
	}
	*a = *row
	return nil
}

// RealnameGet 按 ID 查询实名申请。
func RealnameGet(ctx context.Context, q db.Querier, id int64) (*model.RealnameApplication, error) {
	return getOne[model.RealnameApplication](ctx, q,
		`SELECT `+cols[model.RealnameApplication]()+` FROM realname_applications WHERE id = $1`, id)
}

// RealnameGetForUpdate 按 ID 查询并锁定实名申请（事务内）。
func RealnameGetForUpdate(ctx context.Context, q db.Querier, id int64) (*model.RealnameApplication, error) {
	return getOne[model.RealnameApplication](ctx, q,
		`SELECT `+cols[model.RealnameApplication]()+` FROM realname_applications WHERE id = $1 FOR UPDATE`, id)
}

// RealnameApproved 返回商户当前生效的实名（状态为已通过的那一条）；没有返回 (nil, nil)。
func RealnameApproved(ctx context.Context, q db.Querier, merchantID int64) (*model.RealnameApplication, error) {
	return optional(getOne[model.RealnameApplication](ctx, q,
		`SELECT `+cols[model.RealnameApplication]()+` FROM realname_applications WHERE merchant_id = $1 AND status = 1`, merchantID))
}

// RealnameApprovedOf 批量返回一组商户当前生效的实名（没有的不在结果里）。
func RealnameApprovedOf(ctx context.Context, q db.Querier, merchantIDs []int64) ([]model.RealnameApplication, error) {
	if len(merchantIDs) == 0 {
		return []model.RealnameApplication{}, nil
	}
	return getAll[model.RealnameApplication](ctx, q,
		`SELECT `+cols[model.RealnameApplication]()+` FROM realname_applications WHERE merchant_id = ANY($1::bigint[]) AND status = 1`, merchantIDs)
}

// RealnameLatest 返回商户最近一次提交的实名申请；没有返回 (nil, nil)。
func RealnameLatest(ctx context.Context, q db.Querier, merchantID int64) (*model.RealnameApplication, error) {
	return optional(getOne[model.RealnameApplication](ctx, q,
		`SELECT `+cols[model.RealnameApplication]()+` FROM realname_applications WHERE merchant_id = $1 ORDER BY id DESC LIMIT 1`, merchantID))
}

// RealnameSetStatus 做一次状态迁移（带原状态条件），返回是否命中。
func RealnameSetStatus(ctx context.Context, q db.Querier, id int64, from, to int16, reason, reviewer string, at time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE realname_applications SET status = $3, reason = $4, reviewer = $5, reviewed_at = $6
		WHERE id = $1 AND status = $2`, id, from, to, reason, reviewer, at)
}

// RealnameRevokeApproved 把商户当前生效的实名置为「已失效」，返回是否命中。
func RealnameRevokeApproved(ctx context.Context, q db.Querier, merchantID int64, reason, reviewer string, at time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE realname_applications SET status = 4, reason = $2, reviewer = $3, reviewed_at = $4
		WHERE merchant_id = $1 AND status = 1`, merchantID, reason, reviewer, at)
}

// RealnameApprovedCountByHash 返回使用同一证件号（散列）且已通过实名的其它商户数量。
func RealnameApprovedCountByHash(ctx context.Context, q db.Querier, idNoHash string, exceptMerchantID int64) (int64, error) {
	if idNoHash == "" {
		return 0, nil
	}
	return scalar[int64](ctx, q, `
		SELECT count(DISTINCT merchant_id) FROM realname_applications
		WHERE id_no_hash = $1 AND status = 1 AND merchant_id <> $2`, idNoHash, exceptMerchantID)
}

// RealnameFilter 是实名申请列表的过滤条件。
type RealnameFilter struct {
	MerchantID int64
	Status     *int16
	Kind       *int16
	Keyword    string // 模糊匹配姓名 / 企业名称
	Created    TimeRange
}

// RealnameList 分页查询实名申请，按 id 倒序。
func RealnameList(ctx context.Context, q db.Querier, f RealnameFilter, p Page) ([]model.RealnameApplication, int64, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.Kind != nil {
		w.add("kind = ?", *f.Kind)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		pat := likePattern(kw)
		w.add("(name ILIKE ? OR corp_name ILIKE ?)", pat, pat)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.RealnameApplication](ctx, q, cols[model.RealnameApplication](), "realname_applications", &w,
		" ORDER BY id DESC", p)
}

// RealnameStatusCounts 返回各状态的实名申请数量（后台状态页签用）。
func RealnameStatusCounts(ctx context.Context, q db.Querier) (map[int64]int64, error) {
	rows, err := getAll[KeyCount](ctx, q, `SELECT status::bigint AS key, count(*) AS count FROM realname_applications GROUP BY status`)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]int64, len(rows))
	for _, r := range rows {
		out[r.Key] = r.Count
	}
	return out, nil
}

// RealnamePendingCount 返回待审核的实名申请数量（后台角标用）。
func RealnamePendingCount(ctx context.Context, q db.Querier) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM realname_applications WHERE status = 0`)
}

// ---------------------------------------------------------------- merchant_gates

// gateColumns 是门禁类型到 merchants 开关列的白名单：列名、开启值、关闭值（均为常量，可安全拼接）。
var gateColumns = map[int16][3]string{
	model.GatePay:      {"pay_status", "1", "0"},
	model.GateSettle:   {"settle_status", "1", "0"},
	model.GateTransfer: {"transfer_enabled", "true", "false"},
}

// GatesOfMerchant 返回商户当前被系统规则关掉的开关。
func GatesOfMerchant(ctx context.Context, q db.Querier, merchantID int64) ([]model.MerchantGate, error) {
	return getAll[model.MerchantGate](ctx, q,
		`SELECT `+cols[model.MerchantGate]()+` FROM merchant_gates WHERE merchant_id = $1 ORDER BY kind`, merchantID)
}

// GateCount 返回门禁记录总数。
func GateCount(ctx context.Context, q db.Querier) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM merchant_gates`)
}

// GateRule 描述某个开关当前生效的门禁规则（由系统设置换算而来）。
type GateRule struct {
	Realname        bool  // 未实名的商户要关闭该开关
	Deposit         bool  // 保证金未缴足的商户要关闭该开关
	DepositRequired int64 // 系统默认应缴保证金（分）
}

// gateExprs 返回「商户 m 未实名」「商户 m 保证金未缴足」两个 SQL 布尔表达式（规则未启用的为 false）与参数。
// 参数占位符从 $start 起编号。
func gateExprs(r GateRule, start int) (realname, deposit string, args []any) {
	realname, deposit = "false", "false"
	if r.Realname {
		realname = `NOT EXISTS (SELECT 1 FROM realname_applications a WHERE a.merchant_id = m.id AND a.status = 1)`
	}
	if r.Deposit {
		ph := "$" + strconv.Itoa(start)
		deposit = `COALESCE((SELECT COALESCE(d.required, ` + ph + `::bigint) - d.balance FROM merchant_deposits d WHERE d.merchant_id = m.id), ` + ph + `::bigint) > 0`
		args = append(args, r.DepositRequired)
	}
	return realname, deposit, args
}

// GateCandidates 返回开关状态与门禁规则不一致的商户 ID：
// 该关未关的（开关开着且命中规则），以及该恢复未恢复的（有门禁记录但已不再命中规则）。merchantID 非 0 时只检查该商户。
func GateCandidates(ctx context.Context, q db.Querier, kind int16, r GateRule, merchantID int64, limit int) ([]int64, error) {
	col, ok := gateColumns[kind]
	if !ok {
		return nil, ErrNotFound
	}
	rn, dp, args := gateExprs(r, 4)
	need := "(" + rn + " OR " + dp + ")"
	sql := `
		SELECT m.id FROM merchants m
		WHERE ($1::bigint = 0 OR m.id = $1) AND (
			(m.` + col[0] + ` = ` + col[1] + ` AND ` + need + `)
			OR (EXISTS (SELECT 1 FROM merchant_gates g WHERE g.merchant_id = m.id AND g.kind = $2) AND NOT ` + need + `)
		) ORDER BY m.id LIMIT $3`
	return int64List(ctx, q, sql, append([]any{merchantID, kind, maxLimit(limit)}, args...)...)
}

// GateApply 让一个商户的某个开关与门禁规则一致（事务内调用，会锁商户行）：
//   - 命中规则且开关开着：关闭并登记门禁记录；
//   - 命中规则、开关已关且有门禁记录：只更新原因；
//   - 不再命中规则且有门禁记录：恢复开关并删除记录；
//   - 管理员手动关闭的开关（没有门禁记录）不会被恢复。
//
// 返回开关是否发生了变化。
func GateApply(ctx context.Context, q db.Querier, kind int16, r GateRule, merchantID int64) (bool, error) {
	col, ok := gateColumns[kind]
	if !ok {
		return false, ErrNotFound
	}
	rn, dp, args := gateExprs(r, 3)
	type state struct {
		On       bool `db:"is_on"`
		Realname bool `db:"need_realname"`
		Deposit  bool `db:"need_deposit"`
		Gated    bool `db:"gated"`
	}
	st, err := getOne[state](ctx, q, `
		SELECT (m.`+col[0]+` = `+col[1]+`) AS is_on, `+rn+` AS need_realname, `+dp+` AS need_deposit,
		       EXISTS (SELECT 1 FROM merchant_gates g WHERE g.merchant_id = m.id AND g.kind = $2) AS gated
		FROM merchants m WHERE m.id = $1 FOR UPDATE OF m`, append([]any{merchantID, kind}, args...)...)
	if err != nil {
		return false, err
	}
	var reasons []string
	if st.Realname {
		reasons = append(reasons, model.GateReasonRealname)
	}
	if st.Deposit {
		reasons = append(reasons, model.GateReasonDeposit)
	}
	need, reason := len(reasons) > 0, strings.Join(reasons, ",")
	switch {
	case need && st.On:
		if _, err := q.Exec(ctx, `UPDATE merchants SET `+col[0]+` = `+col[2]+`, updated_at = now() WHERE id = $1`, merchantID); err != nil {
			return false, err
		}
		_, err := q.Exec(ctx, `
			INSERT INTO merchant_gates (merchant_id, kind, reason) VALUES ($1, $2, $3)
			ON CONFLICT (merchant_id, kind) DO UPDATE SET reason = EXCLUDED.reason`, merchantID, kind, reason)
		return true, err
	case need && st.Gated:
		_, err := q.Exec(ctx, `UPDATE merchant_gates SET reason = $3 WHERE merchant_id = $1 AND kind = $2 AND reason <> $3`,
			merchantID, kind, reason)
		return false, err
	case !need && st.Gated:
		if _, err := q.Exec(ctx, `DELETE FROM merchant_gates WHERE merchant_id = $1 AND kind = $2`, merchantID, kind); err != nil {
			return false, err
		}
		if st.On {
			return false, nil
		}
		_, err := q.Exec(ctx, `UPDATE merchants SET `+col[0]+` = `+col[1]+`, updated_at = now() WHERE id = $1`, merchantID)
		return true, err
	}
	return false, nil
}
