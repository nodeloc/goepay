// Package smssend 是短信发送服务：按系统设置选择服务商（internal/sms）、把场景映射到模板、做日配额控制，
// 并把每次发送记入 sms_logs（手机号只存遮挡值与散列，不存验证码）。
//
// 分工：验证码的生成、有效期、尝试次数、同号码冷却与防枚举在 account 服务；本包只管「能不能发」和「发出去」。
//   - Reserve 在生成验证码之前调用：按手机号、按来源 IP 的日上限各记一次，并检查全站日上限是否已满；
//   - SendCode 真正外呼服务商，成功后才计入全站日上限；
//   - 未配置服务商时：生产环境返回明确的 503；其它环境把验证码写入日志，便于本地开发。
package smssend

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sms"
	"github.com/nodeloc/goepay/internal/store"
)

// 发送场景。前四个与 account 的验证码场景一致；test 为后台测试发送。
const (
	SceneRegister = "register"
	SceneLogin    = "login"
	SceneReset    = "reset"
	SceneBind     = "bind"
	SceneTest     = "test"
)

// Deps 是服务依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time
	Cfg    *config.Config
	HTTP   *http.Client // 访问短信服务商：固定超时的上游客户端
}

// Service 是短信发送服务，可并发使用。
type Service struct {
	d Deps

	mu       sync.RWMutex
	endpoint string // 测试用：覆盖服务商接口地址
}

// New 创建短信发送服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

// SetEndpoint 覆盖服务商接口地址（仅测试使用：指向 httptest 假服务器）。
func (s *Service) SetEndpoint(u string) {
	s.mu.Lock()
	s.endpoint = u
	s.mu.Unlock()
}

var (
	errNotConfigured = model.NewBizError(503, 503, "短信服务尚未配置，暂时无法发送短信，请联系平台管理员")
	errSendFailed    = model.NewBizError(502, 502, "短信发送失败，请稍后再试")
	errDailyLimit    = model.TooMany("今日短信发送量已达上限，请明天再试")
)

type mode int

const (
	modeReal    mode = iota // 已配置服务商
	modeDevLog              // 未配置且非生产环境：验证码写日志
	modeMissing             // 未配置且为生产环境：拒绝
)

// provider 返回当前配置的服务商与参数；未配置返回 nil。
func (s *Service) provider(ctx context.Context) (sms.Provider, sms.Config) {
	c := s.d.Conf
	name := c.GetString(ctx, sysconf.KeySMSProvider)
	if name == "" || name == sysconf.SMSProviderOff {
		return nil, sms.Config{}
	}
	p, ok := sms.Get(name)
	if !ok {
		return nil, sms.Config{}
	}
	cfg := sms.Config{
		KeyID:  c.GetString(ctx, sysconf.KeySMSKeyID),
		Secret: c.GetString(ctx, sysconf.KeySMSKeySecret),
		AppID:  c.GetString(ctx, sysconf.KeySMSAppID),
		Region: c.GetString(ctx, sysconf.KeySMSRegion),
		Now:    s.d.Now,
	}
	if cfg.KeyID == "" || cfg.Secret == "" {
		return nil, sms.Config{}
	}
	s.mu.RLock()
	cfg.Endpoint = s.endpoint
	s.mu.RUnlock()
	return p, cfg
}

func (s *Service) mode(ctx context.Context) mode {
	if p, _ := s.provider(ctx); p != nil {
		return modeReal
	}
	if s.d.Cfg != nil && s.d.Cfg.IsProd() {
		return modeMissing
	}
	return modeDevLog
}

// Ready 判断当前是否能真正发出短信（已选择服务商并填写了账号、密钥与验证码模板）。
func (s *Service) Ready(ctx context.Context) bool {
	if s.mode(ctx) != modeReal {
		return false
	}
	return s.template(ctx, SceneRegister) != ""
}

// Available 判断发送功能是否可用：已配置服务商与验证码模板，或处于非生产环境且未配置（验证码写日志）。
// 不可用时返回可展示的 503。
func (s *Service) Available(ctx context.Context) error {
	switch s.mode(ctx) {
	case modeMissing:
		return errNotConfigured
	case modeReal:
		if s.template(ctx, SceneRegister) == "" {
			return errNotConfigured
		}
	}
	return nil
}

// template 返回某场景使用的模板：场景专用模板优先，其次通用验证码模板。
func (s *Service) template(ctx context.Context, scene string) string {
	key := ""
	switch scene {
	case SceneRegister:
		key = sysconf.KeySMSTplRegister
	case SceneLogin:
		key = sysconf.KeySMSTplLogin
	case SceneReset:
		key = sysconf.KeySMSTplReset
	case SceneBind:
		key = sysconf.KeySMSTplBind
	}
	if key != "" {
		if v := s.d.Conf.GetString(ctx, key); v != "" {
			return v
		}
	}
	return s.d.Conf.GetString(ctx, sysconf.KeySMSTplCode)
}

