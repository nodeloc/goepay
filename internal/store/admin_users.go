package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

var adminUpdatable = updatable[model.AdminUser]("id", "created_at", "updated_at")

// AdminGet 按 ID 查询管理员。
func AdminGet(ctx context.Context, q db.Querier, id int64) (*model.AdminUser, error) {
	return getOne[model.AdminUser](ctx, q, `SELECT `+cols[model.AdminUser]()+` FROM admin_users WHERE id = $1`, id)
}

// AdminGetByUsername 按用户名查询管理员。
func AdminGetByUsername(ctx context.Context, q db.Querier, username string) (*model.AdminUser, error) {
	return getOne[model.AdminUser](ctx, q, `SELECT `+cols[model.AdminUser]()+` FROM admin_users WHERE username = $1`, username)
}

// AdminInsert 插入管理员并回填 a。用户名重复返回唯一冲突错误。
func AdminInsert(ctx context.Context, q db.Querier, a *model.AdminUser) error {
	row, err := getOne[model.AdminUser](ctx, q, `
		INSERT INTO admin_users (id, username, password_hash, totp_secret, totp_enabled, is_super, permissions, status)
		VALUES (COALESCE($1, nextval(pg_get_serial_sequence('admin_users', 'id'))), $2, $3, $4, $5, $6, $7, $8)
		RETURNING `+cols[model.AdminUser](),
		nullID(a.ID), a.Username, a.PasswordHash, a.TOTPSecret, a.TOTPEnabled, a.IsSuper, strsOr(a.Permissions), a.Status)
	if err != nil {
		return err
	}
	*a = *row
	return nil
}

// AdminUpdate 更新管理员的若干列，同时刷新 updated_at。返回是否命中。
func AdminUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "admin_users", adminUpdatable, f, "updated_at", "id = ?", id)
}

// AdminTouchLogin 记录最近登录时间与 IP。
func AdminTouchLogin(ctx context.Context, q db.Querier, id int64, at time.Time, ip string) error {
	_, err := q.Exec(ctx, `UPDATE admin_users SET last_login_at = $2, last_login_ip = $3 WHERE id = $1`, id, at, ip)
	return err
}

// AdminDelete 删除管理员，返回是否命中。
func AdminDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM admin_users WHERE id = $1`, id)
}

// AdminList 列出全部管理员（数量很少，不分页）。
func AdminList(ctx context.Context, q db.Querier) ([]model.AdminUser, error) {
	return getAll[model.AdminUser](ctx, q, `SELECT `+cols[model.AdminUser]()+` FROM admin_users ORDER BY id`)
}

// AdminCount 返回管理员数量；superOnly 为 true 时只统计「启用中的超级管理员」（防止删掉最后一个超管）。
func AdminCount(ctx context.Context, q db.Querier, superOnly bool) (int64, error) {
	if superOnly {
		return scalar[int64](ctx, q, `SELECT count(*) FROM admin_users WHERE is_super AND status = 1`)
	}
	return scalar[int64](ctx, q, `SELECT count(*) FROM admin_users`)
}

// AdminAuth 是每次请求校验管理员会话所需的最少字段（见 auth.RequireAdmin）。
type AdminAuth struct {
	Status         int16    `db:"status"`
	IsSuper        bool     `db:"is_super"`
	Permissions    []string `db:"permissions"`
	SessionVersion int64    `db:"session_version"`
}

// AdminAuthState 读取管理员当前的状态、权限与会话版本号；管理员不存在返回 ErrNotFound。
func AdminAuthState(ctx context.Context, q db.Querier, id int64) (*AdminAuth, error) {
	return getOne[AdminAuth](ctx, q, `SELECT status, is_super, permissions, session_version FROM admin_users WHERE id = $1`, id)
}

// AdminBumpSessionVersion 让该管理员已签发的全部会话失效（会话版本号加一）。返回是否命中。
// 权限 / 超管身份 / 状态的变化由触发器自动加一，这里用于改密、重置二次验证等其它场景。
func AdminBumpSessionVersion(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `UPDATE admin_users SET session_version = session_version + 1, updated_at = now() WHERE id = $1`, id)
}
