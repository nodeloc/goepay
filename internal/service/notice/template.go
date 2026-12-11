package notice

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// 模板：纯文本，{变量名} 占位，只替换该事件白名单内的变量；不执行任何模板代码。

var placeholder = regexp.MustCompile(`\{([a-z][a-z0-9_]{0,31})\}`)

const (
	maxTitleLen   = 100
	maxContentLen = 2000
)

// render 用 vars 替换 tpl 中白名单内的占位符；不在白名单或没有取值的占位符替换为空串。
func render(tpl string, allowed map[string]bool, vars map[string]string) string {
	return renderWith(tpl, allowed, vars, nil)
}

// renderMarkdown 与 render 相同，但每个变量的取值先经 mdEscapeVar 转义：变量里可能有商户 / 买家可控的内容
// （商品名称、投诉标题、接收地址名称等），不能借此在钉钉 / 企业微信的 Markdown 消息里伪造链接、标题或引用。
// 模板本身（后台编辑的 Markdown）原样保留。
func renderMarkdown(tpl string, allowed map[string]bool, vars map[string]string) string {
	return renderWith(tpl, allowed, vars, mdEscapeVar)
}

func renderWith(tpl string, allowed map[string]bool, vars map[string]string, esc func(string) string) string {
	return placeholder.ReplaceAllStringFunc(tpl, func(m string) string {
		name := m[1 : len(m)-1]
		if !allowed[name] {
			return m
		}
		if esc != nil {
			return esc(vars[name])
		}
		return vars[name]
	})
}

// mdEscaper 转义变量取值里的 Markdown 控制字符。
var mdEscaper = strings.NewReplacer(
	`\`, `\\`, "`", "\\`", "*", `\*`, "_", `\_`, "[", `\[`, "]", `\]`, "(", `\(`, ")", `\)`,
	"#", `\#`, ">", `\>`, "!", `\!`, "~", `\~`, "|", `\|`, "<", `\<`,
	"\r\n", " ", "\r", " ", "\n", " ", "\t", " ",
)

// mdEscapeVar 转义一个变量取值，使其在 Markdown 里只显示为普通文字：反斜杠转义 Markdown 控制字符，
// 换行与制表符换成空格（变量不能另起一行伪造标题、列表或引用）。
func mdEscapeVar(v string) string { return mdEscaper.Replace(v) }

// markdownKind 判断渠道是否按 Markdown 发送（钉钉、企业微信机器人）。
func markdownKind(kind string) bool { return kind == model.NoticeWecom || kind == model.NoticeDingtalk }

func allowedVars(def *EventDef) map[string]bool {
	m := make(map[string]bool, len(commonVars)+len(def.Vars))
	for _, v := range commonVars {
		m[v.Name] = true
	}
	for _, v := range def.Vars {
		m[v.Name] = true
	}
	return m
}

// checkTemplate 校验后台提交的模板：长度、只允许使用该事件的变量。
func checkTemplate(def *EventDef, title, content string) error {
	if strings.TrimSpace(title) == "" || strings.TrimSpace(content) == "" {
		return model.BadRequest("请填写模板标题与正文")
	}
	if utf8.RuneCountInString(title) > maxTitleLen {
		return model.BadRequest("模板标题不能超过 %d 个字", maxTitleLen)
	}
	if utf8.RuneCountInString(content) > maxContentLen {
		return model.BadRequest("模板正文不能超过 %d 个字", maxContentLen)
	}
	allowed := allowedVars(def)
	for _, s := range []string{title, content} {
		for _, m := range placeholder.FindAllStringSubmatch(s, -1) {
			if !allowed[m[1]] {
				return model.BadRequest("模板里的变量 {%s} 不可用于该事件", m[1])
			}
		}
	}
	return nil
}

// TemplateView 是后台「消息模板」页的一行。
type TemplateView struct {
	Event          string     `json:"event"`
	EventTitle     string     `json:"event_title"`
	Scope          string     `json:"scope"`
	Title          string     `json:"title"`   // 当前生效的标题
	Content        string     `json:"content"` // 当前生效的正文
	Custom         bool       `json:"custom"`  // 是否为后台自定义（否则为内置默认）
	DefaultTitle   string     `json:"default_title"`
	DefaultContent string     `json:"default_content"`
	Vars           []Var      `json:"vars"`
	UpdatedAt      *time.Time `json:"updated_at"`
}

