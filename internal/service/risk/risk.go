// Package risk 实现风控：黑名单（买家账号 / IP）、商品名违禁词、授权支付域名、下单限速，以及风控事件记录。
//
// 约定：
//   - 判定类方法（CheckXxx）返回 *model.BizError 表示拦截（消息可直接展示），返回 nil 表示放行；
//   - 黑名单与授权域名走进程内缓存（TTL 30s + cache.ChanInvalidate 失效广播，payload 为 "risk"）；
//     黑名单会在入账事务内被读取，因此是「过期后后台刷新」的快照（见 localcache），启动时由 Warm 预热；
//     违禁词与各项开关来自 sysconf（它自带缓存），因此下单热路径上的风控判定不访问 PostgreSQL；
//   - 限速用 Redis 固定窗口计数；Redis 故障时放行（Redis 不是事实来源，不能因它拒绝交易）；
//   - 拦截时写 risk_events（同一事件一分钟内只记一次，避免被刷）。
package risk

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/localcache"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// CacheTTL 是进程内快照（黑名单、授权域名）的有效期。
const CacheTTL = 30 * time.Second

// invalidatePayload 是失效广播的缓存域。
const invalidatePayload = "risk"

// Deps 是服务依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time
}

// Service 是风控服务，可并发使用。
type Service struct {
	d Deps

	black *localcache.Snapshot[*blackSnap]

	mu        sync.RWMutex
	domains   map[int64]*domainSnap
	domainGen uint64 // 授权域名缓存的失效代数：加载期间发生失效则丢弃加载结果

	subOnce sync.Once
}

type blackSnap struct {
	items map[blackKey]*time.Time // 值为过期时间；nil 表示永久
}

// maxCachedDomains 是授权域名缓存的商户数上限；超出时随机淘汰一批（见 evictDomainsLocked）。
const maxCachedDomains = 10000

type blackKey struct {
	kind    int16
	content string
}

type domainSnap struct {
	at  time.Time
	set map[string]bool
}

// New 创建风控服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	s := &Service{d: d, domains: map[int64]*domainSnap{}}
	s.black = localcache.New(localcache.Options{Name: "risk_blacklist", TTL: CacheTTL, Logger: d.Logger}, s.loadBlacklist)
	return s
}

// Warm 同步加载黑名单快照（server / worker 启动时调用）。
func (s *Service) Warm(ctx context.Context) error {
	s.ensureSubscribed()
	return s.black.Reload(ctx)
}

// ---------------------------------------------------------------- 缓存失效

// Start 订阅失效广播并返回停止函数。不显式调用也可以：第一次读取缓存时会自动订阅。
func (s *Service) Start(ctx context.Context) (stop func()) {
	if s.d.Cache == nil {
		return func() {}
	}
	return s.d.Cache.Subscribe(ctx, cache.ChanInvalidate, func(payload string) {
		if payload == invalidatePayload {
			s.dropLocal()
		}
	})
}

func (s *Service) ensureSubscribed() {
	s.subOnce.Do(func() {
		if s.d.Cache != nil {
			// 订阅随 Redis 客户端关闭而结束
			s.Start(context.Background())
		}
	})
}

// dropLocal 收到失效广播：黑名单后台刷新（刷新完成前继续用旧值），授权域名缓存清空。
func (s *Service) dropLocal() {
	s.black.Invalidate()
	s.dropDomains()
}

func (s *Service) dropDomains() {
	s.mu.Lock()
	s.domainGen++
	s.domains = map[int64]*domainSnap{}
	s.mu.Unlock()
}

// Invalidate 立即重新加载本进程的黑名单、清空授权域名缓存，并广播给其它进程。
// 后台增删黑名单、审核或删除授权域名后调用。
func (s *Service) Invalidate(ctx context.Context) {
	_ = s.black.Reload(ctx) // 失败已记日志；快照标记为失效，后续读取会在后台重试
	s.dropDomains()
	if s.d.Cache != nil {
		if err := s.d.Cache.Publish(ctx, cache.ChanInvalidate, invalidatePayload); err != nil {
			s.d.Logger.WarnContext(ctx, "risk: 广播缓存失效失败", "err", err)
		}
	}
}

// ---------------------------------------------------------------- 黑名单

// blacklist 返回黑名单快照；从未加载成功时视为空（不因风控数据不可用而中断交易）。
func (s *Service) blacklist(ctx context.Context) *blackSnap {
	s.ensureSubscribed()
	if snap, ok := s.black.Get(ctx); ok && snap != nil {
		return snap
	}
	return &blackSnap{items: map[blackKey]*time.Time{}}
}

