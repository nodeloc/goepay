package geoip

import "strings"

// Province 是一个省级行政区：GB/T 2260 两位代码与简称。
type Province struct {
	Code int16  `json:"code"`
	Name string `json:"name"`
}

// Unknown 是未知省份（境外、内网或查不到）的代码。
const Unknown int16 = 0

// provinces 按 GB/T 2260 代码升序列出 34 个省级行政区。
var provinces = []Province{
	{11, "北京"}, {12, "天津"}, {13, "河北"}, {14, "山西"}, {15, "内蒙古"},
	{21, "辽宁"}, {22, "吉林"}, {23, "黑龙江"},
	{31, "上海"}, {32, "江苏"}, {33, "浙江"}, {34, "安徽"}, {35, "福建"}, {36, "江西"}, {37, "山东"},
	{41, "河南"}, {42, "湖北"}, {43, "湖南"}, {44, "广东"}, {45, "广西"}, {46, "海南"},
	{50, "重庆"}, {51, "四川"}, {52, "贵州"}, {53, "云南"}, {54, "西藏"},
	{61, "陕西"}, {62, "甘肃"}, {63, "青海"}, {64, "宁夏"}, {65, "新疆"},
	{71, "台湾"}, {81, "香港"}, {82, "澳门"},
}

var (
	byCode = map[int16]string{}
	byName = map[string]int16{}
)

// aliases 是数据里偶见的、写在省份位置上的城市名，以及英文名。
var aliases = map[string]int16{
	"广州": 44, "深圳": 44, "武汉": 42, "成都": 51, "杭州": 33, "南京": 32,
	"Hong Kong": 81, "Macau": 82, "Macao": 82, "Taiwan": 71,
}

// 省级名称的后缀（长的在前）。
var suffixes = []string{"维吾尔自治区", "壮族自治区", "回族自治区", "特别行政区", "自治区", "省", "市"}

func init() {
	for _, p := range provinces {
		byCode[p.Code] = p.Name
		byName[p.Name] = p.Code
	}
	for k, v := range aliases {
		byName[k] = v
	}
}

// Provinces 返回全部省级行政区（不含「未知」），按代码升序。
func Provinces() []Province {
	out := make([]Province, len(provinces))
	copy(out, provinces)
	return out
}

// ProvinceName 返回代码对应的简称；0 或不认识的代码返回「未知」。
func ProvinceName(code int16) string {
	if n, ok := byCode[code]; ok {
		return n
	}
	return "未知"
}

// ValidProvince 报告 code 是否是已知的省份代码或 0（未知）。
func ValidProvince(code int16) bool {
	_, ok := byCode[code]
	return ok || code == Unknown
}

// ProvinceCode 把省份名称（全称或简称，如「广东省」「广西壮族自治区」「香港特别行政区」「北京」）映射为代码；
// 不认识时返回 0。
func ProvinceCode(name string) int16 {
	name = strings.TrimSpace(name)
	if name == "" || name == "0" {
		return Unknown
	}
	if c, ok := byName[name]; ok {
		return c
	}
	for _, s := range suffixes {
		if base, ok := strings.CutSuffix(name, s); ok && base != "" {
			if c, ok := byName[base]; ok {
				return c
			}
		}
	}
	return Unknown
}
