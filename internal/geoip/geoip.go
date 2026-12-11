// Package geoip 用 ip2region 的 xdb 离线库查询 IP 归属地，并把省份映射为 GB/T 2260 的省级两位代码（订单的 province 列）。
//
// 数据文件不随仓库分发（`make ipdb` 从 ip2region 官方仓库下载，见 docs/deploy.md）。IPv4 与 IPv6 各一个文件，
// 启动时整库读入内存，之后只读、无锁并发查询；文件缺失或损坏时对应的地址族一律返回「未知」（0），不影响下单。
//
// 没有使用官方 Go binding：它没有发布版本号（只能依赖伪版本），且整库缓存模式下的 Search 会写共享计数器，
// 并发调用存在数据竞争。xdb 的查询逻辑很短，这里按文件格式独立实现（见 xdb.go）。
package geoip

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/netip"
	"os"
	"strings"
)

// Region 是一条归属地记录（字段来自 xdb 的地域字符串，缺失的字段为空串）。
type Region struct {
	Country  string `json:"country"`
	Province string `json:"province"`
	City     string `json:"city"`
	ISP      string `json:"isp"`
}

// DB 是 IPv4 / IPv6 两个 xdb 的内存副本。零值与 nil 都可用（一律返回未知）。
type DB struct {
	v4 *xdb
	v6 *xdb
}

// Status 描述数据文件的载入情况（系统信息页展示用）。
type Status struct {
	V4Loaded bool `json:"v4_loaded"`
	V6Loaded bool `json:"v6_loaded"`
}

// Open 读取 v4Path / v6Path 两个 xdb 文件（路径为空表示不启用该地址族）。
// 文件不存在时该地址族降级为未知并记 INFO 日志；文件存在但无法解析时记 WARN 日志，同样降级。不会返回错误。
func Open(v4Path, v6Path string, logger *slog.Logger) *DB {
	if logger == nil {
		logger = slog.Default()
	}
	d := &DB{}
	load := func(path string, ver int) *xdb {
		if path == "" {
			return nil
		}
		buf, err := os.ReadFile(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				logger.Info(fmt.Sprintf("geoip: 未找到 IPv%d 归属地数据文件，订单省份将记为未知（可执行 make ipdb 下载）", ver), "path", path)
			} else {
				logger.Warn(fmt.Sprintf("geoip: 读取 IPv%d 归属地数据文件失败，订单省份将记为未知", ver), "path", path, "err", err)
			}
			return nil
		}
		x, err := parseXDB(buf, ver)
		if err != nil {
			logger.Warn(fmt.Sprintf("geoip: IPv%d 归属地数据文件无效，订单省份将记为未知", ver), "path", path, "err", err)
			return nil
		}
		logger.Info(fmt.Sprintf("geoip: 已载入 IPv%d 归属地数据", ver), "path", path, "bytes", len(buf))
		return x
	}
	d.v4 = load(v4Path, ipVersion4)
	d.v6 = load(v6Path, ipVersion6)
	return d
}

// FromBytes 用内存中的 xdb 内容构造 DB（测试与嵌入场景用）；某个参数为 nil 表示不启用该地址族。
func FromBytes(v4, v6 []byte) (*DB, error) {
	d := &DB{}
	var err error
	if v4 != nil {
		if d.v4, err = parseXDB(v4, ipVersion4); err != nil {
			return nil, fmt.Errorf("geoip: IPv4 数据无效：%w", err)
		}
	}
	if v6 != nil {
		if d.v6, err = parseXDB(v6, ipVersion6); err != nil {
			return nil, fmt.Errorf("geoip: IPv6 数据无效：%w", err)
		}
	}
	return d, nil
}

// Status 返回数据文件的载入情况。
func (d *DB) Status() Status {
	if d == nil {
		return Status{}
	}
	return Status{V4Loaded: d.v4 != nil, V6Loaded: d.v6 != nil}
}

// Raw 返回 ip 的原始地域字符串；地址无效、数据未载入或没有命中时返回空串。
func (d *DB) Raw(ip string) string {
	if d == nil {
		return ""
	}
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return ""
	}
	b, v4 := addrBytes(a)
	x := d.v6
	if v4 {
		x = d.v4
	}
	if x == nil {
		return ""
	}
	return x.search(b)
}

// Lookup 返回 ip 的归属地；查不到时返回零值。
func (d *DB) Lookup(ip string) Region {
	return parseRegion(d.Raw(ip))
}

// Province 返回 ip 所在省份的 GB/T 2260 两位代码；境外地址、内网地址或查不到时返回 0（未知）。
func (d *DB) Province(ip string) int16 {
	return provinceOfRegion(d.Raw(ip))
}

// parseRegion 解析地域字符串。官方数据的格式为「国家|省份|城市|ISP|国家代码」，缺失的字段写作 "0"。
func parseRegion(s string) Region {
	if s == "" {
		return Region{}
	}
	f := strings.Split(s, string(regionSeparator))
	get := func(i int) string {
		if i >= len(f) || f[i] == "0" {
			return ""
		}
		return f[i]
	}
	return Region{Country: get(0), Province: get(1), City: get(2), ISP: get(3)}
}

// provinceOfRegion 从地域字符串里取出省份代码。
//
// 依次尝试省份字段与城市字段（个别数据把城市填在省份位置，如「广州」），再看国家字段
// （部分数据源把港澳台写在国家位置）。都不认识时返回 0。
func provinceOfRegion(s string) int16 {
	if s == "" {
		return 0
	}
	f := strings.Split(s, string(regionSeparator))
	country := f[0]
	if country == "中国" || country == "China" {
		for i := 1; i < len(f) && i <= 2; i++ {
			if c := ProvinceCode(f[i]); c != 0 {
				return c
			}
		}
		return 0
	}
	return ProvinceCode(country)
}
