// Package trade 是交易核心：下单、选路、发起支付、支付成功处理、退款、关单、冻结、补单、商户回调参数。
//
// 方法签名是稳定契约（gateway / paypage / admin / merchant / worker 都按此调用）。流程与规则见 docs/architecture.md 第 4 节。
//
// 实现约定：
//   - 可展示的失败一律返回 *model.BizError；上游通道返回的 *channel.Error 转成 BizError（Msg 取其文本）；
//   - 资金动作（MarkPaid / Refund）必须幂等、单事务，余额只经 ledger.Change 变更；
//   - 通道参数（channels.config）用 Deps.Secret.OpenJSON 解密后再构造 channel.Channel。
//
// 文件组织：
//
//	trade.go    依赖、入参类型
//	cache.go    进程内缓存（商户、路由快照）与失效广播
//	route.go    选路、计费、通道日限额计数
//	create.go   CreateOrder
//	pay.go      Pay / PayOrder / SyncUpstream / Close / CloseExpired
//	paid.go     MarkPaid / HandleUpstreamNotify
//	refund.go   Refund / RefundSync
//	ops.go      Freeze / Unfreeze / Renotify
//	notify.go   NotifyParams / MerchantReturnURL
//	query.go    供 gateway 等调用的只读查询
//	links.go    买家页面链接与令牌、PayTypesFor
package trade

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/geoip"
	"github.com/nodeloc/goepay/internal/idgen"
	"github.com/nodeloc/goepay/internal/localcache"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/risk"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// Deps 是服务依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time

	Cfg    *config.Config   // 启动配置（SiteURL 等）
	IDGen  *idgen.Generator // 单号生成
	Ledger *ledger.Service
	Risk   *risk.Service
	HTTP   *http.Client // 上游通道请求（固定超时）；商户回调请用 App.NotifyHTTP（防 SSRF）
	GeoIP  *geoip.DB    // 买家 IP 归属地（下单时写 orders.province）；nil 时省份一律为未知
}

// Service 是交易服务，可并发使用。
type Service struct {
	d Deps

	hooks hooks // 扩展挂接点（见 hooks.go）

	notifyNotFound atomic.Int64 // 订单不存在的上游通知计数（见 HandleUpstreamNotify）
	payLock        keyLock      // 入账前按商户排队（见 keylock.go）

	// 进程内缓存（见 cache.go）
	mu          sync.RWMutex
	merchants   map[int64]*merchantEntry
	merchantGen uint64 // 商户缓存的失效代数（见 putMerchant）
	routing     *localcache.Snapshot[*routing]
	routesOnce  sync.Once
	subOnce     sync.Once

	testHookMerchantLoaded func() // 仅测试：商户行读出之后、写入缓存之前调用

	oq orderQueryState // 主动查单的轮转游标与本地兜底标记（见 jobs.go）

	rollSeq   sync.Map // roll_id → *atomic.Int64：Redis 不可用时的顺序轮询游标
	touchedAt sync.Map // channel_id → time.Time：最近一次写 channels.last_paid_at 的时间（节流）
	subWarned sync.Map // sub_channel_id → time.Time（子通道的 updated_at）：已告警过「平台代收通道下覆盖了凭证」（见 sub.go）
}

// New 创建交易服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	s := &Service{d: d, merchants: map[int64]*merchantEntry{}}
	s.payLock.name = "pay"
	return s
}

// CreateOrderInput 是下单入参（验签与参数格式校验由 gateway 完成，这里做业务校验、选路、计费、落库）。
type CreateOrderInput struct {
	MerchantID  int64
	BizType     int16        // model.BizAPI / BizRecharge / BizQRCode / BizTest
	PayType     string       // 支付方式调用值（alipay / wxpay …）；空串 = 收银台，由买家稍后选择
	OutTradeNo  string       // 商户订单号（同一商户唯一）
	Name        string       // 商品名
	Amount      money.Amount // 订单金额
	NotifyURL   string       // 异步通知地址（充值 / 测试等内部订单可空）
	ReturnURL   string       // 同步跳转地址
	Param       string       // 业务扩展参数，回调时原样返回
	SignVersion int16        // model.SignV1 / SignV2，决定回调签名方式
	ClientIP    string       // 买家 IP

	// ClientIPReported 表示 ClientIP 是商户在请求里填的（clientip 参数），不是本站看到的来源地址：
	// 按 IP 的下单限速此时只在该商户范围内计数，商户填什么都影响不到别的商户的买家。
	ClientIPReported bool

	Device    string         // 买家设备：pc / mobile / wechat / alipay / qq
	Domain    string         // 来源域名（授权域名校验用）
	FeeMode   *int16         // nil = 使用商户配置；否则 model.FeeModeMerchant / FeeModeBuyer
	ChannelID int64          // 0 = 自动选路；>0 = 指定通道（仅内部/后台场景允许）
	Ext       map[string]any // 写入 orders.ext 的扩展信息

	// SubChannelID 可选（追加字段）：商户指定使用自己的某个子通道（商户 API 的 channel_id 参数）；0 = 自动。
	// 子通道必须属于该商户且已启用，其所属通道须与支付方式匹配，否则下单失败。ChannelID > 0 时忽略。
	SubChannelID int64
}

// PayInput 是发起支付入参。
type PayInput struct {
	TradeNo   string
	PayType   string         // 仅「收银台选择支付方式」时传；订单已有支付方式时忽略
	Method    channel.Method // web / jump / jsapi / app / scan / applet
	Device    channel.Device
	AuthCode  string // 付款码（Method=scan）
	SubOpenID string // JSAPI 用户 openid
	SubAppID  string // JSAPI 所用 appid
	IsApplet  bool
}

// RefundInput 是退款入参。
type RefundInput struct {
	MerchantID  int64        // 0 = 不限（后台操作）；否则订单必须属于该商户
	TradeNo     string       // 平台订单号；与 OutTradeNo 二选一
	OutTradeNo  string       // 商户订单号（需同时提供 MerchantID）
	OutRefundNo string       // 商户退款单号（幂等键）；空则由平台生成
	Amount      money.Amount // 0 = 剩余可退金额全额
	Source      int16        // model.RefundSourceXxx
	Operator    string       // 操作人（管理员用户名等）
	Reason      string
}

// now 返回当前时刻（可注入）。
func (s *Service) now() time.Time { return s.d.Now() }

// detach 返回一个不随请求取消、带独立超时的上下文：用于「已经开始就必须收尾」的动作（上游退款、提交后的善后）。
func detach(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), d)
}
