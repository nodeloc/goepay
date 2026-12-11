package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// SMSLogInsert 写入一条短信发送记录并回填 l。
func SMSLogInsert(ctx context.Context, q db.Querier, l *model.SMSLog) error {
	row, err := getOne[model.SMSLog](ctx, q, `
		INSERT INTO sms_logs (provider, scene, phone_mask, phone_hash, template_id, merchant_id, status, error, request_id, ip)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING `+cols[model.SMSLog](),
		l.Provider, l.Scene, l.PhoneMask, l.PhoneHash, l.TemplateID, l.MerchantID, l.Status,
		truncate(l.Error, 500), truncate(l.RequestID, 100), l.IP)
	if err != nil {
		return err
	}
	*l = *row
	return nil
}

// SMSLogFilter 是短信发送记录的过滤条件；零值字段不参与过滤。
type SMSLogFilter struct {
	PhoneHash  string // 按号码精确检索（由 service 把手机号换算成散列）
	Scene      string
	Status     *int16
	MerchantID int64
	Created    TimeRange
}

// SMSLogList 分页查询短信发送记录，按 id 倒序。
func SMSLogList(ctx context.Context, q db.Querier, f SMSLogFilter, p Page) ([]model.SMSLog, int64, error) {
	var w where
	if f.PhoneHash != "" {
		w.add("phone_hash = ?", f.PhoneHash)
	}
	if f.Scene != "" {
		w.add("scene = ?", f.Scene)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.SMSLog](ctx, q, cols[model.SMSLog](), "sms_logs", &w, " ORDER BY id DESC", p)
}

// SMSLogDeleteBefore 删除某时间之前的短信发送记录，返回删除行数。
func SMSLogDeleteBefore(ctx context.Context, q db.Querier, before time.Time) (int64, error) {
	return execN(ctx, q, `DELETE FROM sms_logs WHERE created_at < $1`, before)
}
