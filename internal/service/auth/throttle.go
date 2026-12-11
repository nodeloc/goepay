package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/model"
)

// 登录失败的限制分三个维度（失败计数都在 failWindow 内累计）：
//
//   - 账号 + 来源 IP：阶梯硬锁定（accountIPLadder），防「从一个来源对单个账号爆破」。只锁这个来源，
//     攻击者从别的 IP 狂输错误口令，不会让真正的用户在自己的 IP 上被拒之门外；
//   - 来源 IP（不分账号）：阶梯硬锁定（ipLadder，阈值更宽，避免误伤共享出口），防撞库；
//   - 账号（不分来源）：不锁定，只在超过 accountSlowAfter 次后对该账号的每次登录尝试做渐进延迟
//     （最长 accountSlowMax），拖慢分布式爆破；正确口令照常可以登录。
//
// 登录成功清除「账号」与「账号 + 本次 IP」的计数；IP 计数不清（防止用一个已知账号为撞库「续命」）。
// 管理员与商户（口令、短信验证码、扫码 login_ticket、密钥登录）共用这套规则。
const failWindow = 24 * time.Hour

type lockStep struct {
	fails int64
	lock  time.Duration
}

var (
	accountIPLadder = []lockStep{{5, time.Minute}, {8, 5 * time.Minute}, {10, 15 * time.Minute}, {15, time.Hour}, {20, 24 * time.Hour}}
	ipLadder        = []lockStep{{20, 5 * time.Minute}, {50, time.Hour}, {100, 24 * time.Hour}}
)

// 账号维度（不分来源）的渐进延迟：第 accountSlowAfter 次失败之后，每多一次失败延迟增加 accountSlowStep。
const (
	accountSlowAfter = 10
	accountSlowStep  = 500 * time.Millisecond
	accountSlowMax   = 5 * time.Second
)

// sleepCtx 是默认的渐进延迟实现。ctx 取消时提前返回。
func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func slowFor(fails int64) time.Duration {
	if fails < accountSlowAfter {
		return 0
	}
	return min(time.Duration(fails-accountSlowAfter+1)*accountSlowStep, accountSlowMax)
}

func lockFor(ladder []lockStep, fails int64) time.Duration {
	var d time.Duration
	for _, s := range ladder {
		if fails >= s.fails {
			d = s.lock
		}
	}
	return d
}

func shortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:12])
}

func normAccount(a string) string { return strings.ToLower(strings.TrimSpace(a)) }

func failKey(kind Kind, dim, v string) string {
	return "login:fail:" + string(kind) + ":" + dim + ":" + shortHash(v)
}

func lockKey(kind Kind, dim, v string) string {
	return "login:lock:" + string(kind) + ":" + dim + ":" + shortHash(v)
}

// acctIPKey 是「账号 + 来源 IP」维度的键：login:<fail|lock>:<kind>:acctip:<账号哈希>:<IP 哈希>，
// 账号哈希在前，管理员解锁时可以按前缀清掉该账号在所有来源上的锁定。
func acctIPKey(typ string, kind Kind, acct, ip string) string {
	return "login:" + typ + ":" + string(kind) + ":acctip:" + shortHash(acct) + ":" + shortHash(ip)
}

func lockedErr(d time.Duration) error {
	mins := int(d.Round(time.Minute) / time.Minute)
	if mins < 1 {
		mins = 1
	}
	return model.ErrLoginLocked.WithMsg("登录失败次数过多，请 %d 分钟后再试", mins)
}

// CheckLogin 在校验口令之前调用：该账号在本来源 IP 上、或来源 IP 本身处于锁定期时返回 model.ErrLoginLocked（429）。
// 账号（不分来源）失败过多时不拒绝，只做渐进延迟。
// Redis 故障时返回普通 error（登录本身也依赖 Redis 保存会话，此时应整体失败）。
func (s *Service) CheckLogin(ctx context.Context, kind Kind, account, ip string) error {
	acct := normAccount(account)
	for _, k := range []string{acctIPKey("lock", kind, acct, ip), lockKey(kind, "ip", ip)} {
		ttl, err := s.d.Cache.TTL(ctx, k)
		if err != nil {
			return fmt.Errorf("auth: 读取登录锁定状态失败：%w", err)
		}
		if ttl > 0 {
			return lockedErr(ttl)
		}
	}
	n, err := s.d.Cache.Count(ctx, failKey(kind, "acct", acct))
	if err != nil {
		return fmt.Errorf("auth: 读取登录失败次数失败：%w", err)
	}
	if d := slowFor(n); d > 0 {
		if s.delay != nil {
			s.delay(ctx, d)
		} else {
			sleepCtx(ctx, d)
		}
	}
	return nil
}

