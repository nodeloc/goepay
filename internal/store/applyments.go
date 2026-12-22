package store

import (
	"context"
	"strconv"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// 进件（迁移 0008）：进件渠道 apply_channels、进件申请 apply_merchants、进件材料 apply_files、商户管控记录 mch_risks。
// config / info / raw 为密文原值，apply_files.data 为二进制密文；加解密在 service 层。

var (
	applyChannelUpdatable  = updatable[model.ApplyChannel]("id", "plugin", "created_at", "updated_at")
	applyMerchantUpdatable = updatable[model.ApplyMerchant]("id", "apply_no", "created_at", "updated_at")
)

// ---------------------------------------------------------------- 进件渠道

// ApplyChannelGet 按 ID 查询进件渠道。
func ApplyChannelGet(ctx context.Context, q db.Querier, id int64) (*model.ApplyChannel, error) {
	return getOne[model.ApplyChannel](ctx, q, `SELECT `+cols[model.ApplyChannel]()+` FROM apply_channels WHERE id = $1`, id)
}

// ApplyChannelsAll 返回全部进件渠道（数量很少），按 sort、id 排序。
func ApplyChannelsAll(ctx context.Context, q db.Querier) ([]model.ApplyChannel, error) {
	return getAll[model.ApplyChannel](ctx, q, `SELECT `+cols[model.ApplyChannel]()+` FROM apply_channels ORDER BY sort, id`)
}

// ApplyChannelInsert 插入进件渠道并回填 c。
func ApplyChannelInsert(ctx context.Context, q db.Querier, c *model.ApplyChannel) error {
	row, err := getOne[model.ApplyChannel](ctx, q, `
		INSERT INTO apply_channels (plugin, channel_id, name, description, price, sort, group_ids, status, config)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING `+cols[model.ApplyChannel](),
		c.Plugin, c.ChannelID, c.Name, c.Description, c.Price, c.Sort, int64sOr(c.GroupIDs), c.Status, c.Config)
	if err != nil {
		return err
	}
	*c = *row
	return nil
}

// ApplyChannelUpdate 更新进件渠道的若干列并刷新 updated_at。
func ApplyChannelUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	if v, ok := f["group_ids"].([]int64); ok {
		f["group_ids"] = int64sOr(v)
	}
	return updateFields(ctx, q, "apply_channels", applyChannelUpdatable, f, "updated_at", "id = ?", id)
}

