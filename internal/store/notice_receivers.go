package store

import (
	"context"
	"errors"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// 消息通知：接收地址、订阅、模板。merchant_id = 0 表示平台级（发给管理员）。

var noticeReceiverUpdatable = updatable[model.NoticeReceiver]("id", "merchant_id", "kind", "created_at")

// NoticeReceiverInsert 新增接收地址并回填 r。Config 原样写入（应已是密文）。
func NoticeReceiverInsert(ctx context.Context, q db.Querier, r *model.NoticeReceiver) error {
	row, err := getOne[model.NoticeReceiver](ctx, q, `
		INSERT INTO notice_receivers (merchant_id, kind, name, config, hint, status)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING `+cols[model.NoticeReceiver](),
		r.MerchantID, r.Kind, r.Name, r.Config, r.Hint, r.Status)
	if err != nil {
		return err
	}
	*r = *row
	return nil
}

// NoticeReceiverGet 按 ID 查询接收地址（不限归属，调用方自行校验 MerchantID）。
func NoticeReceiverGet(ctx context.Context, q db.Querier, id int64) (*model.NoticeReceiver, error) {
	return getOne[model.NoticeReceiver](ctx, q, `SELECT `+cols[model.NoticeReceiver]()+` FROM notice_receivers WHERE id = $1`, id)
}

// NoticeReceiverGetOwned 查询属于 merchantID 的接收地址；不属于它时与不存在一样返回 ErrNotFound。
func NoticeReceiverGetOwned(ctx context.Context, q db.Querier, merchantID, id int64) (*model.NoticeReceiver, error) {
	return getOne[model.NoticeReceiver](ctx, q, `
		SELECT `+cols[model.NoticeReceiver]()+` FROM notice_receivers WHERE id = $1 AND merchant_id = $2`, id, merchantID)
}

// NoticeReceiversOf 返回某主体的全部接收地址，按 id 升序。
func NoticeReceiversOf(ctx context.Context, q db.Querier, merchantID int64) ([]model.NoticeReceiver, error) {
	return getAll[model.NoticeReceiver](ctx, q, `
		SELECT `+cols[model.NoticeReceiver]()+` FROM notice_receivers WHERE merchant_id = $1 ORDER BY id`, merchantID)
}

// NoticeReceiverCount 返回某主体的接收地址数量。
func NoticeReceiverCount(ctx context.Context, q db.Querier, merchantID int64) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM notice_receivers WHERE merchant_id = $1`, merchantID)
}

// NoticeReceiverUpdate 更新属于 merchantID 的接收地址的若干列。返回是否命中。
func NoticeReceiverUpdate(ctx context.Context, q db.Querier, merchantID, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "notice_receivers", noticeReceiverUpdatable, f, "updated_at", "id = ? AND merchant_id = ?", id, merchantID)
}

// NoticeReceiverTouch 记录最近一次投递结果（errMsg 为空表示成功）。
func NoticeReceiverTouch(ctx context.Context, q db.Querier, id int64, at time.Time, errMsg string) error {
	_, err := q.Exec(ctx, `UPDATE notice_receivers SET last_at = $2, last_error = $3 WHERE id = $1`, id, at, truncate(errMsg, 300))
	return err
}

// NoticeReceiverDelete 删除属于 merchantID 的接收地址，并把它从该主体的全部订阅里移除。返回是否命中。
// 请在事务内调用，保证两步同成同败。
func NoticeReceiverDelete(ctx context.Context, q db.Querier, merchantID, id int64) (bool, error) {
	ok, err := hit(ctx, q, `DELETE FROM notice_receivers WHERE id = $1 AND merchant_id = $2`, id, merchantID)
	if err != nil || !ok {
		return ok, err
	}
	_, err = q.Exec(ctx, `
		UPDATE notice_subscriptions SET receiver_ids = array_remove(receiver_ids, $2), updated_at = now()
		WHERE merchant_id = $1 AND $2 = ANY(receiver_ids)`, merchantID, id)
	return true, err
}

// ---------------------------------------------------------------- 订阅

// NoticeSubscriptionUpsert 保存某主体对某事件的订阅（整行覆盖）。
func NoticeSubscriptionUpsert(ctx context.Context, q db.Querier, s *model.NoticeSubscription) error {
	ids := s.ReceiverIDs
	if ids == nil {
		ids = []int64{}
	}
	row, err := getOne[model.NoticeSubscription](ctx, q, `
		INSERT INTO notice_subscriptions (merchant_id, event, receiver_ids, params, enabled, updated_at)
		VALUES ($1, $2, $3, $4::jsonb, $5, now())
		ON CONFLICT (merchant_id, event) DO UPDATE SET
			receiver_ids = EXCLUDED.receiver_ids, params = EXCLUDED.params, enabled = EXCLUDED.enabled, updated_at = now()
		RETURNING `+cols[model.NoticeSubscription](),
		s.MerchantID, s.Event, ids, jsonOr(s.Params, "{}"), s.Enabled)
	if err != nil {
		return err
	}
	*s = *row
	return nil
}

// NoticeSubscriptionGet 查询某主体对某事件的订阅；没有返回 ErrNotFound。
func NoticeSubscriptionGet(ctx context.Context, q db.Querier, merchantID int64, event string) (*model.NoticeSubscription, error) {
	return getOne[model.NoticeSubscription](ctx, q, `
		SELECT `+cols[model.NoticeSubscription]()+` FROM notice_subscriptions WHERE merchant_id = $1 AND event = $2`, merchantID, event)
}

// NoticeSubscriptionsOf 返回某主体的全部订阅。
func NoticeSubscriptionsOf(ctx context.Context, q db.Querier, merchantID int64) ([]model.NoticeSubscription, error) {
	return getAll[model.NoticeSubscription](ctx, q, `
		SELECT `+cols[model.NoticeSubscription]()+` FROM notice_subscriptions WHERE merchant_id = $1 ORDER BY event`, merchantID)
}

// NoticeSubscriptionsActive 返回订阅了任一给定事件、已启用且至少选了一个接收地址的全部订阅（命中 notice_subscriptions_event_idx）。
func NoticeSubscriptionsActive(ctx context.Context, q db.Querier, events ...string) ([]model.NoticeSubscription, error) {
	return getAll[model.NoticeSubscription](ctx, q, `
		SELECT `+cols[model.NoticeSubscription]()+` FROM notice_subscriptions
		WHERE enabled AND event = ANY($1::text[]) AND cardinality(receiver_ids) > 0
		ORDER BY merchant_id`, events)
}

// ---------------------------------------------------------------- 模板

// NoticeTemplatesAll 返回全部自定义模板。
func NoticeTemplatesAll(ctx context.Context, q db.Querier) ([]model.NoticeTemplate, error) {
	return getAll[model.NoticeTemplate](ctx, q, `SELECT `+cols[model.NoticeTemplate]()+` FROM notice_templates ORDER BY event`)
}

// NoticeTemplateSet 保存某事件的自定义模板。
func NoticeTemplateSet(ctx context.Context, q db.Querier, event, title, content string) error {
	_, err := q.Exec(ctx, `
		INSERT INTO notice_templates (event, title, content, updated_at) VALUES ($1, $2, $3, now())
		ON CONFLICT (event) DO UPDATE SET title = EXCLUDED.title, content = EXCLUDED.content, updated_at = now()`,
		event, title, content)
	return err
}

// NoticeTemplateDelete 删除自定义模板（恢复内置默认），返回是否命中。
func NoticeTemplateDelete(ctx context.Context, q db.Querier, event string) (bool, error) {
	return hit(ctx, q, `DELETE FROM notice_templates WHERE event = $1`, event)
}

// ---------------------------------------------------------------- 状态（游标 / 去抖）

// NoticeStateGet 读取状态值；不存在时 ok=false。
func NoticeStateGet(ctx context.Context, q db.Querier, k string) (v string, ok bool, err error) {
	v, err = scalar[string](ctx, q, `SELECT v FROM notice_state WHERE k = $1`, k)
	if errors.Is(err, ErrNotFound) {
		return "", false, nil
	}
	return v, err == nil, err
}

// NoticeStateSet 写入状态值。
func NoticeStateSet(ctx context.Context, q db.Querier, k, v string) error {
	_, err := q.Exec(ctx, `
		INSERT INTO notice_state (k, v, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (k) DO UPDATE SET v = EXCLUDED.v, updated_at = now()`, k, v)
	return err
}

// NoticeStateSetNX 仅当 k 不存在时写入，返回是否写入（用于「只触发一次」的去抖标记）。
func NoticeStateSetNX(ctx context.Context, q db.Querier, k, v string) (bool, error) {
	return hit(ctx, q, `INSERT INTO notice_state (k, v) VALUES ($1, $2) ON CONFLICT (k) DO NOTHING`, k, v)
}

// NoticeStateDelete 删除状态值，返回是否命中。
func NoticeStateDelete(ctx context.Context, q db.Querier, k string) (bool, error) {
	return hit(ctx, q, `DELETE FROM notice_state WHERE k = $1`, k)
}
