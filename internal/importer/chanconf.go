package importer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
)

// pluginKeyMap 描述易支付某个支付插件的通道参数如何对应到 GoePay 同名插件的参数。
// 没有列出的 key：与目标插件参数同名的原样带入，其余算作无法映射。
type pluginKeyMap struct {
	Rename map[string]string // 源 key → 目标 key（值原样带入）
	Files  map[string]string // 源 key（证书目录下的文件名）→ 目标 key（文件内容）
	Ignore map[string]bool   // 源里存在、GoePay 不需要的 key（不算无法映射）
}

// pluginKeyMaps 以 GoePay 的插件名为键。
var pluginKeyMaps = map[string]pluginKeyMap{
	// 支付宝官方：证书模式下易支付保存的是证书文件名，GoePay 直接保存证书内容
	"alipay": {Files: map[string]string{
		"app_cert_path":    "app_cert",
		"alipay_cert_path": "alipay_cert",
		"root_cert_path":   "root_cert",
	}},
	// 微信官方（APIv2）：API 证书同样由文件名改为内容
	"wxpay": {Files: map[string]string{
		"sslcert_path": "sslcert",
		"sslkey_path":  "sslkey",
	}},
	// 易支付上游对接：参数名不同；是否使用 mapi 接口由 GoePay 自动判断
	"epay": {
		Rename: map[string]string{"appurl": "apiurl", "appid": "pid", "appkey": "key"},
		Ignore: map[string]bool{"appswitch": true},
	},
	// BEpusdt（易支付的 bepusdt 插件）：接口地址与对接令牌的参数名不同，其余（收款地址、超时、汇率、法币）同名带入
	"bepusdt": {
		Rename: map[string]string{"appurl": "apiurl", "appkey": "token"},
	},
}

// legacyChannelColumns 是很早期的易支付把通道参数直接放在列里的那几个字段（没有 config JSON 时回退使用）。
var legacyChannelColumns = []string{"appid", "appkey", "appsecret", "appurl", "appmchid"}

// certReader 按文件名读取证书内容。
type certReader func(name string) (string, error)

// errNoCertDir 表示没有提供证书目录。
var errNoCertDir = errors.New("未提供证书目录")

// maxCertSize 限制单个证书文件的大小，避免误把大文件读进配置。
const maxCertSize = 64 << 10

// dirCertReader 返回从 dir 读取证书的函数；文件名不允许带路径（防止配置里的值逃出证书目录）。
func dirCertReader(dir string) certReader {
	return func(name string) (string, error) {
		if dir == "" {
			return "", errNoCertDir
		}
		name = strings.TrimSpace(name)
		if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
			return "", errors.New("证书文件名不合法")
		}
		p := filepath.Join(dir, name)
		st, err := os.Stat(p)
		if err != nil {
			return "", errors.New("证书文件不存在或无法读取")
		}
		if !st.Mode().IsRegular() || st.Size() > maxCertSize {
			return "", errors.New("证书文件不是普通文件或过大")
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return "", errors.New("证书文件不存在或无法读取")
		}
		return string(b), nil
	}
}

// decodeChannelConfig 把源通道的 config JSON 解成 key → 文本。值可能是字符串、数字或布尔。
func decodeChannelConfig(raw string) (map[string]string, error) {
	out := map[string]string{}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "[]" {
		return out, nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, errors.New("通道参数不是合法的 JSON 对象")
	}
	for k, v := range m {
		switch tv := v.(type) {
		case nil:
			out[k] = ""
		case string:
			out[k] = tv
		case bool:
			if tv {
				out[k] = "1"
			} else {
				out[k] = "0"
			}
		case float64:
			out[k] = strconv.FormatFloat(tv, 'f', -1, 64)
		default:
			b, _ := json.Marshal(tv)
			out[k] = string(b)
		}
	}
	return out, nil
}

// channelConfigResult 是通道参数的映射结果。Notes 与 Unmapped 只包含参数名，不包含参数值。
type channelConfigResult struct {
	Config   map[string]string
	Unmapped []string // 无法映射的源参数名（有值的）
	Missing  []string // 目标插件必填但没有值的参数名
	Notes    []string
}

// mapChannelConfig 把源通道参数映射为目标插件的参数。
//
// info 为 nil 表示 GoePay 没有这个插件：参数原样保留（仍会加密落库），由调用方把通道置为关闭。
func mapChannelConfig(src map[string]string, info *channel.Info, readCert certReader) channelConfigResult {
	res := channelConfigResult{Config: map[string]string{}}
	if info == nil {
		for k, v := range src {
			res.Config[k] = v
		}
		return res
	}
	km := pluginKeyMaps[info.Name]
	inputs := map[string]channel.Input{}
	for _, in := range info.Inputs {
		inputs[in.Key] = in
	}
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := src[k]
		switch {
		case km.Files[k] != "":
			target := km.Files[k]
			if strings.TrimSpace(v) == "" {
				continue
			}
			content, err := readCert(v)
			switch {
			case errors.Is(err, errNoCertDir):
				res.Notes = append(res.Notes, fmt.Sprintf("参数 %s 指向证书文件，但没有提供 --cert-dir：%s 未带入，需在后台补填", k, target))
			case err != nil:
				res.Notes = append(res.Notes, fmt.Sprintf("参数 %s 指向的证书文件读取失败（%v）：%s 未带入，需在后台补填", k, err, target))
			default:
				res.Config[target] = content
			}
		case km.Rename[k] != "":
			res.Config[km.Rename[k]] = v
		case km.Ignore[k]:
		default:
			if _, ok := inputs[k]; ok {
				res.Config[k] = v
			} else if strings.TrimSpace(v) != "" {
				res.Unmapped = append(res.Unmapped, k)
			}
		}
	}
	// 必填项检查：尊重 ShowIf（形如 "sign_type=1"，被引用的参数缺省时取其默认值）
	for _, in := range info.Inputs {
		if !in.Required || strings.TrimSpace(res.Config[in.Key]) != "" {
			continue
		}
		if in.Default != "" {
			// 有默认值的必填项：源数据没写就落默认值，与后台表单的行为一致
			res.Config[in.Key] = in.Default
			continue
		}
		if in.ShowIf != "" {
			refKey, refVal, _ := strings.Cut(in.ShowIf, "=")
			cur, ok := res.Config[refKey]
			if !ok || cur == "" {
				cur = inputs[refKey].Default
			}
			if cur != refVal {
				continue
			}
		}
		res.Missing = append(res.Missing, in.Key)
	}
	return res
}

// filterAppTypes 只保留目标插件认识的子产品编号，返回保留项与被丢弃项。info 为 nil 时原样保留。
func filterAppTypes(src []string, info *channel.Info) (kept, dropped []string) {
	kept = []string{}
	if info == nil || len(info.AppTypes) == 0 {
		return append(kept, src...), nil
	}
	known := map[string]bool{}
	for _, a := range info.AppTypes {
		known[a.Value] = true
	}
	for _, a := range src {
		if known[a] {
			kept = append(kept, a)
		} else {
			dropped = append(dropped, a)
		}
	}
	return kept, dropped
}
