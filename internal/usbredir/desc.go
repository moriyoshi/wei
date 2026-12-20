package usbredir

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// USB descriptor types and the few standard request numbers this package knows.
const (
	descDevice      = 1
	descConfig      = 2
	descString      = 3
	descInterface   = 4
	descEndpoint    = 5
	descOtherSpeed  = 7
	descIAD         = 11
	reqGetStatus    = 0
	reqClearFeature = 1
	reqSetFeature   = 3
	reqSetAddress   = 5
	reqGetDesc      = 6
	reqSetDesc      = 7
	reqGetConfig    = 8
	reqSetConfig    = 9
	reqGetInterface = 10
	reqSetInterface = 11
	reqSynchFrame   = 12
	featureHalt     = 0
)

// ErrDescriptor is a configuration descriptor that is not well formed.
var ErrDescriptor = errors.New("usbredir: malformed configuration descriptor")

// A block of a configuration descriptor: what belongs to one interface (an alternate setting is a block of its own), or an
// interface association descriptor, or what comes before the first interface.
type descBlock struct {
	kind  uint8 // descInterface, descIAD, or 0 for the part before the first interface
	iface uint8
	first uint8 // IAD: first interface
	count uint8 // IAD: interface count
	b     []byte
}

// splitConfig cuts a configuration descriptor (the part up to wTotalLength) into blocks. Every descriptor must be at least two bytes
// and fit; an interface descriptor is nine bytes at least and an interface association descriptor eight.
func splitConfig(cfg []byte) (head []byte, blocks []descBlock, err error) {
	if len(cfg) < 9 || cfg[0] != 9 || (cfg[1] != descConfig && cfg[1] != descOtherSpeed) {
		return nil, nil, fmt.Errorf("%w: header", ErrDescriptor)
	}
	total := int(binary.LittleEndian.Uint16(cfg[2:]))
	if total < 9 || total > len(cfg) {
		return nil, nil, fmt.Errorf("%w: total length %d of %d bytes", ErrDescriptor, total, len(cfg))
	}
	head = cfg[:9]
	rest := cfg[9:total]
	for len(rest) > 0 {
		if len(rest) < 2 || rest[0] < 2 || int(rest[0]) > len(rest) {
			return nil, nil, fmt.Errorf("%w: a descriptor of %d bytes", ErrDescriptor, rest[0])
		}
		d := rest[:rest[0]]
		rest = rest[rest[0]:]
		switch d[1] {
		case descInterface:
			if len(d) < 9 {
				return nil, nil, fmt.Errorf("%w: interface descriptor", ErrDescriptor)
			}
			blocks = append(blocks, descBlock{kind: descInterface, iface: d[2], b: append([]byte(nil), d...)})
		case descIAD:
			if len(d) < 8 {
				return nil, nil, fmt.Errorf("%w: interface association descriptor", ErrDescriptor)
			}
			blocks = append(blocks, descBlock{kind: descIAD, first: d[2], count: d[3], b: append([]byte(nil), d...)})
		default:
			if len(blocks) == 0 {
				blocks = append(blocks, descBlock{kind: 0})
			}
			last := &blocks[len(blocks)-1]
			last.b = append(last.b, d...)
		}
	}
	return head, blocks, nil
}

// iadKept says whether an interface association descriptor stays: only when every interface it groups does.
func iadKept(b descBlock, keep func(uint8) bool) bool {
	if b.count == 0 {
		return false
	}
	for i := 0; i < int(b.count); i++ {
		n := int(b.first) + i
		if n > 255 || !keep(uint8(n)) {
			return false
		}
	}
	return true
}

// RewriteConfig returns the configuration descriptor cfg (as a device gives it, in whole) with only the interfaces keep accepts: the
// blocks of the others (their alternate settings, endpoints and class-specific descriptors) are gone, so is an interface association
// descriptor that groups an interface that is gone, and bNumInterfaces and wTotalLength say what is left. The guest then never sees
// an interface it can't use (a hid or mass-storage one that WebUSB won't claim) and never binds a driver to it.
func RewriteConfig(cfg []byte, keep func(iface uint8) bool) ([]byte, error) {
	head, blocks, err := splitConfig(cfg)
	if err != nil {
		return nil, err
	}
	out := append([]byte(nil), head...)
	seen := map[uint8]bool{}
	for _, b := range blocks {
		switch b.kind {
		case 0:
		case descInterface:
			if !keep(b.iface) {
				continue
			}
			seen[b.iface] = true
		case descIAD:
			if !iadKept(b, keep) {
				continue
			}
		}
		out = append(out, b.b...)
	}
	out[4] = uint8(len(seen))
	binary.LittleEndian.PutUint16(out[2:], uint16(len(out)))
	return out, nil
}

