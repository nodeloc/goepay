package trade

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/localcache"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
)

// 下单热路径上的只读数据走进程内缓存：
//
//   - 商户：按 ID 缓存（含解密后的 API 密钥与解析好的 RSA 公钥），TTL 30s；超过上限时随机淘汰一批（不整表清空）；
//   - 路由快照：通道、商户组支付规则、支付方式、轮询组、公众号/小程序一次性载入，TTL 30s；
//     过期后在后台刷新、刷新完成前继续用旧快照（见 localcache）。
//
// 后台改动后调用对应的 InvalidateXxx：本进程立即丢弃（路由快照立即重新加载），并经 cache.ChanInvalidate 广播给其它进程。
// 加载与失效并发时用版本号防止把旧数据写回：加载开始时记下版本，写入时版本变了就丢弃（只用于本次请求）。
// 广播的 payload：merchant:<id> / channels / group_rules / pay_types / rolls / wx_accounts / routing。
// Pub/Sub 断线期间的消息会丢，TTL 是兜底：最坏情况下改动在 30 秒后生效。
//
// 缓存里的商户余额（Merchant.Balance）可能是旧值，资金判断一律以事务内加锁读到的为准。

// CacheTTL 是进程内缓存的有效期。
const CacheTTL = 30 * time.Second

// 商户不存在的结果只短暂缓存，防止用不存在的 pid 反复打库，又不至于让新注册的商户长时间不可用。
const negativeTTL = 5 * time.Second

const maxCachedMerchants = 100000

// 失效广播的 payload。
const (
	invMerchantPrefix = "merchant:"
	invChannels       = "channels"
	invGroupRules     = "group_rules"
	invPayTypes       = "pay_types"
	invRolls          = "rolls"
	invWxAccounts     = "wx_accounts"
	invRouting        = "routing"
	invSubChannels    = "sub_channels"
)

type merchantEntry struct {
	at      time.Time
	missing bool
	cred    *MerchantCred
}

// MerchantCred 是商户及其验签凭据（来自缓存，只读，不要修改其中的字段）。
type MerchantCred struct {
	Merchant  *model.Merchant
	APIKey    string         // 解密后的 MD5 密钥
	PublicKey *rsa.PublicKey // 商户 RSA 公钥；未设置或格式不正确时为 nil
}

type ruleKey struct {
	groupID   int64
	payTypeID int
}

// routing 是一次性载入的路由快照（只读）。
type routing struct {
	channels map[int64]*model.Channel
	byType   map[int][]*model.Channel // 已启用的通道，按 id 升序
	rules    map[ruleKey]*model.GroupPayRule
	payTypes []model.PayType // 按 sort、id 升序
	typeByID map[int]*model.PayType
	rolls    map[int64]*model.ChannelRoll
	wx       map[int64]*model.WxAccount

	subs    map[int64]*model.SubChannel    // 已启用的子通道，按 id（见 sub.go）
	subsFor map[subKey][]*model.SubChannel // （商户，平台通道）→ 该商户挂在通道下的已启用子通道，按 id 升序

	built sync.Map // channel_id（或 subBuiltKey）→ 解密后的通道实例，随快照一起失效
}

// ---------------------------------------------------------------- 订阅与失效

// Start 订阅缓存失效广播并返回停止函数。不显式调用也可以：第一次读取缓存时会自动订阅。
func (s *Service) Start(ctx context.Context) (stop func()) {
	if s.d.Cache == nil {
		return func() {}
	}
	return s.d.Cache.Subscribe(ctx, cache.ChanInvalidate, s.onInvalidate)
}

func (s *Service) ensureSubscribed() {
	s.subOnce.Do(func() {
		if s.d.Cache != nil {
			// 订阅随 Redis 客户端关闭而结束
			s.Start(context.Background())
		}
	})
}

func (s *Service) onInvalidate(payload string) {
	switch {
	case strings.HasPrefix(payload, invMerchantPrefix):
		if id, err := strconv.ParseInt(payload[len(invMerchantPrefix):], 10, 64); err == nil {
			s.dropMerchant(id)
		}
	case payload == invChannels, payload == invGroupRules, payload == invPayTypes,
		payload == invRolls, payload == invWxAccounts, payload == invRouting, payload == invSubChannels:
		s.dropRouting()
	}
}

func (s *Service) dropMerchant(id int64) {
	s.mu.Lock()
	s.merchantGen++
	delete(s.merchants, id)
	s.mu.Unlock()
}

// dropRouting 收到其它进程的失效广播：路由快照在后台刷新。
func (s *Service) dropRouting() { s.routes().Invalidate() }

