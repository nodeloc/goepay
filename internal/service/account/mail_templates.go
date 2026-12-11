package account

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// 邮件模板。HTML 版用 html/template 渲染（变量自动转义），另附等价的纯文本版以兼容只显示文本的客户端。
// 版式只用内联样式与表格，不引用任何外部资源。

const mailLayout = `<!DOCTYPE html>
<html lang="zh-CN">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>{{.Subject}}</title></head>
<body style="margin:0;padding:0;background:#f3f5f8;font-family:-apple-system,'Segoe UI','PingFang SC','Microsoft YaHei',sans-serif;color:#1f2733;">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="background:#f3f5f8;padding:32px 12px;">
<tr><td align="center">
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" style="max-width:520px;background:#ffffff;border-radius:12px;border:1px solid #e4e8ee;">
<tr><td style="padding:24px 32px 0 32px;font-size:16px;font-weight:600;color:#1f2733;">{{.Site}}</td></tr>
<tr><td style="padding:20px 32px 28px 32px;font-size:14px;line-height:1.8;">{{template "body" .}}</td></tr>
<tr><td style="padding:16px 32px 24px 32px;border-top:1px solid #eef1f5;font-size:12px;line-height:1.7;color:#8a94a3;">
这是一封系统自动发出的邮件，请不要直接回复。{{if .SiteURL}}<br>{{.Site}} · <a href="{{.SiteURL}}" style="color:#8a94a3;">{{.SiteURL}}</a>{{end}}
</td></tr>
</table>
</td></tr>
</table>
</body>
</html>`

const mailCodeBody = `{{define "body"}}
<p style="margin:0 0 12px 0;">你好，</p>
<p style="margin:0 0 16px 0;">你正在进行<strong>{{.Action}}</strong>，本次操作的验证码是：</p>
<p style="margin:0 0 16px 0;font-size:30px;font-weight:700;letter-spacing:8px;color:#1a56db;font-family:Consolas,Menlo,monospace;">{{.Code}}</p>
<p style="margin:0 0 12px 0;">验证码 {{.Minutes}} 分钟内有效，只能使用一次。</p>
<p style="margin:0;color:#8a94a3;">请不要把验证码告诉任何人，平台工作人员也不会向你索要。如果这不是你本人的操作，忽略这封邮件即可，你的账户不会有任何变化。</p>
{{end}}`

const mailWelcomeBody = `{{define "body"}}
<p style="margin:0 0 12px 0;">你好，</p>
<p style="margin:0 0 16px 0;">你的商户账户已经创建成功，商户号是 <strong>{{.MerchantID}}</strong>。</p>
{{if .Pending}}<p style="margin:0 0 16px 0;">账户目前处于<strong>待审核</strong>状态，审核通过后才能开始收款。审核期间你可以先登录商户中心完善资料。</p>
{{else}}<p style="margin:0 0 16px 0;">现在可以登录商户中心，查看接口密钥、配置结算账户并开始接入收款。</p>{{end}}
{{if .LoginURL}}<p style="margin:0 0 16px 0;"><a href="{{.LoginURL}}" style="display:inline-block;padding:9px 22px;background:#1a56db;color:#ffffff;border-radius:8px;text-decoration:none;">登录商户中心</a></p>{{end}}
<p style="margin:0;color:#8a94a3;">接口密钥等同于账户口令，请妥善保管，不要写进前端代码或公开的仓库。</p>
{{end}}`

const mailPasswordResetBody = `{{define "body"}}
<p style="margin:0 0 12px 0;">你好，</p>
<p style="margin:0 0 16px 0;">商户号 <strong>{{.MerchantID}}</strong> 的登录密码已于 {{.Time}} 重置，所有已登录的设备都已退出，需要使用新密码重新登录。</p>
{{if .Reclaimed}}<p style="margin:0 0 16px 0;">这个账号的邮箱此前<strong>从未验证过</strong>，本次是第一次确认邮箱属于你。为防止他人曾用你的邮箱注册并留下登录方式，系统已同时：</p>
<ul style="margin:0 0 16px 0;padding-left:20px;">
<li>解除全部第三方登录绑定与手机号</li>
<li>关闭二次验证与「密钥登录」</li>
<li><strong>重置接口密钥</strong>并清除商户 RSA 公钥：如果你的系统已经接入收款，请在「开发设置」中查看新密钥并更新</li>
</ul>
<p style="margin:0 0 16px 0;">结算账户、通知接收地址、授权域名等设置没有改动，请登录后逐项核对。</p>
{{else}}<p style="margin:0 0 16px 0;">以下登录方式与凭据<strong>不会</strong>随密码重置而失效，请登录商户中心逐项核对：</p>
<ul style="margin:0 0 16px 0;padding-left:20px;">
{{range .Bindings}}<li>已绑定的第三方登录：{{.}}（不认识请在「账号安全」中解绑）</li>
{{else}}<li>当前没有绑定第三方登录</li>
{{end}}<li>接口密钥{{if .KeyLogin}}（已开启「密钥登录」，接口密钥可直接登录商户中心）{{end}}：如怀疑泄露，请在「开发设置」中重置</li>
</ul>{{end}}
<p style="margin:0;color:#8a94a3;">如果这不是你本人的操作，说明你的邮箱可能已被他人使用：请立即再次重置密码、检查邮箱安全，并联系平台处理。</p>
{{end}}`

