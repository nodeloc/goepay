package applyment

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/secret"
)

// FieldType 是表单字段类型。值的形状见各常量注释；前端的通用动态表单组件按类型渲染。
type FieldType string

const (
	FieldText     FieldType = "text"     // string
	FieldTextarea FieldType = "textarea" // string
	FieldNumber   FieldType = "number"   // string（十进制数）
	FieldDate     FieldType = "date"     // string：YYYY-MM-DD
	FieldSelect   FieldType = "select"   // string
	FieldRadio    FieldType = "radio"    // string
	FieldCheckbox FieldType = "checkbox" // []string
	FieldImage    FieldType = "image"    // string：文件 ID
	FieldImages   FieldType = "images"   // []string：文件 ID
	FieldFile     FieldType = "file"     // string：文件 ID
	FieldBank     FieldType = "bank"     // {value, label, extra?}
	FieldBranch   FieldType = "branch"   // {value, label}
	FieldRegion   FieldType = "region"   // {codes: []string, names: []string}
	FieldIDPeriod FieldType = "idcard_valid_period"
	FieldTitle    FieldType = "title" // 无值：分组标题
	FieldTips     FieldType = "tips"  // 无值：提示文字（label 为内容）
)

// LongTerm 是证件有效期「长期」的取值。
const LongTerm = "长期"

// Option 是选项（select / radio / checkbox，以及银行、支行、地区字典项）。
type Option struct {
	Value string         `json:"value"`
	Label string         `json:"label"`
	Extra map[string]any `json:"extra,omitempty"`
}

// Cond 是字段的显示条件：Field 的值（字符串，或数组中任一元素）在 Values 中时显示。
type Cond struct {
	Field  string   `json:"field"`
	Values []string `json:"values"`
}

// Field 描述一个表单字段。
type Field struct {
	Key              string    `json:"key"`
	Label            string    `json:"label"`
	Type             FieldType `json:"type"`
	Required         bool      `json:"required,omitempty"`
	Placeholder      string    `json:"placeholder,omitempty"`
	Note             string    `json:"note,omitempty"`
	Options          []Option  `json:"options,omitempty"`
	MaxLen           int       `json:"max_len,omitempty"`
	Pattern          string    `json:"pattern,omitempty"`
	PatternMsg       string    `json:"pattern_msg,omitempty"`
	Sensitive        bool      `json:"sensitive,omitempty"`
	ShowIf           *Cond     `json:"show_if,omitempty"`
	MaxCount         int       `json:"max_count,omitempty"`
	Levels           int       `json:"levels,omitempty"`
	BankField        string    `json:"bank_field,omitempty"`
	RegionField      string    `json:"region_field,omitempty"`
	AccountTypeField string    `json:"account_type_field,omitempty"`
	Default          any       `json:"default,omitempty"`
	Readonly         bool      `json:"readonly,omitempty"`
}

// Step 是表单的一步。
type Step struct {
	Title  string  `json:"title"`
	Note   string  `json:"note,omitempty"`
	Fields []Field `json:"fields"`
}

// Form 是插件给出的进件表单。
type Form struct {
	Steps []Step `json:"steps"`
}

// Fields 按顺序返回全部字段。
func (f *Form) Fields() []Field {
	var out []Field
	for _, s := range f.Steps {
		out = append(out, s.Fields...)
	}
	return out
}

// hasValue 判断字段类型是否承载值。
func (t FieldType) hasValue() bool { return t != FieldTitle && t != FieldTips }

// defaultMaxLen 是未声明 max_len 的文本字段的长度上限。
const defaultMaxLen = 512

// ---------------------------------------------------------------- 取值助手

// Str 读取字符串值；不是字符串时返回空串。
func Str(info map[string]any, key string) string {
	s, _ := info[key].(string)
	return strings.TrimSpace(s)
}

// Strs 读取字符串数组（兼容 JSON 解码得到的 []any）。
func Strs(info map[string]any, key string) []string {
	return toStrs(info[key])
}

func toStrs(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			s, ok := e.(string)
			if !ok {
				return nil
			}
			out = append(out, s)
		}
		return out
	}
	return nil
}

// Obj 读取对象值（bank / branch / region / idcard_valid_period）。
func Obj(info map[string]any, key string) map[string]any {
	m, _ := info[key].(map[string]any)
	return m
}

// OptValue 读取 bank / branch 字段的 value 与 label。
func OptValue(info map[string]any, key string) (value, label string) {
	m := Obj(info, key)
	return Str(m, "value"), Str(m, "label")
}

// OptExtra 读取 bank 字段 extra 里的字符串。
func OptExtra(info map[string]any, key, extraKey string) string {
	return Str(Obj(Obj(info, key), "extra"), extraKey)
}

// RegionCodes 读取 region 字段的 codes 与 names。
func RegionCodes(info map[string]any, key string) (codes, names []string) {
	m := Obj(info, key)
	return toStrs(m["codes"]), toStrs(m["names"])
}

// Period 读取证件有效期（begin、end；end 可能为 LongTerm）。
func Period(info map[string]any, key string) (begin, end string) {
	m := Obj(info, key)
	return Str(m, "begin"), Str(m, "end")
}

// ---------------------------------------------------------------- 可见性

// visible 判断字段在当前取值下是否显示（显示条件可以级联：依赖的字段本身被隐藏时也视为不满足）。
func visible(fields map[string]Field, info map[string]any, f Field, depth int) bool {
	if f.ShowIf == nil {
		return true
	}
	if depth > 8 {
		return false
	}
	dep, ok := fields[f.ShowIf.Field]
	if !ok || !visible(fields, info, dep, depth+1) {
		return false
	}
	v := info[f.ShowIf.Field]
	if s, ok := v.(string); ok {
		return slices.Contains(f.ShowIf.Values, s)
	}
	for _, s := range toStrs(v) {
		if slices.Contains(f.ShowIf.Values, s) {
			return true
		}
	}
	return false
}

// Visible 返回在 info 下需要填写的字段（排除被 show_if 隐藏的与无值的 title / tips）。
func (f *Form) Visible(info map[string]any) []Field {
	all := f.Fields()
	idx := make(map[string]Field, len(all))
	for _, fd := range all {
		idx[fd.Key] = fd
	}
	out := make([]Field, 0, len(all))
	for _, fd := range all {
		if fd.Type.hasValue() && visible(idx, info, fd, 0) {
			out = append(out, fd)
		}
	}
	return out
}

// ---------------------------------------------------------------- 校验

// FieldError 是某个字段的校验错误。
type FieldError struct {
	Field string
	Label string
	Msg   string
}

func (e *FieldError) Error() string { return e.Msg }

var (
	reCache sync.Map // pattern -> *regexp.Regexp
	reDate  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	reID    = regexp.MustCompile(`^[1-9]\d{0,18}$`)
)

func compiled(p string) *regexp.Regexp {
	if v, ok := reCache.Load(p); ok {
		return v.(*regexp.Regexp)
	}
	re, err := regexp.Compile(p)
	if err != nil {
		re = nil
	}
	reCache.Store(p, re)
	return re
}

