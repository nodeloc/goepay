// Package sms 是可插拔的短信发送层：Provider 接口 + 注册表，内置阿里云短信、腾讯云短信、短信宝三个实现。
//
// 约定：
//   - 本包只负责「按服务商协议构造请求、签名、解析结果」，不读配置、不碰数据库；发送频控、发送记录、
//     场景到模板的映射在 service/smssend；
//   - 全部用标准库实现，不引入各家 SDK；
//   - 密钥会参与签名（短信宝还会出现在请求地址里），因此返回的错误一律不带请求地址与密钥；
//   - 服务商明确拒绝返回 *Error（Code / Msg 可展示给管理员）；网络或解析错误返回普通 error。
//
// 新增服务商：实现 Provider 并在 init 里 Register 即可，后台的服务商下拉与参数说明来自 Info。
package sms

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// Param 是一个模板变量。顺序有意义：腾讯云按位置传参，阿里云与短信宝按名称替换。
type Param struct {
	Name  string
	Value string
}

// Message 是一条待发送的模板短信。
type Message struct {
	Phone      string  // 中国大陆手机号，11 位数字，不带国家码
	SignName   string  // 短信签名（不含【】）
	TemplateID string  // 模板标识：阿里云 TemplateCode、腾讯云 TemplateId；短信宝没有模板库，这里是带 {变量} 的正文
	Params     []Param // 模板变量
}

// Result 是服务商受理成功后的回执。
type Result struct {
	RequestID string // 服务商流水号（排查用），可能为空
}

// Error 是服务商明确返回的失败。
type Error struct {
	Code string
	Msg  string
}

func (e *Error) Error() string {
	if e.Code == "" {
		return e.Msg
	}
	return "[" + e.Code + "]" + e.Msg
}

// Config 是服务商参数（来自系统设置）。各实现只读取自己需要的键。
type Config struct {
	KeyID    string // 阿里云 AccessKeyId / 腾讯云 SecretId / 短信宝用户名
	Secret   string // 阿里云 AccessKeySecret / 腾讯云 SecretKey / 短信宝密码或 ApiKey
	AppID    string // 腾讯云 SdkAppId
	Region   string // 地域：阿里云默认 cn-hangzhou，腾讯云默认 ap-guangzhou
	Endpoint string // 接口地址；留空使用官方地址（测试或经反向代理访问时覆盖）

	Now   func() time.Time // 可选：签名用的时钟
	Nonce func() string    // 可选：随机串来源
}

// Info 描述一个服务商，供后台渲染配置说明。
type Info struct {
	Name         string `json:"name"`          // 配置值，如 aliyun
	Title        string `json:"title"`         // 中文名
	KeyIDLabel   string `json:"key_id_label"`  // 「账号」一栏在该服务商处的叫法
	SecretLabel  string `json:"secret_label"`  // 「密钥」一栏的叫法
	NeedAppID    bool   `json:"need_app_id"`   // 是否需要应用 ID
	RegionNote   string `json:"region_note"`   // 地域说明；空表示不需要
	TemplateNote string `json:"template_note"` // 模板 ID 一栏应该填什么
}

// Provider 是一个短信服务商。实现必须可并发使用。
type Provider interface {
	Info() Info
	// Send 发送一条模板短信。client 为 nil 时使用 http.DefaultClient。
	Send(ctx context.Context, client *http.Client, cfg Config, msg Message) (*Result, error)
}

var (
	regMu     sync.RWMutex
	providers = map[string]Provider{}
)

// Register 注册服务商；重名会 panic（属于编程错误）。
func Register(p Provider) {
	name := p.Info().Name
	if name == "" {
		panic("sms: 服务商缺少名称")
	}
	regMu.Lock()
	defer regMu.Unlock()
	if _, dup := providers[name]; dup {
		panic("sms: 重复的服务商 " + name)
	}
	providers[name] = p
}

// Get 按名称取服务商。
func Get(name string) (Provider, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	p, ok := providers[name]
	return p, ok
}

// List 返回全部服务商的说明，按名称排序。
func List() []Info {
	regMu.RLock()
	defer regMu.RUnlock()
	out := make([]Info, 0, len(providers))
	for _, p := range providers {
		out = append(out, p.Info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ---------------------------------------------------------------- 公共助手

const maxBody = 64 << 10

func (c Config) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c Config) endpoint(def string) string {
	if v := strings.TrimSpace(c.Endpoint); v != "" {
		return v
	}
	return def
}

// validate 做各服务商通用的入参检查。
func validate(cfg Config, msg Message) error {
	if cfg.KeyID == "" || cfg.Secret == "" {
		return errors.New("sms: 未配置短信服务商的账号或密钥")
	}
	if !ValidPhone(msg.Phone) {
		return errors.New("sms: 手机号格式不正确")
	}
	if msg.TemplateID == "" {
		return errors.New("sms: 未配置短信模板")
	}
	return nil
}

// ValidPhone 判断是否为中国大陆手机号（11 位，1 开头，第二位 3~9）。
func ValidPhone(p string) bool {
	if len(p) != 11 || p[0] != '1' || p[1] < '3' || p[1] > '9' {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < '0' || p[i] > '9' {
			return false
		}
	}
	return true
}

// do 发出请求并读取响应体。返回的错误不包含请求地址（其中可能带密钥）。
func do(client *http.Client, req *http.Request) (int, []byte, error) {
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			if ue.Timeout() {
				return 0, nil, errors.New("sms: 请求短信服务商超时")
			}
			err = ue.Err
		}
		return 0, nil, fmt.Errorf("sms: 请求短信服务商失败：%w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return resp.StatusCode, nil, errors.New("sms: 读取短信服务商响应失败")
	}
	return resp.StatusCode, body, nil
}

// newRequest 构造请求；地址不合法时返回不含地址的错误。
func newRequest(ctx context.Context, method, rawURL string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, errors.New("sms: 短信接口地址不合法")
	}
	return req, nil
}
