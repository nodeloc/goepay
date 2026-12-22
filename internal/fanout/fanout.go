// Package fanout 按键（通道）分组并发处理一批待查询的单据：同一通道内逐笔串行，不同通道互不等待，总并发有上限。
//
// 一个通道卡住或配置错误时只影响它自己：连续出错达到上限后本轮不再处理该通道剩下的单据，留到下一轮。
package fanout

import (
	"context"
	"fmt"
	"sync"
)

// 主动查询任务的默认参数。
const (
	DefaultWorkers   = 8 // 同时处理的通道数
	DefaultMaxErrors = 3 // 同一通道连续出错多少次后本轮放弃
)

// ByKey 对 items 逐个调用 do，返回因通道连续出错或 ctx 结束而没有处理的数量。
// do 会被多个 goroutine 同时调用（同一键除外）；do 里的 panic 转成错误，不影响其它单据。
func ByKey[T any](ctx context.Context, items []T, key func(*T) int64, do func(context.Context, *T) error) (skipped int) {
	return byKey(ctx, items, key, do, DefaultWorkers, DefaultMaxErrors)
}

func byKey[T any](ctx context.Context, items []T, key func(*T) int64, do func(context.Context, *T) error, workers, maxErrors int) int {
	var order []int64
	groups := map[int64][]*T{}
	for i := range items {
		k := key(&items[i])
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], &items[i])
	}
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		skipped int
		sem     = make(chan struct{}, max(workers, 1))
	)
	for _, k := range order {
		list := groups[k]
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			errs := 0
			for i, it := range list {
				if ctx.Err() != nil || errs >= maxErrors {
					mu.Lock()
					skipped += len(list) - i
					mu.Unlock()
					return
				}
				if err := call(ctx, it, do); err != nil {
					errs++
				} else {
					errs = 0
				}
			}
		}()
	}
	wg.Wait()
	return skipped
}

func call[T any](ctx context.Context, it *T, do func(context.Context, *T) error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("fanout: panic: %v", p)
		}
	}()
	return do(ctx, it)
}