const mailResetBlockedBody = `{{define "body"}}
<p style="margin:0 0 12px 0;">你好，</p>
<p style="margin:0 0 16px 0;">有人在尝试找回商户号 <strong>{{.MerchantID}}</strong> 的登录密码时，连续多次输错验证码。为保护账号安全，该账号的「找回密码」已于 {{.Time}} 起暂停 {{.Hours}} 小时。</p>
<p style="margin:0 0 16px 0;">你的密码<strong>没有</strong>被修改，现有的登录不受影响。</p>
<p style="margin:0;color:#8a94a3;">如果是你本人在操作，请在暂停结束后重新获取验证码；急需找回密码可以联系平台处理。如果不是你本人，无需任何操作——但请不要把收到的验证码告诉任何人。</p>
{{end}}`

var (
	tplResetBlocked  = template.Must(template.Must(template.New("layout").Parse(mailLayout)).Parse(mailResetBlockedBody))
	tplCode          = template.Must(template.Must(template.New("layout").Parse(mailLayout)).Parse(mailCodeBody))
	tplWelcome       = template.Must(template.Must(template.New("layout").Parse(mailLayout)).Parse(mailWelcomeBody))
	tplPasswordReset = template.Must(template.Must(template.New("layout").Parse(mailLayout)).Parse(mailPasswordResetBody))
)

type mailData struct {
	Subject string
	Site    string
	SiteURL string

	Action  string // 验证码邮件：场景描述
	Code    string
	Minutes int

	MerchantID int64
	Pending    bool
	LoginURL   string
	Time       string
	Bindings   []string // 密码已重置邮件：仍然有效的第三方登录绑定
	KeyLogin   bool     // 密码已重置邮件：是否开启了密钥登录
	Reclaimed  bool     // 密码已重置邮件：本次同时收回了账号（清除旧的登录方式与凭据）
	Hours      int      // 找回密码暂停提醒：暂停时长
}

func (s *Service) mailBase(ctx context.Context, subject string) mailData {
	site := s.d.Conf.GetString(ctx, sysconf.KeySiteName)
	if site == "" {
		site = "GoePay"
	}
	return mailData{Subject: "【" + site + "】" + subject, Site: site, SiteURL: s.siteURL(ctx)}
}

// siteURL 返回对外站点根地址（以 / 结尾；未配置时为空串）。
func (s *Service) siteURL(ctx context.Context) string {
	v := s.d.Conf.GetString(ctx, sysconf.KeySiteURL)
	if v == "" && s.d.Cfg != nil {
		v = s.d.Cfg.SiteURL
	}
	if v != "" && !strings.HasSuffix(v, "/") {
		v += "/"
	}
	return v
}

func render(t *template.Template, d mailData, text string) (Message, error) {
	var b bytes.Buffer
	if err := t.ExecuteTemplate(&b, "layout", d); err != nil {
		return Message{}, fmt.Errorf("account: 渲染邮件模板失败：%w", err)
	}
	return Message{Subject: d.Subject, HTML: b.String(), Text: text}, nil
}

var sceneActions = map[string]string{
	SceneRegister: "注册商户账户",
	SceneReset:    "找回登录密码",
	SceneBind:     "绑定新的邮箱地址",
}

// codeMail 生成验证码邮件。
func (s *Service) codeMail(ctx context.Context, scene, code string) (Message, error) {
	d := s.mailBase(ctx, "邮箱验证码")
	d.Action, d.Code, d.Minutes = sceneActions[scene], code, int(codeTTL.Minutes())
	text := fmt.Sprintf("你好，\n\n你正在进行%s，本次操作的验证码是：%s\n\n验证码 %d 分钟内有效，只能使用一次。请不要把验证码告诉任何人。\n如果这不是你本人的操作，忽略这封邮件即可。\n\n%s",
		d.Action, code, d.Minutes, d.Site)
	return render(tplCode, d, text)
}

