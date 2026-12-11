package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// ---------------------------------------------------------------- 分页与查询参数

// maxPage 是允许的最大页码，防止 OFFSET 计算溢出与无意义的深翻页。
const maxPage = 1_000_000

// ParsePage 解析 page / page_size 查询参数；缺失或非法时回落默认值（第 1 页、每页 20），page_size 上限 100。
func ParsePage(r *http.Request) store.Page {
	q := r.URL.Query()
	page, err := strconv.Atoi(strings.TrimSpace(q.Get("page")))
	if err != nil || page > maxPage {
		page = 0
	}
	size, err := strconv.Atoi(strings.TrimSpace(q.Get("page_size")))
	if err != nil {
		size = 0
	}
	return store.Page{Page: page, Size: size}.Normalize()
}

// QueryString 返回去掉首尾空白的查询参数。
func QueryString(r *http.Request, key string) string {
	return strings.TrimSpace(r.URL.Query().Get(key))
}

// QueryInt64 返回整数查询参数；缺失或非法时返回 def。
func QueryInt64(r *http.Request, key string, def int64) int64 {
	s := QueryString(r, key)
	if s == "" {
		return def
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return def
	}
	return n
}

// QueryInt 返回整数查询参数；缺失或非法时返回 def。
func QueryInt(r *http.Request, key string, def int) int {
	s := QueryString(r, key)
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

// QueryInt64Ptr 返回可选的整数查询参数；缺失或非法时返回 nil（用于「不传 = 不过滤」的过滤项）。
func QueryInt64Ptr(r *http.Request, key string) *int64 {
	s := QueryString(r, key)
	if s == "" {
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil
	}
	return &n
}

// QueryInt16Ptr 返回可选的状态类查询参数；缺失或非法时返回 nil。
func QueryInt16Ptr(r *http.Request, key string) *int16 {
	s := QueryString(r, key)
	if s == "" {
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 16)
	if err != nil {
		return nil
	}
	v := int16(n)
	return &v
}

// QueryBool 返回布尔查询参数（1/true/on/yes 为真）；缺失或其它值返回 def。
func QueryBool(r *http.Request, key string, def bool) bool {
	switch strings.ToLower(QueryString(r, key)) {
	case "1", "true", "on", "yes":
		return true
	case "0", "false", "off", "no":
		return false
	}
	return def
}

// 仅含日期的时间参数格式。
const dateOnlyLayout = "2006-01-02"

func parseTime(s string) (t time.Time, dateOnly, ok bool) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, false, true
	}
	if t, err := time.ParseInLocation(dateOnlyLayout, s, model.Location); err == nil {
		return t, true, true
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, model.Location); err == nil {
		return t, false, true
	}
	return time.Time{}, false, false
}

// QueryTime 解析时间查询参数：支持 RFC3339、"2006-01-02 15:04:05" 与 "2006-01-02"（后两者按业务时区 Asia/Shanghai）。
// 缺失或非法时 ok=false。
func QueryTime(r *http.Request, key string) (t time.Time, ok bool) {
	s := QueryString(r, key)
	if s == "" {
		return time.Time{}, false
	}
	t, _, ok = parseTime(s)
	return t, ok
}

// QueryTimeRange 解析一对起止时间参数为半开区间 [From, To)。
// 结束参数只给日期（如 2024-01-31）时按「含当天」处理，即 To 为次日 00:00。缺失或非法的一端保持零值（不限）。
func QueryTimeRange(r *http.Request, fromKey, toKey string) store.TimeRange {
	var tr store.TimeRange
	if s := QueryString(r, fromKey); s != "" {
		if t, _, ok := parseTime(s); ok {
			tr.From = t
		}
	}
	if s := QueryString(r, toKey); s != "" {
		if t, dateOnly, ok := parseTime(s); ok {
			if dateOnly {
				t = t.AddDate(0, 0, 1)
			}
			tr.To = t
		}
	}
	return tr
}

// ---------------------------------------------------------------- JSON 绑定

// friendlyDecodeErrors 是自定义类型 UnmarshalJSON 返回的、可以直接展示的错误消息。
var friendlyDecodeErrors = []string{
	money.ErrInvalidAmount.Error(),
	money.ErrAmountRange.Error(),
	"费率格式不正确",
	"日期格式不正确",
}

// BindJSON 把请求体解析到 dst。要求 Content-Type 为 application/json、请求体只含一个 JSON 值、不含未知字段。
// 解析失败返回 model.BadRequest（中文消息，可直接展示）；请求体超限时原样返回 *http.MaxBytesError（Fail 映射为 413）。
func BindJSON(r *http.Request, dst any) error {
	ct := r.Header.Get("Content-Type")
	if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != "application/json" {
		return model.BadRequest("请求的 Content-Type 必须是 application/json")
	}
	if r.Body == nil {
		return model.BadRequest("请求体不能为空")
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return decodeError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return err
		}
		return model.BadRequest("请求体只能包含一个 JSON 对象")
	}
	return nil
}

