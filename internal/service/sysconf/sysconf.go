// Package sysconf 提供系统配置（sys_config 表）的类型化读取、保存与进程内缓存。
//
//   - 配置项先在注册表登记（Register），带类型、默认值与中文说明；后台「系统设置」页直接按注册表渲染；
//   - 读取走进程内快照（TTL 30s，过期后后台刷新、刷新完成前继续用旧值，见 localcache），
//     其它进程修改后经 Redis Pub/Sub 主动失效；Redis 不可用时靠 TTL 兜底。读取从不在调用方路径上同步取数据库连接
//     （入账事务内也会读配置，见 localcache 包注释），server / worker 启动时由 Warm 预热；
//   - Secret 项密文落库，读取时自动解密；Items 不回显密文项的值；
//   - 数据库暂时不可用时使用旧快照，连旧快照都没有时返回默认值（并记录日志），读取方法因此不返回 error。
//
// 存储格式：金额为元字符串（"10.00"）、费率为百分比字符串（"0.50"）、开关为 "1"/"0"。
package sysconf

import (
	"context"
	"crypto/rsa"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/localcache"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
)

// CacheTTL 是进程内快照的有效期。
const CacheTTL = 30 * time.Second

// invalidateTopic 是失效广播（cache.ChanInvalidate）中本服务使用的 payload。
const invalidateTopic = "sysconf"

// Deps 是服务依赖。Cache 可为 nil（不做跨进程失效广播）。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Logger *slog.Logger
	Now    func() time.Time
}

// Service 是系统配置服务，可并发使用。
type Service struct {
	d Deps

	snap *localcache.Snapshot[map[string]string] // key -> 明文值（仅包含表中存在且非空的项）

	keyMu      sync.Mutex
	privSrc    string
	privParsed *rsa.PrivateKey
}

// New 创建服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	s := &Service{d: d}
	s.snap = localcache.New(localcache.Options{Name: "sysconf", TTL: CacheTTL, Logger: d.Logger, Now: d.Now}, s.load)
	return s
}

// Warm 同步加载配置快照（server / worker 启动时调用，之后的读取都不会同步访问数据库）。
func (s *Service) Warm(ctx context.Context) error { return s.snap.Reload(ctx) }

// Start 订阅失效广播，返回停止函数。server 与 worker 启动时各调用一次。
func (s *Service) Start(ctx context.Context) (stop func()) {
	if s.d.Cache == nil {
		return func() {}
	}
	return s.d.Cache.Subscribe(ctx, cache.ChanInvalidate, func(payload string) {
		if payload == invalidateTopic {
			s.dropLocal()
		}
	})
}

// dropLocal 收到其它进程的失效广播：后台刷新，刷新完成前继续用旧值。
func (s *Service) dropLocal() { s.snap.Invalidate() }

// Invalidate 立即重新加载本进程快照（改完数据的一方要马上读到新值），并广播给其它进程。
func (s *Service) Invalidate(ctx context.Context) {
	_ = s.snap.Reload(ctx) // 失败已记日志；快照标记为失效，后续读取会在后台重试
	if s.d.Cache != nil {
		if err := s.d.Cache.Publish(ctx, cache.ChanInvalidate, invalidateTopic); err != nil {
			s.d.Logger.WarnContext(ctx, "sysconf: 广播配置失效失败，其它进程将在 TTL 后生效", "err", err)
		}
	}
}

// snapshot 返回当前快照（可能为 nil：从未加载成功，调用方回落默认值）。
func (s *Service) snapshot(ctx context.Context) map[string]string {
	m, _ := s.snap.Get(ctx)
	return m
}

// load 从数据库读取全部配置并解密。
func (s *Service) load(ctx context.Context) (map[string]string, error) {
	rows, err := store.SysConfigAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	next := make(map[string]string, len(rows))
	for _, r := range rows {
		v := r.V
		if r.IsSecret || secret.IsSealed(v) {
			plain, err := s.d.Secret.Open(v)
			if err != nil {
				s.d.Logger.ErrorContext(ctx, "sysconf: 配置项解密失败（主密钥是否更换过？）", "key", r.K)
				continue
			}
			v = plain
		}
		if v != "" {
			next[r.K] = v
		}
	}
	return next, nil
}

// ---------------------------------------------------------------- 读取

// GetString 返回配置值；未设置时返回注册表默认值，未注册的 key 返回空串。
func (s *Service) GetString(ctx context.Context, key string) string {
	if v, ok := s.snapshot(ctx)[key]; ok {
		return v
	}
	if d, ok := Lookup(key); ok {
		return d.Default
	}
	return ""
}

