package admin

import (
	"context"
	"encoding/csv"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/stats"
	"github.com/nodeloc/goepay/internal/store"
)

type handler struct {
	a *app.App
}

// ---------------------------------------------------------------- 请求解析

// pathInt64 解析路径里的整数参数；非法时返回 400。
func pathInt64(r *http.Request, key string) (int64, error) {
	v, err := strconv.ParseInt(chi.URLParam(r, key), 10, 64)
	if err != nil || v < 0 {
		return 0, model.BadRequest("参数 %s 不正确", key)
	}
	return v, nil
}

// pathNo 取路径里的单号类参数（订单号、退款单号、代付单号、批次号）：只接受 1~64 位的字母数字与 _-。
// 不像单号的直接当作不存在，不去查库。
func pathNo(r *http.Request, key string) (string, error) {
	s := chi.URLParam(r, key)
	if s == "" || len(s) > 64 {
		return "", store.ErrNotFound
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '-') {
			return "", store.ErrNotFound
		}
	}
	return s, nil
}

// queryAmount 解析可选的金额查询参数（元）；缺失返回 nil，非法返回 400。
func queryAmount(r *http.Request, key string) (*money.Amount, error) {
	s := httpx.QueryString(r, key)
	if s == "" {
		return nil, nil
	}
	a, err := money.Parse(s)
	if err != nil || a < 0 {
		return nil, model.BadRequest("金额参数 %s 不正确", key)
	}
	return &a, nil
}

// queryDate 解析 YYYY-MM-DD 查询参数；缺失返回零值，非法返回 400。
func queryDate(r *http.Request, key string) (model.Date, error) {
	s := httpx.QueryString(r, key)
	if s == "" {
		return model.Date{}, nil
	}
	d, err := model.ParseDate(s)
	if err != nil {
		return model.Date{}, model.BadRequest("日期参数 %s 应为 YYYY-MM-DD", key)
	}
	return d, nil
}

// defaultRange 在调用方没有给出时间范围时补上「最近 days 天」（含今天）。
func (h *handler) defaultRange(tr store.TimeRange, days int) store.TimeRange {
	if !tr.From.IsZero() || !tr.To.IsZero() {
		return tr
	}
	today := model.DateOf(h.a.Now())
	return store.TimeRange{From: today.AddDays(-(days - 1)).Time(), To: today.AddDays(1).Time()}
}

// ---------------------------------------------------------------- 会话与审计

// me 返回当前管理员会话（路由都经过 RequireAdmin，不会为 nil）。
func me(r *http.Request) *auth.Session { return auth.AdminFrom(r.Context()) }

// audit 写一条审计日志。detail 里不要放密钥、口令等敏感内容。
func (h *handler) audit(r *http.Request, action, target string, detail any) {
	h.a.Auth.Audit(r, action, target, detail)
}

func idStr(id int64) string { return strconv.FormatInt(id, 10) }

// limit 是按「管理员 + 接口域」的限流（敏感或昂贵的操作）。
func (h *handler) limit(name string, n int, window time.Duration) func(http.Handler) http.Handler {
	return httpx.RateLimit(h.a.Cache, httpx.RateLimitOptions{
		Name: "admin-" + name, Limit: n, Window: window,
		Key: func(r *http.Request) string {
			if s := auth.AdminFrom(r.Context()); s != nil {
				return idStr(s.SubjectID)
			}
			return httpx.ClientKey(r)
		},
	})
}

// requireAny 要求管理员拥有 perms 中的任意一个（超管自动通过）。必须挂在 RequireAdmin() 之后。
func requireAny(perms ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			s := auth.AdminFrom(r.Context())
			if s == nil {
				httpx.Fail(w, r, model.Unauthorized("请先登录"))
				return
			}
			for _, p := range perms {
				if s.HasPerms(p) {
					next.ServeHTTP(w, r)
					return
				}
			}
			httpx.Fail(w, r, model.Forbidden("没有权限执行此操作"))
		})
	}
}

// notFound 把 store.ErrNotFound 换成带中文说明的 404。
func notFound(err error, msg string) error {
	if errors.Is(err, store.ErrNotFound) {
		return model.NotFound("%s", msg)
	}
	return err
}

// bindOptional 解析可以省略的 JSON 请求体：没有请求体时保持 dst 的默认值。
func bindOptional(r *http.Request, dst any) error {
	if r.ContentLength == 0 {
		return nil
	}
	return httpx.BindJSON(r, dst)
}