// FailResult 是一次登录失败登记后的状态。
type FailResult struct {
	Fails       int64         // 该账号在本来源 IP 上、窗口内的累计失败次数
	AccountFail int64         // 该账号在所有来源上、窗口内的累计失败次数（追加字段，用于审计与告警）
	LockedFor   time.Duration // >0 表示本次失败触发/延续了锁定（本来源）
	Remaining   int64         // 距离下一次锁定还可以再失败几次（已锁定时为 0）
}

// LoginFailed 登记一次登录失败（口令错误、二次验证码错误、账号不存在都要登记），并按阶梯设置锁定。
func (s *Service) LoginFailed(ctx context.Context, kind Kind, account, ip string) (FailResult, error) {
	acct := normAccount(account)
	n, err := s.d.Cache.Incr(ctx, acctIPKey("fail", kind, acct, ip), 1, failWindow)
	if err != nil {
		return FailResult{}, fmt.Errorf("auth: 登记登录失败次数出错：%w", err)
	}
	res := FailResult{Fails: n}
	if d := lockFor(accountIPLadder, n); d > 0 {
		res.LockedFor = d
		if err := s.d.Cache.Set(ctx, acctIPKey("lock", kind, acct, ip), "1", d); err != nil {
			return res, err
		}
	} else {
		res.Remaining = accountIPLadder[0].fails - n
	}
	if res.AccountFail, err = s.d.Cache.Incr(ctx, failKey(kind, "acct", acct), 1, failWindow); err != nil {
		return res, err
	}
	if ip != "" {
		ipN, err := s.d.Cache.Incr(ctx, failKey(kind, "ip", ip), 1, failWindow)
		if err != nil {
			return res, err
		}
		if d := lockFor(ipLadder, ipN); d > 0 {
			if err := s.d.Cache.Set(ctx, lockKey(kind, "ip", ip), "1", d); err != nil {
				return res, err
			}
			if d > res.LockedFor {
				res.LockedFor = d
			}
			res.Remaining = 0
		}
	}
	return res, nil
}

// LoginSucceededFrom 登录成功后清除该账号的失败计数，以及该账号在本次来源 IP 上的计数与锁定
// （其它来源上的锁定保留：多半是攻击者的来源；IP 计数也不清）。
func (s *Service) LoginSucceededFrom(ctx context.Context, kind Kind, account, ip string) error {
	acct := normAccount(account)
	return s.d.Cache.Del(ctx, failKey(kind, "acct", acct), acctIPKey("fail", kind, acct, ip), acctIPKey("lock", kind, acct, ip))
}

// LoginSucceeded 清除该账号（不分来源）的失败计数。不知道来源 IP 时使用；能拿到 IP 时请用 LoginSucceededFrom。
func (s *Service) LoginSucceeded(ctx context.Context, kind Kind, account string) error {
	return s.d.Cache.Del(ctx, failKey(kind, "acct", normAccount(account)))
}

// Unlock 由管理员手动解除某账号的登录限制：清除账号计数，以及该账号在所有来源 IP 上的计数与锁定。
// 需要按前缀扫描 Redis 键，只用于低频的后台操作。
func (s *Service) Unlock(ctx context.Context, kind Kind, account string) error {
	acct := normAccount(account)
	if err := s.LoginSucceeded(ctx, kind, account); err != nil {
		return err
	}
	rdb := s.d.Cache.Client()
	for _, typ := range []string{"fail", "lock"} {
		pattern := s.d.Cache.Key("login:" + typ + ":" + string(kind) + ":acctip:" + shortHash(acct) + ":*")
		iter := rdb.Scan(ctx, 0, pattern, 200).Iterator()
		var keys []string
		for iter.Next(ctx) {
			keys = append(keys, iter.Val())
		}
		if err := iter.Err(); err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := rdb.Del(ctx, keys...).Err(); err != nil {
				return err
			}
		}
	}
	return nil
}
