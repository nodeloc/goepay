package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
)

// 登录失败的限制分以下维度（失败计数都在 failWindow 内累计）：
//
//   - 账号 + 来源：阶梯硬锁定（accountIPLadder），防「从一个来源对单个账号爆破」；
//   - 来源（不分账号）：阶梯硬锁定（ipLadder，阈值更宽，避免误伤共享出口），防撞库；
//     IPv6 另按 /48 聚合一档（ip48Ladder），防在一整段地址里轮换；
//   - 账号（不分来源）：防分布式爆破，但不再「任何人都能把别人的账号锁死」——
//     1. 超过 accountSlowAfter 次后，对来自「陌生来源」的每次尝试做渐进延迟（最长 accountSlowMax）；
//     2. 达到 accountLockAfter 次后账号进入「受攻击」状态（持续 accountLockFor，期间每多一次失败都续期），
//     并发出安全告警。受攻击期间：在该账号上失败过的来源一律拒绝（每个来源只有一次试错机会）；
//     从未在该账号上失败过的陌生来源仍可尝试；
//     3. 达到 challengeLadder 的阈值后，陌生来源的尝试还要排队：整个账号每隔一段时间只放行一次
//     （间隔随失败次数增大），抢不到名额的返回 429。分布式爆破因此被压到每天几百次以内；
//     4. 「熟悉来源」——最近 knownSourceTTL 内在该来源上成功登录过这个账号——不受 1~3 约束，
//     只受它自己的「账号 + 来源」阶梯与来源阶梯限制。攻击者无法伪造这个标记（它记在服务端，按来源地址）。
//     所以：陌生人从别处反复输错密码，锁住的只是他们自己的来源；账号主人在常用网络上始终可以登录。
//     账号主人换了从未用过的网络、又恰逢账号正被大规模分布式爆破时，仍可能需要等待或由管理员解锁。
//
// 「来源」指 IPv4 地址或 IPv6 的 /64 网段（httpx.IPKey）：一台主机 / 一个家庭宽带通常分到整段 /64，
// 按完整 IPv6 地址计数等于不限。
//
// 计数按「用途」（Scope）分开命名空间，互不影响：
//
//   - ScopeLogin：匿名登录，账号串（用户名 / 邮箱 / 手机号）由客户端提供；
//   - ScopeKey：商户 ID + 密钥登录；
//   - ScopeOAuth：第三方身份已确认之后的第二因子；
//   - ScopeReauth：已登录会话的二次验证（敏感操作前再输一次密码），账号为主体 ID。
//
// 匿名登录接口无论提交什么账号串，都只能落在 ScopeLogin 里，碰不到二次验证、密钥登录、第三方登录的计数。
// ScopeReauth 只有持有该主体有效会话的人才能触发，因此只按主体计数（accountIPLadder 阶梯，不分来源），
// 不看来源维度的锁定，也不计入来源计数：别人的登录失败不会让已登录的用户做不了二次验证。
//
// 登录成功清除「账号 + 本次来源」的计数与锁定，并把本次来源记为熟悉来源；账号不在受攻击状态时同时清除
// 账号（不分来源）的计数。来源计数不清（防止用一个已知账号为撞库「续命」）。
// 管理员与商户（口令、短信验证码、扫码 login_ticket、密钥登录）共用这套规则。
const failWindow = 24 * time.Hour

type lockStep struct {
	fails int64
	lock  time.Duration
}

var (
	accountIPLadder = []lockStep{{5, time.Minute}, {8, 5 * time.Minute}, {10, 15 * time.Minute}, {15, time.Hour}, {20, 24 * time.Hour}}
	ipLadder        = []lockStep{{20, 5 * time.Minute}, {50, time.Hour}, {100, 24 * time.Hour}}
	ip48Ladder      = []lockStep{{60, 5 * time.Minute}, {150, time.Hour}, {300, 24 * time.Hour}}
	// challengeLadder：账号（不分来源）累计失败达到 fails 次后，陌生来源的尝试整个账号每 lock 只放行一次。
	challengeLadder = []lockStep{{100, time.Minute}, {300, 5 * time.Minute}, {600, 15 * time.Minute}}
)

// 账号维度（不分来源）：第 accountSlowAfter 次失败之后，每多一次失败延迟增加 accountSlowStep；
// 达到 accountLockAfter 次时进入受攻击状态 accountLockFor（此后窗口内每多一次失败都续期 accountLockFor）。
const (
	accountSlowAfter = 10
	accountSlowStep  = 500 * time.Millisecond
	accountSlowMax   = 5 * time.Second
	accountLockAfter = 20
	accountLockFor   = 15 * time.Minute
	knownSourceTTL   = 30 * 24 * time.Hour // 熟悉来源标记的有效期（每次成功登录续期）
)