// ---------------------------------------------------------------- 配额

// PhoneHash 返回手机号的带密钥散列（发送记录检索与频控 key 用，不可逆推）。
func (s *Service) PhoneHash(phone string) string {
	return s.d.Secret.MAC("smsphone", phone)[:32]
}

// MaskPhone 把手机号遮挡成 138****0001 的形式。
func MaskPhone(phone string) string {
	if len(phone) < 7 {
		return "****"
	}
	return phone[:3] + "****" + phone[len(phone)-4:]
}

func (s *Service) day() string { return model.DateOf(s.d.Now()).String() }

func (s *Service) globalKey() string { return "sms:d:all:" + s.day() }

const quotaTTL = 26 * time.Hour

// Reserve 在生成验证码之前登记一次发送意图：同一手机号、同一来源 IP 的日发送次数各加一，超过上限时拒绝（429）；
// 全站日上限已满时同样拒绝。无论之后是否真正外呼都要调用，这样「号码是否已注册」不会从配额消耗上表现出来。
func (s *Service) Reserve(ctx context.Context, phone, ip string) error {
	c := s.d.Conf
	if limit := c.GetInt(ctx, sysconf.KeySMSDailyLimit); limit > 0 {
		n, err := s.d.Cache.Count(ctx, s.globalKey())
		if err != nil {
			return fmt.Errorf("smssend: 短信配额不可用：%w", err)
		}
		if n >= limit {
			s.d.Logger.WarnContext(ctx, "smssend: 全站短信日上限已满，拒绝发送", "limit", limit)
			return errDailyLimit
		}
	}
	if ip != "" {
		// 来源按 IPv4 地址 / IPv6 的 /64 计（按完整 IPv6 地址计数等于不限）
		n, err := s.d.Cache.Incr(ctx, "sms:d:ip:"+httpx.IPKey(ip)+":"+s.day(), 1, quotaTTL)
		if err != nil {
			return fmt.Errorf("smssend: 短信配额不可用：%w", err)
		}
		if n > c.GetInt(ctx, sysconf.KeySMSIPDailyLimit) {
			return model.TooMany("短信发送过于频繁，请明天再试")
		}
	}
	n, err := s.d.Cache.Incr(ctx, "sms:d:p:"+s.PhoneHash(phone)+":"+s.day(), 1, quotaTTL)
	if err != nil {
		return fmt.Errorf("smssend: 短信配额不可用：%w", err)
	}
	if n > c.GetInt(ctx, sysconf.KeySMSPhoneDailyLimit) {
		return model.TooMany("该手机号今日获取验证码次数已达上限，请明天再试")
	}
	return nil
}

// ---------------------------------------------------------------- 发送

// CodeInput 是发送验证码短信的入参。
type CodeInput struct {
	Phone      string // 中国大陆手机号（11 位）
	Scene      string // SceneRegister / SceneLogin / SceneReset / SceneBind
	Code       string // 验证码明文：只用于组装短信，不落库、不写日志（开发环境的日志模式除外）
	IP         string
	MerchantID int64
}

// SendCode 发送验证码短信并记录发送结果。配额请先经 Reserve 检查。
// 服务商拒绝或网络失败返回 502（细节只进发送记录与日志）；生产环境未配置返回 503。
func (s *Service) SendCode(ctx context.Context, in CodeInput) error {
	if !sms.ValidPhone(in.Phone) {
		return model.BadRequest("手机号格式不正确")
	}
	switch s.mode(ctx) {
	case modeMissing:
		return errNotConfigured
	case modeDevLog:
		// 仅非生产环境：没有配置短信服务时把验证码写入日志，方便本地开发联调
		s.d.Logger.InfoContext(ctx, "smssend: 未配置短信服务，验证码仅写入日志（开发环境）", "scene", in.Scene, "phone", in.Phone, "code", in.Code)
		return nil
	}
	_, err := s.send(ctx, in.Phone, in.Scene, in.Scene, in.Code, in.IP, in.MerchantID)
	return err
}

// Test 由后台发起一条测试短信：用 scene 对应的模板向 phone 发送固定的示例验证码。
// 返回发送记录（失败时记录里带服务商返回的原因）。不受手机号 / IP 日配额限制，但计入全站日上限。
func (s *Service) Test(ctx context.Context, phone, scene, ip string) (*model.SMSLog, error) {
	if !sms.ValidPhone(phone) {
		return nil, model.BadRequest("手机号格式不正确（仅支持中国大陆 11 位手机号）")
	}
	switch scene {
	case "":
		scene = SceneRegister
	case SceneRegister, SceneLogin, SceneReset, SceneBind:
	default:
		return nil, model.BadRequest("短信场景无效")
	}
	if p, _ := s.provider(ctx); p == nil {
		return nil, model.Rejected("尚未配置短信服务商（服务商、账号、密钥）")
	}
	l, err := s.send(ctx, phone, scene, SceneTest, "123456", ip, 0)
	if l != nil {
		return l, nil // 服务商拒绝也返回记录，由调用方展示原因
	}
	return nil, err
}

