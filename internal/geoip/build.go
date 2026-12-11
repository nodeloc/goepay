package geoip

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
)

// Segment 是生成 xdb 时的一个网段（闭区间）与它的地域字符串。
type Segment struct {
	From, To string // IP 地址文本
	Region   string // 如「中国|广东省|深圳市|电信|CN」
}

// Build 按 xdb 3.0 的布局生成一个数据文件（ver 为 4 或 6）。网段须按升序排列且互不重叠；
// 跨越前两字节前缀边界的网段会被拆开（与官方生成器一致）。
//
// 用于测试与小规模的自建数据，不做官方生成器的去重压缩；生产数据请用 ip2region 官方发布的文件。
func Build(ver int, segs []Segment) ([]byte, error) {
	n, segLen := ipv4AddrLen, segmentLenIPv4
	switch ver {
	case ipVersion4:
	case ipVersion6:
		n, segLen = ipv6AddrLen, segmentLenIPv6
	default:
		return nil, fmt.Errorf("geoip: 不支持的 IP 版本 %d", ver)
	}
	parse := func(s string) ([]byte, error) {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return nil, err
		}
		b, v4 := addrBytes(a)
		if v4 != (ver == ipVersion4) {
			return nil, fmt.Errorf("地址 %s 与 IP 版本不符", s)
		}
		return b, nil
	}
	type rec struct {
		start, end []byte
		region     string
	}
	var recs []rec
	var prevEnd []byte
	for _, s := range segs {
		start, err := parse(s.From)
		if err != nil {
			return nil, err
		}
		end, err := parse(s.To)
		if err != nil {
			return nil, err
		}
		if bytes.Compare(start, end) > 0 || (prevEnd != nil && bytes.Compare(start, prevEnd) <= 0) {
			return nil, fmt.Errorf("geoip: 网段 %s-%s 无序或重叠", s.From, s.To)
		}
		if s.Region == "" || len(s.Region) > maxRegionLen {
			return nil, errors.New("geoip: 地域字符串为空或过长")
		}
		prevEnd = end
		for {
			last := append([]byte{start[0], start[1]}, bytes.Repeat([]byte{0xff}, n-2)...) // 当前前缀的最后一个地址
			if bytes.Compare(end, last) <= 0 {
				recs = append(recs, rec{start, end, s.Region})
				break
			}
			recs = append(recs, rec{start, last, s.Region})
			next := append([]byte(nil), last...)
			for i := n - 1; i >= 0; i-- { // last + 1
				next[i]++
				if next[i] != 0 {
					break
				}
			}
			start = next
		}
	}
	if len(recs) == 0 {
		return nil, errors.New("geoip: 没有网段")
	}

	buf := make([]byte, minFileLen)
	binary.LittleEndian.PutUint16(buf[0:], structure30)
	binary.LittleEndian.PutUint16(buf[2:], 1) // 向量索引策略
	binary.LittleEndian.PutUint16(buf[16:], uint16(ver))
	binary.LittleEndian.PutUint16(buf[18:], 4) // 运行时指针 4 字节
	ptrs := map[string]uint32{}
	for _, r := range recs {
		if _, ok := ptrs[r.region]; !ok {
			ptrs[r.region] = uint32(len(buf))
			buf = append(buf, r.region...)
		}
	}
	segStart := uint32(len(buf))
	var last uint32
	for _, r := range recs {
		p := uint32(len(buf))
		vi := vectorIndexStart + (int(r.start[0])*vectorCols+int(r.start[1]))*vectorEntryLen
		if binary.LittleEndian.Uint32(buf[vi:]) == 0 {
			binary.LittleEndian.PutUint32(buf[vi:], p)
		}
		binary.LittleEndian.PutUint32(buf[vi+4:], p+uint32(segLen)) // 结束偏移指向下一条记录（与官方生成器一致）
		b := make([]byte, segLen)
		if ver == ipVersion4 {
			binary.LittleEndian.PutUint32(b[0:], binary.BigEndian.Uint32(r.start))
			binary.LittleEndian.PutUint32(b[4:], binary.BigEndian.Uint32(r.end))
		} else {
			copy(b[0:], r.start)
			copy(b[16:], r.end)
		}
		binary.LittleEndian.PutUint16(b[2*n:], uint16(len(r.region)))
		binary.LittleEndian.PutUint32(b[2*n+2:], ptrs[r.region])
		buf = append(buf, b...)
		last = p
	}
	binary.LittleEndian.PutUint32(buf[8:], segStart)
	binary.LittleEndian.PutUint32(buf[12:], last)
	return buf, nil
}