// ApplyChannelDelete 删除进件渠道。已有进件申请引用时外键拒绝（由 service 先行判断并给出友好提示）。
func ApplyChannelDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM apply_channels WHERE id = $1`, id)
}

// ApplyChannelInUse 判断进件渠道下是否已有进件申请。
func ApplyChannelInUse(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return scalar[bool](ctx, q, `SELECT EXISTS (SELECT 1 FROM apply_merchants WHERE apply_channel_id = $1)`, id)
}

// ChannelUsedByApplyments 判断支付通道是否用于商户进件：有进件渠道关联它，或它下面有进件创建的子通道
// （进件渠道之后改为关联别的通道时，已创建的子通道仍在原通道下）。
func ChannelUsedByApplyments(ctx context.Context, q db.Querier, channelID int64) (bool, error) {
	return scalar[bool](ctx, q, `SELECT EXISTS (SELECT 1 FROM apply_channels WHERE channel_id = $1)
		OR EXISTS (SELECT 1 FROM apply_merchants a JOIN sub_channels s ON s.id = a.sub_channel_id WHERE s.channel_id = $1)`, channelID)
}

func int64sOr(v []int64) []int64 {
	if v == nil {
		return []int64{}
	}
	return v
}

// ---------------------------------------------------------------- 进件申请

// ApplyMerchantGet 按 ID 查询进件申请。
func ApplyMerchantGet(ctx context.Context, q db.Querier, id int64) (*model.ApplyMerchant, error) {
	return getOne[model.ApplyMerchant](ctx, q, `SELECT `+cols[model.ApplyMerchant]()+` FROM apply_merchants WHERE id = $1`, id)
}

// ApplyMerchantGetForUpdate 在事务内锁定一张进件申请。
func ApplyMerchantGetForUpdate(ctx context.Context, q db.Querier, id int64) (*model.ApplyMerchant, error) {
	return getOne[model.ApplyMerchant](ctx, q, `SELECT `+cols[model.ApplyMerchant]()+` FROM apply_merchants WHERE id = $1 FOR UPDATE`, id)
}

// ApplyMerchantGetByNo 按平台申请单号查询。
func ApplyMerchantGetByNo(ctx context.Context, q db.Querier, applyNo string) (*model.ApplyMerchant, error) {
	return getOne[model.ApplyMerchant](ctx, q, `SELECT `+cols[model.ApplyMerchant]()+` FROM apply_merchants WHERE apply_no = $1`, applyNo)
}

// ApplyMerchantBySubMchID 按上游子商户号查找最近一张进件申请（管控通知匹配商户用），找不到返回 ErrNotFound。
func ApplyMerchantBySubMchID(ctx context.Context, q db.Querier, applyChannelID int64, subMchID string) (*model.ApplyMerchant, error) {
	return getOne[model.ApplyMerchant](ctx, q, `
		SELECT `+cols[model.ApplyMerchant]()+` FROM apply_merchants
		WHERE sub_mchid = $1 AND apply_channel_id IN (
			SELECT id FROM apply_channels WHERE channel_id = (SELECT channel_id FROM apply_channels WHERE id = $2))
		ORDER BY id DESC LIMIT 1`, subMchID, applyChannelID)
}

// ApplyMerchantInsert 插入进件申请并回填 a。
func ApplyMerchantInsert(ctx context.Context, q db.Querier, a *model.ApplyMerchant) error {
	row, err := getOne[model.ApplyMerchant](ctx, q, `
		INSERT INTO apply_merchants (apply_channel_id, merchant_id, apply_no, mch_type, mch_name, status, info, ext, remark)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING `+cols[model.ApplyMerchant](),
		a.ApplyChannelID, a.MerchantID, a.ApplyNo, a.MchType, a.MchName, a.Status, a.Info, jsonOr(a.Ext, "{}"), a.Remark)
	if err != nil {
		return err
	}
	*a = *row
	return nil
}

// ApplyMerchantUpdate 更新进件申请的若干列并刷新 updated_at。
func ApplyMerchantUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "apply_merchants", applyMerchantUpdatable, f, "updated_at", "id = ?", id)
}

// ApplyMerchantTouchRefresh 只记录「刚查询过」，不改 updated_at。
func ApplyMerchantTouchRefresh(ctx context.Context, q db.Querier, id int64, at time.Time) error {
	_, err := execN(ctx, q, `UPDATE apply_merchants SET refresh_at = $2 WHERE id = $1`, id, at)
	return err
}

// ApplyMerchantLinkSubChannel 关联自动创建的子通道；已关联过时不覆盖，返回 false。
func ApplyMerchantLinkSubChannel(ctx context.Context, q db.Querier, id, subChannelID int64) (bool, error) {
	return hit(ctx, q, `UPDATE apply_merchants SET sub_channel_id = $2, updated_at = now() WHERE id = $1 AND sub_channel_id IS NULL`, id, subChannelID)
}

// ApplyMerchantDelete 删除进件申请。
func ApplyMerchantDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM apply_merchants WHERE id = $1`, id)
}

// ApplyMerchantFilter 是进件申请列表的过滤条件；零值字段不参与过滤。
type ApplyMerchantFilter struct {
	MerchantID     int64
	ApplyChannelID int64
	Status         *int16
	Keyword        string // 模糊匹配名称；也精确匹配申请单号、上游单号、子商户号；纯数字时匹配 ID
}

func (f ApplyMerchantFilter) where(withStatus bool) *where {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.ApplyChannelID != 0 {
		w.add("apply_channel_id = ?", f.ApplyChannelID)
	}
	if withStatus && f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.Keyword != "" {
		if id, err := strconv.ParseInt(f.Keyword, 10, 64); err == nil && id > 0 {
			w.add("(id = ? OR apply_no = ? OR third_id = ? OR sub_mchid = ? OR mch_name ILIKE ?)",
				id, f.Keyword, f.Keyword, f.Keyword, likePattern(f.Keyword))
		} else {
			w.add("(apply_no = ? OR third_id = ? OR sub_mchid = ? OR mch_name ILIKE ?)",
				f.Keyword, f.Keyword, f.Keyword, likePattern(f.Keyword))
		}
	}
	return &w
}

