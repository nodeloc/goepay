package trade_test

import (
	"context"
	"net/url"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
)

// 方法签名是与 gateway / paypage / admin / merchant / worker 之间的契约；改动签名会在这里编译失败。
var _ interface {
	CreateOrder(context.Context, trade.CreateOrderInput) (*model.Order, error)
	Pay(context.Context, trade.PayInput) (*model.Order, *channel.PayResult, error)
	MarkPaid(context.Context, string, channel.PaidInfo) (*model.Order, error)
	Refund(context.Context, trade.RefundInput) (*model.Refund, error)
	Close(context.Context, int64, string) error
	Freeze(context.Context, string) error
	Unfreeze(context.Context, string) error
	SyncUpstream(context.Context, string) (*model.Order, error)
	Renotify(context.Context, string) error
	NotifyParams(context.Context, *model.Order) (url.Values, error)
} = (*trade.Service)(nil)

func TestNewAppliesDefaults(t *testing.T) {
	if s := trade.New(trade.Deps{}); s == nil {
		t.Fatal("New 不应返回 nil")
	}
}
