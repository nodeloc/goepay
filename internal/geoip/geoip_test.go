package geoip

import (
	"encoding/binary"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// buildXDB 用 Build 生成测试数据（失败即终止测试）。
func buildXDB(t *testing.T, ver int, segs []Segment) []byte {
	t.Helper()
	b, err := Build(ver, segs)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func testDB(t *testing.T) *DB {
	t.Helper()
	v4 := buildXDB(t, ipVersion4, []Segment{
		{"0.0.0.0", "1.255.255.255", "0|0|0|内网IP|0"},
		{"192.0.2.0", "192.0.2.255", "中国|0|0|0|CN"},
		{"198.18.255.0", "198.19.0.10", "中国|香港特别行政区|0|0|CN"}, // 跨越 /16 前缀边界（RFC 2544 保留段）
		{"198.51.100.0", "198.51.100.255", "中国|广东省|深圳市|电信|CN"},
		{"203.0.113.0", "203.0.113.127", "中国|广西|南宁市|联通|CN"},
		{"203.0.113.128", "203.0.113.255", "United States|California|0|0|US"},
	})
	v6 := buildXDB(t, ipVersion6, []Segment{
		{"2001:db8::", "2001:db8:0:ffff:ffff:ffff:ffff:ffff", "中国|北京市|北京市|0|CN"},
		{"2001:db8:1::", "2001:db8:1::ffff", "中国|广州|0|0|CN"},
	})
	d, err := FromBytes(v4, v6)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestLookup(t *testing.T) {
	d := testDB(t)
	cases := []struct {
		ip   string
		code int16
		raw  string
	}{
		{"198.51.100.7", 44, "中国|广东省|深圳市|电信|CN"},
		{"198.18.255.1", 81, "中国|香港特别行政区|0|0|CN"},
		{"198.19.0.10", 81, "中国|香港特别行政区|0|0|CN"},
		{"198.19.0.11", 0, ""}, // 没有数据
		{"203.0.113.1", 45, "中国|广西|南宁市|联通|CN"},
		{"203.0.113.200", 0, "United States|California|0|0|US"},
		{"192.0.2.9", 0, "中国|0|0|0|CN"},
		{"0.1.2.3", 0, "0|0|0|内网IP|0"},
		{"::ffff:198.51.100.7", 44, "中国|广东省|深圳市|电信|CN"}, // IPv4 映射地址按 IPv4 查
		{"2001:db8::1", 11, "中国|北京市|北京市|0|CN"},
		{"2001:db8:1::1", 44, "中国|广州|0|0|CN"},
		{"2001:db8:2::1", 0, ""},
		{"not-an-ip", 0, ""},
		{"", 0, ""},
	}
	for _, c := range cases {
		if got := d.Province(c.ip); got != c.code {
			t.Errorf("Province(%q) = %d，期望 %d", c.ip, got, c.code)
		}
		if got := d.Raw(c.ip); got != c.raw {
			t.Errorf("Raw(%q) = %q，期望 %q", c.ip, got, c.raw)
		}
	}
	r := d.Lookup("198.51.100.7")
	if r != (Region{Country: "中国", Province: "广东省", City: "深圳市", ISP: "电信"}) {
		t.Fatalf("Lookup 结果不符：%+v", r)
	}
	if r := d.Lookup("192.0.2.9"); r.Province != "" || r.Country != "中国" {
		t.Fatalf("缺失字段应为空串：%+v", r)
	}
}

func TestNilAndPartialDB(t *testing.T) {
	var d *DB
	if d.Province("198.51.100.7") != 0 || d.Raw("198.51.100.7") != "" || d.Status() != (Status{}) {
		t.Fatal("nil DB 应一律返回未知")
	}
	v4 := buildXDB(t, ipVersion4, []Segment{{"198.51.100.0", "198.51.100.255", "中国|上海市|上海市|0|CN"}})
	d, err := FromBytes(v4, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Province("198.51.100.1") != 31 || d.Province("2001:db8::1") != 0 {
		t.Fatal("只载入 IPv4 时 IPv6 应为未知")
	}
	if s := d.Status(); !s.V4Loaded || s.V6Loaded {
		t.Fatalf("Status 不符：%+v", s)
	}
}

func TestParseRejectsBadFiles(t *testing.T) {
	v4 := buildXDB(t, ipVersion4, []Segment{{"198.51.100.0", "198.51.100.255", "中国|上海市|0|0|CN"}})
	if _, err := FromBytes(nil, v4); err == nil {
		t.Fatal("IPv4 文件当作 IPv6 载入应失败")
	}
	if _, err := FromBytes(v4[:1000], nil); err == nil {
		t.Fatal("截断的文件应失败")
	}
	bad := append([]byte(nil), v4...)
	binary.LittleEndian.PutUint16(bad[0:], 9)
	if _, err := FromBytes(bad, nil); err == nil {
		t.Fatal("未知结构版本应失败")
	}
	bad = append([]byte(nil), v4...)
	binary.LittleEndian.PutUint32(bad[12:], uint32(len(bad))+100)
	if _, err := FromBytes(bad, nil); err == nil {
		t.Fatal("越界的段索引应失败")
	}
	// 地域偏移越界：查询返回空串而不是 panic
	bad = append([]byte(nil), v4...)
	segEnd := binary.LittleEndian.Uint32(bad[12:])
	binary.LittleEndian.PutUint32(bad[segEnd+4+4+2:], uint32(len(bad))+10)
	d, err := FromBytes(bad, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d.Raw("198.51.100.1") != "" {
		t.Fatal("损坏的地域偏移应返回空串")
	}
}

func TestBuildValidates(t *testing.T) {
	bad := [][]Segment{
		nil,
		{{"198.51.100.9", "198.51.100.1", "中国|上海市|0|0|CN"}},                             // 起止颠倒
		{{"198.51.100.0", "198.51.100.9", "a"}, {"198.51.100.5", "198.51.100.20", "b"}}, // 重叠
		{{"2001:db8::1", "2001:db8::2", "中国|上海市|0|0|CN"}},                               // IPv6 地址放进 IPv4 库
		{{"198.51.100.0", "198.51.100.9", ""}},                                          // 空地域
	}
	for i, segs := range bad {
		if _, err := Build(ipVersion4, segs); err == nil {
			t.Errorf("第 %d 组应被拒绝", i)
		}
	}
	if _, err := Build(5, []Segment{{"198.51.100.0", "198.51.100.9", "x"}}); err == nil {
		t.Error("非法 IP 版本应被拒绝")
	}
}

func TestOpenDegrades(t *testing.T) {
	dir := t.TempDir()
	logger := slog.New(slog.DiscardHandler)
	d := Open(filepath.Join(dir, "missing_v4.xdb"), "", logger)
	if d.Status() != (Status{}) || d.Province("198.51.100.1") != 0 {
		t.Fatal("文件缺失时应降级为未知")
	}
	junk := filepath.Join(dir, "junk.xdb")
	if err := os.WriteFile(junk, []byte("not an xdb"), 0o600); err != nil {
		t.Fatal(err)
	}
	if Open(junk, junk, logger).Status() != (Status{}) {
		t.Fatal("无效文件应降级为未知")
	}
	good := filepath.Join(dir, "v4.xdb")
	if err := os.WriteFile(good, buildXDB(t, ipVersion4, []Segment{{"198.51.100.0", "198.51.100.255", "中国|浙江省|0|0|CN"}}), 0o600); err != nil {
		t.Fatal(err)
	}
	if d := Open(good, "", logger); d.Province("198.51.100.1") != 33 {
		t.Fatal("应能从文件载入")
	}
}

func TestConcurrentLookup(t *testing.T) {
	d := testDB(t)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				if d.Province("198.51.100.7") != 44 || d.Province("2001:db8::1") != 11 {
					t.Error("并发查询结果不一致")
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestProvinceCode(t *testing.T) {
	cases := map[string]int16{
		"北京市": 11, "北京": 11, "内蒙古": 15, "内蒙古自治区": 15, "黑龙江省": 23, "广西壮族自治区": 45, "宁夏回族自治区": 64,
		"新疆维吾尔自治区": 65, "西藏自治区": 54, "台湾省": 71, "香港特别行政区": 81, "澳门特别行政区": 82, "山西省": 14, "陕西省": 61,
		"重庆市": 50, "广州": 44, "广州市": 44, "Hong Kong": 81,
		"": 0, "0": 0, "深": 0, "California": 0, "省": 0,
	}
	for name, want := range cases {
		if got := ProvinceCode(name); got != want {
			t.Errorf("ProvinceCode(%q) = %d，期望 %d", name, got, want)
		}
	}
	if len(Provinces()) != 34 {
		t.Fatalf("省级行政区应为 34 个，实际 %d", len(Provinces()))
	}
	for _, p := range Provinces() {
		if ProvinceCode(p.Name) != p.Code || ProvinceName(p.Code) != p.Name || !ValidProvince(p.Code) {
			t.Errorf("省份 %d %s 映射不一致", p.Code, p.Name)
		}
	}
	if ProvinceName(0) != "未知" || ProvinceName(99) != "未知" || !ValidProvince(0) || ValidProvince(99) {
		t.Fatal("未知代码处理不符")
	}
}

// TestRealData 在本地下载了官方数据文件（make ipdb）时做一次冒烟检查；没有文件时跳过。
func TestRealData(t *testing.T) {
	v4 := os.Getenv("GOEPAY_IP2REGION_V4")
	if v4 == "" {
		v4 = filepath.Join("..", "..", "data", "ip2region_v4.xdb")
	}
	v6 := os.Getenv("GOEPAY_IP2REGION_V6")
	if v6 == "" {
		v6 = filepath.Join("..", "..", "data", "ip2region_v6.xdb")
	}
	if _, err := os.Stat(v4); err != nil {
		t.Skip("没有本地 ip2region 数据文件，跳过")
	}
	d := Open(v4, v6, slog.New(slog.DiscardHandler))
	if !d.Status().V4Loaded {
		t.Fatal("官方 IPv4 数据文件载入失败")
	}
	// 文档专用地址段不属于任何省份；只校验查询不出错、结果可解析
	for _, ip := range []string{"192.0.2.1", "198.51.100.1", "203.0.113.1", "2001:db8::1"} {
		_ = d.Lookup(ip)
		if c := d.Province(ip); !ValidProvince(c) {
			t.Errorf("Province(%q) 返回了无效代码 %d", ip, c)
		}
	}
}