func (s *Service) loadBlacklist(ctx context.Context) (*blackSnap, error) {
	if s.d.Pool == nil {
		return &blackSnap{items: map[blackKey]*time.Time{}}, nil
	}
	rows, err := store.BlacklistAllActive(ctx, s.d.Pool, s.d.Now())
	if err != nil {
		return nil, err
	}
	next := &blackSnap{items: make(map[blackKey]*time.Time, len(rows))}
	for _, b := range rows {
		next.items[blackKey{b.Kind, normalizeBlack(b.Kind, b.Content)}] = b.ExpireAt
	}
	return next, nil
}

func normalizeBlack(kind int16, content string) string {
	content = strings.TrimSpace(content)
	if kind == model.BlackIP {
		return strings.ToLower(content)
	}
	return content
}

// IsBlacklisted 判断（类型，内容）是否在黑名单内且未过期。kind 取 model.BlackBuyer / model.BlackIP。
func (s *Service) IsBlacklisted(ctx context.Context, kind int16, content string) bool {
	content = normalizeBlack(kind, content)
	if content == "" {
		return false
	}
	exp, ok := s.blacklist(ctx).items[blackKey{kind, content}]
	if !ok {
		return false
	}
	return exp == nil || exp.After(s.d.Now())
}

// CheckIP 拦截黑名单内的买家 IP。
func (s *Service) CheckIP(ctx context.Context, merchantID int64, ip string) error {
	if s.IsBlacklisted(ctx, model.BlackIP, ip) {
		s.Record(ctx, merchantID, model.RiskBlacklist, "黑名单 IP："+ip, "")
		return model.ErrRiskBlocked
	}
	return nil
}

// CheckBuyer 拦截黑名单内的买家账号（openid / 支付宝用户号）。
func (s *Service) CheckBuyer(ctx context.Context, merchantID int64, buyer string) error {
	if s.IsBlacklisted(ctx, model.BlackBuyer, buyer) {
		s.Record(ctx, merchantID, model.RiskBlacklist, "黑名单买家："+buyer, "")
		return model.ErrRiskBlocked
	}
	return nil
}

// BlacklistInput 是加入黑名单的入参。
type BlacklistInput struct {
	Kind     int16 // model.BlackBuyer / model.BlackIP
	Content  string
	Remark   string
	ExpireAt *time.Time // nil = 永久
}

// BlacklistAdd 加入黑名单（已存在则覆盖备注与过期时间），并使缓存失效。
func (s *Service) BlacklistAdd(ctx context.Context, in BlacklistInput) (*model.Blacklist, error) {
	if in.Kind != model.BlackBuyer && in.Kind != model.BlackIP {
		return nil, model.BadRequest("黑名单类型不正确")
	}
	content := normalizeBlack(in.Kind, in.Content)
	if content == "" {
		return nil, model.BadRequest("黑名单内容不能为空")
	}
	if len(content) > 128 {
		return nil, model.BadRequest("黑名单内容过长")
	}
	if in.Kind == model.BlackIP && net.ParseIP(content) == nil {
		return nil, model.BadRequest("IP 地址格式不正确")
	}
	if len([]rune(in.Remark)) > 200 {
		return nil, model.BadRequest("备注过长")
	}
	if in.ExpireAt != nil && !in.ExpireAt.After(s.d.Now()) {
		return nil, model.BadRequest("过期时间必须晚于当前时间")
	}
	b := &model.Blacklist{Kind: in.Kind, Content: content, Remark: strings.TrimSpace(in.Remark), ExpireAt: in.ExpireAt}
	if err := store.BlacklistAdd(ctx, s.d.Pool, b); err != nil {
		return nil, err
	}
	s.Invalidate(ctx)
	return b, nil
}

// BlacklistRemove 按 ID 移出黑名单，并使缓存失效。
func (s *Service) BlacklistRemove(ctx context.Context, id int64) error {
	ok, err := store.BlacklistDelete(ctx, s.d.Pool, id)
	if err != nil {
		return err
	}
	if !ok {
		return model.NotFound("黑名单记录不存在")
	}
	s.Invalidate(ctx)
	return nil
}

// BlacklistList 分页查询黑名单。
func (s *Service) BlacklistList(ctx context.Context, f store.BlacklistFilter, p store.Page) ([]model.Blacklist, int64, error) {
	return store.BlacklistList(ctx, s.d.Pool, f, p)
}

// ---------------------------------------------------------------- 违禁词