// ApplyMerchantList 分页查询进件申请，按 id 倒序。
func ApplyMerchantList(ctx context.Context, q db.Querier, f ApplyMerchantFilter, p Page) ([]model.ApplyMerchant, int64, error) {
	return listPage[model.ApplyMerchant](ctx, q, cols[model.ApplyMerchant](), "apply_merchants", f.where(true), " ORDER BY id DESC", p)
}

// ApplyMerchantStatusCounts 返回各状态的申请数（忽略 Status 过滤条件，其它条件照常生效）。
func ApplyMerchantStatusCounts(ctx context.Context, q db.Querier, f ApplyMerchantFilter) ([]int64, error) {
	w := f.where(false)
	rows, err := q.Query(ctx, `SELECT status, count(*) FROM apply_merchants`+w.sql()+` GROUP BY status`, w.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]int64, model.ApplyStatusCount)
	for rows.Next() {
		var st int16
		var n int64
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		if st >= 0 && int(st) < len(out) {
			out[st] = n
		}
	}
	return out, rows.Err()
}

// ApplyMerchantsDue 返回需要向上游刷新进度的申请：审核中 / 待验证 / 待签约，或提交结果未知的；
// 只取 updated_at 早于 settledBefore（避开刚提交、仍在处理中的请求）且 refresh_at 早于 refreshBefore（或从未刷新）的，
// 按最久未刷新优先。
func ApplyMerchantsDue(ctx context.Context, q db.Querier, settledBefore, refreshBefore time.Time, limit int) ([]model.ApplyMerchant, error) {
	return getAll[model.ApplyMerchant](ctx, q, `
		SELECT `+cols[model.ApplyMerchant]()+` FROM apply_merchants
		WHERE (status IN (1, 2, 3) OR submitting)
		  AND updated_at <= $1 AND (refresh_at IS NULL OR refresh_at <= $2)
		ORDER BY refresh_at NULLS FIRST, id
		LIMIT $3`, settledBefore, refreshBefore, maxLimit(limit))
}

// ---------------------------------------------------------------- 进件材料

// ApplyFileGet 按 ID 查询进件材料（含密文内容）。
func ApplyFileGet(ctx context.Context, q db.Querier, id int64) (*model.ApplyFile, error) {
	return getOne[model.ApplyFile](ctx, q, `SELECT `+cols[model.ApplyFile]()+` FROM apply_files WHERE id = $1`, id)
}

// ApplyFileFindDup 查找同一商户、同一进件渠道下内容相同的文件（去重），找不到返回 ErrNotFound。
func ApplyFileFindDup(ctx context.Context, q db.Querier, merchantID, applyChannelID int64, sha string) (*model.ApplyFile, error) {
	return getOne[model.ApplyFile](ctx, q, `
		SELECT `+cols[model.ApplyFile]()+` FROM apply_files
		WHERE merchant_id = $1 AND apply_channel_id = $2 AND sha256 = $3
		ORDER BY id DESC LIMIT 1`, merchantID, applyChannelID, sha)
}

// ApplyFileInsert 插入进件材料并回填 ID 与创建时间。
func ApplyFileInsert(ctx context.Context, q db.Querier, f *model.ApplyFile) error {
	return q.QueryRow(ctx, `
		INSERT INTO apply_files (merchant_id, apply_channel_id, kind, name, mime, size, sha256, data, upstream_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING id, created_at`,
		f.MerchantID, f.ApplyChannelID, f.Kind, f.Name, f.Mime, f.Size, f.SHA256, f.Data, f.UpstreamID,
	).Scan(&f.ID, &f.CreatedAt)
}

// ApplyFileUsage 返回商户已保存的进件材料个数与总字节数（全部 / since 之后上传的），用于上传配额。
func ApplyFileUsage(ctx context.Context, q db.Querier, merchantID int64, since time.Time) (files int, bytes int64, recentFiles int, recentBytes int64, err error) {
	err = q.QueryRow(ctx, `
		SELECT count(*), COALESCE(sum(size), 0),
		       count(*) FILTER (WHERE created_at >= $2), COALESCE(sum(size) FILTER (WHERE created_at >= $2), 0)
		FROM apply_files WHERE merchant_id = $1`, merchantID, since).Scan(&files, &bytes, &recentFiles, &recentBytes)
	return
}

// ApplyFileSetUpstream 记录文件在上游的标识（如微信的 media_id）。
func ApplyFileSetUpstream(ctx context.Context, q db.Querier, id int64, upstreamID string) error {
	_, err := execN(ctx, q, `UPDATE apply_files SET upstream_id = $2 WHERE id = $1`, id, upstreamID)
	return err
}

