// Package geoip 根据 IP 地址推断归属地，精确到省级（境外地址返回国家名称）。
//
// 数据由 ip2region（https://github.com/lionsoul2014/ip2region，Apache-2.0）
// 的 ipv4_source.txt / ipv6_source.txt 归并而成：相邻且归属地相同的网段会被合并，
// 只保留省级名称，压缩后随二进制一起发布，运行时无需外部服务或数据文件。
package geoip

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sort"
	"sync"

	_ "embed"
)

//go:embed data/regions.bin.gz
var embedded []byte

const magic = "SRGEO1"

type v4Range struct {
	start uint32
	end   uint32
	idx   uint16
}

type v6Range struct {
	start [16]byte
	end   [16]byte
	idx   uint16
}

var (
	loadOnce sync.Once
	loadErr  error
	regions  []string
	v4Ranges []v4Range
	v6Ranges []v6Range
)

// Lookup 返回 IP 的省级归属地；内网地址返回「本地/内网」，无法识别时返回「未知」。
func Lookup(ipStr string) string {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return "未知"
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return "本地/内网"
	}
	loadOnce.Do(func() { loadErr = load() })
	if loadErr != nil {
		return "未知"
	}

	if v4 := ip.To4(); v4 != nil {
		return lookupV4(binary.BigEndian.Uint32(v4))
	}
	v6 := ip.To16()
	if v6 == nil {
		return "未知"
	}
	var key [16]byte
	copy(key[:], v6)
	return lookupV6(key)
}

func lookupV4(value uint32) string {
	i := sort.Search(len(v4Ranges), func(i int) bool { return v4Ranges[i].start > value })
	if i == 0 {
		return "未知"
	}
	r := v4Ranges[i-1]
	if value <= r.end {
		return regionName(r.idx)
	}
	return "未知"
}

func lookupV6(key [16]byte) string {
	i := sort.Search(len(v6Ranges), func(i int) bool {
		return bytes.Compare(v6Ranges[i].start[:], key[:]) > 0
	})
	if i == 0 {
		return "未知"
	}
	r := v6Ranges[i-1]
	if bytes.Compare(key[:], r.end[:]) <= 0 {
		return regionName(r.idx)
	}
	return "未知"
}

func regionName(idx uint16) string {
	if int(idx) >= len(regions) {
		return "未知"
	}
	name := regions[idx]
	if name == "" || name == "Reserved" {
		return "未知"
	}
	return name
}

func load() error {
	zr, err := gzip.NewReader(bytes.NewReader(embedded))
	if err != nil {
		return fmt.Errorf("geoip: open data: %w", err)
	}
	data, err := io.ReadAll(zr)
	if err != nil {
		return fmt.Errorf("geoip: read data: %w", err)
	}
	if len(data) < 16 || string(data[:6]) != magic {
		return fmt.Errorf("geoip: invalid data header")
	}
	v4Count := int(binary.BigEndian.Uint32(data[6:10]))
	v6Count := int(binary.BigEndian.Uint32(data[10:14]))
	regionCount := int(binary.BigEndian.Uint16(data[14:16]))
	off := 16

	regions = make([]string, regionCount)
	for i := range regions {
		if off+2 > len(data) {
			return fmt.Errorf("geoip: truncated region table")
		}
		n := int(binary.BigEndian.Uint16(data[off:]))
		off += 2
		if off+n > len(data) {
			return fmt.Errorf("geoip: truncated region name")
		}
		regions[i] = string(data[off : off+n])
		off += n
	}

	v4Ranges = make([]v4Range, v4Count)
	for i := range v4Ranges {
		if off+10 > len(data) {
			return fmt.Errorf("geoip: truncated ipv4 table")
		}
		v4Ranges[i] = v4Range{
			start: binary.BigEndian.Uint32(data[off:]),
			end:   binary.BigEndian.Uint32(data[off+4:]),
			idx:   binary.BigEndian.Uint16(data[off+8:]),
		}
		off += 10
	}

	v6Ranges = make([]v6Range, v6Count)
	for i := range v6Ranges {
		if off+34 > len(data) {
			return fmt.Errorf("geoip: truncated ipv6 table")
		}
		copy(v6Ranges[i].start[:], data[off:off+16])
		copy(v6Ranges[i].end[:], data[off+16:off+32])
		v6Ranges[i].idx = binary.BigEndian.Uint16(data[off+32:])
		off += 34
	}
	return nil
}