// IsSet 判断配置项是否被显式设置过（数据库里有非空值）；没有设置过时各 GetXxx 返回注册表默认值。
func (s *Service) IsSet(ctx context.Context, key string) bool {
	_, ok := s.snapshot(ctx)[key]
	return ok
}

// GetInt 返回整数配置；值非法时返回默认值（默认值也非法则为 0）。
// 超出定义范围的值（范围收紧之前存下的旧值）按边界取，见 clampInt。
func (s *Service) GetInt(ctx context.Context, key string) int64 {
	d, ok := Lookup(key)
	if n, err := strconv.ParseInt(strings.TrimSpace(s.GetString(ctx, key)), 10, 64); err == nil {
		if ok {
			return clampInt(d, n)
		}
		return n
	}
	if ok {
		n, _ := strconv.ParseInt(d.Default, 10, 64)
		return n
	}
	return 0
}

// GetBool 返回开关配置："1" / "true" 为真。
func (s *Service) GetBool(ctx context.Context, key string) bool {
	switch strings.ToLower(strings.TrimSpace(s.GetString(ctx, key))) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

// GetAmount 返回金额配置（分）；值非法时返回默认值。
func (s *Service) GetAmount(ctx context.Context, key string) money.Amount {
	if a, err := money.Parse(strings.TrimSpace(s.GetString(ctx, key))); err == nil {
		return a
	}
	if d, ok := Lookup(key); ok {
		a, _ := money.Parse(d.Default)
		return a
	}
	return 0
}

// GetBP 返回费率配置（万分比）；值非法时返回默认值。
func (s *Service) GetBP(ctx context.Context, key string) money.BP {
	if bp, err := money.ParseBP(strings.TrimSpace(s.GetString(ctx, key))); err == nil {
		return bp
	}
	if d, ok := Lookup(key); ok {
		bp, _ := money.ParseBP(d.Default)
		return bp
	}
	return 0
}

// GetList 把配置值按 逗号 / 竖线 / 换行 拆成去空白、去空项的列表（违禁词、允许的结算方式等）。
func (s *Service) GetList(ctx context.Context, key string) []string {
	raw := s.GetString(ctx, key)
	fields := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '|' || r == '\n' || r == '\r' || r == '，' })
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// Item 是设置页的一行：定义 + 当前值。
type Item struct {
	Def
	Value string `json:"value"` // 密文项恒为空串
	IsSet bool   `json:"is_set"`
}

// Items 返回全部非隐藏配置项及其当前值，密文项不回显（只给出是否已设置）。
func (s *Service) Items(ctx context.Context) []Item {
	snap := s.snapshot(ctx)
	all := Defs()
	out := make([]Item, 0, len(all))
	for _, d := range all {
		if d.Hidden {
			continue
		}
		v, set := snap[d.Key]
		it := Item{Def: d, IsSet: set}
		switch {
		case d.Secret:
			// 不回显
		case set:
			it.Value = v
			if d.Type == TypeInt {
				// 与 GetInt 一致：展示实际生效的值
				if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
					it.Value = strconv.FormatInt(clampInt(d, n), 10)
				}
			}
		default:
			it.Value = d.Default
		}
		out = append(out, it)
	}
	return out
}

// ---------------------------------------------------------------- 保存

// Set 保存单个配置项。key 必须已注册；值按类型校验；Secret 项自动加密。
func (s *Service) Set(ctx context.Context, key, value string) error {
	return s.SetMany(ctx, map[string]string{key: value})
}

// SetMany 在一个事务内保存多个配置项，然后使缓存失效。
// 密文项传空串表示「保持不变」（设置页不回显密文，原样提交时不应清空）；要清空请用 Clear。
func (s *Service) SetMany(ctx context.Context, kv map[string]string) error {
	type row struct {
		k, v   string
		secret bool
	}
	rows := make([]row, 0, len(kv))
	for k, v := range kv {
		d, ok := Lookup(k)
		if !ok {
			return model.BadRequest("未知的配置项：%s", k)
		}
		norm, err := normalize(d, v)
		if err != nil {
			return err
		}
		if d.Secret {
			if norm == "" {
				continue
			}
			if norm, err = s.d.Secret.Seal(norm); err != nil {
				return fmt.Errorf("sysconf: 加密 %s 失败：%w", k, err)
			}
		}
		rows = append(rows, row{k, norm, d.Secret})
	}
	if len(rows) == 0 {
		return nil
	}
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		for _, r := range rows {
			if err := store.SysConfigSet(ctx, tx, r.k, r.v, r.secret); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("sysconf: 保存配置失败：%w", err)
	}
	s.Invalidate(ctx)
	return nil
}