// routes 返回路由快照（首次使用时创建）。
func (s *Service) routes() *localcache.Snapshot[*routing] {
	s.routesOnce.Do(func() {
		s.routing = localcache.New(localcache.Options{Name: "trade_routing", TTL: CacheTTL, Logger: s.d.Logger}, s.loadRouting)
	})
	return s.routing
}

func (s *Service) broadcast(ctx context.Context, payload string) {
	if s.d.Cache == nil {
		return
	}
	if err := s.d.Cache.Publish(ctx, cache.ChanInvalidate, payload); err != nil {
		s.d.Logger.WarnContext(ctx, "trade: 广播缓存失效失败", "payload", payload, "err", err)
	}
}

// InvalidateMerchant 使某商户的缓存失效（改状态、密钥、公钥、商户组、费率模式、金额范围等之后调用）。
func (s *Service) InvalidateMerchant(ctx context.Context, merchantID int64) {
	s.dropMerchant(merchantID)
	s.broadcast(ctx, invMerchantPrefix+strconv.FormatInt(merchantID, 10))
}

// InvalidateChannels 使通道缓存失效（新增、修改、启停、删除通道之后调用）。
func (s *Service) InvalidateChannels(ctx context.Context) { s.invalidateRouting(ctx, invChannels) }

// InvalidateGroupRules 使商户组支付规则缓存失效。
func (s *Service) InvalidateGroupRules(ctx context.Context) { s.invalidateRouting(ctx, invGroupRules) }

// InvalidatePayTypes 使支付方式缓存失效。
func (s *Service) InvalidatePayTypes(ctx context.Context) { s.invalidateRouting(ctx, invPayTypes) }

// InvalidateRolls 使轮询组缓存失效。
func (s *Service) InvalidateRolls(ctx context.Context) { s.invalidateRouting(ctx, invRolls) }

// InvalidateWxAccounts 使公众号 / 小程序缓存失效。
func (s *Service) InvalidateWxAccounts(ctx context.Context) { s.invalidateRouting(ctx, invWxAccounts) }

// InvalidateRouting 使整个路由快照（通道、组规则、支付方式、轮询组、公众号）失效。
func (s *Service) InvalidateRouting(ctx context.Context) { s.invalidateRouting(ctx, invRouting) }

func (s *Service) invalidateRouting(ctx context.Context, payload string) {
	_ = s.routes().Reload(ctx) // 失败已记日志；快照标记为失效，后续读取在后台重试
	s.broadcast(ctx, payload)
}

// ---------------------------------------------------------------- 商户

// MerchantCred 返回商户及其验签凭据（走缓存）。商户不存在返回 404 业务错误。
func (s *Service) MerchantCred(ctx context.Context, merchantID int64) (*MerchantCred, error) {
	if merchantID <= 0 {
		return nil, errMerchantNotFound
	}
	s.ensureSubscribed()
	s.mu.RLock()
	e, gen := s.merchants[merchantID], s.merchantGen
	s.mu.RUnlock()
	if e != nil {
		ttl := CacheTTL
		if e.missing {
			ttl = negativeTTL
		}
		if time.Since(e.at) < ttl {
			if e.missing {
				return nil, errMerchantNotFound
			}
			return e.cred, nil
		}
	}

	m, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
	if s.testHookMerchantLoaded != nil {
		s.testHookMerchantLoaded()
	}
	if errors.Is(err, store.ErrNotFound) {
		s.putMerchant(merchantID, &merchantEntry{at: time.Now(), missing: true}, gen)
		return nil, errMerchantNotFound
	}
	if err != nil {
		if e != nil && !e.missing {
			// 数据库暂时不可用：沿用过期的缓存，好过直接失败
			s.d.Logger.WarnContext(ctx, "trade: 读取商户失败，沿用缓存", "merchant_id", merchantID, "err", err)
			return e.cred, nil
		}
		return nil, err
	}
	cred := &MerchantCred{Merchant: m}
	if m.APIKey != "" {
		key, err := s.d.Secret.Open(m.APIKey)
		if err != nil {
			return nil, fmt.Errorf("trade: 解密商户 %d 的密钥失败：%w", merchantID, err)
		}
		cred.APIKey = key
	}
	if strings.TrimSpace(m.PublicKey) != "" {
		if pub, err := sign.ParsePublicKey(m.PublicKey); err == nil {
			cred.PublicKey = pub
		}
	}
	s.putMerchant(merchantID, &merchantEntry{at: time.Now(), cred: cred}, gen)
	return cred, nil
}

var errMerchantNotFound = model.NotFound("商户不存在！")