// welcomeMail 生成注册成功邮件。
func (s *Service) welcomeMail(ctx context.Context, merchantID int64, pending bool) (Message, error) {
	d := s.mailBase(ctx, "商户账户创建成功")
	d.MerchantID, d.Pending = merchantID, pending
	if d.SiteURL != "" {
		d.LoginURL = d.SiteURL + "merchant/"
	}
	state := "现在可以登录商户中心，查看接口密钥、配置结算账户并开始接入收款。"
	if pending {
		state = "账户目前处于待审核状态，审核通过后才能开始收款。"
	}
	text := fmt.Sprintf("你好，\n\n你的商户账户已经创建成功，商户号是 %d。\n%s\n%s\n\n%s", merchantID, state, d.LoginURL, d.Site)
	return render(tplWelcome, d, text)
}

// identityName 返回第三方登录方式的展示名；手机号（短信验证记录）不算第三方登录。
func identityName(provider string) string {
	switch provider {
	case model.IdentityWechat:
		return "微信"
	case model.IdentityAlipay:
		return "支付宝"
	}
	return ""
}

// resetBlockedMail 生成「找回密码已暂停」提醒邮件。
func (s *Service) resetBlockedMail(ctx context.Context, merchantID int64) (Message, error) {
	d := s.mailBase(ctx, "找回密码已暂停")
	d.MerchantID = merchantID
	d.Time = s.d.Now().In(model.Location).Format("2006-01-02 15:04")
	d.Hours = int(codeLockFor / time.Hour)
	text := fmt.Sprintf("你好，\n\n有人在尝试找回商户号 %d 的登录密码时，连续多次输错验证码。为保护账号安全，该账号的「找回密码」已于 %s 起暂停 %d 小时。\n你的密码没有被修改，现有的登录不受影响。\n如果不是你本人在操作，无需任何操作，但请不要把收到的验证码告诉任何人。\n\n%s",
		merchantID, d.Time, d.Hours, d.Site)
	return render(tplResetBlocked, d, text)
}

// passwordResetMail 生成「密码已重置」通知邮件。
func (s *Service) passwordResetMail(ctx context.Context, merchantID int64, res *ResetResult) (Message, error) {
	d := s.mailBase(ctx, "登录密码已重置")
	d.MerchantID = merchantID
	d.Time = s.d.Now().In(model.Location).Format("2006-01-02 15:04")
	// 第三方登录绑定与接口密钥不随密码重置失效：在通知里列出，提醒本人核对（短暂拿到过密码的人可能事先绑定或抄走）
	d.Bindings, d.KeyLogin, d.Reclaimed = res.Bindings, res.KeyLogin, res.Reclaimed
	if d.Reclaimed {
		text := fmt.Sprintf("你好，\n\n商户号 %d 的登录密码已于 %s 重置，所有已登录的设备都已退出。\n这个账号的邮箱此前从未验证过，本次是第一次确认邮箱属于你。为防止他人曾用你的邮箱注册并留下登录方式，系统已同时：\n- 解除全部第三方登录绑定与手机号\n- 关闭二次验证与「密钥登录」\n- 重置接口密钥并清除商户 RSA 公钥（已接入收款的系统请在「开发设置」中查看新密钥并更新）\n结算账户、通知接收地址、授权域名等设置没有改动，请登录后逐项核对。\n\n%s",
			merchantID, d.Time, d.Site)
		return render(tplPasswordReset, d, text)
	}
	binds := "当前没有绑定第三方登录"
	if len(d.Bindings) > 0 {
		binds = "已绑定的第三方登录：" + strings.Join(d.Bindings, "、") + "（不认识请在「账号安全」中解绑）"
	}
	keyNote := "接口密钥不会随密码失效，如怀疑泄露请在「开发设置」中重置"
	if d.KeyLogin {
		keyNote += "（已开启「密钥登录」，接口密钥可直接登录商户中心）"
	}
	text := fmt.Sprintf("你好，\n\n商户号 %d 的登录密码已于 %s 重置，所有已登录的设备都已退出。\n以下内容不会随密码重置而失效，请核对：\n- %s\n- %s\n如果这不是你本人的操作，请立即再次重置密码并联系平台处理。\n\n%s",
		merchantID, d.Time, binds, keyNote, d.Site)
	return render(tplPasswordReset, d, text)
}
