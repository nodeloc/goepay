package model

import (
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// Location 是业务时区（Asia/Shanghai，无夏令时）。「今天」「按日统计」「日限额」都以它为准。
var Location = time.FixedZone("Asia/Shanghai", 8*3600)

// DateLayout 是日期的文本格式。
const DateLayout = "2006-01-02"

// Date 对应 PostgreSQL 的 DATE 列（无时区的日历日）。JSON 为 "2006-01-02"。
type Date struct {
	Year  int
	Month time.Month
	Day   int
}

// DateOf 返回时刻 t 在业务时区所属的日期。
func DateOf(t time.Time) Date {
	y, m, d := t.In(Location).Date()
	return Date{Year: y, Month: m, Day: d}
}

// ParseDate 解析 "2006-01-02"。
func ParseDate(s string) (Date, error) {
	t, err := time.Parse(DateLayout, s)
	if err != nil {
		return Date{}, errors.New("日期格式不正确，应为 YYYY-MM-DD")
	}
	return Date{Year: t.Year(), Month: t.Month(), Day: t.Day()}, nil
}

// IsZero 是否零值。
func (d Date) IsZero() bool { return d == Date{} }

// Time 返回该日在业务时区的 00:00:00。
func (d Date) Time() time.Time {
	return time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, Location)
}

// AddDays 返回 n 天之后（n 可为负）的日期。
func (d Date) AddDays(n int) Date {
	t := time.Date(d.Year, d.Month, d.Day+n, 0, 0, 0, 0, time.UTC)
	return Date{Year: t.Year(), Month: t.Month(), Day: t.Day()}
}

// Before 判断 d 是否早于 o。
func (d Date) Before(o Date) bool {
	if d.Year != o.Year {
		return d.Year < o.Year
	}
	if d.Month != o.Month {
		return d.Month < o.Month
	}
	return d.Day < o.Day
}

func (d Date) String() string {
	if d.IsZero() {
		return ""
	}
	return time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, time.UTC).Format(DateLayout)
}

func (d Date) MarshalJSON() ([]byte, error) {
	return []byte(`"` + d.String() + `"`), nil
}

func (d *Date) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		*d = Date{}
		return nil
	}
	v, err := ParseDate(s)
	if err != nil {
		return err
	}
	*d = v
	return nil
}

// ScanDate 实现 pgtype.DateScanner。
func (d *Date) ScanDate(v pgtype.Date) error {
	if !v.Valid {
		*d = Date{}
		return nil
	}
	if v.InfinityModifier != pgtype.Finite {
		return errors.New("model: 不支持 infinity 日期")
	}
	*d = Date{Year: v.Time.Year(), Month: v.Time.Month(), Day: v.Time.Day()}
	return nil
}

// DateValue 实现 pgtype.DateValuer。零值写入 NULL。
func (d Date) DateValue() (pgtype.Date, error) {
	if d.IsZero() {
		return pgtype.Date{}, nil
	}
	return pgtype.Date{Time: time.Date(d.Year, d.Month, d.Day, 0, 0, 0, 0, time.UTC), Valid: true}, nil
}