// Templates 返回全部事件的模板（自定义优先，否则内置默认）。
func (s *Service) Templates(ctx context.Context) ([]TemplateView, error) {
	custom, err := store.NoticeTemplatesAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	byEvent := make(map[string]model.NoticeTemplate, len(custom))
	for _, t := range custom {
		byEvent[t.Event] = t
	}
	out := make([]TemplateView, 0, len(events))
	for _, e := range Events("") {
		v := TemplateView{
			Event: e.Key, EventTitle: e.Title, Scope: e.Scope, Title: e.DefaultTitle, Content: e.DefaultContent,
			DefaultTitle: e.DefaultTitle, DefaultContent: e.DefaultContent, Vars: e.Vars,
		}
		if t, ok := byEvent[e.Key]; ok {
			at := t.UpdatedAt
			v.Title, v.Content, v.Custom, v.UpdatedAt = t.Title, t.Content, true, &at
		}
		out = append(out, v)
	}
	return out, nil
}

// SaveTemplate 保存某事件的自定义模板。
func (s *Service) SaveTemplate(ctx context.Context, event, title, content string) error {
	def := Event(event)
	if def == nil {
		return errEventUnknown
	}
	title, content = strings.TrimSpace(title), strings.TrimSpace(content)
	if err := checkTemplate(def, title, content); err != nil {
		return err
	}
	return store.NoticeTemplateSet(ctx, s.d.Pool, event, title, content)
}

// ResetTemplate 删除自定义模板，恢复内置默认。
func (s *Service) ResetTemplate(ctx context.Context, event string) error {
	if Event(event) == nil {
		return errEventUnknown
	}
	_, err := store.NoticeTemplateDelete(ctx, s.d.Pool, event)
	return err
}

// PreviewTemplate 用示例数据渲染模板（后台编辑时预览）。title / content 为空时使用当前生效的模板。
func (s *Service) PreviewTemplate(ctx context.Context, event, title, content string) (string, string, error) {
	def := Event(event)
	if def == nil {
		return "", "", errEventUnknown
	}
	if title == "" && content == "" {
		var err error
		if title, content, err = s.templateOf(ctx, s.d.Pool, def); err != nil {
			return "", "", err
		}
	} else if err := checkTemplate(def, title, content); err != nil {
		return "", "", err
	}
	vars := s.sampleVars(ctx, def)
	allowed := allowedVars(def)
	return render(title, allowed, vars), render(content, allowed, vars), nil
}

// templateOf 返回事件当前生效的模板。
func (s *Service) templateOf(ctx context.Context, q db.Querier, def *EventDef) (string, string, error) {
	list, err := store.NoticeTemplatesAll(ctx, q)
	if err != nil {
		return "", "", err
	}
	for _, t := range list {
		if t.Event == def.Key {
			return t.Title, t.Content, nil
		}
	}
	return def.DefaultTitle, def.DefaultContent, nil
}

// templateCache 是一次分发批次内的模板缓存。
type templateCache map[string][2]string

func (s *Service) loadTemplates(ctx context.Context, q db.Querier) (templateCache, error) {
	list, err := store.NoticeTemplatesAll(ctx, q)
	if err != nil {
		return nil, err
	}
	tc := templateCache{}
	for _, t := range list {
		tc[t.Event] = [2]string{t.Title, t.Content}
	}
	return tc, nil
}

func (tc templateCache) of(def *EventDef) (string, string) {
	if t, ok := tc[def.Key]; ok {
		return t[0], t[1]
	}
	return def.DefaultTitle, def.DefaultContent
}

// sampleVars 返回预览与测试发送用的示例变量。
func (s *Service) sampleVars(ctx context.Context, def *EventDef) map[string]string {
	vars := map[string]string{}
	for _, v := range def.Vars {
		vars[v.Name] = "〔" + v.Title + "〕"
	}
	s.commonVarsInto(ctx, vars, def, 10001, s.now())
	return vars
}

func (s *Service) commonVarsInto(ctx context.Context, vars map[string]string, def *EventDef, merchantID int64, at time.Time) {
	vars["site_name"] = s.siteName(ctx)
	vars["event_title"] = def.Title
	if merchantID > 0 {
		vars["merchant_id"] = idStr(merchantID)
	} else if vars["merchant_id"] == "" {
		vars["merchant_id"] = "-"
	}
	if vars["time"] == "" {
		vars["time"] = at.In(model.Location).Format("2006-01-02 15:04:05")
	}
}
