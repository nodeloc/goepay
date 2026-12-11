// Package complaint 实现交易投诉的同步与处理：从支持 channel.Complainer 的通道拉取投诉、落库、回复、完结。
//
// 归属规则：投诉通过订单关联到商户。带 merchantID 的方法（Get / Reply / Complete / List 的过滤条件）
// 只允许操作该商户名下的投诉，传 0 表示管理员视角（不限商户）。商户中心必须传入当前登录商户的 ID。
//
// 文件组织：complaint.go 服务与查询；sync.go 同步；handle.go 回复与完结；chan.go 通道装配。
package complaint

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/model"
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

// Service 是投诉服务。
type Service struct {
	d Deps
}

// New 创建投诉服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

// Actor 是操作人：Type 取 model.AuthorAdmin / model.AuthorMerchant，Name 为展示用的账号（管理员用户名 / 商户号）。
type Actor struct {
	Type int16
	Name string
}

// Detail 是投诉详情：投诉本身 + 回复时间线 + 关联信息。
type Detail struct {
	model.Complaint
	Replies     []model.ComplaintReply `json:"replies"`
	ChannelName string                 `json:"channel_name"`
	Plugin      string                 `json:"plugin"`
	CanHandle   bool                   `json:"can_handle"` // 通道仍存在、已启用且插件支持投诉处理
	Order       *OrderBrief            `json:"order"`      // 关联不到订单时为 null
}

// OrderBrief 是投诉详情里展示的订单摘要。
type OrderBrief struct {
	TradeNo    string     `json:"trade_no"`
	OutTradeNo string     `json:"out_trade_no"`
	Name       string     `json:"name"`
	Amount     string     `json:"amount"`
	PayAmount  string     `json:"pay_amount"`
	Refunded   string     `json:"refunded"`
	Status     int16      `json:"status"`
	CreatedAt  time.Time  `json:"created_at"`
	PaidAt     *time.Time `json:"paid_at"`
}

var errNotFound = model.NotFound("投诉不存在")

// load 读取投诉并校验归属。
func (s *Service) load(ctx context.Context, merchantID, id int64) (*model.Complaint, error) {
	c, err := store.ComplaintGet(ctx, s.d.Pool, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, errNotFound
		}
		return nil, err
	}
	// 不属于该商户时与「不存在」同样处理，避免泄露其它商户的投诉是否存在
	if merchantID != 0 && c.MerchantID != merchantID {
		return nil, errNotFound
	}
	return c, nil
}

// List 分页查询投诉。merchantID 非 0 时强制只看该商户的投诉（覆盖 f.MerchantID）。
func (s *Service) List(ctx context.Context, merchantID int64, f store.ComplaintFilter, p store.Page) ([]model.Complaint, int64, error) {
	if merchantID != 0 {
		f.MerchantID = merchantID
	}
	return store.ComplaintList(ctx, s.d.Pool, f, p)
}

// Get 返回投诉详情（含回复时间线）。merchantID 非 0 时只能查看自己的投诉。
func (s *Service) Get(ctx context.Context, merchantID, id int64) (*Detail, error) {
	c, err := s.load(ctx, merchantID, id)
	if err != nil {
		return nil, err
	}
	d := &Detail{Complaint: *c}
	if d.Replies, err = store.ComplaintRepliesList(ctx, s.d.Pool, id); err != nil {
		return nil, err
	}
	if d.Replies == nil {
		d.Replies = []model.ComplaintReply{}
	}
	if mc, err := store.ChannelGet(ctx, s.d.Pool, c.ChannelID); err == nil {
		d.ChannelName, d.Plugin = mc.Name, mc.Plugin
		if _, ok := complainerOf(mc.Plugin); ok && mc.Status == model.StatusOn {
			d.CanHandle = true
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if c.TradeNo != "" {
		o, err := store.OrderGet(ctx, s.d.Pool, c.TradeNo)
		switch {
		case err == nil:
			d.Order = &OrderBrief{
				TradeNo: o.TradeNo, OutTradeNo: o.OutTradeNo, Name: o.Name, Amount: o.Amount.String(), PayAmount: o.PayAmount.String(),
				Refunded: o.Refunded.String(), Status: o.Status, CreatedAt: o.CreatedAt, PaidAt: o.PaidAt,
			}
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
	}
	return d, nil
}

// PendingCount 返回待处理（status=0）的投诉数量；merchantID 为 0 表示全站。
func (s *Service) PendingCount(ctx context.Context, merchantID int64) (int64, error) {
	return store.ComplaintCountByStatus(ctx, s.d.Pool, merchantID, model.ComplaintPending)
}