// pagedWith 输出带附加字段（如 summary）的列表信封。
func pagedWith(w http.ResponseWriter, items any, total int64, p store.Page, extra map[string]any) {
	p = p.Normalize()
	data := map[string]any{"items": items, "total": total, "page": p.Page, "page_size": p.Size}
	for k, v := range extra {
		data[k] = v
	}
	httpx.OK(w, data)
}

// ---------------------------------------------------------------- 名称解析

// refs 把列表里出现的各种 ID 解析成展示名称。
type refs struct {
	payTypes  map[int]model.PayType
	channels  map[int64]model.Channel
	merchants map[int64]model.Merchant
}

// loadRefs 读取支付方式、通道（数量都很少）以及给定 ID 的商户。
func (h *handler) loadRefs(ctx context.Context, merchantIDs []int64) (*refs, error) {
	rf := &refs{payTypes: map[int]model.PayType{}, channels: map[int64]model.Channel{}, merchants: map[int64]model.Merchant{}}
	pts, err := store.PayTypeList(ctx, h.a.Pool, false)
	if err != nil {
		return nil, err
	}
	for _, p := range pts {
		rf.payTypes[p.ID] = p
	}
	chs, err := store.ChannelsAll(ctx, h.a.Pool)
	if err != nil {
		return nil, err
	}
	for _, c := range chs {
		rf.channels[c.ID] = c
	}
	ids := uniqueIDs(merchantIDs)
	if len(ids) > 0 {
		ms, err := store.MerchantsByIDs(ctx, h.a.Pool, ids)
		if err != nil {
			return nil, err
		}
		for _, m := range ms {
			rf.merchants[m.ID] = m
		}
	}
	return rf, nil
}

func uniqueIDs(ids []int64) []int64 {
	seen := make(map[int64]struct{}, len(ids))
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out
}

func (rf *refs) merchantName(id int64) string {
	if id == 0 {
		return ""
	}
	if m, ok := rf.merchants[id]; ok {
		return stats.MerchantLabel(&m)
	}
	return "商户 " + idStr(id)
}

func (rf *refs) channelName(id int64) string {
	if id == 0 {
		return ""
	}
	if c, ok := rf.channels[id]; ok {
		return c.Name
	}
	return "通道 #" + idStr(id) + "（已删除）"
}

func (rf *refs) plugin(id int64) string { return rf.channels[id].Plugin }

func (rf *refs) payType(id int) (name, show string) {
	p := rf.payTypes[id]
	return p.Name, p.ShowName
}

// ---------------------------------------------------------------- CSV 导出

// maxExportRows 是单次导出的最大行数。
const maxExportRows = 100000

// csvWriter 以流式写出 CSV：带 UTF-8 BOM（Excel 直接打开不乱码），每 500 行刷新一次。
type csvWriter struct {
	w    *csv.Writer
	fl   http.Flusher
	rows int
}

// newCSV 写出下载响应头与表头行。
func newCSV(w http.ResponseWriter, filename string, header []string) *csvWriter {
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"; filename*=UTF-8''`+url.PathEscape(filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	c := &csvWriter{w: csv.NewWriter(w)}
	c.fl, _ = w.(http.Flusher)
	_ = c.w.Write(header)
	return c
}

// row 写一行；单元格经 csvSafe 处理。
func (c *csvWriter) row(cells ...string) error {
	for i, s := range cells {
		cells[i] = csvSafe(s)
	}
	if err := c.w.Write(cells); err != nil {
		return err
	}
	c.rows++
	if c.rows%500 == 0 {
		c.flush()
	}
	return c.w.Error()
}

func (c *csvWriter) flush() {
	c.w.Flush()
	if c.fl != nil {
		c.fl.Flush()
	}
}

// csvSafe 防止 CSV 公式注入：以 = + - @ 或制表符 / 回车开头的单元格前面加单引号。
func csvSafe(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '+', '-':
		// 负数金额等纯数字保持原样，方便在表格里求和
		if _, err := strconv.ParseFloat(s, 64); err == nil {
			return s
		}
		return "'" + s
	case '=', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

func csvTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(model.Location).Format("2006-01-02 15:04:05")
}

func csvTimePtr(t *time.Time) string {
	if t == nil {
		return ""
	}
	return csvTime(*t)
}

func exportName(prefix string, now time.Time) string {
	return prefix + "-" + now.In(model.Location).Format("20060102-150405") + ".csv"
}

// ---------------------------------------------------------------- 小工具

func trimPtr(s *string) *string {
	if s == nil {
		return nil
	}
	v := strings.TrimSpace(*s)
	return &v
}

func boolInt16(b bool) int16 {
	if b {
		return model.StatusOn
	}
	return model.StatusOff
}

func validStatus(v int16) bool { return v == model.StatusOff || v == model.StatusOn }