// CheckKeyword 校验商品名是否包含违禁词；命中时记录风控事件并返回配置的提示语。
func (s *Service) CheckKeyword(ctx context.Context, merchantID int64, name, url string) error {
	if s.d.Conf == nil || name == "" {
		return nil
	}
	words := s.d.Conf.GetList(ctx, sysconf.KeyBlockedKeywords)
	if len(words) == 0 {
		return nil
	}
	lower := strings.ToLower(name)
	for _, w := range words {
		if w == "" {
			continue
		}
		if strings.Contains(lower, strings.ToLower(w)) {
			s.Record(ctx, merchantID, model.RiskKeyword, w, url)
			msg := s.d.Conf.GetString(ctx, sysconf.KeyBlockedAlert)
			if msg == "" {
				msg = "该商品禁止出售"
			}
			return model.ErrRiskBlocked.WithMsg("%s", msg)
		}
	}
	return nil
}

// ---------------------------------------------------------------- 授权域名

// NormalizeDomain 把域名规整为比较用的形式：小写、去端口、去首尾空白与结尾的点。
func NormalizeDomain(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	return strings.TrimSuffix(host, ".")
}

// mainDomain 去掉最左侧一级（a.b.example.com → b.example.com）；IP 或只有两级的域名原样返回。
func mainDomain(host string) string {
	if net.ParseIP(host) != nil {
		return host
	}
	if strings.Count(host, ".") > 1 {
		return host[strings.IndexByte(host, '.')+1:]
	}
	return host
}

func (s *Service) approvedDomains(ctx context.Context, merchantID int64) (map[string]bool, error) {
	s.ensureSubscribed()
	s.mu.RLock()
	snap, gen := s.domains[merchantID], s.domainGen
	s.mu.RUnlock()
	if snap != nil && time.Since(snap.at) < CacheTTL {
		return snap.set, nil
	}
	rows, err := store.DomainsOfMerchant(ctx, s.d.Pool, merchantID)
	if err != nil {
		if snap != nil {
			return snap.set, nil
		}
		return nil, err
	}
	set := make(map[string]bool, len(rows))
	for _, d := range rows {
		if d.Status == model.DomainApproved {
			set[NormalizeDomain(d.Domain)] = true
		}
	}
	s.mu.Lock()
	if s.domainGen == gen { // 加载期间发生了失效：结果可能是旧的，只用于本次判断，不写回缓存
		if len(s.domains) >= maxCachedDomains {
			s.evictDomainsLocked()
		}
		s.domains[merchantID] = &domainSnap{at: time.Now(), set: set}
	}
	s.mu.Unlock()
	return set, nil
}

// evictDomainsLocked 淘汰约 1/8 的条目：先淘汰已过期的，不够再随机淘汰（map 遍历顺序是随机的）。
// 避免整表清空导致所有商户同时回源。
func (s *Service) evictDomainsLocked() {
	want := len(s.domains) / 8
	if want < 1 {
		want = 1
	}
	n := 0
	for id, d := range s.domains {
		if time.Since(d.at) >= CacheTTL {
			delete(s.domains, id)
			n++
		}
	}
	for id := range s.domains {
		if n >= want {
			break
		}
		delete(s.domains, id)
		n++
	}
}

// DomainAllowed 判断域名是否为该商户已审核通过的授权域名：精确匹配，或匹配通配记录 *.上级域名。
func (s *Service) DomainAllowed(ctx context.Context, merchantID int64, host string) (bool, error) {
	host = NormalizeDomain(host)
	if host == "" {
		return false, nil
	}
	set, err := s.approvedDomains(ctx, merchantID)
	if err != nil {
		return false, err
	}
	return set[host] || set["*."+mainDomain(host)], nil
}

// CheckDomain 在「校验授权支付域名」开启时，要求域名在商户已审核通过的列表内；未开启时直接放行。
func (s *Service) CheckDomain(ctx context.Context, merchantID int64, host string) error {
	if s.d.Conf == nil || !s.d.Conf.GetBool(ctx, sysconf.KeyDomainCheck) {
		return nil
	}
	ok, err := s.DomainAllowed(ctx, merchantID, host)
	if err != nil {
		return err
	}
	if !ok {
		s.Record(ctx, merchantID, model.RiskDomain, NormalizeDomain(host), host)
		return model.ErrRiskBlocked.WithMsg("该域名不可发起支付，原因：域名未授权，请前往商户中心添加并等待审核通过")
	}
	return nil
}

// ---------------------------------------------------------------- 限速

