// Package notice 是消息通知服务：把业务事实（支付成功、结算 / 代付 / 退款结果、新投诉、余额预警、登录提醒、
// 审核结果，以及给平台管理员的大额订单、通道连续失败、待审核事项、投诉）投递到商户或平台配置的接收地址。
//
// 可靠性设计（事件 outbox）：
//  1. 采集：支付成功在入账事务内用 SAVEPOINT 做一次轻量插入（失败只回滚这一步，绝不影响入账）；
//     其余事件由后台任务按游标 / 时间窗扫描相关表的最新状态写入 notice_events，不改别人的主流程；
//     每个业务事实有唯一的幂等键，重复采集不会产生重复事件；
//  2. 分发：后台任务锁定待分发事件，按订阅与事件参数（金额门槛、仅新 IP 等）展开成投递任务，
//     按模板渲染正文后写入 notice_deliveries；
//  3. 投递：后台任务领取到期任务（租约，崩溃可重领），有限次重试、指数退避，结果写回投递记录。
//
// 渠道：邮件（复用账户的发信配置）、企业微信群机器人、钉钉群机器人（可加签）、Telegram Bot、通用 Webhook
// （HMAC-SHA256 签名）。出站请求一律走防 SSRF 的安全客户端；接收地址里的 Token / 密钥加密存储，接口只返回遮挡摘要。
package notice

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/localcache"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// MailFunc 发送一封纯文本通知邮件（由 account.Service.SendNoticeMail 实现）。
type MailFunc func(ctx context.Context, to, subject, text string) error

// Deps 是服务依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time
	Cfg    *config.Config
	HTTP   *http.Client // 出站请求：防 SSRF 的安全客户端（GOEPAY_ALLOW_PRIVATE_NOTIFY 控制是否放行内网）
	Mail   MailFunc     // 邮件渠道；nil 时邮件渠道不可用
}

// Endpoints 是各机器人渠道的接口基础地址（测试时指向 httptest 假服务器）。
type Endpoints struct {
	Wecom    string // 默认 https://qyapi.weixin.qq.com
	Dingtalk string // 默认 https://oapi.dingtalk.com
	Telegram string // 默认取系统设置 notice_telegram_api_base，再默认 https://api.telegram.org
}

// Service 是消息通知服务，可并发使用。
type Service struct {
	d Deps

	mu   sync.RWMutex
	ep   Endpoints
	subs *localcache.Snapshot[subMap] // 订阅快照（见 outbox.go）
}

// New 创建消息通知服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.HTTP == nil {
		d.HTTP = &http.Client{Timeout: 10 * time.Second}
	}
	s := &Service{d: d}
	s.subs = s.newSubSnapshot()
	return s
}

// SetEndpoints 覆盖机器人渠道的接口地址（仅测试使用）。
func (s *Service) SetEndpoints(ep Endpoints) {
	s.mu.Lock()
	s.ep = ep
	s.mu.Unlock()
}

// SetMail 注入邮件渠道的发送函数（测试或装配时使用）。
func (s *Service) SetMail(fn MailFunc) {
	s.mu.Lock()
	s.d.Mail = fn
	s.mu.Unlock()
}

func (s *Service) mailFunc() MailFunc {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.d.Mail
}

func (s *Service) endpoints(ctx context.Context) Endpoints {
	s.mu.RLock()
	ep := s.ep
	s.mu.RUnlock()
	if ep.Wecom == "" {
		ep.Wecom = "https://qyapi.weixin.qq.com"
	}
	if ep.Dingtalk == "" {
		ep.Dingtalk = "https://oapi.dingtalk.com"
	}
	if ep.Telegram == "" {
		ep.Telegram = s.d.Conf.GetString(ctx, sysconf.KeyNoticeTelegramBase)
	}
	if ep.Telegram == "" {
		ep.Telegram = "https://api.telegram.org"
	}
	return ep
}

// Open 判断是否开启了消息通知（关闭后不再采集事件与投递）。
func (s *Service) Open(ctx context.Context) bool {
	return s.d.Conf.GetBool(ctx, sysconf.KeyNoticeOpen)
}

func (s *Service) now() time.Time { return s.d.Now() }

// 业务错误。
var (
	errReceiverNotFound = model.NotFound("接收地址不存在")
	errEventUnknown     = model.BadRequest("事件类型无效")
)
