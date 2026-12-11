package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// SysConfigAll 读取全部配置项（数量有限，sysconf 服务整表缓存）。
func SysConfigAll(ctx context.Context, q db.Querier) ([]model.SysConfig, error) {
	return getAll[model.SysConfig](ctx, q, `SELECT `+cols[model.SysConfig]()+` FROM sys_config ORDER BY k`)
}

// SysConfigGet 读取单个配置项。
func SysConfigGet(ctx context.Context, q db.Querier, k string) (*model.SysConfig, error) {
	return getOne[model.SysConfig](ctx, q, `SELECT `+cols[model.SysConfig]()+` FROM sys_config WHERE k = $1`, k)
}

// SysConfigSet 写入配置项（存在则覆盖）。isSecret 为 true 时 v 应已是密文。
func SysConfigSet(ctx context.Context, q db.Querier, k, v string, isSecret bool) error {
	_, err := q.Exec(ctx, `
		INSERT INTO sys_config (k, v, is_secret, updated_at) VALUES ($1, $2, $3, now())
		ON CONFLICT (k) DO UPDATE SET v = EXCLUDED.v, is_secret = EXCLUDED.is_secret, updated_at = now()`, k, v, isSecret)
	return err
}

// SysConfigSetIfAbsent 仅当配置项不存在时写入，返回是否写入（用于并发安全的首次初始化，如平台密钥对）。
func SysConfigSetIfAbsent(ctx context.Context, q db.Querier, k, v string, isSecret bool) (bool, error) {
	return hit(ctx, q, `INSERT INTO sys_config (k, v, is_secret) VALUES ($1, $2, $3) ON CONFLICT (k) DO NOTHING`, k, v, isSecret)
}

// SysConfigDelete 删除配置项（恢复默认值）。
func SysConfigDelete(ctx context.Context, q db.Querier, k string) error {
	_, err := q.Exec(ctx, `DELETE FROM sys_config WHERE k = $1`, k)
	return err
}