// Scope 是限速计数的用途（命名空间）。
type Scope string

const (
	ScopeLogin  Scope = "login"  // 匿名登录：账号串由客户端提供
	ScopeKey    Scope = "key"    // 商户 ID + 密钥登录：账号为商户 ID
	ScopeOAuth  Scope = "oauth"  // 第三方登录之后的第二因子：账号为「方式:商户 ID」
	ScopeReauth Scope = "reauth" // 已登录会话的二次验证：账号为主体 ID
)

// Subject 是一个限速对象：主体类型 + 用途 + 账号。Account 为空表示「没有可计数的账号」
// （例如形状不合法、不可能存在的登录名），此时只按来源计数。
type Subject struct {
	Kind    Kind
	Scope   Scope
	Account string
}

// LoginSubject 返回匿名登录（用户名 / 邮箱 / 手机号 + 凭据）的限速对象。account 可以是客户端提交的任意内容。
func LoginSubject(kind Kind, account string) Subject {
	return Subject{Kind: kind, Scope: ScopeLogin, Account: account}
}

// SourceOnlySubject 返回只按来源计数的限速对象：用于形状不合法、不可能存在的登录名。
func SourceOnlySubject(kind Kind) Subject { return Subject{Kind: kind, Scope: ScopeLogin} }

// KeySubject 返回「商户 ID + 密钥」登录的限速对象。
func KeySubject(kind Kind, id int64) Subject {
	return Subject{Kind: kind, Scope: ScopeKey, Account: strconv.FormatInt(id, 10)}
}

// OAuthSubject 返回第三方登录（身份已确认）之后第二因子的限速对象。
func OAuthSubject(kind Kind, provider string, id int64) Subject {
	return Subject{Kind: kind, Scope: ScopeOAuth, Account: provider + ":" + strconv.FormatInt(id, 10)}
}

// ReauthSubject 返回已登录主体做二次验证的限速对象。
func ReauthSubject(kind Kind, id int64) Subject {
	return Subject{Kind: kind, Scope: ScopeReauth, Account: strconv.FormatInt(id, 10)}
}

// legacySubject 把旧接口（CheckLogin / LoginFailed / ... 的 account 字符串）映射为限速对象：
// 服务端自己拼出来的 "reauth:<ID>"、"pid:<ID>"、"wechat:<ID>" / "alipay:<ID>" 归入各自的用途，其余一律是 ScopeLogin。
// 旧接口只能用于服务端构造的账号串；客户端提交的登录名必须走 LoginSubject（否则提交 "reauth:1" 之类的登录名
// 就能碰到别的用途的计数）。
func legacySubject(kind Kind, account string) Subject {
	a := normAccount(account)
	if p, id, ok := strings.Cut(a, ":"); ok && isDigits(id) {
		switch p {
		case "reauth":
			return Subject{Kind: kind, Scope: ScopeReauth, Account: id}
		case "pid":
			return Subject{Kind: kind, Scope: ScopeKey, Account: id}
		case "wechat", "alipay":
			return Subject{Kind: kind, Scope: ScopeOAuth, Account: a}
		}
	}
	return Subject{Kind: kind, Scope: ScopeLogin, Account: a}
}