// CheckConfig checks what a usb-host sent as the answer to a guest's GET_DESCRIPTOR of a configuration, which may be the whole
// descriptor or only its first part (the guest asks for nine bytes first): no interface that allowed refuses, no interface
// association that groups one, no bytes beyond wTotalLength, and, for a whole one, bNumInterfaces right. It is the daemon's second
// look at what RewriteConfig did in the browser.
func CheckConfig(data []byte, allowed func(iface uint8) bool) error {
	if len(data) < 4 {
		return nil // too short to say anything yet
	}
	if data[1] != descConfig && data[1] != descOtherSpeed {
		return fmt.Errorf("%w: type %d", ErrDescriptor, data[1])
	}
	total := int(binary.LittleEndian.Uint16(data[2:]))
	if total < 9 || len(data) > total {
		return fmt.Errorf("%w: %d bytes of a descriptor of %d", ErrDescriptor, len(data), total)
	}
	if len(data) < 9 {
		return nil
	}
	rest := data[9:]
	seen := map[uint8]bool{}
	for len(rest) >= 2 {
		n := int(rest[0])
		if n < 2 {
			return fmt.Errorf("%w: a descriptor of %d bytes", ErrDescriptor, n)
		}
		if n > len(rest) {
			break // cut off by the length the guest asked for
		}
		d := rest[:n]
		rest = rest[n:]
		switch d[1] {
		case descInterface:
			if len(d) < 9 {
				return fmt.Errorf("%w: interface descriptor", ErrDescriptor)
			}
			if !allowed(d[2]) {
				return fmt.Errorf("%w: interface %d was not granted", ErrDescriptor, d[2])
			}
			seen[d[2]] = true
		case descIAD:
			if len(d) < 8 {
				return fmt.Errorf("%w: interface association descriptor", ErrDescriptor)
			}
			if !iadKept(descBlock{first: d[2], count: d[3]}, allowed) {
				return fmt.Errorf("%w: an interface association groups an interface that was not granted", ErrDescriptor)
			}
		}
	}
	if len(data) == total {
		if len(rest) != 0 {
			return fmt.Errorf("%w: a cut-off descriptor at the end", ErrDescriptor)
		}
		if int(data[4]) != len(seen) {
			return fmt.Errorf("%w: bNumInterfaces %d for %d interfaces", ErrDescriptor, data[4], len(seen))
		}
	}
	return nil
}

// Endpoint, Alt, Interface and DeviceInfo describe a device the way ep_info, interface_info and device_connect need it. A WebUSB
// device gives its configuration parsed (interfaces, alternates, endpoints), and ParseConfig does the same from a configuration
// descriptor's bytes.
type Endpoint struct {
	Address   uint8
	Type      uint8 // EpControl .. EpInterrupt
	Interval  uint8
	MaxPacket uint16
}

// Alt is one alternate setting of an interface.
type Alt struct {
	Setting   uint8
	Class     uint8
	SubClass  uint8
	Protocol  uint8
	Endpoints []Endpoint
}

// Interface is an interface of the active configuration, with the alternate setting that is active now.
type Interface struct {
	Number uint8
	Active uint8
	Alts   []Alt
}

// DeviceInfo is what a device says about itself at connection.
type DeviceInfo struct {
	Speed                     uint8
	Class, SubClass, Protocol uint8
	VendorID, ProductID, BCD  uint16
	MaxPacket0                uint16
	Configuration             uint8       // the active configuration's value
	Interfaces                []Interface // of the active configuration
	ConfigurationValues       []uint8     // every configuration the device has
}

// active returns the active alternate of i, or nil.
func (i *Interface) active() *Alt {
	for k := range i.Alts {
		if i.Alts[k].Setting == i.Active {
			return &i.Alts[k]
		}
	}
	return nil
}

// ParseConfig reads the interfaces of a configuration descriptor, with alternate 0 active. The descriptor must be well formed.
func ParseConfig(cfg []byte) (value uint8, ifs []Interface, err error) {
	_, blocks, err := splitConfig(cfg)
	if err != nil {
		return 0, nil, err
	}
	value = cfg[5]
	idx := map[uint8]int{}
	for _, b := range blocks {
		if b.kind != descInterface {
			continue
		}
		d := b.b
		alt := Alt{Setting: d[3], Class: d[5], SubClass: d[6], Protocol: d[7]}
		rest := d[d[0]:]
		for len(rest) >= 2 {
			n := int(rest[0])
			if n < 2 || n > len(rest) {
				return 0, nil, fmt.Errorf("%w: descriptor inside an interface", ErrDescriptor)
			}
			e := rest[:n]
			rest = rest[n:]
			if e[1] == descEndpoint && n >= 7 {
				ep := Endpoint{Address: e[2], Type: e[3] & 3, Interval: e[6], MaxPacket: binary.LittleEndian.Uint16(e[4:])}
				if ep.Type != EpIso {
					ep.MaxPacket &= 0x7ff
				}
				alt.Endpoints = append(alt.Endpoints, ep)
			}
		}
		i, ok := idx[b.iface]
		if !ok {
			i = len(ifs)
			idx[b.iface] = i
			ifs = append(ifs, Interface{Number: b.iface})
		}
		ifs[i].Alts = append(ifs[i].Alts, alt)
	}
	return value, ifs, nil
}
