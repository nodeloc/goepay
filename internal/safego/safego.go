// Package safego 让后台 goroutine 里的 panic 只影响它自己处理的那一项，而不是带走整个进程。
//
// Go 的 recover 只对同一个 goroutine 有效：HTTP 中间件、任务调度器外层的 recover 都管不到它们再启动的 goroutine。
// 因此凡是新启动的 goroutine，要么用 Go 启动，要么在里面用 Do 包住可能 panic 的部分。
package safego

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
)

// PanicError 是由 panic 转成的错误。Error() 带调用栈，只应写入服务端日志，不要展示给商户或买家。
type PanicError struct {
	Value any
	Stack []byte
}

func (e *PanicError) Error() string { return fmt.Sprintf("panic: %v\n%s", e.Value, e.Stack) }

// IsPanic 判断 err 是否由 panic 转换而来。
func IsPanic(err error) bool {
	var p *PanicError
	return errors.As(err, &p)
}

// Do 执行 fn，把其中的 panic 转成 *PanicError 返回。
func Do(fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = &PanicError{Value: p, Stack: debug.Stack()}
		}
	}()
	return fn()
}

// Go 在新的 goroutine 里执行 fn；panic 记错误日志（带调用栈），不影响进程。what 说明这个 goroutine 在做什么。
// fn 里的 defer（释放信号量、WaitGroup.Done 等）在 panic 时照常执行。
func Go(l *slog.Logger, what string, fn func()) {
	go func() {
		if err := Do(func() error { fn(); return nil }); err != nil {
			if l == nil {
				l = slog.Default()
			}
			l.Error("后台 goroutine 发生 panic，已恢复", "what", what, "err", err)
		}
	}()
}