func isDigits(s string) bool {
	if s == "" || len(s) > 19 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// norm 规整限速对象：账号去空白转小写，缺省用途为 ScopeLogin。
func (b Subject) norm() Subject {
	b.Account = normAccount(b.Account)
	if b.Scope == "" {
		b.Scope = ScopeLogin
	}
	return b
}

// id 是账号在计数键里的标识：用途与账号一起散列，不同用途之间不可能相撞。
func (b Subject) id() string { return shortHash(string(b.Scope) + "\x00" + b.Account) }

// srcKey 是一个来源维度：计数键里的维度名、取值与锁定阶梯。
type srcKey struct {
	dim, v string
	ladder []lockStep
}

// srcKeys 返回来源维度的计数键：IPv4 地址 / IPv6 的 /64；IPv6 另加 /48。
func srcKeys(ip string) []srcKey {
	if ip == "" {
		return nil
	}
	out := []srcKey{{"ip", httpx.IPKey(ip), ipLadder}}
	if httpx.IsIPv6(ip) {
		out = append(out, srcKey{"ip48", httpx.IPPrefix(ip, 48), ip48Ladder})
	}
	return out
}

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

// srcFailKey / srcLockKey 是来源维度的键：login:<fail|lock>:<kind>:<ip|ip48>:<来源哈希>。各用途共用。
func srcFailKey(kind Kind, dim, v string) string {
	return "login:fail:" + string(kind) + ":" + dim + ":" + shortHash(v)
}

func srcLockKey(kind Kind, dim, v string) string {
	return "login:lock:" + string(kind) + ":" + dim + ":" + shortHash(v)
}

// acctKey 是账号（不分来源）维度的键：login:<typ>:<kind>:acct:<账号标识>。
// typ：fail 失败计数；lock 受攻击状态（ScopeReauth 下是主体的锁定）；gate 陌生来源的放行名额。
func acctKey(typ string, b Subject) string {
	return "login:" + typ + ":" + string(b.Kind) + ":acct:" + b.id()
}

// acctIPKey 是「账号 + 来源」维度的键：login:<fail|lock|known>:<kind>:acctip:<账号标识>:<来源哈希>，
// 账号标识在前，管理员解锁时可以按前缀清掉该账号在所有来源上的锁定。来源为 httpx.IPKey（IPv6 按 /64）。
func acctIPKey(typ string, b Subject, ip string) string {
	return "login:" + typ + ":" + string(b.Kind) + ":acctip:" + b.id() + ":" + shortHash(httpx.IPKey(ip))
}

func lockedErr(d time.Duration) error {
	mins := int(d.Round(time.Minute) / time.Minute)
	if mins < 1 {
		mins = 1
	}
	return model.ErrLoginLocked.WithMsg("登录失败次数过多，请 %d 分钟后再试", mins)
}

func (s *Service) sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	if s.delay != nil {
		s.delay(ctx, d)
		return
	}
	sleepCtx(ctx, d)
}

// knownSource 判断该来源最近是否成功登录过这个账号。
func (s *Service) knownSource(ctx context.Context, b Subject, ip string) (bool, error) {
	if ip == "" {
		return false, nil
	}
	_, ok, err := s.d.Cache.Get(ctx, acctIPKey("known", b, ip))
	return ok, err
}

// Check 在校验凭据之前调用：处于锁定期（本来源在该账号上、来源本身、或账号受攻击而本来源失败过 / 抢不到名额）
// 时返回 model.ErrLoginLocked（429，文案统一）。账号失败较多但未到阈值时，对陌生来源做渐进延迟。
// Redis 故障时返回普通 error（登录本身也依赖 Redis 保存会话，此时应整体失败）。
func (s *Service) Check(ctx context.Context, sub Subject, ip string) error {
	b := sub.norm()
	if b.Scope == ScopeReauth {
		ttl, err := s.d.Cache.TTL(ctx, acctKey("lock", b))
		if err != nil {
			return fmt.Errorf("auth: 读取登录锁定状态失败：%w", err)
		}
		if ttl > 0 {
			return lockedErr(ttl)
		}
		return nil
	}
	var keys []string
	if b.Account != "" {
		keys = append(keys, acctIPKey("lock", b, ip))
	}
	for _, k := range srcKeys(ip) {
		keys = append(keys, srcLockKey(b.Kind, k.dim, k.v))
	}
	for _, k := range keys {
		ttl, err := s.d.Cache.TTL(ctx, k)
		if err != nil {
			return fmt.Errorf("auth: 读取登录锁定状态失败：%w", err)
		}
		if ttl > 0 {
			return lockedErr(ttl)
		}
	}
	if b.Account == "" {
		return nil
	}
	n, err := s.d.Cache.Count(ctx, acctKey("fail", b))
	if err != nil {
		return fmt.Errorf("auth: 读取登录失败次数失败：%w", err)
	}
	attack, err := s.d.Cache.TTL(ctx, acctKey("lock", b))
	if err != nil {
		return fmt.Errorf("auth: 读取登录锁定状态失败：%w", err)
	}
	if n == 0 && attack <= 0 {
		return nil
	}
	// 账号（不分来源）维度：熟悉来源不受约束
	known, err := s.knownSource(ctx, b, ip)
	if err != nil {
		return fmt.Errorf("auth: 读取登录来源状态失败：%w", err)
	}
	if known {
		return nil
	}
	if attack > 0 {
		own, err := s.d.Cache.Count(ctx, acctIPKey("fail", b, ip))
		if err != nil {
			return fmt.Errorf("auth: 读取登录失败次数失败：%w", err)
		}
		if own > 0 {
			return lockedErr(attack) // 受攻击期间，失败过的来源不再放行
		}
		if gap := lockFor(challengeLadder, n); gap > 0 {
			// 陌生来源排队：整个账号每 gap 只放行一次
			first, err := s.d.Cache.SetNX(ctx, acctKey("gate", b), "1", gap)
			if err != nil {
				return fmt.Errorf("auth: 读取登录锁定状态失败：%w", err)
			}
			if !first {
				wait, _ := s.d.Cache.TTL(ctx, acctKey("gate", b))
				return lockedErr(wait)
			}
		}
	}
	s.sleep(ctx, slowFor(n))
	return nil
}