// ApplyFilesOwnedCount 返回 ids 中属于该商户、该进件渠道的文件个数（保存进件资料时校验引用的材料）。
func ApplyFilesOwnedCount(ctx context.Context, q db.Querier, ids []int64, merchantID, applyChannelID int64) (int, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	var n int
	err := q.QueryRow(ctx, `SELECT count(*) FROM apply_files WHERE id = ANY($1) AND merchant_id = $2 AND apply_channel_id = $3`,
		ids, merchantID, applyChannelID).Scan(&n)
	return n, err
}

// ApplyFilesReassign 把属于 from 商户的若干文件转给 to 商户（进件申请更换商户时）。
func ApplyFilesReassign(ctx context.Context, q db.Querier, ids []int64, from, to int64) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := execN(ctx, q, `UPDATE apply_files SET merchant_id = $3 WHERE id = ANY($1) AND merchant_id = $2`, ids, from, to)
	return err
}

// ---------------------------------------------------------------- 商户管控记录

// MchRiskUpsert 按 (channel_id, third_id) 插入或更新一条管控记录（上游重复推送时更新内容，不改处理状态）。
// 返回记录 ID 与是否为新插入。
func MchRiskUpsert(ctx context.Context, q db.Querier, r *model.MchRisk) (id int64, inserted bool, err error) {
	err = q.QueryRow(ctx, `
		INSERT INTO mch_risks (channel_id, merchant_id, sub_mchid, mch_name, third_id, risk_type, risk_desc,
			punish_type, punish_desc, punish_at, recover_way, recover_url, status, raw)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		ON CONFLICT (channel_id, third_id) DO UPDATE SET
			merchant_id = CASE WHEN mch_risks.merchant_id = 0 THEN EXCLUDED.merchant_id ELSE mch_risks.merchant_id END,
			sub_mchid = EXCLUDED.sub_mchid, mch_name = EXCLUDED.mch_name, risk_type = EXCLUDED.risk_type,
			risk_desc = EXCLUDED.risk_desc, punish_type = EXCLUDED.punish_type, punish_desc = EXCLUDED.punish_desc,
			punish_at = EXCLUDED.punish_at, recover_way = EXCLUDED.recover_way, recover_url = EXCLUDED.recover_url,
			raw = EXCLUDED.raw, updated_at = now()
		RETURNING id, (xmax = 0)`,
		r.ChannelID, r.MerchantID, r.SubMchID, r.MchName, r.ThirdID, r.RiskType, r.RiskDesc,
		r.PunishType, r.PunishDesc, r.PunishAt, r.RecoverWay, r.RecoverURL, r.Status, r.Raw,
	).Scan(&id, &inserted)
	return id, inserted, err
}

// MchRiskGet 按 ID 查询管控记录。
func MchRiskGet(ctx context.Context, q db.Querier, id int64) (*model.MchRisk, error) {
	return getOne[model.MchRisk](ctx, q, `SELECT `+cols[model.MchRisk]()+` FROM mch_risks WHERE id = $1`, id)
}

// MchRiskSetStatus 修改处理状态。
func MchRiskSetStatus(ctx context.Context, q db.Querier, id int64, status int16) (bool, error) {
	return hit(ctx, q, `UPDATE mch_risks SET status = $2, updated_at = now() WHERE id = $1`, id, status)
}

// MchRiskFilter 是管控记录列表的过滤条件。
type MchRiskFilter struct {
	MerchantID int64
	ChannelID  int64
	Status     *int16
	Keyword    string // 精确匹配子商户号 / 通知 ID，模糊匹配商户名称
}

// MchRiskList 分页查询管控记录，按 id 倒序。
func MchRiskList(ctx context.Context, q db.Querier, f MchRiskFilter, p Page) ([]model.MchRisk, int64, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.ChannelID != 0 {
		w.add("channel_id = ?", f.ChannelID)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.Keyword != "" {
		w.add("(sub_mchid = ? OR third_id = ? OR mch_name ILIKE ?)", f.Keyword, f.Keyword, likePattern(f.Keyword))
	}
	return listPage[model.MchRisk](ctx, q, cols[model.MchRisk](), "mch_risks", &w, " ORDER BY id DESC", p)
}
