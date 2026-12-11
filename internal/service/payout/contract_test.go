package payout_test

import (
	"context"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/payout"
)

// 方法签名是与 gateway / admin / merchant / worker 之间的契约；改动签名会在这里编译失败。
var _ interface {
	ApplySettle(context.Context, int64, money.Amount) (*model.Settlement, error)
	CreateTransfer(context.Context, payout.TransferInput) (*model.Transfer, error)
	QueryTransfer(context.Context, int64, string, string) (*model.Transfer, error)
	ChannelBalance(context.Context, int64) (money.Amount, error)
} = (*payout.Service)(nil)

func TestNewAppliesDefaults(t *testing.T) {
	if s := payout.New(payout.Deps{}); s == nil {
		t.Fatal("New 不应返回 nil")
	}
}
