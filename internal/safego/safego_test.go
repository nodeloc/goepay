package safego

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

func TestDo(t *testing.T) {
	want := errors.New("x")
	if err := Do(func() error { return want }); err != want || IsPanic(err) {
		t.Fatalf("普通错误应原样返回：%v", err)
	}
	err := Do(func() error { panic("炸了") })
	if !IsPanic(err) || !strings.Contains(err.Error(), "炸了") || !strings.Contains(err.Error(), "safego_test.go") {
		t.Fatalf("panic 应转成带调用栈的错误：%v", err)
	}
}

func TestGoRecoversAndRunsDefers(t *testing.T) {
	var buf syncBuf
	var wg sync.WaitGroup
	wg.Add(1)
	logged := make(chan struct{})
	buf.on = func() { close(logged) }
	Go(slog.New(slog.NewTextHandler(&buf, nil)), "测试", func() {
		defer wg.Done()
		panic("炸了")
	})
	wg.Wait()
	<-logged
	if s := buf.String(); !strings.Contains(s, "炸了") || !strings.Contains(s, "测试") {
		t.Fatalf("应记录 panic：%s", s)
	}
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
	on func()
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.on()
	return s.b.Write(p)
}

func (s *syncBuf) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }
