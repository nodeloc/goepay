// Command goepay 是 GoePay 的单一二进制入口。
//
//	goepay server [--with-worker] [--addr host:port]   启动 HTTP 服务
//	goepay worker                                      启动后台任务进程
//	goepay migrate [--status]                          执行（或查看）数据库迁移
//	goepay admin create|passwd|list                    管理后台账号
//	goepay keygen [--platform [--force]]               生成主密钥 / 平台 RSA 密钥对
//	goepay import-epay --mysql DSN [--prefix pay_]     从易支付数据库导入
//
// 配置全部来自环境变量（GOEPAY_*，见 .env.example）；工作目录下的 .env 会被自动读取。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/nodeloc/goepay/internal/model"
)

// version 由构建时 -ldflags "-X main.version=..." 注入。
var version = "dev"

// stdio 是命令的输入输出，便于测试替换。
type stdio struct {
	in  io.Reader
	out io.Writer
	err io.Writer
}

// errUsage 表示命令行用法错误（退出码 2）；用法说明已经打印过。
var errUsage = errors.New("用法错误")

const usageText = `GoePay —— 兼容易支付协议的聚合支付系统

用法：
  goepay <命令> [参数]

命令：
  server        启动 HTTP 服务（--with-worker 同进程运行后台任务，--addr 覆盖监听地址）
  worker        启动后台任务进程（回调投递、订单超时、自动结算等）
  migrate       执行数据库迁移（--status 只查看）
  admin         管理后台账号：create / passwd / list
  keygen        生成主密钥（GOEPAY_MASTER_KEY）；--platform 生成平台 RSA 密钥对
  import-epay   从易支付（MySQL）导入数据
  version       显示版本

配置来自环境变量 GOEPAY_*（参见 .env.example），工作目录下的 .env 会被自动读取。
首次部署：goepay keygen → 写入 .env → goepay migrate → goepay admin create → goepay server
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// 第一次信号触发优雅退出；随后恢复默认行为，再按一次 Ctrl-C 可以立即终止
	go func() {
		<-ctx.Done()
		stop()
	}()
	os.Exit(run(ctx, os.Args[1:], stdio{in: os.Stdin, out: os.Stdout, err: os.Stderr}))
}

// run 分发子命令并返回进程退出码。
func run(ctx context.Context, args []string, std stdio) int {
	if len(args) == 0 {
		fmt.Fprint(std.err, usageText)
		return 2
	}
	var err error
	switch cmd, rest := args[0], args[1:]; cmd {
	case "server":
		err = cmdServer(ctx, std, rest)
	case "worker":
		err = cmdWorker(ctx, std, rest)
	case "migrate":
		err = cmdMigrate(ctx, std, rest)
	case "admin":
		err = cmdAdmin(ctx, std, rest)
	case "keygen":
		err = cmdKeygen(ctx, std, rest)
	case "import-epay":
		err = cmdImport(ctx, std, rest)
	case "version", "--version", "-v":
		fmt.Fprintln(std.out, "goepay", version)
	case "help", "--help", "-h":
		fmt.Fprint(std.out, usageText)
	default:
		fmt.Fprintf(std.err, "未知命令：%s\n\n%s", cmd, usageText)
		return 2
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	}
	fmt.Fprintln(std.err, "goepay:", model.ErrMsg(err, err.Error()))
	return 1
}

// newFlagSet 创建子命令的参数集：出错时打印用法并返回错误（而不是直接退出进程）。
func newFlagSet(std stdio, name, synopsis string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(std.err)
	fs.Usage = func() {
		fmt.Fprintf(std.err, "用法：goepay %s\n", synopsis)
		hasFlags := false
		fs.VisitAll(func(*flag.Flag) { hasFlags = true })
		if hasFlags {
			fmt.Fprintln(std.err, "\n参数：")
			fs.PrintDefaults()
		}
	}
	return fs
}

// parseFlags 解析参数；不接受多余的位置参数。
func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(fs.Output(), "多余的参数：%v\n\n", fs.Args())
		fs.Usage()
		return errUsage
	}
	return nil
}
