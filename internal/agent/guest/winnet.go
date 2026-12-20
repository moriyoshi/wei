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

// mibForwardRow2 is MIB_IPFORWARD_ROW2 (104 bytes, 64-bit), the row of a route (CreateIpForwardEntry2, GetIpForwardEntry2,
// DeleteIpForwardEntry2). The layout of netioapi.h, written out with its padding (the C compiler aligns SOCKADDR_INET, which
// holds a ULONG, to 4 bytes, and a Go array of bytes has no alignment):
//
//	0   NET_LUID InterfaceLuid
//	8   NET_IFINDEX InterfaceIndex
//	12  IP_ADDRESS_PREFIX DestinationPrefix  { SOCKADDR_INET Prefix (28); UINT8 PrefixLength at 40; 3 bytes of padding }
//	44  SOCKADDR_INET NextHop (28)
//	72  UCHAR SitePrefixLength
//	76  ULONG ValidLifetime
//	80  ULONG PreferredLifetime
//	84  ULONG Metric
//	88  NL_ROUTE_PROTOCOL Protocol (an enum: 4 bytes)
//	92  BOOLEAN Loopback, AutoconfigureAddress, Publish, Immortal
//	96  ULONG Age
//	100 NL_ROUTE_ORIGIN Origin (an enum: 4 bytes)
//
// Written from memory of the header and of the documentation, UNPROVEN: the 104 bytes and the offset 44 of NextHop are the
// ones to doubt first (a test checks that this struct has them; it can not check the header).
type mibForwardRow2 struct {
	InterfaceLuid        uint64
	InterfaceIndex       uint32
	DestinationPrefix    sockaddrInet
	DestinationPrefixLen uint8
	_                    [3]byte
	NextHop              sockaddrInet
	SitePrefixLength     uint8
	_                    [3]byte
	ValidLifetime        uint32
	PreferredLifetime    uint32
	Metric               uint32
	Protocol             uint32
	Loopback             uint8
	AutoconfigureAddress uint8
	Publish              uint8
	Immortal             uint8
	Age                  uint32
	Origin               uint32
}

const (
	routeProtocolNetMgmt = 3 // NL_ROUTE_PROTOCOL: MIB_IPPROTO_NETMGMT, a route a person or a program made
	routeOriginManual    = 0 // NL_ROUTE_ORIGIN: NlroManual
)

// newRouteRow is the row of the route to dst through nextHop on the interface luid; an invalid nextHop is the unspecified address 0.0.0.0, which
// is how the IP Helper API says that the destination is on the interface's own link (no gateway). It is the key of the route too: Get and
// Delete find it by the interface, the prefix and the next hop.
func newRouteRow(luid uint64, dst netip.Prefix, nextHop netip.Addr) mibForwardRow2 {
	if !nextHop.IsValid() {
		nextHop = netip.IPv4Unspecified()
	}
	return mibForwardRow2{
		InterfaceLuid:        luid,
		DestinationPrefix:    newSockaddrInet(dst.Addr()),
		DestinationPrefixLen: uint8(dst.Bits()),
		NextHop:              newSockaddrInet(nextHop),
		ValidLifetime:        infiniteLifetime,
		PreferredLifetime:    infiniteLifetime,
		Metric:               defaultRouteMetric,
		Protocol:             routeProtocolNetMgmt,
		Origin:               routeOriginManual,
	}
}

// newDefaultRouteRow is the row of the default route 0.0.0.0/0 through gw.
func newDefaultRouteRow(luid uint64, gw netip.Addr) mibForwardRow2 {
	return newRouteRow(luid, netip.PrefixFrom(netip.IPv4Unspecified(), 0), gw)
}

var _ = unsafe.Sizeof(mibUnicastRow{})
