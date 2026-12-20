package guest

import (
	"net/netip"
	"unsafe"
)

// What the Windows agent needs to make an address with the IP Helper API
// (CreateUnicastIpAddressEntry). The layout of the C structures is written out
// here, without a build tag, so that a test on any system checks it against the
// sizes and offsets of the header (netioapi.h, 64-bit).

const (
	afInet  = 2
	afInet6 = 23

	ipPrefixOriginManual = 1 // NL_PREFIX_ORIGIN: IpPrefixOriginManual
	ipSuffixOriginManual = 1 // NL_SUFFIX_ORIGIN: NlsoManual
	infiniteLifetime     = 0xffffffff
)

// sockaddrInet is SOCKADDR_INET: a union of SOCKADDR_IN and SOCKADDR_IN6, 28 bytes.
type sockaddrInet [28]byte

// newSockaddrInet encodes an address: the family in the first two bytes (in the
// machine's byte order, little-endian on every Windows we run on), the port 0,
// and the address in network order.
func newSockaddrInet(a netip.Addr) sockaddrInet {
	var s sockaddrInet
	a = a.Unmap()
	if a.Is4() {
		s[0] = afInet
		b := a.As4()
		copy(s[4:8], b[:])
		return s
	}
	s[0] = afInet6
	b := a.As16()
	copy(s[8:24], b[:])
	return s
}

// mibUnicastRow is MIB_UNICASTIPADDRESS_ROW (80 bytes).
type mibUnicastRow struct {
	Address            sockaddrInet
	InterfaceLuid      uint64
	InterfaceIndex     uint32
	PrefixOrigin       uint32
	SuffixOrigin       uint32
	ValidLifetime      uint32
	PreferredLifetime  uint32
	OnLinkPrefixLength uint8
	SkipAsSource       uint8
	DadState           uint32
	ScopeID            uint32
	CreationTimeStamp  int64
}

// newUnicastRow is the row for a fixed, permanent address on the interface luid.
func newUnicastRow(luid uint64, p netip.Prefix) mibUnicastRow {
	return mibUnicastRow{
		Address:            newSockaddrInet(p.Addr()),
		InterfaceLuid:      luid,
		PrefixOrigin:       ipPrefixOriginManual,
		SuffixOrigin:       ipSuffixOriginManual,
		ValidLifetime:      infiniteLifetime,
		PreferredLifetime:  infiniteLifetime,
		OnLinkPrefixLength: uint8(p.Bits()),
	}
}

var _ = unsafe.Sizeof(mibUnicastRow{})
