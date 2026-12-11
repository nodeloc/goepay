package merchant

import (
	"net/http"
	"strconv"
	"time"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// 列表查询的时间范围约定：created_from / created_to，支持 RFC3339、"2006-01-02 15:04:05"、"2006-01-02"
// （后两者按 Asia/Shanghai；created_to 只给日期时含当天）。都不传时默认最近 defaultRangeDays 天，
// 保证大表查询命中 (merchant_id, created_at) 索引且扫描范围可控。
const (
	defaultRangeDays = 90
	maxRangeDays     = 366
)

// queryTimeRange 严格解析时间范围：格式不对返回 400，而不是悄悄忽略。
func queryTimeRange(r *http.Request, fromKey, toKey string) (store.TimeRange, error) {
	for _, k := range []string{fromKey, toKey} {
		if httpx.QueryString(r, k) == "" {
			continue
		}
		if _, ok := httpx.QueryTime(r, k); !ok {
			return store.TimeRange{}, model.BadRequest("时间参数 %s 格式不正确", k)
		}
	}
	tr := httpx.QueryTimeRange(r, fromKey, toKey)
	if !tr.From.IsZero() && !tr.To.IsZero() && !tr.To.After(tr.From) {
		return store.TimeRange{}, model.BadRequest("结束时间必须晚于开始时间")
	}
	return tr, nil
}

// boundedRange 给缺省的时间范围补默认值，并限制最大跨度。exact 为 true（按单号精确查询）时不补默认值。
func boundedRange(tr store.TimeRange, now time.Time, exact bool) (store.TimeRange, error) {
	if exact {
		return tr, nil
	}
	if tr.From.IsZero() {
		end := now
		if !tr.To.IsZero() {
			end = tr.To
		}
		tr.From = end.AddDate(0, 0, -defaultRangeDays)
	}
	end := now
	if !tr.To.IsZero() {
		end = tr.To
	}
	if end.Sub(tr.From) > maxRangeDays*24*time.Hour {
		return store.TimeRange{}, model.BadRequest("查询的时间跨度不能超过 %d 天", maxRangeDays)
	}
	return tr, nil
}

// queryInt16 严格解析可选的整数参数（状态等）：缺失返回 nil，非法返回 400。
func queryInt16(r *http.Request, key string) (*int16, error) {
	s := httpx.QueryString(r, key)
	if s == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(s, 10, 16)
	if err != nil {
		return nil, model.BadRequest("参数 %s 不正确", key)
	}
	v := int16(n)
	return &v, nil
}

// queryInt 严格解析可选的非负整数参数：缺失返回 0。
func queryInt(r *http.Request, key string) (int, error) {
	s := httpx.QueryString(r, key)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 || n > 1<<30 {
		return 0, model.BadRequest("参数 %s 不正确", key)
	}
	return n, nil
}

// queryAmount 严格解析可选的金额参数（元）。
func queryAmount(r *http.Request, key string) (*money.Amount, error) {
	s := httpx.QueryString(r, key)
	if s == "" {
		return nil, nil
	}
	a, err := money.Parse(s)
	if err != nil {
		return nil, model.BadRequest("金额参数 %s 格式不正确", key)
	}
	return &a, nil
}

// queryNo 读取单号类过滤参数：超长或含非法字符返回 400。
func queryNo(r *http.Request, key string) (string, error) {
	s := httpx.QueryString(r, key)
	if s == "" {
		return "", nil
	}
	if !validNo(s) {
		return "", model.BadRequest("参数 %s 不正确", key)
	}
	return s, nil
}