// FailResult 是一次登录失败登记后的状态。
type FailResult struct {
	Fails       int64         // 该账号在本来源 IP 上、窗口内的累计失败次数（ScopeReauth：该主体的累计失败次数）
	AccountFail int64         // 该账号在所有来源上、窗口内的累计失败次数（追加字段，用于审计与告警）
	LockedFor   time.Duration // >0 表示本次失败触发/延续了锁定（本来源）
	Remaining   int64         // 距离下一次锁定还可以再失败几次（已锁定时为 0）
}

// Failed 登记一次失败（口令错误、二次验证码错误、账号不存在都要登记），并按阶梯设置锁定。
// 账号（不分来源）达到 accountLockAfter 次时进入受攻击状态并发出安全告警（见 SetAlert）。
func (s *Service) Failed(ctx context.Context, sub Subject, ip string) (FailResult, error) {
	b := sub.norm()
	if b.Scope == ScopeReauth {
		return s.reauthFailed(ctx, b, ip)
	}
	var res FailResult
	if b.Account != "" {
		n, err := s.d.Cache.Incr(ctx, acctIPKey("fail", b, ip), 1, failWindow)
		if err != nil {
			return FailResult{}, fmt.Errorf("auth: 登记登录失败次数出错：%w", err)
		}
		res.Fails = n
		if d := lockFor(accountIPLadder, n); d > 0 {
			res.LockedFor = d
			if err := s.d.Cache.Set(ctx, acctIPKey("lock", b, ip), "1", d); err != nil {
				return res, err
			}
		} else {
			res.Remaining = accountIPLadder[0].fails - n
		}
		if res.AccountFail, err = s.d.Cache.Incr(ctx, acctKey("fail", b), 1, failWindow); err != nil {
			return res, err
		}
		if res.AccountFail >= accountLockAfter {
			// 受攻击状态：SetNX 判断是否为「新进入」，只在新进入时告警；已在其中则续期到 accountLockFor
			fresh, err := s.d.Cache.SetNX(ctx, acctKey("lock", b), "1", accountLockFor)
			if err != nil {
				return res, err
			}
			if !fresh {
				if _, err := s.d.Cache.Expire(ctx, acctKey("lock", b), accountLockFor); err != nil {
					return res, err
				}
			} else {
				s.alert(ctx, SecurityAlert{
					Event: AlertAccountLocked, Kind: b.Kind, Account: b.Account, IP: ip, Fails: res.AccountFail, LockedFor: accountLockFor,
				})
			}
			// 本来源刚在该账号上失败：受攻击期间不再放行（熟悉来源除外，它只受自己的阶梯限制）
			if known, _ := s.knownSource(ctx, b, ip); !known {
				res.LockedFor = max(res.LockedFor, accountLockFor)
				res.Remaining = 0
			}
		}
	}
	for _, k := range srcKeys(ip) {
		ipN, err := s.d.Cache.Incr(ctx, srcFailKey(b.Kind, k.dim, k.v), 1, failWindow)
		if err != nil {
			return res, err
		}
		if d := lockFor(k.ladder, ipN); d > 0 {
			if err := s.d.Cache.Set(ctx, srcLockKey(b.Kind, k.dim, k.v), "1", d); err != nil {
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

// reauthFailed 登记一次二次验证失败：只按主体计数（不分来源、不计入来源计数），阶梯与「账号 + 来源」相同。
func (s *Service) reauthFailed(ctx context.Context, b Subject, ip string) (FailResult, error) {
	n, err := s.d.Cache.Incr(ctx, acctKey("fail", b), 1, failWindow)
	if err != nil {
		return FailResult{}, fmt.Errorf("auth: 登记二次验证失败次数出错：%w", err)
	}
	res := FailResult{Fails: n, AccountFail: n}
	d := lockFor(accountIPLadder, n)
	if d <= 0 {
		res.Remaining = accountIPLadder[0].fails - n
		return res, nil
	}
	res.LockedFor = d
	if err := s.d.Cache.Set(ctx, acctKey("lock", b), "1", d); err != nil {
		return res, err
	}
	if n == accountLockAfter {
		s.alert(ctx, SecurityAlert{Event: AlertAccountLocked, Kind: b.Kind, Account: "reauth:" + b.Account, IP: ip, Fails: n, LockedFor: d})
	}
	return res, nil
}

// Succeeded 在凭据校验通过后调用：清除该账号在本次来源上的计数与锁定，并把本次来源记为熟悉来源
// （其它来源上的锁定保留：多半是攻击者的来源；来源计数也不清）。账号不在受攻击状态时同时清除账号（不分来源）的计数；
// 受攻击期间不清，以免每次正常登录都给分布式爆破「续命」。ScopeReauth：清除该主体的计数与锁定。
func (s *Service) Succeeded(ctx context.Context, sub Subject, ip string) error {
	b := sub.norm()
	if b.Scope == ScopeReauth {
		return s.d.Cache.Del(ctx, acctKey("fail", b), acctKey("lock", b))
	}
	if b.Account == "" {
		return nil
	}
	if err := s.d.Cache.Del(ctx, acctIPKey("fail", b, ip), acctIPKey("lock", b, ip)); err != nil {
		return err
	}
	if ip != "" {
		if err := s.d.Cache.Set(ctx, acctIPKey("known", b, ip), "1", knownSourceTTL); err != nil {
			return err
		}
	}
	attack, err := s.d.Cache.TTL(ctx, acctKey("lock", b))
	if err != nil {
		return err
	}
	if attack > 0 {
		return nil
	}
	return s.d.Cache.Del(ctx, acctKey("fail", b))
}

// UnlockSubject 由管理员手动解除某个限速对象的限制：清除账号计数、受攻击状态与放行名额，
// 以及该账号在所有来源上的计数与锁定（熟悉来源标记保留）。需要按前缀扫描 Redis 键，只用于低频的后台操作。
func (s *Service) UnlockSubject(ctx context.Context, sub Subject) error {
	b := sub.norm()
	if err := s.d.Cache.Del(ctx, acctKey("fail", b), acctKey("lock", b), acctKey("gate", b)); err != nil {
		return err
	}
	rdb := s.d.Cache.Client()
	for _, typ := range []string{"fail", "lock"} {
		pattern := s.d.Cache.Key("login:" + typ + ":" + string(b.Kind) + ":acctip:" + b.id() + ":*")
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

// ---------------------------------------------------------------- 旧接口（account 为服务端构造的账号串）
//
// 下面四个方法保留给已有调用方：account 形如 "reauth:<ID>" / "pid:<ID>" / "wechat:<ID>" / "alipay:<ID>" 时
// 归入对应用途，其余归入 ScopeLogin（见 legacySubject）。新代码请直接用 Check / Failed / Succeeded / UnlockSubject，
// 尤其是 account 来自客户端输入时必须用 LoginSubject。

// CheckLogin 等价于 Check(legacySubject(kind, account), ip)。
func (s *Service) CheckLogin(ctx context.Context, kind Kind, account, ip string) error {
	return s.Check(ctx, legacySubject(kind, account), ip)
}

// LoginFailed 等价于 Failed(legacySubject(kind, account), ip)。
func (s *Service) LoginFailed(ctx context.Context, kind Kind, account, ip string) (FailResult, error) {
	return s.Failed(ctx, legacySubject(kind, account), ip)
}

// LoginSucceededFrom 等价于 Succeeded(legacySubject(kind, account), ip)。
func (s *Service) LoginSucceededFrom(ctx context.Context, kind Kind, account, ip string) error {
	return s.Succeeded(ctx, legacySubject(kind, account), ip)
}

// LoginSucceeded 清除该账号（不分来源）的失败计数。不知道来源 IP 时使用；能拿到 IP 时请用 LoginSucceededFrom。
func (s *Service) LoginSucceeded(ctx context.Context, kind Kind, account string) error {
	return s.d.Cache.Del(ctx, acctKey("fail", legacySubject(kind, account)))
}

// Unlock 等价于 UnlockSubject(legacySubject(kind, account))。
func (s *Service) Unlock(ctx context.Context, kind Kind, account string) error {
	return s.UnlockSubject(ctx, legacySubject(kind, account))
}
