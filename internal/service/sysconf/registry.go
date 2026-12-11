package sysconf

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// Type 是配置项的值类型，决定校验方式与后台表单控件。
type Type string

const (
	TypeString Type = "string" // 单行文本
	TypeText   Type = "text"   // 多行文本
	TypeInt    Type = "int"    // 整数
	TypeBool   Type = "bool"   // 开关，存 "1" / "0"
	TypeAmount Type = "amount" // 金额，存元字符串 "10.00"
	TypeBP     Type = "bp"     // 费率，存百分比字符串 "0.50"（= 50bp）
	TypeSelect Type = "select" // 单选，取值见 Options
)

// Option 是 select 类型的可选值。
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Def 是一个配置项的定义。后台「系统设置」页按 Group 分组、按注册顺序渲染。
type Def struct {
	Key     string   `json:"key"`
	Group   string   `json:"group"`             // 分组中文名
	Title   string   `json:"title"`             // 中文标题
	Type    Type     `json:"type"`              //
	Default string   `json:"default"`           // 默认值（存储格式）
	Note    string   `json:"note,omitempty"`    // 中文说明
	Options []Option `json:"options,omitempty"` // TypeSelect 的选项
	Secret  bool     `json:"secret"`            // 密文落库，接口不回显
	Hidden  bool     `json:"hidden"`            // 不在设置页展示（由专门的功能维护，如平台密钥对）
	// SuperOnly 只有超级管理员可以修改（追加字段）。用于与密钥成对使用的地址 / 账号 / 公钥类配置：
	// 普通管理员若能改它们（如把 SMTP 服务器、Telegram API 地址指向自己的服务器，或替换支付宝网关与公钥），
	// 就能间接截获或绕过只有超级管理员才能查看的密钥。Secret 项本身也只有超级管理员可以修改。
	SuperOnly bool   `json:"super_only,omitempty"`
	Min       *int64 `json:"min,omitempty"` // TypeInt 的下限
	Max       *int64 `json:"max,omitempty"` // TypeInt 的上限

	// Check 可选（追加字段）：类型校验通过之后对非空值再做的格式校验；返回的错误消息会直接展示给管理员。
	Check func(v string) error `json:"-"`
}

var (
	regMu  sync.RWMutex
	defs   []Def
	defIdx = map[string]int{}
)

// Register 追加配置项定义（在各功能模块自己的文件的 init 中调用）；重复的 Key 会 panic。
func Register(ds ...Def) {
	regMu.Lock()
	defer regMu.Unlock()
	for _, d := range ds {
		if d.Key == "" || d.Type == "" {
			panic("sysconf: 配置项必须有 Key 与 Type")
		}
		if _, dup := defIdx[d.Key]; dup {
			panic("sysconf: 重复的配置项 " + d.Key)
		}
		if d.Default != "" {
			norm, err := normalize(d, d.Default)
			if err != nil {
				panic(fmt.Sprintf("sysconf: 配置项 %s 的默认值无效：%v", d.Key, err))
			}
			d.Default = norm
		}
		defIdx[d.Key] = len(defs)
		defs = append(defs, d)
	}
}

// Defs 返回全部配置项定义（按注册顺序）。
func Defs() []Def {
	regMu.RLock()
	defer regMu.RUnlock()
	return slices.Clone(defs)
}

// Lookup 查找配置项定义。
func Lookup(key string) (Def, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	i, ok := defIdx[key]
	if !ok {
		return Def{}, false
	}
	return defs[i], true
}

// normalize 按类型校验并规整一个待保存的值；错误消息可直接展示。
func normalize(d Def, v string) (string, error) {
	if d.Type != TypeText {
		v = strings.TrimSpace(v)
	}
	if v == "" {
		return "", nil // 空值 = 未设置，读取时回落默认值
	}
	if d.Check != nil {
		if err := d.Check(v); err != nil {
			return "", err
		}
	}
	switch d.Type {
	case TypeInt:
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return "", model.BadRequest("「%s」必须是整数", d.Title)
		}
		if d.Min != nil && n < *d.Min {
			return "", model.BadRequest("「%s」不能小于 %d", d.Title, *d.Min)
		}
		if d.Max != nil && n > *d.Max {
			return "", model.BadRequest("「%s」不能大于 %d", d.Title, *d.Max)
		}
		return strconv.FormatInt(n, 10), nil
	case TypeBool:
		switch strings.ToLower(v) {
		case "1", "true", "on", "yes":
			return "1", nil
		case "0", "false", "off", "no":
			return "0", nil
		}
		return "", model.BadRequest("「%s」必须是开或关", d.Title)
	case TypeAmount:
		a, err := money.Parse(v)
		if err != nil {
			return "", model.BadRequest("「%s」金额格式不正确", d.Title)
		}
		return a.String(), nil
	case TypeBP:
		bp, err := money.ParseBP(v)
		if err != nil {
			return "", model.BadRequest("「%s」费率格式不正确（0~100，最多两位小数）", d.Title)
		}
		return bp.String(), nil
	case TypeSelect:
		for _, o := range d.Options {
			if o.Value == v {
				return v, nil
			}
		}
		return "", model.BadRequest("「%s」取值无效", d.Title)
	case TypeString:
		if strings.ContainsAny(v, "\r\n") {
			return "", model.BadRequest("「%s」不能包含换行", d.Title)
		}
		if len(v) > 2000 {
			return "", model.BadRequest("「%s」过长", d.Title)
		}
		return v, nil
	case TypeText:
		if len(v) > 100_000 {
			return "", model.BadRequest("「%s」过长", d.Title)
		}
		return v, nil
	}
	return "", model.BadRequest("「%s」类型未知", d.Title)
}

func i64(n int64) *int64 { return &n }
