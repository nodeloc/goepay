// Package profitshare 实现订单分账：分账接收方的维护、下单时打标与规则快照、入账时生成分账单、
// 延迟发起分账并由查询任务收敛、退款前回退已分出的资金、剩余资金解冻。
//
// 资金规则（详见 docs/CONSOLE_API_ADMIN.md「分账」一节）：
//
//   - 分账金额 = 订单买家实付 × 接收方比例（向下取整到分）。资金由上游冻结在收款主体的账户里，
//     分账时从冻结资金中划给接收方，剩余部分随分账请求一并解冻（Finish）；
//   - 商户直清通道：钱在商户自己的上游账户里，分账不经过平台账本，余额不动；
//   - 平台代收通道：钱在平台的上游账户里。接收方的「承担方」为平台时由平台利润承担，余额不动；
//     为商户时，在订单入账的同一事务内把分账金额从商户余额里「预扣」（流水 profit_share），
//     分账成功即为最终扣款；分账取消、某接收方最终失败、退款调低、分账回退成功时按实际金额退回（流水 profit_share_return）。
//     这样商户不可能在分账之前把这部分钱提现走，账本始终与上游资金一致；
//   - 退款：trade 先校验订单状态、可退金额与余额，通过后才联动分账——已分账的在退款前（RefundBefore 钩子）
//     按比例向接收方回退，回退处理中时拒绝退款（稍后重试），回退失败时按系统设置拒绝退款或放行并记风控事件；
//     待分账 / 失败待处理的在退款事务内（RefundPrepareTx 钩子）按剩余金额等比调低，与退款同成同败。
//
// 上游三态约定：明确结果按结果处理；请求未发出（*channel.Error）视为失败；其它错误视为结果未知，
// 分账单保持处理中，由查询任务以同一个分账请求号收敛，绝不重复发起、也不判失败。
//
// 文件组织：receivers.go 接收方；hooks.go 下单打标 / 入账 / 退款联动；share.go 发起与收敛分账、取消、解冻；
// returns.go 分账回退；jobs.go 后台任务；view.go 对外展示。
package profitshare

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/localcache"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/risk"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// Deps 是服务依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time

	Ledger *ledger.Service
	Risk   *risk.Service // 可为 nil（测试）
	Trade  *trade.Service

	// OutflowGate（可选）检查商户资金能否转出本商户（系统门禁：未实名 / 保证金未缴足、结算开关等），
	// 装配时取 growth.Service.CheckOutflow。为 nil 时只检查商户状态与结算开关。
	OutflowGate func(ctx context.Context, q db.Querier, merchantID int64) error
}

// Service 是分账服务，可并发使用。
type Service struct {
	d Deps

	rcache  *localcache.Snapshot[*receiverCache]
	subOnce sync.Once
}

// New 创建分账服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	s := &Service{d: d}
	s.rcache = localcache.New(localcache.Options{Name: "ps_receivers", TTL: cacheTTL, Logger: d.Logger, Now: d.Now}, s.loadReceivers)
	return s
}

func (s *Service) now() time.Time { return s.d.Now() }

// SetOutflowGate 设置 Deps.OutflowGate（装配时调用，须在开始接收请求之前）。
func (s *Service) SetOutflowGate(fn func(ctx context.Context, q db.Querier, merchantID int64) error) {
	s.d.OutflowGate = fn
}

// outflowBlocked 判断商户自建接收方的分账能否进行（等同于商户把钱转出），返回不能进行的原因（空串表示可以）：
// 商户状态正常、结算开关打开、余额不为负，且通过系统门禁（OutflowGate）。
func (s *Service) outflowBlocked(ctx context.Context, q db.Querier, m *model.Merchant) string {
	switch {
	case m.Status != model.MerchantNormal:
		return "商户状态异常"
	case m.SettleStatus != model.StatusOn:
		return "商户的结算功能已关闭"
	case m.Balance < 0:
		return "商户余额为负"
	}
	if s.d.OutflowGate != nil {
		if err := s.d.OutflowGate(ctx, q, m.ID); err != nil {
			return model.ErrMsg(err, "未通过结算门禁")
		}
	}
	return ""
}

// ---------------------------------------------------------------- 接收方的进程内缓存
//
// 下单热路径（RoutedHook）只读这里：全部已启用的接收方一次性载入，TTL 30 秒（过期后后台刷新，见 localcache）；
// 接收方增删改之后本进程立即重新加载，并经 cache.ChanInvalidate 广播 invReceivers，其它进程在后台刷新。

const (
	cacheTTL     = 30 * time.Second
	invReceivers = "ps_receivers"
)

type receiverCache struct {
	byChannel map[int64][]model.PSReceiver // 按 id 升序
}

