package trade_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/redis/go-redis/v9"

	"github.com/nodeloc/goepay/internal/model"
)

// cmdCounter 统计访问通道日计数 key（gp:ch:*）的 Redis 命令。
type cmdCounter struct {
	mu   sync.Mutex
	cmds []string
}

func (c *cmdCounter) DialHook(next redis.DialHook) redis.DialHook { return next }
func (c *cmdCounter) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		for _, a := range cmd.Args() {
			if s, ok := a.(string); ok && strings.HasPrefix(s, "gp:ch:") {
				c.mu.Lock()
				c.cmds = append(c.cmds, cmd.Name())
				c.mu.Unlock()
				break
			}
		}
		return next(ctx, cmd)
	}
}
func (c *cmdCounter) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

// 修复前：每个候选通道的日限额、日笔数各一次 GET，顺序执行（3 条通道 = 6 次往返）；修复后一次 MGET。
func TestRouteReadsDayCountersInOneRoundTrip(t *testing.T) {
	limited := func(c *model.Channel) { c.DayLimit = 1_000_000; c.DayMaxOrders = 1000 }
	e := newEnv(t, limited)
	e.channel(limited)
	e.channel(limited)
	e.useGroup(newGroupWithRule(e, model.GroupPayRule{Mode: model.RuleAuto}))
	e.paid(100) // 让计数 key 存在

	cc := &cmdCounter{}
	e.a.Cache.Client().AddHook(cc)
	e.order(100)
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if len(cc.cmds) != 1 || cc.cmds[0] != "mget" {
		t.Fatalf("选路应只用一次 MGET 读取全部候选通道的日计数，实际 %v", cc.cmds)
	}
}