// putMerchant 写入缓存；gen 是加载开始前读到的失效代数，期间发生过商户失效则不写（结果只用于本次请求），
// 避免「加载读到旧行 → 后台改密钥并失效 → 加载把旧行写回」让旧密钥再存活一个 TTL。
func (s *Service) putMerchant(id int64, e *merchantEntry, gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.merchantGen != gen {
		return
	}
	if len(s.merchants) >= maxCachedMerchants {
		s.evictMerchantsLocked()
	}
	s.merchants[id] = e
}

// evictMerchantsLocked 淘汰约 1/8 的条目：先淘汰已过期的，不够再随机淘汰（map 遍历顺序是随机的）。
// 不整表清空，避免缓存满时所有商户同时回源打库。
func (s *Service) evictMerchantsLocked() {
	want := len(s.merchants) / 8
	if want < 1 {
		want = 1
	}
	n := 0
	for id, e := range s.merchants {
		if time.Since(e.at) >= CacheTTL {
			delete(s.merchants, id)
			n++
		}
	}
	for id := range s.merchants {
		if n >= want {
			break
		}
		delete(s.merchants, id)
		n++
	}
}

func (s *Service) merchant(ctx context.Context, merchantID int64) (*model.Merchant, error) {
	c, err := s.MerchantCred(ctx, merchantID)
	if err != nil {
		return nil, err
	}
	return c.Merchant, nil
}

// ---------------------------------------------------------------- 路由快照

func (s *Service) snapshot(ctx context.Context) (*routing, error) {
	s.ensureSubscribed()
	rt, ok := s.routes().Get(ctx)
	if !ok || rt == nil {
		return nil, errors.New("trade: 载入路由数据失败")
	}
	return rt, nil
}

func (s *Service) loadRouting(ctx context.Context) (*routing, error) {
	q := s.d.Pool
	chs, err := store.ChannelsAll(ctx, q)
	if err != nil {
		return nil, err
	}
	rules, err := store.GroupRulesAll(ctx, q)
	if err != nil {
		return nil, err
	}
	types, err := store.PayTypeList(ctx, q, false)
	if err != nil {
		return nil, err
	}
	rolls, err := store.RollsAll(ctx, q)
	if err != nil {
		return nil, err
	}
	wxs, err := store.WxAccountList(ctx, q, nil)
	if err != nil {
		return nil, err
	}

	rt := &routing{
		channels: make(map[int64]*model.Channel, len(chs)),
		byType:   map[int][]*model.Channel{},
		rules:    make(map[ruleKey]*model.GroupPayRule, len(rules)),
		payTypes: types,
		typeByID: make(map[int]*model.PayType, len(types)),
		rolls:    make(map[int64]*model.ChannelRoll, len(rolls)),
		wx:       make(map[int64]*model.WxAccount, len(wxs)),
	}
	sort.Slice(chs, func(i, j int) bool { return chs[i].ID < chs[j].ID })
	for i := range chs {
		c := &chs[i]
		rt.channels[c.ID] = c
		if c.Status == model.StatusOn {
			rt.byType[c.PayTypeID] = append(rt.byType[c.PayTypeID], c)
		}
	}
	for i := range rules {
		r := &rules[i]
		rt.rules[ruleKey{r.GroupID, r.PayTypeID}] = r
	}
	sort.SliceStable(rt.payTypes, func(i, j int) bool {
		if rt.payTypes[i].Sort != rt.payTypes[j].Sort {
			return rt.payTypes[i].Sort < rt.payTypes[j].Sort
		}
		return rt.payTypes[i].ID < rt.payTypes[j].ID
	})
	for i := range rt.payTypes {
		rt.typeByID[rt.payTypes[i].ID] = &rt.payTypes[i]
	}
	for i := range rolls {
		rt.rolls[rolls[i].ID] = &rolls[i]
	}
	for i := range wxs {
		rt.wx[wxs[i].ID] = &wxs[i]
	}
	if err := s.loadSubChannels(ctx, rt); err != nil {
		return nil, err
	}
	return rt, nil
}

// payTypeName 返回支付方式的调用值；未知返回空串。
func (rt *routing) payTypeName(id int) string {
	if p := rt.typeByID[id]; p != nil {
		return p.Name
	}
	return ""
}

// PayTypeName 返回支付方式 ID 对应的调用值（alipay / wxpay …）；未知或未选择返回空串。
func (s *Service) PayTypeName(ctx context.Context, payTypeID int) string {
	if payTypeID == 0 {
		return ""
	}
	rt, err := s.snapshot(ctx)
	if err != nil {
		return ""
	}
	return rt.payTypeName(payTypeID)
}

