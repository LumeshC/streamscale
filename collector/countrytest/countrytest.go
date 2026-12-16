// Package countrytest writes small country databases for tests, so that no real one is needed in
// the repository.
package countrytest

import (
	"encoding/binary"
	"maps"
	"net/netip"
	"slices"
)

// File returns an MMDB file with the given country code per network.
func File(nets map[string]string) []byte {
	type node struct{ child [2]int } // 0: nothing; > 0: node; < 0: -(1 + index of the country)
	nodes := []node{{}}
	var data []byte
	var offsets []int
	for _, cidr := range slices.Sorted(maps.Keys(nets)) {
		p := netip.MustParsePrefix(cidr)
		addr, bits := p.Addr().As16(), p.Bits()
		if p.Addr().Is4() { // IPv4 is at ::/96
			a4 := p.Addr().As4()
			addr, bits = [16]byte{}, bits+96
			copy(addr[12:], a4[:])
		}
		offsets = append(offsets, len(data))
		data = append(data, object("country", object("iso_code", text(nets[cidr])))...)
		at := 0
		for i := range bits {
			b := addr[i/8] >> (7 - i%8) & 1
			if i == bits-1 {
				nodes[at].child[b] = -len(offsets)
				break
			}
			if nodes[at].child[b] <= 0 {
				nodes = append(nodes, node{})
				nodes[at].child[b] = len(nodes) - 1
			}
			at = nodes[at].child[b]
		}
	}
	var out []byte
	for _, n := range nodes {
		for _, c := range n.child {
			v := len(nodes) // nothing
			switch {
			case c > 0:
				v = c
			case c < 0:
				v = len(nodes) + 16 + offsets[-c-1]
			}
			out = append(out, byte(v>>16), byte(v>>8), byte(v)) //nolint:gosec // 24 bits
		}
	}
	out = append(out, make([]byte, 16)...)
	out = append(out, data...)
	out = append(out, "\xab\xcd\xefMaxMind.com"...)
	meta := slices.Concat(
		[]byte{7<<5 | 8},
		text("node_count"), number(6, uint64(len(nodes))), text("record_size"), number(5, 24), text("ip_version"), number(5, 6),
		text("database_type"), text("Test-Country"), text("description"), object("en", text("Test")), text("binary_format_major_version"), number(5, 2),
		text("binary_format_minor_version"), number(5, 0), text("build_epoch"), number(9, 1_790_000_000))
	return append(out, meta...)
}

func text(s string) []byte {
	if len(s) < 29 {
		return append([]byte{byte(2<<5 | len(s))}, s...)
	}
	return append([]byte{2<<5 | 29, byte(len(s) - 29)}, s...) //nolint:gosec // short names
}

func object(key string, value []byte) []byte {
	return slices.Concat([]byte{7<<5 | 1}, text(key), value)
}

// number writes an unsigned integer: kind 5 (16 bits), 6 (32 bits) or 9 (64 bits).
func number(kind byte, v uint64) []byte {
	b := binary.BigEndian.AppendUint64(nil, v)
	for len(b) > 0 && b[0] == 0 {
		b = b[1:]
	}
	if kind > 7 {
		return append([]byte{byte(len(b)), kind - 7}, b...) //nolint:gosec // at most 8
	}
	return append([]byte{kind<<5 | byte(len(b))}, b...) //nolint:gosec // at most 8
}