func validDate(s string) bool {
	if !reDate.MatchString(s) {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// Clean 只保留表单中当前可见字段的值，并把取值规整成标准形状（去掉未知键、隐藏字段与空值）。
// 以 "_" 开头的键（保留给系统）一律丢弃。
func (f *Form) Clean(info map[string]any) map[string]any {
	out := map[string]any{}
	for _, fd := range f.Visible(info) {
		v, ok := info[fd.Key]
		if !ok || v == nil {
			continue
		}
		switch fd.Type {
		case FieldCheckbox, FieldImages:
			if ss := toStrs(v); len(ss) > 0 {
				out[fd.Key] = ss
			} else if _, isArr := v.([]any); !isArr {
				out[fd.Key] = v // 形状不对：留给 Validate 报错
			}
		case FieldBank, FieldBranch, FieldRegion, FieldIDPeriod:
			if m, ok := v.(map[string]any); ok && len(m) == 0 {
				continue
			}
			out[fd.Key] = v
		default:
			if s, ok := v.(string); ok {
				if s = strings.TrimSpace(s); s != "" {
					out[fd.Key] = s
				}
				continue
			}
			out[fd.Key] = v
		}
	}
	return out
}

// Validate 校验 info（应先经 Clean）。full 为 true 时检查必填项（提交）；为 false 时只检查已填写项的格式（保存草稿）。
// 返回第一个错误（*FieldError）。
func (f *Form) Validate(info map[string]any, full bool) error {
	for _, fd := range f.Visible(info) {
		if err := validateField(fd, info, full); err != nil {
			return err
		}
	}
	return nil
}

func ferr(fd Field, format string, a ...any) *FieldError {
	return &FieldError{Field: fd.Key, Label: fd.Label, Msg: fmt.Sprintf(format, a...)}
}

func validateField(fd Field, info map[string]any, full bool) error {
	v, present := info[fd.Key]
	if !present || v == nil {
		if full && fd.Required {
			return ferr(fd, "请填写「%s」", fd.Label)
		}
		return nil
	}
	switch fd.Type {
	case FieldText, FieldTextarea, FieldNumber, FieldDate, FieldSelect, FieldRadio, FieldImage, FieldFile:
		s, ok := v.(string)
		if !ok {
			return ferr(fd, "「%s」的格式不正确", fd.Label)
		}
		return validateString(fd, s)
	case FieldCheckbox:
		ss := toStrs(v)
		if ss == nil {
			return ferr(fd, "「%s」的格式不正确", fd.Label)
		}
		if full && fd.Required && len(ss) == 0 {
			return ferr(fd, "请选择「%s」", fd.Label)
		}
		for _, s := range ss {
			if !hasOption(fd.Options, s) {
				return ferr(fd, "「%s」的取值不正确", fd.Label)
			}
		}
	case FieldImages:
		ss := toStrs(v)
		if ss == nil {
			return ferr(fd, "「%s」的格式不正确", fd.Label)
		}
		if full && fd.Required && len(ss) == 0 {
			return ferr(fd, "请上传「%s」", fd.Label)
		}
		max := fd.MaxCount
		if max <= 0 {
			max = 10
		}
		if len(ss) > max {
			return ferr(fd, "「%s」最多上传 %d 张", fd.Label, max)
		}
		for _, s := range ss {
			if !reID.MatchString(s) {
				return ferr(fd, "「%s」的文件不正确", fd.Label)
			}
		}
	case FieldBank, FieldBranch:
		m, ok := v.(map[string]any)
		if !ok {
			return ferr(fd, "「%s」的格式不正确", fd.Label)
		}
		val, label := Str(m, "value"), Str(m, "label")
		if val == "" {
			if full && fd.Required {
				return ferr(fd, "请选择「%s」", fd.Label)
			}
			return nil
		}
		if len(val) > 64 || utf8.RuneCountInString(label) > 128 {
			return ferr(fd, "「%s」的取值不正确", fd.Label)
		}
	case FieldRegion:
		m, ok := v.(map[string]any)
		if !ok {
			return ferr(fd, "「%s」的格式不正确", fd.Label)
		}
		codes, names := toStrs(m["codes"]), toStrs(m["names"])
		if len(codes) == 0 {
			if full && fd.Required {
				return ferr(fd, "请选择「%s」", fd.Label)
			}
			return nil
		}
		if (fd.Levels > 0 && len(codes) != fd.Levels) || len(codes) > 4 || (names != nil && len(names) != len(codes)) {
			return ferr(fd, "请把「%s」选择完整", fd.Label)
		}
		for _, c := range codes {
			if c == "" || len(c) > 16 {
				return ferr(fd, "「%s」的取值不正确", fd.Label)
			}
		}
	case FieldIDPeriod:
		m, ok := v.(map[string]any)
		if !ok {
			return ferr(fd, "「%s」的格式不正确", fd.Label)
		}
		begin, end := Str(m, "begin"), Str(m, "end")
		if begin == "" && end == "" {
			if full && fd.Required {
				return ferr(fd, "请填写「%s」", fd.Label)
			}
			return nil
		}
		if !validDate(begin) {
			return ferr(fd, "「%s」的开始日期不正确", fd.Label)
		}
		if end != LongTerm && (!validDate(end) || end <= begin) {
			return ferr(fd, "「%s」的结束日期不正确（长期有效请选择「长期」）", fd.Label)
		}
	default:
		return ferr(fd, "「%s」的类型不受支持", fd.Label)
	}
	return nil
}

func hasOption(opts []Option, v string) bool {
	return slices.ContainsFunc(opts, func(o Option) bool { return o.Value == v })
}

func validateString(fd Field, s string) error {
	max := fd.MaxLen
	if max <= 0 {
		max = defaultMaxLen
		if fd.Type == FieldTextarea {
			max = 2048
		}
	}
	if utf8.RuneCountInString(s) > max {
		return ferr(fd, "「%s」不能超过 %d 个字", fd.Label, max)
	}
	switch fd.Type {
	case FieldDate:
		if !validDate(s) {
			return ferr(fd, "「%s」不是合法的日期（YYYY-MM-DD）", fd.Label)
		}
	case FieldNumber:
		if _, err := strconv.ParseFloat(s, 64); err != nil {
			return ferr(fd, "「%s」应为数字", fd.Label)
		}
	case FieldSelect, FieldRadio:
		if len(fd.Options) > 0 && !hasOption(fd.Options, s) {
			return ferr(fd, "「%s」的取值不正确", fd.Label)
		}
	case FieldImage, FieldFile:
		if !reID.MatchString(s) {
			return ferr(fd, "「%s」的文件不正确", fd.Label)
		}
	}
	if fd.Pattern != "" {
		if re := compiled(fd.Pattern); re != nil && !re.MatchString(s) {
			if fd.PatternMsg != "" {
				return ferr(fd, "%s", fd.PatternMsg)
			}
			return ferr(fd, "「%s」的格式不正确", fd.Label)
		}
	}
	return nil
}

// FileIDs 返回 info 中引用的全部文件 ID（image / images / file 字段）。
func (f *Form) FileIDs(info map[string]any) []string {
	var out []string
	for _, fd := range f.Visible(info) {
		switch fd.Type {
		case FieldImage, FieldFile:
			if s := Str(info, fd.Key); s != "" {
				out = append(out, s)
			}
		case FieldImages:
			out = append(out, Strs(info, fd.Key)...)
		}
	}
	return out
}

// ---------------------------------------------------------------- 脱敏

// MaskValue 返回敏感值的掩码。
func MaskValue(s string) string { return secret.Mask(s, 2) }

// Mask 返回可以输出给前端的 info：敏感字段替换为掩码，"_" 开头的保留键去掉。
func (f *Form) Mask(info map[string]any) map[string]any {
	sens := map[string]bool{}
	for _, fd := range f.Fields() {
		if fd.Sensitive {
			sens[fd.Key] = true
		}
	}
	out := make(map[string]any, len(info))
	for k, v := range info {
		if strings.HasPrefix(k, "_") {
			continue
		}
		if sens[k] {
			if s, ok := v.(string); ok {
				out[k] = MaskValue(s)
				continue
			}
		}
		out[k] = v
	}
	return out
}

// Restore 把提交上来的 info 中「原样提交的掩码」还原为旧值（敏感字段不修改）。
func (f *Form) Restore(old, in map[string]any) {
	for _, fd := range f.Fields() {
		if !fd.Sensitive {
			continue
		}
		s, ok := in[fd.Key].(string)
		if !ok {
			continue
		}
		prev, _ := old[fd.Key].(string)
		if prev != "" && s == MaskValue(prev) {
			in[fd.Key] = prev
		}
	}
}

// Defaults 返回新建时的默认值。
func (f *Form) Defaults() map[string]any {
	out := map[string]any{}
	for _, fd := range f.Fields() {
		if fd.Default != nil && fd.Type.hasValue() {
			out[fd.Key] = fd.Default
		}
	}
	return out
}