func decodeError(err error) error {
	var (
		tooLarge *http.MaxBytesError
		syntax   *json.SyntaxError
		typeErr  *json.UnmarshalTypeError
		be       *model.BizError
	)
	switch {
	case errors.As(err, &tooLarge):
		return err
	case errors.As(err, &be):
		return be
	case errors.Is(err, io.EOF):
		return model.BadRequest("请求体不能为空")
	case errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &syntax):
		return model.BadRequest("请求体不是合法的 JSON")
	case errors.As(err, &typeErr):
		if typeErr.Field != "" {
			return model.BadRequest("字段 %s 的类型不正确", typeErr.Field)
		}
		return model.BadRequest("请求体的数据类型不正确")
	}
	msg := err.Error()
	for _, f := range friendlyDecodeErrors {
		if strings.Contains(msg, f) {
			return model.BadRequest(f)
		}
	}
	if rest, ok := strings.CutPrefix(msg, "json: unknown field "); ok {
		return model.BadRequest("不支持的字段：%s", strings.Trim(rest, `"`))
	}
	return model.BadRequest("请求体格式不正确")
}

// ---------------------------------------------------------------- 校验

// Validator 是极简的链式校验器，只保留第一个错误：
//
//	var v httpx.Validator
//	v.Required("商品名称", in.Name).MaxLen("商品名称", in.Name, 127)
//	v.In("手续费承担方", in.FeeMode, model.FeeModeMerchant, model.FeeModeBuyer)
//	v.Check(in.Amount > 0, "金额必须大于 0")
//	if err := v.Err(); err != nil { httpx.Fail(w, r, err); return }
//
// field 是展示给用户的字段名（中文）。
type Validator struct {
	msg string
}

func (v *Validator) fail(msg string) *Validator {
	if v.msg == "" {
		v.msg = msg
	}
	return v
}

// Required 要求字符串去掉空白后非空。
func (v *Validator) Required(field, val string) *Validator {
	if strings.TrimSpace(val) == "" {
		return v.fail(field + "不能为空")
	}
	return v
}

// MaxLen 限制字符串长度（按字符数，不是字节数）。
func (v *Validator) MaxLen(field, val string, max int) *Validator {
	if utf8.RuneCountInString(val) > max {
		return v.fail(field + "长度不能超过 " + strconv.Itoa(max) + " 个字符")
	}
	return v
}

// In 要求 val 等于 allowed 之一。整数类型按数值比较（int16 字段可以直接和无类型常量比），其余按 == 比较。
func (v *Validator) In(field string, val any, allowed ...any) *Validator {
	for _, a := range allowed {
		if looseEqual(val, a) {
			return v
		}
	}
	return v.fail(field + "取值无效")
}

func looseEqual(a, b any) bool {
	if ai, ok := asInt64(a); ok {
		bi, ok := asInt64(b)
		return ok && ai == bi
	}
	ra, rb := reflect.ValueOf(a), reflect.ValueOf(b)
	if !ra.IsValid() || !rb.IsValid() {
		return !ra.IsValid() && !rb.IsValid()
	}
	if ra.Kind() == reflect.String && rb.Kind() == reflect.String {
		return ra.String() == rb.String()
	}
	return ra.Type().Comparable() && rb.Type().Comparable() && a == b
}

func asInt64(v any) (int64, bool) {
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		u := rv.Uint()
		if u > 1<<63-1 {
			return 0, false
		}
		return int64(u), true
	}
	return 0, false
}

// Check 断言 cond 成立，否则记录 msg。
func (v *Validator) Check(cond bool, msg string) *Validator {
	if !cond {
		return v.fail(msg)
	}
	return v
}

// Valid 是否尚无错误。
func (v *Validator) Valid() bool { return v.msg == "" }

// Err 返回第一个校验错误（model.BadRequest）；全部通过返回 nil。
func (v *Validator) Err() error {
	if v.msg == "" {
		return nil
	}
	return model.BadRequest(v.msg)
}

// IsHTTPURL 判断是否为合法的 http/https 绝对地址：有主机名、不带账号口令、长度不超过 1024。
// 仅做语法检查；出站请求的目标地址安全由 NewSafeClient 在拨号时保证。
func IsHTTPURL(s string) bool {
	if s == "" || len(s) > 1024 || strings.ContainsAny(s, " \t\r\n") {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil
}
