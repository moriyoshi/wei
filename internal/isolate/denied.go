package isolate

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"sort"
)

// What a routed bridge denied, as the firewall lists it (.agents/docs/design/peer-rules.md, "How a denied connection looks"). The chain that a denied
// packet goes to (denyRules) adds the packet's sender, receiver, protocol and port to a set that fills itself and forgets after DeniedTimeout seconds; the
// firewall counts the packets of each element. This program never reads a packet: it lists the sets, and what is in them is the kernel's reading of the
// packets' own headers, which are pinned to the machines' addresses by the filter of the ports (a machine can't make another one's address denied).

// DeniedEntry is a tuple that was denied: the addresses of two machines of the bridge, the protocol (tcp, udp, icmp, or the number of another one) and the
// destination port (0 for a protocol that has none). Packets is how many times it was listed, which is no more than the limit of the list allows (the bridge's
// own counter, Stats.DroppedPackets, counts every packet the end of the rules dropped). Expires is how many seconds are left of the tuple's life in the list: it
// starts again at DeniedTimeout each time the tuple is listed again, so DeniedTimeout less Expires is how long ago it was last seen.
type DeniedEntry struct {
	Src     string `json:"src"`
	Dst     string `json:"dst"`
	Proto   string `json:"proto"`
	Port    int    `json:"port,omitempty"`
	Packets uint64 `json:"packets"`
	Expires int    `json:"expires"`
}

// Denied is what a bridge's lists hold. Full says that a list is full: what a hostile scan makes is the more of it, and the rest is not listed (the bridge's counter
// still counts it, and the rules still hold: a packet that could not be listed is dropped like the others).
type Denied struct {
	Entries []DeniedEntry `json:"entries,omitempty"`
	Full    bool          `json:"full,omitempty"`
}

// DeniedOf reads the lists of a routed bridge out of the output of `nft -j list table inet wei_isolate`. A bridge that has no lists (it is open and has no deny
// rule) has nothing denied that is worth listing, and the answer is empty.
func DeniedOf(listJSON []byte, bridge string) (Denied, error) {
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(listJSON, &doc); err != nil {
		return Denied{}, fmt.Errorf("the firewall's answer is not what was expected: %w", err)
	}
	var out Denied
	for _, item := range doc.Nftables {
		raw, ok := item["set"]
		if !ok {
			continue
		}
		var s struct {
			Name string `json:"name"`
			Size int    `json:"size"`
			Elem []struct {
				Elem struct {
					Val     struct{ Concat []json.RawMessage } `json:"val"`
					Expires int                                `json:"expires"`
					Counter struct{ Packets uint64 }           `json:"counter"`
				} `json:"elem"`
			} `json:"elem"`
		}
		if json.Unmarshal(raw, &s) != nil || (s.Name != deniedSet(bridge) && s.Name != deniedSetNP(bridge)) {
			continue
		}
		if s.Size > 0 && len(s.Elem) >= s.Size {
			out.Full = true
		}
		for _, e := range s.Elem {
			c := e.Elem.Val.Concat
			if len(c) < 3 {
				continue
			}
			var src, dst string
			if json.Unmarshal(c[0], &src) != nil || json.Unmarshal(c[1], &dst) != nil {
				continue
			}
			if a, err := netip.ParseAddr(src); err != nil || !a.Is4() {
				continue
			}
			if a, err := netip.ParseAddr(dst); err != nil || !a.Is4() {
				continue
			}
			ent := DeniedEntry{Src: src, Dst: dst, Packets: e.Elem.Counter.Packets, Expires: e.Elem.Expires}
			// the protocol is listed by name, or by number for one nft has no name for
			var name string
			var num int
			switch {
			case json.Unmarshal(c[2], &name) == nil:
				ent.Proto = name
			case json.Unmarshal(c[2], &num) == nil:
				ent.Proto = fmt.Sprint(num)
			default:
				continue
			}
			if len(c) > 3 {
				if json.Unmarshal(c[3], &ent.Port) != nil {
					continue
				}
			}
			out.Entries = append(out.Entries, ent)
		}
	}
	sort.Slice(out.Entries, func(i, j int) bool {
		a, b := out.Entries[i], out.Entries[j]
		if a.Src != b.Src {
			return addrLess(a.Src, b.Src)
		}
		if a.Dst != b.Dst {
			return addrLess(a.Dst, b.Dst)
		}
		if a.Proto != b.Proto {
			return a.Proto < b.Proto
		}
		return a.Port < b.Port
	})
	out.Entries = slices.Clip(out.Entries)
	return out, nil
}