// Start 订阅缓存失效广播并返回停止函数。不显式调用也可以：第一次读取缓存时会自动订阅。
func (s *Service) Start(ctx context.Context) (stop func()) {
	if s.d.Cache == nil {
		return func() {}
	}
	return s.d.Cache.Subscribe(ctx, cache.ChanInvalidate, func(payload string) {
		if payload == invReceivers {
			s.dropReceivers()
		}
	})
}

func (s *Service) dropReceivers() { s.rcache.Invalidate() }

// InvalidateReceivers 使接收方缓存失效（直接改库之后调用；经本服务增删改时会自动调用）。
func (s *Service) InvalidateReceivers(ctx context.Context) { s.invalidateReceivers(ctx) }

// invalidateReceivers 立即重新加载本进程的接收方缓存并广播给其它进程。
func (s *Service) invalidateReceivers(ctx context.Context) {
	_ = s.rcache.Reload(ctx)
	if s.d.Cache == nil {
		return
	}
	if err := s.d.Cache.Publish(ctx, cache.ChanInvalidate, invReceivers); err != nil {
		s.d.Logger.WarnContext(ctx, "profitshare: 广播缓存失效失败", "err", err)
	}
}

// receivers 返回某通道下全部已启用的接收方（来自缓存，只读）。
func (s *Service) receivers(ctx context.Context, channelID int64) ([]model.PSReceiver, error) {
	s.subOnce.Do(func() {
		if s.d.Cache != nil {
			s.Start(context.Background())
		}
	})
	rc, ok := s.rcache.Get(ctx)
	if !ok {
		return nil, errors.New("profitshare: 接收方缓存不可用")
	}
	return rc.byChannel[channelID], nil
}

func (s *Service) loadReceivers(ctx context.Context) (*receiverCache, error) {
	all, err := store.PSReceiversActive(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	rc := &receiverCache{byChannel: map[int64][]model.PSReceiver{}}
	for _, r := range all {
		rc.byChannel[r.ChannelID] = append(rc.byChannel[r.ChannelID], r)
	}
	return rc, nil
}

// ---------------------------------------------------------------- 配置

// upstreamMaxRate 是上游对单笔订单分账比例合计的限制（万分比）；未列出的插件不额外限制。
var upstreamMaxRate = map[string]money.BP{
	"wxpay":  3000,
	"wxpayn": 3000,
}

// MaxRate 返回某插件下单笔订单各接收方比例合计的上限：系统设置与上游限制中较小的一个。
func (s *Service) MaxRate(ctx context.Context, plugin string) money.BP {
	limit := money.BP(3000)
	if s.d.Conf != nil {
		limit = s.d.Conf.GetBP(ctx, sysconf.KeyPSMaxRate)
	}
	if limit <= 0 || limit > money.FullBP {
		limit = money.FullBP
	}
	if up, ok := upstreamMaxRate[plugin]; ok && up < limit {
		limit = up
	}
	return limit
}

// MerchantReceiversOpen 返回系统是否允许商户自行配置分账接收方。
func (s *Service) MerchantReceiversOpen(ctx context.Context) bool {
	return s.d.Conf != nil && s.d.Conf.GetBool(ctx, sysconf.KeyPSMerchantReceiver)
}

func (s *Service) delay(ctx context.Context) time.Duration {
	if s.d.Conf == nil {
		return time.Minute
	}
	return time.Duration(s.d.Conf.GetInt(ctx, sysconf.KeyPSDelayMinutes)) * time.Minute
}

func (s *Service) alarmAfter(ctx context.Context) time.Duration {
	h := int64(24)
	if s.d.Conf != nil {
		if v := s.d.Conf.GetInt(ctx, sysconf.KeyPSAlarmHours); v > 0 {
			h = v
		}
	}
	return time.Duration(h) * time.Hour
}

func (s *Service) refundOnReturnFail(ctx context.Context) bool {
	return s.d.Conf != nil && s.d.Conf.GetBool(ctx, sysconf.KeyPSRefundOnReturnFail)
}

func (s *Service) desc(ctx context.Context) string {
	if s.d.Conf == nil {
		return ""
	}
	return s.d.Conf.GetString(ctx, sysconf.KeyPSDesc)
}

// riskRecord 记一条风控事件（Risk 为 nil 时只写日志）。
func (s *Service) riskRecord(ctx context.Context, merchantID int64, kind, content string) {
	s.d.Logger.WarnContext(ctx, "profitshare: "+content, "merchant_id", merchantID, "kind", kind)
	if s.d.Risk != nil {
		s.d.Risk.Record(context.WithoutCancel(ctx), merchantID, kind, content, "")
	}
}
