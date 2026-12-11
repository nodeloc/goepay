package chutil

import (
	"html"
	"net/url"
	"sort"
	"strings"
)

// AutoSubmitForm 生成一段自动提交的表单 HTML 片段（非完整文档）。
// 所有值都经过 HTML 转义；页面 CSP 禁止内联脚本时，买家仍可点击按钮手动提交。
func AutoSubmitForm(action, method, hint string, params url.Values) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(`<form id="paysubmit" action="`)
	b.WriteString(html.EscapeString(action))
	b.WriteString(`" method="`)
	b.WriteString(html.EscapeString(method))
	b.WriteString(`" accept-charset="utf-8">`)
	for _, k := range keys {
		v := params.Get(k)
		if v == "" {
			continue
		}
		b.WriteString(`<input type="hidden" name="`)
		b.WriteString(html.EscapeString(k))
		b.WriteString(`" value="`)
		b.WriteString(html.EscapeString(v))
		b.WriteString(`"/>`)
	}
	b.WriteString(`<button type="submit">`)
	b.WriteString(html.EscapeString(hint))
	b.WriteString(`</button></form><script>document.getElementById("paysubmit").submit();</script>`)
	return b.String()
}

// SignString 生成各上游通用的「排序拼接」待签名串：按 key 的 ASCII 升序，以 k=v 用 & 连接，值不做 URL 编码。
// skip 返回 true 的键值对不参与（各上游对 sign、sign_type、空值的处理略有不同，由调用方决定）。
func SignString(params map[string]string, skip func(k, v string) bool) string {
	keys := make([]string, 0, len(params))
	for k, v := range params {
		if skip != nil && skip(k, v) {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(params[k])
	}
	return b.String()
}

// Flatten 把 url.Values 压平成 map（每个键取第一个值）。
func Flatten(v url.Values) map[string]string {
	m := make(map[string]string, len(v))
	for k, vals := range v {
		if len(vals) > 0 {
			m[k] = vals[0]
		}
	}
	return m
}