// CheckRate 下单限速：按买家 IP 与按商户各一个每分钟上限（系统设置，0 为不限）。Redis 故障时放行。
//
// ip 是本站看到的来源地址，全站共用一个计数；商户在接口里填写的 clientip 不可信，见 OrderCheck.ClientIPReported。
func (s *Service) CheckRate(ctx context.Context, merchantID int64, ip string) error {
	return s.checkRate(ctx, merchantID, ip, false)
}

func (s *Service) checkRate(ctx context.Context, merchantID int64, ip string, reported bool) error {
	if s.d.Conf == nil || s.d.Cache == nil {
		return nil
	}
	if limit := int(s.d.Conf.GetInt(ctx, sysconf.KeyOrderLimitPerMinute)); limit > 0 && ip != "" {
		key := "order:ip:" + httpx.IPKey(ip)
		if reported {
			key = "order:ip:m" + strconv.FormatInt(merchantID, 10) + ":" + httpx.IPKey(ip)
		}
		res, err := s.d.Cache.AllowFixed(ctx, key, limit, time.Minute)
		if err != nil {
			s.d.Logger.WarnContext(ctx, "risk: 限速计数失败，已放行", "err", err)
		} else if !res.Allowed {
			s.Record(ctx, merchantID, model.RiskRateLimit, "IP 下单过于频繁："+ip, "")
			return model.TooMany("下单过于频繁，请稍后再试")
		}
	}
	if limit := int(s.d.Conf.GetInt(ctx, sysconf.KeyOrderLimitMerchantPerMinute)); limit > 0 && merchantID > 0 {
		res, err := s.d.Cache.AllowFixed(ctx, "order:mch:"+strconv.FormatInt(merchantID, 10), limit, time.Minute)
		if err != nil {
			s.d.Logger.WarnContext(ctx, "risk: 限速计数失败，已放行", "err", err)
		} else if !res.Allowed {
			s.Record(ctx, merchantID, model.RiskRateLimit, "商户下单过于频繁", "")
			return model.TooMany("当前商户下单过于频繁，请稍后再试")
		}
	}
	return nil
}

// ---------------------------------------------------------------- 下单综合校验

// OrderCheck 是下单时的风控入参。
type OrderCheck struct {
	MerchantID int64
	Name       string // 商品名
	ClientIP   string // 买家 IP
	// ClientIPReported：ClientIP 由商户填写，限速只在该商户范围内计数
	ClientIPReported bool
	Domain           string // 来源域名（通常取 notify_url 的主机名）；为空则不做域名校验
	URL              string // 记录到风控事件里的地址（便于排查）
}

// CheckOrder 依次执行：违禁词 → 买家 IP 黑名单 → 授权域名（开启时）→ 下单限速。任何一项拦截即返回。
func (s *Service) CheckOrder(ctx context.Context, in OrderCheck) error {
	if err := s.CheckKeyword(ctx, in.MerchantID, in.Name, in.URL); err != nil {
		return err
	}
	if err := s.CheckIP(ctx, in.MerchantID, in.ClientIP); err != nil {
		return err
	}
	if in.Domain != "" {
		if err := s.CheckDomain(ctx, in.MerchantID, in.Domain); err != nil {
			return err
		}
	}
	return s.checkRate(ctx, in.MerchantID, in.ClientIP, in.ClientIPReported)
}

// ---------------------------------------------------------------- 风控事件

// Record 写入一条风控事件。同一（商户，类型，内容）一分钟内只记录一次；写入失败只记日志，不影响主流程。
func (s *Service) Record(ctx context.Context, merchantID int64, kind, content, url string) {
	if s.d.Pool == nil {
		return
	}
	if s.d.Cache != nil {
		sum := sha256.Sum256([]byte(strconv.FormatInt(merchantID, 10) + "\x00" + kind + "\x00" + content))
		ok, err := s.d.Cache.SetNX(ctx, "risk:evt:"+hex.EncodeToString(sum[:12]), "1", time.Minute)
		if err == nil && !ok {
			return
		}
	}
	// 请求被取消也要把事件记下来
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	ev := &model.RiskEvent{MerchantID: merchantID, Kind: kind, Content: content, URL: url, CreatedAt: s.d.Now()}
	if err := store.RiskEventInsert(wctx, s.d.Pool, ev); err != nil && !errors.Is(err, context.Canceled) {
		s.d.Logger.ErrorContext(ctx, "risk: 写入风控事件失败", "kind", kind, "err", err)
	}
}

// EventList 分页查询风控事件。
func (s *Service) EventList(ctx context.Context, f store.RiskEventFilter, p store.Page) ([]model.RiskEvent, int64, error) {
	return store.RiskEventList(ctx, s.d.Pool, f, p)
}