// Clear 删除配置项（恢复默认值；也用于清空密文项）。
func (s *Service) Clear(ctx context.Context, key string) error {
	if _, ok := Lookup(key); !ok {
		return model.BadRequest("未知的配置项：%s", key)
	}
	if err := store.SysConfigDelete(ctx, s.d.Pool, key); err != nil {
		return fmt.Errorf("sysconf: 删除配置失败：%w", err)
	}
	s.Invalidate(ctx)
	return nil
}

// ---------------------------------------------------------------- 平台 RSA 密钥对

// EnsurePlatformKeys 保证平台 RSA 密钥对存在：没有则生成 2048 位密钥对写入 sys_config（私钥加密）。
// 并发安全：多个进程同时首次启动时只有一个写入成功。已存在（如导入器带入的原密钥对）则不做任何事。
func (s *Service) EnsurePlatformKeys(ctx context.Context) error {
	if c, err := store.SysConfigGet(ctx, s.d.Pool, KeyPlatformPrivateKey); err == nil && c.V != "" {
		return nil
	}
	priv, pub, err := sign.GenerateKeyPair(2048)
	if err != nil {
		return fmt.Errorf("sysconf: 生成平台密钥对失败：%w", err)
	}
	return s.setPlatformKeys(ctx, priv, pub, false)
}

// SetPlatformKeys 覆盖平台密钥对（keygen --force 或导入器使用）。私钥与公钥必须匹配。
// 注意：更换后商户侧需要同步更新平台公钥，否则回调验签会失败。
func (s *Service) SetPlatformKeys(ctx context.Context, privateKey, publicKey string) error {
	priv, err := sign.ParsePrivateKey(privateKey)
	if err != nil {
		return model.BadRequest("平台私钥格式不正确")
	}
	pub, err := sign.ParsePublicKey(publicKey)
	if err != nil {
		return model.BadRequest("平台公钥格式不正确")
	}
	if !priv.PublicKey.Equal(pub) {
		return model.BadRequest("平台私钥与公钥不匹配")
	}
	normPub, err := sign.NormalizePublicKey(publicKey)
	if err != nil {
		return model.BadRequest("平台公钥格式不正确")
	}
	return s.setPlatformKeys(ctx, strings.TrimSpace(privateKey), normPub, true)
}

func (s *Service) setPlatformKeys(ctx context.Context, priv, pub string, overwrite bool) error {
	sealed, err := s.d.Secret.Seal(priv)
	if err != nil {
		return err
	}
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		if overwrite {
			if err := store.SysConfigSet(ctx, tx, KeyPlatformPrivateKey, sealed, true); err != nil {
				return err
			}
			return store.SysConfigSet(ctx, tx, KeyPlatformPublicKey, pub, false)
		}
		// 先清掉可能存在的空值行，再用 ON CONFLICT DO NOTHING 抢占
		if _, err := tx.Exec(ctx, `DELETE FROM sys_config WHERE k = $1 AND v = ''`, KeyPlatformPrivateKey); err != nil {
			return err
		}
		won, err := store.SysConfigSetIfAbsent(ctx, tx, KeyPlatformPrivateKey, sealed, true)
		if err != nil || !won {
			return err // 别的进程已写入：保持它的密钥对
		}
		return store.SysConfigSet(ctx, tx, KeyPlatformPublicKey, pub, false)
	})
	if err != nil {
		return fmt.Errorf("sysconf: 保存平台密钥对失败：%w", err)
	}
	s.Invalidate(ctx)
	return nil
}

// PlatformPublicKey 返回平台公钥（base64 DER，无 PEM 头）；尚未生成时返回空串。
func (s *Service) PlatformPublicKey(ctx context.Context) string {
	return s.GetString(ctx, KeyPlatformPublicKey)
}

// PlatformPrivateKey 返回解析好的平台私钥（解析结果按密钥内容缓存）。
func (s *Service) PlatformPrivateKey(ctx context.Context) (*rsa.PrivateKey, error) {
	src := s.GetString(ctx, KeyPlatformPrivateKey)
	if src == "" {
		return nil, model.Internal("平台 RSA 密钥尚未生成，请执行 goepay keygen")
	}
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if s.privParsed != nil && s.privSrc == src {
		return s.privParsed, nil
	}
	key, err := sign.ParsePrivateKey(src)
	if err != nil {
		return nil, fmt.Errorf("sysconf: 平台私钥无法解析：%w", err)
	}
	s.privSrc, s.privParsed = src, key
	return key, nil
}