// channelRow 取通道行：先查快照，快照里没有（刚新增或已删除）再查库。
func (s *Service) channelRow(ctx context.Context, id int64) (*model.Channel, *routing, error) {
	rt, err := s.snapshot(ctx)
	if err != nil {
		return nil, nil, err
	}
	if c := rt.channels[id]; c != nil {
		return c, rt, nil
	}
	c, err := store.ChannelGet(ctx, s.d.Pool, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, rt, model.ErrNoChannel.WithMsg("订单使用的支付通道已不存在")
	}
	if err != nil {
		return nil, rt, err
	}
	return c, rt, nil
}

// buildChannel 解密通道参数并构造插件可用的通道实例（结果缓存在快照内）。
func (s *Service) buildChannel(rt *routing, c *model.Channel) (*channel.Channel, error) {
	if v, ok := rt.built.Load(c.ID); ok {
		if bc := v.(*builtChannel); bc.src == c {
			return bc.ch, nil
		}
	}
	raw := map[string]any{}
	if err := s.d.Secret.OpenJSON(c.Config, &raw); err != nil {
		return nil, fmt.Errorf("trade: 解密通道 %d 的参数失败：%w", c.ID, err)
	}
	cfg := make(map[string]string, len(raw))
	for k, v := range raw {
		switch t := v.(type) {
		case nil:
		case string:
			cfg[k] = t
		case bool:
			if t {
				cfg[k] = "1"
			} else {
				cfg[k] = "0"
			}
		case float64:
			cfg[k] = strconv.FormatFloat(t, 'f', -1, 64)
		default:
			b, _ := json.Marshal(t)
			cfg[k] = string(b)
		}
	}
	ch := &channel.Channel{
		ID:       c.ID,
		Plugin:   c.Plugin,
		PayType:  rt.payTypeName(c.PayTypeID),
		AppTypes: append([]string(nil), c.AppTypes...),
		Config:   cfg,
	}
	var err error
	if ch.WxMP, err = s.wxAccount(rt, c.WxMPID); err != nil {
		return nil, err
	}
	if ch.WxMini, err = s.wxAccount(rt, c.WxMiniID); err != nil {
		return nil, err
	}
	rt.built.Store(c.ID, &builtChannel{src: c, ch: ch})
	return ch, nil
}

type builtChannel struct {
	src *model.Channel
	ch  *channel.Channel
}

func (s *Service) wxAccount(rt *routing, id *int64) (*channel.WxAccount, error) {
	if id == nil || *id == 0 {
		return nil, nil
	}
	a := rt.wx[*id]
	if a == nil || a.Status != model.StatusOn {
		return nil, nil
	}
	sec, err := s.d.Secret.Open(a.AppSecret)
	if err != nil {
		return nil, fmt.Errorf("trade: 解密公众号 %d 的密钥失败：%w", a.ID, err)
	}
	return &channel.WxAccount{AppID: a.AppID, AppSecret: sec}, nil
}

// channelFor 返回订单所用通道的行、插件实例与解密后的通道。订单下单时选中了子通道的，
// 返回的通道参数已叠加该子通道的覆盖项（见 sub.go）——发起支付、查单、关单、退款、通知验签都经过这里，
// 因此同一笔订单自始至终使用同一份参数。
func (s *Service) channelFor(ctx context.Context, o *model.Order) (*model.Channel, channel.Plugin, *channel.Channel, error) {
	direct := o.ChannelMode == model.ChannelModeDirect
	return s.channelWithSub(ctx, o.ChannelID, o.SubChannelID, &direct)
}

// channelWithSub 按（通道，子通道）返回通道的行、插件实例与解密后的通道；subChannelID 为 0 表示不使用子通道。
// direct 是订单下单时的通道模式是否为商户直清（决定子通道能否覆盖凭证类参数，见 sub.go）；
// 为 nil 表示没有订单，按通道当前的模式判断。
func (s *Service) channelWithSub(ctx context.Context, channelID, subChannelID int64, direct *bool) (*model.Channel, channel.Plugin, *channel.Channel, error) {
	if channelID == 0 {
		return nil, nil, nil, model.ErrNoChannel.WithMsg("订单尚未选择支付通道")
	}
	row, rt, err := s.channelRow(ctx, channelID)
	if err != nil {
		return nil, nil, nil, err
	}
	p, ok := channel.Get(row.Plugin)
	if !ok {
		return nil, nil, nil, model.ErrNoChannel.WithMsg("支付通道插件未启用")
	}
	ch, err := s.buildChannel(rt, row)
	if err != nil {
		return nil, nil, nil, err
	}
	if subChannelID != 0 {
		isDirect := row.Mode == model.ChannelModeDirect
		if direct != nil {
			isDirect = *direct
		}
		if ch, err = s.overlaySub(ctx, rt, row, p, ch, subChannelID, isDirect); err != nil {
			return nil, nil, nil, err
		}
	}
	return row, p, ch, nil
}
