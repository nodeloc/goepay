package account

import (
	"context"
	"fmt"

	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/store"
)

// RehashLegacyPasswords 把仍以易支付旧格式（epaymd5$<MD5>）保存的商户口令哈希包装为 epaywrap$（MD5 外再包一层 argon2id），
// 商户的登录口令不变、无需重置。早期版本的导入器直接保存旧格式；现在的导入器已在导入时包装，升级后执行一次即可
// （goepay admin rehash-legacy）。可重复执行：已包装的哈希不再处理；处理期间商户改过密码的跳过。
// progress 非 nil 时每处理一批回调一次（累计处理数）。返回包装成功的条数。
func (s *Service) RehashLegacyPasswords(ctx context.Context, progress func(done int)) (int, error) {
	const batch = 200
	var after int64
	done := 0
	for {
		list, err := store.MerchantLegacyPasswords(ctx, s.d.Pool, auth.LegacyMD5Prefix, after, batch)
		if err != nil {
			return done, fmt.Errorf("account: 读取旧口令哈希失败：%w", err)
		}
		for _, it := range list {
			after = it.ID
			wrapped, err := auth.WrapLegacyMD5(it.PasswordHash)
			if err != nil {
				s.d.Logger.Warn("account: 旧口令哈希格式无法识别，跳过", "merchant_id", it.ID)
				continue
			}
			ok, err := store.MerchantReplacePasswordHash(ctx, s.d.Pool, it.ID, it.PasswordHash, wrapped)
			if err != nil {
				return done, fmt.Errorf("account: 保存商户 %d 的口令哈希失败：%w", it.ID, err)
			}
			if ok {
				done++
			}
		}
		if progress != nil && len(list) > 0 {
			progress(done)
		}
		if len(list) < batch {
			return done, nil
		}
	}
}
