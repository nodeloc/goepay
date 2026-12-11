package main

import (
	"bufio"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"os/signal"
	"strings"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
)

// passwordAlphabet 去掉了容易混淆的字符（0/O、1/l/I）。20 位约 116 比特熵。
const passwordAlphabet = "abcdefghijkmnopqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func generatePassword(n int) (string, error) {
	max := big.NewInt(int64(len(passwordAlphabet)))
	b := make([]byte, n)
	for i := range b {
		k, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", fmt.Errorf("生成随机口令失败：%w", err)
		}
		b[i] = passwordAlphabet[k.Int64()]
	}
	return string(b), nil
}

// obtainPassword 取得新口令：随机生成、从标准输入读一行，或在终端里交互输入两遍。
// 故意不支持命令行参数传入口令。
func obtainPassword(std stdio, fromStdin, generate bool) (pw string, generated bool, err error) {
	switch {
	case fromStdin && generate:
		return "", false, model.BadRequest("--password-stdin 与 --generate 不能同时使用")
	case generate:
		pw, err = generatePassword(20)
		return pw, true, err
	case fromStdin:
		line, err := bufio.NewReader(std.in).ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && line != "") {
			return "", false, model.BadRequest("未能从标准输入读到口令")
		}
		pw = strings.TrimRight(line, "\r\n")
	default:
		f, ok := std.in.(*os.File)
		if !ok || !isTerminal(f) {
			return "", false, model.BadRequest("标准输入不是终端：请使用 --password-stdin（从标准输入读取）或 --generate（随机生成）")
		}
		if pw, err = promptPassword(std, f); err != nil {
			return "", false, err
		}
	}
	if err := auth.ValidatePassword(pw); err != nil {
		return "", false, err
	}
	return pw, false, nil
}

func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// promptPassword 在终端里关闭回显读取口令并要求再输入一遍确认。
// 关闭回显借助系统的 stty（避免为此引入额外依赖）；stty 不可用时给出提示后照常读取。
func promptPassword(std stdio, tty *os.File) (string, error) {
	restore := disableEcho(tty)
	if restore == nil {
		fmt.Fprintln(std.err, "提示：无法关闭终端回显，输入的口令会显示在屏幕上。")
		restore = func() {}
	}
	// 输入途中被 Ctrl-C 打断时也要恢复回显，否则终端会一直不显示输入
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	done := make(chan struct{})
	go func() {
		select {
		case <-sig:
			restore()
			fmt.Fprintln(std.err)
			os.Exit(130)
		case <-done:
		}
	}()
	defer func() {
		close(done)
		signal.Stop(sig)
		restore()
	}()

	rd := bufio.NewReader(tty)
	read := func(prompt string) (string, error) {
		fmt.Fprint(std.err, prompt)
		line, err := rd.ReadString('\n')
		fmt.Fprintln(std.err)
		if err != nil {
			return "", model.BadRequest("读取口令失败")
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	pw, err := read("新口令（至少 8 位）：")
	if err != nil {
		return "", err
	}
	if err := auth.ValidatePassword(pw); err != nil {
		return "", err
	}
	again, err := read("再输入一遍：")
	if err != nil {
		return "", err
	}
	if pw != again {
		return "", model.BadRequest("两次输入的口令不一致")
	}
	return pw, nil
}

// disableEcho 关闭终端回显，返回恢复函数；做不到时返回 nil。
func disableEcho(tty *os.File) (restore func()) {
	stty := func(arg string) error {
		cmd := exec.Command("stty", arg)
		cmd.Stdin = tty
		return cmd.Run()
	}
	if err := stty("-echo"); err != nil {
		return nil
	}
	return func() { _ = stty("echo") }
}
