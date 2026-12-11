// Package stats 提供仪表盘与报表查询（读 stats_daily 聚合表，不扫 orders），以及聚合表的回填与校准（Rollup）。
//
// 口径：
//   - 成交额 = 买家实付（orders.pay_amount）；成功率 = 支付成功笔数 ÷ 创建订单数；
//   - 业务日一律 Asia/Shanghai；
//   - stats_daily.order_count 由 Rollup 周期性回填，因此「今天」的下单数用一条带时间范围的实时查询补上；
//   - 仪表盘类结果在 Redis 缓存 30 秒（Redis 不可用时直接查库）。
//
// 文件组织：stats.go 服务、指标与缓存；dashboard.go 仪表盘；report.go 报表；rollup.go 回填与校准。
package stats

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/sysconf"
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
}

// Service 是统计服务。
type Service struct {
	d Deps

	afterSnapshot func() // 测试用：校准算完快照差额、合并之前调用
}

// New 创建统计服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

// CacheTTL 是仪表盘类查询结果的缓存时间。
const CacheTTL = 30 * time.Second

// Metrics 是一组交易指标。
type Metrics struct {
	OrderCount     int64        `json:"order_count"`     // 创建订单数
	PaidCount      int64        `json:"paid_count"`      // 支付成功笔数
	PaidAmount     money.Amount `json:"paid_amount"`     // 成交额（买家实付）
	MerchantAmount money.Amount `json:"merchant_amount"` // 商户应得
	Profit         money.Amount `json:"profit"`          // 平台利润（已扣通道成本）
	RefundCount    int64        `json:"refund_count"`    //
	RefundAmount   money.Amount `json:"refund_amount"`   //
	SuccessRate    string       `json:"success_rate"`    // 支付成功率，百分比字符串，如 "91.30"
	AvgAmount      money.Amount `json:"avg_amount"`      // 客单价 = 成交额 ÷ 成功笔数
}

func metricsOf(s store.StatsSums) Metrics {
	m := Metrics{
		OrderCount: s.OrderCount, PaidCount: s.PaidCount, PaidAmount: s.PaidAmount, MerchantAmount: s.MerchantAmount,
		Profit: s.Profit, RefundCount: s.RefundCount, RefundAmount: s.RefundAmount,
	}
	m.finish()
	return m
}

// finish 计算派生指标。下单数回填有延迟时可能小于成功笔数，此时以成功笔数为分母下限。
func (m *Metrics) finish() {
	if m.OrderCount < m.PaidCount {
		m.OrderCount = m.PaidCount
	}
	m.SuccessRate = ratePercent(m.PaidCount, m.OrderCount)
	m.AvgAmount = 0
	if m.PaidCount > 0 {
		m.AvgAmount = money.Amount((int64(m.PaidAmount) + m.PaidCount/2) / m.PaidCount)
	}
}

// ratePercent 返回 a ÷ b 的百分比字符串（两位小数，定点运算）；b 为 0 时返回 "0.00"。
func ratePercent(a, b int64) string {
	if b <= 0 || a <= 0 {
		return "0.00"
	}
	if a > b {
		a = b
	}
	return money.BP((a*10000 + b/2) / b).String()
}

// ChangePercent 返回 cur 相对 prev 的变化百分比字符串（带符号，两位小数，如 "+8.20"、"-2.10"）；prev 为 0 时返回空串。
func ChangePercent(cur, prev int64) string {
	if prev <= 0 {
		return ""
	}
	diff := cur - prev
	sign := "+"
	if diff < 0 {
		sign, diff = "-", -diff
	}
	bp := (diff*10000 + prev/2) / prev
	return sign + strconv.FormatInt(bp/100, 10) + "." + pad2(bp%100)
}

func pad2(n int64) string {
	if n < 10 {
		return "0" + strconv.FormatInt(n, 10)
	}
	return strconv.FormatInt(n, 10)
}

// cached 读取 Redis 中的缓存结果；未命中则计算并写入。Redis 读写失败不影响结果。
func cached[T any](ctx context.Context, s *Service, key string, fn func() (*T, error)) (*T, error) {
	if s.d.Cache != nil {
		var v T
		if ok, err := s.d.Cache.GetJSON(ctx, "stats:"+key, &v); err == nil && ok {
			return &v, nil
		}
	}
	v, err := fn()
	if err != nil {
		return nil, err
	}
	if s.d.Cache != nil {
		if err := s.d.Cache.SetJSON(ctx, "stats:"+key, v, CacheTTL); err != nil {
			s.d.Logger.DebugContext(ctx, "stats: 写入缓存失败", "key", key, "err", err)
		}
	}
	return v, nil
}

// today 返回当前业务日。
func (s *Service) today() model.Date { return model.DateOf(s.d.Now()) }

// dayRange 返回某业务日的时间范围 [00:00, 次日 00:00)。
func dayRange(d model.Date) store.TimeRange {
	return store.TimeRange{From: d.Time(), To: d.AddDays(1).Time()}
}

// ---------------------------------------------------------------- 名称解析

// names 把统计维度的 ID 解析成展示名称。
type names struct {
	payTypes  map[int64]model.PayType
	channels  map[int64]model.Channel
	merchants map[int64]model.Merchant
}

func (s *Service) loadNames(ctx context.Context, merchantIDs []int64) (*names, error) {
	n := &names{payTypes: map[int64]model.PayType{}, channels: map[int64]model.Channel{}, merchants: map[int64]model.Merchant{}}
	pts, err := store.PayTypeList(ctx, s.d.Pool, false)
	if err != nil {
		return nil, err
	}
	for _, p := range pts {
		n.payTypes[int64(p.ID)] = p
	}
	chs, err := store.ChannelsAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	for _, c := range chs {
		n.channels[c.ID] = c
	}
	if len(merchantIDs) > 0 {
		ms, err := store.MerchantsByIDs(ctx, s.d.Pool, merchantIDs)
		if err != nil {
			return nil, err
		}
		for _, m := range ms {
			n.merchants[m.ID] = m
		}
	}
	return n, nil
}

func (n *names) payType(id int64) (name, show string) {
	if id == 0 {
		return "", "未选择"
	}
	if p, ok := n.payTypes[id]; ok {
		return p.Name, p.ShowName
	}
	return "", "支付方式 #" + strconv.FormatInt(id, 10)
}

func (n *names) channel(id int64) string {
	if id == 0 {
		return "未选择通道"
	}
	if c, ok := n.channels[id]; ok {
		return c.Name
	}
	return "通道 #" + strconv.FormatInt(id, 10) + "（已删除）"
}

// MerchantLabel 返回商户的展示名：优先网站地址，其次邮箱、手机号，最后是商户号。
func MerchantLabel(m *model.Merchant) string {
	switch {
	case m == nil:
		return ""
	case m.SiteURL != "":
		return m.SiteURL
	case m.Email != nil && *m.Email != "":
		return *m.Email
	case m.Phone != nil && *m.Phone != "":
		return *m.Phone
	}
	return "商户 " + strconv.FormatInt(m.ID, 10)
}

func (n *names) merchant(id int64) string {
	if m, ok := n.merchants[id]; ok {
		return MerchantLabel(&m)
	}
	return "商户 " + strconv.FormatInt(id, 10)
}
