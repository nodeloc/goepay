package geoip

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
)

// xdb 文件布局（ip2region 结构 2.0 / 3.0，全部整数为小端序）：
//
//	[0, 256)            头部：结构版本 u16、索引策略 u16、生成时间 u32、段索引起止偏移 u32 × 2、
//	                    IP 版本 u16（仅 3.0：4 或 6）、运行时指针字节数 u16（仅 3.0）
//	[256, 256+512KiB)   向量索引：按 IP 的前两个字节定位，256 × 256 项，每项为段索引区间的起止偏移 u32 × 2
//	...                 地域字符串（UTF-8，形如「国家|省份|城市|ISP|国家代码」）
//	[start, end]        段索引：按 IP 升序排列的定长记录 {起始 IP, 结束 IP, 地域长度 u16, 地域偏移 u32}
//
// IPv4 的段索引记录为 14 字节，起止 IP 是小端序的 uint32；IPv6 为 38 字节，起止 IP 是按网络字节序存放的 16 字节。
const (
	headerLen        = 256
	vectorRows       = 256
	vectorCols       = 256
	vectorEntryLen   = 8
	vectorIndexLen   = vectorRows * vectorCols * vectorEntryLen
	minFileLen       = headerLen + vectorIndexLen
	structure20      = 2 // 早期只支持 IPv4 的结构
	structure30      = 3 // 支持 IPv6 之后的结构
	segmentLenIPv4   = 4 + 4 + 2 + 4
	segmentLenIPv6   = 16 + 16 + 2 + 4
	maxRegionLen     = 1024 // 单条地域字符串的合理上限，超出视为文件损坏
	ipVersion4       = 4
	ipVersion6       = 6
	ipv4AddrLen      = 4
	ipv6AddrLen      = 16
	regionSeparator  = '|'
	vectorIndexStart = headerLen
)

// xdb 是一个完整载入内存的 xdb 文件。载入后只读，可并发查询。
type xdb struct {
	buf      []byte
	addrLen  int // 4 或 16
	segLen   int // 段索引记录长度
	created  uint32
	segStart uint32
	segEnd   uint32
}

// parseXDB 校验并包装一个 xdb 文件的内容。want 为期望的 IP 版本（4 或 6）。
func parseXDB(buf []byte, want int) (*xdb, error) {
	if len(buf) < minFileLen {
		return nil, errors.New("文件过短，不是有效的 xdb")
	}
	ver := binary.LittleEndian.Uint16(buf[0:])
	ipVer := ipVersion4
	switch ver {
	case structure20:
	case structure30:
		ipVer = int(binary.LittleEndian.Uint16(buf[16:]))
	default:
		return nil, fmt.Errorf("不支持的 xdb 结构版本 %d", ver)
	}
	if ipVer != want {
		return nil, fmt.Errorf("xdb 的 IP 版本是 IPv%d，期望 IPv%d", ipVer, want)
	}
	x := &xdb{
		buf:      buf,
		created:  binary.LittleEndian.Uint32(buf[4:]),
		segStart: binary.LittleEndian.Uint32(buf[8:]),
		segEnd:   binary.LittleEndian.Uint32(buf[12:]),
	}
	if ipVer == ipVersion4 {
		x.addrLen, x.segLen = ipv4AddrLen, segmentLenIPv4
	} else {
		x.addrLen, x.segLen = ipv6AddrLen, segmentLenIPv6
	}
	if x.segStart < minFileLen || x.segEnd < x.segStart || int(x.segEnd)+x.segLen > len(buf) ||
		(x.segEnd-x.segStart)%uint32(x.segLen) != 0 {
		return nil, errors.New("xdb 段索引范围无效")
	}
	return x, nil
}

// search 返回 addr 所在网段的地域字符串；没有命中或数据缺失时返回空串。addr 的长度必须等于 x.addrLen。
func (x *xdb) search(addr []byte) string {
	vi := vectorIndexStart + (int(addr[0])*vectorCols+int(addr[1]))*vectorEntryLen
	lo := binary.LittleEndian.Uint32(x.buf[vi:])
	hi := binary.LittleEndian.Uint32(x.buf[vi+4:])
	seg := uint32(x.segLen)
	// 官方生成器写入的结束偏移指向该前缀最后一条记录的下一条（最后一个前缀即文件末尾），这里按「至多到 segEnd」截断，
	// 兼容「指向最后一条记录本身」的写法。
	if lo == 0 || hi == 0 || hi < lo || lo < x.segStart || lo > x.segEnd || hi > x.segEnd+seg {
		return "" // 该前缀没有数据
	}
	l, h := 0, int((hi-lo)/seg)
	if lo+uint32(h)*seg > x.segEnd {
		h--
	}
	for l <= h {
		m := (l + h) / 2
		p := int(lo) + m*x.segLen
		rec := x.buf[p : p+x.segLen]
		n := x.addrLen
		if x.cmp(addr, rec[:n]) < 0 {
			h = m - 1
			continue
		}
		if x.cmp(addr, rec[n:2*n]) > 0 {
			l = m + 1
			continue
		}
		dlen := int(binary.LittleEndian.Uint16(rec[2*n:]))
		dptr := int(binary.LittleEndian.Uint32(rec[2*n+2:]))
		if dlen == 0 || dlen > maxRegionLen || dptr < minFileLen || dptr+dlen > len(x.buf) {
			return ""
		}
		return string(x.buf[dptr : dptr+dlen])
	}
	return ""
}

// cmp 比较查询地址（网络字节序）与段索引里存放的地址：IPv4 存为小端序 uint32，IPv6 存为网络字节序。
func (x *xdb) cmp(addr, stored []byte) int {
	if x.addrLen == ipv4AddrLen {
		a := binary.BigEndian.Uint32(addr)
		b := binary.LittleEndian.Uint32(stored)
		switch {
		case a < b:
			return -1
		case a > b:
			return 1
		}
		return 0
	}
	return bytes.Compare(addr, stored)
}

// addrBytes 把地址转成查询用的字节序列；IPv4 映射的 IPv6 地址（::ffff:a.b.c.d）按 IPv4 处理。
func addrBytes(a netip.Addr) (b []byte, v4 bool) {
	a = a.Unmap()
	if a.Is4() {
		x := a.As4()
		return x[:], true
	}
	x := a.As16()
	return x[:], false
}