// send 外呼服务商并写发送记录。tplScene 决定模板，logScene 是记录里的场景。
func (s *Service) send(ctx context.Context, phone, tplScene, logScene, code, ip string, merchantID int64) (*model.SMSLog, error) {
	p, cfg := s.provider(ctx)
	if p == nil {
		return nil, errNotConfigured
	}
	tpl := s.template(ctx, tplScene)
	l := &model.SMSLog{
		Provider: p.Info().Name, Scene: logScene, PhoneMask: MaskPhone(phone), PhoneHash: s.PhoneHash(phone),
		TemplateID: tpl, MerchantID: merchantID, IP: ip, Status: model.SMSSent,
	}
	var sendErr error
	if tpl == "" {
		sendErr = &sms.Error{Msg: "未配置验证码短信模板"}
	} else {
		res, err := p.Send(ctx, s.d.HTTP, cfg, sms.Message{
			Phone: phone, SignName: s.d.Conf.GetString(ctx, sysconf.KeySMSSignName), TemplateID: tpl,
			Params: []sms.Param{{Name: "code", Value: code}},
		})
		sendErr = err
		if res != nil {
			l.RequestID = res.RequestID
		}
	}
	if sendErr != nil {
		l.Status = model.SMSFailed
		l.Error = errText(sendErr)
	} else if _, err := s.d.Cache.Incr(ctx, s.globalKey(), 1, quotaTTL); err != nil {
		s.d.Logger.WarnContext(ctx, "smssend: 登记全站短信发送量失败", "err", err)
	}
	// 即使请求已取消也要留下发送记录
	if err := store.SMSLogInsert(context.WithoutCancel(ctx), s.d.Pool, l); err != nil {
		s.d.Logger.ErrorContext(ctx, "smssend: 写入短信发送记录失败", "err", err)
	}
	if sendErr != nil {
		s.d.Logger.WarnContext(ctx, "smssend: 短信发送失败", "provider", l.Provider, "scene", logScene, "phone", l.PhoneMask, "err", l.Error)
		return l, errSendFailed
	}
	return l, nil
}

// errText 返回可以存入发送记录的失败原因：服务商的错误码与说明；其它错误只保留概括性文字。
func errText(err error) string {
	var se *sms.Error
	if errors.As(err, &se) {
		return se.Error()
	}
	msg := err.Error()
	if i := strings.Index(msg, "sms: "); i >= 0 {
		msg = msg[i+len("sms: "):]
	}
	return msg
}

// ---------------------------------------------------------------- 查询

// LogFilter 是发送记录的过滤条件。
type LogFilter struct {
	Phone      string // 完整手机号：精确检索
	Scene      string
	Status     *int16
	MerchantID int64
	Created    store.TimeRange
}

// Logs 分页查询发送记录。
func (s *Service) Logs(ctx context.Context, f LogFilter, p store.Page) ([]model.SMSLog, int64, error) {
	sf := store.SMSLogFilter{Scene: f.Scene, Status: f.Status, MerchantID: f.MerchantID, Created: f.Created}
	if phone := strings.TrimSpace(f.Phone); phone != "" {
		sf.PhoneHash = s.PhoneHash(phone)
	}
	return store.SMSLogList(ctx, s.d.Pool, sf, p)
}

// Status 是后台「短信设置」页展示的当前状态。
type Status struct {
	Provider   string     `json:"provider"`    // off 或服务商名
	Ready      bool       `json:"ready"`       // 是否可以真正发出验证码短信
	TodaySent  int64      `json:"today_sent"`  // 今日全站已发送量
	DailyLimit int64      `json:"daily_limit"` // 全站日上限，0 不限
	Providers  []sms.Info `json:"providers"`   // 可选的服务商及其参数说明
}

// GetStatus 返回当前短信配置状态。
func (s *Service) GetStatus(ctx context.Context) Status {
	n, _ := s.d.Cache.Count(ctx, s.globalKey())
	name := s.d.Conf.GetString(ctx, sysconf.KeySMSProvider)
	if name == "" {
		name = sysconf.SMSProviderOff
	}
	return Status{
		Provider: name, Ready: s.Ready(ctx), TodaySent: n,
		DailyLimit: s.d.Conf.GetInt(ctx, sysconf.KeySMSDailyLimit), Providers: sms.List(),
	}
}

// Cleanup 删除 before 之前的发送记录，返回删除行数。
func (s *Service) Cleanup(ctx context.Context, before time.Time) (int64, error) {
	return store.SMSLogDeleteBefore(ctx, s.d.Pool, before)
}
