// Package usbredir is the usbredir protocol (the USB redirection that SPICE and QEMU's `usb-redir` device speak), written from the
// public protocol description only: a codec with exact lengths, the capability negotiation with the one shape that QEMU's xHCI needs,
// the daemon's Guard that checks both directions against a person's grant, and the usb-host side (Host) over a Device interface, which a
// browser implements over WebUSB and the tests over a fake.
//
// Roles: the usb-host owns the physical device (the person's browser); the usb-guest uses it (QEMU's `usb-redir`, which feeds the
// machine's xHCI controller). All integers are little endian and structures are packed.
//
// One shape only. QEMU's xHCI refuses a usb-host that lacks ep_info_max_packet_size, 64bits_ids or 32bits_bulk_length, and it stops the
// whole machine when a usb-host sends a packet whose length is not the one its parser expects for that type and both sides'
// capabilities (found on a real Incus: .agents/docs/design/usb-redirect.md, "Phase 0 spike results"). So this package offers exactly
// OurCaps (never bulk_streams or bulk_receiving), refuses a peer that lacks RequiredPeerCaps, and knows exactly one length for each
// packet type. Everything it refuses is named in an error that says why.
package usbredir

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Packet types (usb_redir_type_*).
const (
	TypeHello                    uint32 = 0
	TypeDeviceConnect            uint32 = 1
	TypeDeviceDisconnect         uint32 = 2
	TypeReset                    uint32 = 3
	TypeInterfaceInfo            uint32 = 4
	TypeEpInfo                   uint32 = 5
	TypeSetConfiguration         uint32 = 6
	TypeGetConfiguration         uint32 = 7
	TypeConfigurationStatus      uint32 = 8
	TypeSetAltSetting            uint32 = 9
	TypeGetAltSetting            uint32 = 10
	TypeAltSettingStatus         uint32 = 11
	TypeStartIsoStream           uint32 = 12
	TypeStopIsoStream            uint32 = 13
	TypeIsoStreamStatus          uint32 = 14
	TypeStartInterruptReceiving  uint32 = 15
	TypeStopInterruptReceiving   uint32 = 16
	TypeInterruptReceivingStatus uint32 = 17
	TypeAllocBulkStreams         uint32 = 18
	TypeFreeBulkStreams          uint32 = 19
	TypeBulkStreamsStatus        uint32 = 20
	TypeCancelDataPacket         uint32 = 21
	TypeFilterReject             uint32 = 22
	TypeFilterFilter             uint32 = 23
	TypeDeviceDisconnectAck      uint32 = 24
	TypeStartBulkReceiving       uint32 = 25
	TypeStopBulkReceiving        uint32 = 26
	TypeBulkReceivingStatus      uint32 = 27
	TypeControlPacket            uint32 = 100
	TypeBulkPacket               uint32 = 101
	TypeIsoPacket                uint32 = 102
	TypeInterruptPacket          uint32 = 103
	TypeBufferedBulkPacket       uint32 = 104
)

// Capability bits of the hello packet (usb_redir_cap_*).
const (
	CapBulkStreams          = 0
	CapConnectDeviceVersion = 1
	CapFilter               = 2
	CapDeviceDisconnectAck  = 3
	CapEpInfoMaxPacketSize  = 4
	Cap64BitsIDs            = 5
	Cap32BitsBulkLength     = 6
	CapBulkReceiving        = 7
)

// Caps is a set of capability bits (the first capability word of a hello, the only one the protocol has defined).
type Caps uint32

// Has says whether bit is in the set.
func (c Caps) Has(bit int) bool { return bit >= 0 && bit < 32 && c&(1<<bit) != 0 }

func capBits(bits ...int) Caps {
	var c Caps
	for _, b := range bits {
		c |= 1 << b
	}
	return c
}

var (
	// OurCaps is what a usb-host built on this package offers, and the only capability set the daemon lets pass. It leaves out bulk
	// streams and bulk receiving, which change the shapes of packets and which no WebUSB host could serve.
	OurCaps = capBits(CapConnectDeviceVersion, CapFilter, CapDeviceDisconnectAck, CapEpInfoMaxPacketSize, Cap64BitsIDs, Cap32BitsBulkLength)
	// RequiredPeerCaps is what the usb-guest (QEMU) must offer for the shape to work: what its xHCI controller insists on, and the
	// 10-byte device_connect that carries the device's version.
	RequiredPeerCaps = capBits(CapConnectDeviceVersion, CapEpInfoMaxPacketSize, Cap64BitsIDs, Cap32BitsBulkLength)
)

// Status values of a transfer or a request (usb_redir_*, the status of a response).
type Status uint8

// The statuses.
const (
	StatusSuccess   Status = 0
	StatusCancelled Status = 1
	StatusInval     Status = 2
	StatusIOError   Status = 3
	StatusStall     Status = 4
	StatusTimeout   Status = 5
	StatusBabble    Status = 6
)

func (s Status) String() string {
	switch s {
	case StatusSuccess:
		return "success"
	case StatusCancelled:
		return "cancelled"
	case StatusInval:
		return "inval"
	case StatusIOError:
		return "ioerror"
	case StatusStall:
		return "stall"
	case StatusTimeout:
		return "timeout"
	case StatusBabble:
		return "babble"
	}
	return fmt.Sprintf("status(%d)", uint8(s))
}

// Speeds of device_connect.
const (
	SpeedLow     uint8 = 0
	SpeedFull    uint8 = 1
	SpeedHigh    uint8 = 2
	SpeedSuper   uint8 = 3
	SpeedUnknown uint8 = 255
)

// Endpoint transfer types as ep_info gives them (usb_redir_type_*; the same numbers as USB's own bmAttributes).
const (
	EpControl   uint8 = 0
	EpIso       uint8 = 1
	EpBulk      uint8 = 2
	EpInterrupt uint8 = 3
	EpInvalid   uint8 = 255
)

// Sizes and limits.
const (
	// HelloHeaderLen is the header of the hello packet, and HeaderLen of every later one (the id is 64 bits wide with Cap64BitsIDs).
	HelloHeaderLen = 12
	HeaderLen      = 16
	// VersionLen is the version string of the hello.
	VersionLen = 64
	// MaxHelloCaps bounds the capability words of a hello (the protocol has defined one).
	MaxHelloCaps = 16
	// MaxData is the most data one packet may carry here: a megabyte (32bits_bulk_length would allow far more).
	MaxData = 1 << 20
	// MaxFilter bounds the text of a filter_filter.
	MaxFilter = 4096
	// MaxControlData is the most a control transfer carries (its length field is 16 bits).
	MaxControlData = 65535
	// MaxEndpoints is the size of the endpoint tables of ep_info and interface_info.
	MaxEndpoints = 32
)

// Sizes of the type-specific headers in the one shape (OurCaps with RequiredPeerCaps: no bulk streams, so ep_info has no
// max_streams; 32-bit bulk lengths, so bulk_packet has length_high; ep_info has max_packet_size).
const (
	lenDeviceConnect  = 10
	lenInterfaceInfo  = 4 + 4*32
	lenEpInfo         = 32 + 32 + 32 + 2*32
	lenControlPacket  = 10
	lenBulkPacket     = 10
	lenSmallPacket    = 4 // iso_packet and interrupt_packet
	lenConfigStatus   = 2
	lenAltSettingStat = 3
)

// Dir says which way a packet travels.
type Dir uint8

const (
	// ToGuest is from the usb-host (the browser) to the usb-guest (QEMU).
	ToGuest Dir = iota + 1
	// ToHost is from the usb-guest (QEMU) to the usb-host.
	ToHost
)

func (d Dir) String() string {
	if d == ToGuest {
		return "to the machine"
	}
	return "from the machine"
}

// Errors of the codec. A *ProtocolError wraps one and says what was wrong in words.
var (
	ErrProtocol = errors.New("usbredir: protocol error")
	ErrCaps     = errors.New("usbredir: capabilities")
)

// ProtocolError is what Decoder and Guard return for a packet that is not allowed. Reason is short, for a close frame and a log; it
// never holds bytes of the packet.
type ProtocolError struct {
	Reason string
	Kind   error
}

func (e *ProtocolError) Error() string { return "usbredir: " + e.Reason }
func (e *ProtocolError) Unwrap() error { return e.Kind }

func protoErr(format string, args ...any) *ProtocolError {
	return &ProtocolError{Reason: fmt.Sprintf(format, args...), Kind: ErrProtocol}
}

// Packet is one decoded packet. Raw is the whole packet as it was on the wire (header included) and Body what follows the header:
// the type-specific header and then the data.
type Packet struct {
	Type uint32
	ID   uint64
	Body []byte
	Raw  []byte
}

func le16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }
func le32(b []byte) uint32 { return binary.LittleEndian.Uint32(b) }

// epOK says whether b is the address of an endpoint: the direction bit and four bits of number.
func epOK(b uint8) bool { return b&0x70 == 0 }

// epIndex is the position of an endpoint in the tables of ep_info and interface_info (usbredir's ep2i).
func epIndex(ep uint8) int { return int(ep&0x0f) | int(ep&0x80)>>3 }

// epAddr is the endpoint address of a table position (usbredir's i2ep).
func epAddr(i int) uint8 { return uint8(i&0x0f) | uint8(i&0x10)<<3 }

// typeInfo is what the codec knows of one packet type in one direction.
type typeInfo struct {
	// th is the length of the type-specific header.
	th int
	// data: the packet may carry data after the header (its exact length is then a rule of the type: dataLen).
	data bool
	// free: the rest of the packet is data of any length up to maxData (a filter's text).
	free bool
	// maxData bounds the data, when it is below MaxData.
	maxData int
}

var toGuest = map[uint32]typeInfo{
	TypeDeviceConnect:            {th: lenDeviceConnect},
	TypeDeviceDisconnect:         {},
	TypeInterfaceInfo:            {th: lenInterfaceInfo},
	TypeEpInfo:                   {th: lenEpInfo},
	TypeConfigurationStatus:      {th: lenConfigStatus},
	TypeAltSettingStatus:         {th: lenAltSettingStat},
	TypeIsoStreamStatus:          {th: 2},
	TypeInterruptReceivingStatus: {th: 2},
	TypeControlPacket:            {th: lenControlPacket, data: true, maxData: MaxControlData},
	TypeBulkPacket:               {th: lenBulkPacket, data: true},
	TypeIsoPacket:                {th: lenSmallPacket, data: true, maxData: 65535},
	TypeInterruptPacket:          {th: lenSmallPacket, data: true, maxData: 65535},
}

var toHost = map[uint32]typeInfo{
	TypeReset:                   {},
	TypeSetConfiguration:        {th: 1},
	TypeGetConfiguration:        {},
	TypeSetAltSetting:           {th: 2},
	TypeGetAltSetting:           {th: 1},
	TypeStartIsoStream:          {th: 3},
	TypeStopIsoStream:           {th: 1},
	TypeStartInterruptReceiving: {th: 1},
	TypeStopInterruptReceiving:  {th: 1},
	TypeCancelDataPacket:        {},
	TypeFilterReject:            {},
	TypeFilterFilter:            {free: true, maxData: MaxFilter},
	TypeDeviceDisconnectAck:     {},
	TypeControlPacket:           {th: lenControlPacket, data: true, maxData: MaxControlData},
	TypeBulkPacket:              {th: lenBulkPacket, data: true},
	TypeIsoPacket:               {th: lenSmallPacket, data: true, maxData: 65535},
	TypeInterruptPacket:         {th: lenSmallPacket, data: true, maxData: 65535},
}

func table(d Dir) map[uint32]typeInfo {
	if d == ToGuest {
		return toGuest
	}
	return toHost
}

// isRequest says that a data packet that travels in direction d is a request (and not a response): the usb-guest asks, the usb-host
// answers.
func isRequest(d Dir) bool { return d == ToHost }

// dataLen is the exact length of the data of a data packet, from its type-specific header th (which is long enough). Data follows
// when it is OUT data in a request or IN data in a response; otherwise there is none. ok is false for a header that can't be right.
func dataLen(typ uint32, d Dir, th []byte) (n int, ok bool) {
	var ep uint8
	var length int
	switch typ {
	case TypeControlPacket:
		ep, length = th[0], int(le16(th[8:]))
		if ep != 0x00 && ep != 0x80 {
			return 0, false
		}
	case TypeBulkPacket:
		ep, length = th[0], int(le16(th[2:]))|int(le16(th[8:]))<<16
		if !epOK(ep) || ep&0x0f == 0 || length > MaxData {
			return 0, false
		}
	case TypeIsoPacket, TypeInterruptPacket:
		ep, length = th[0], int(le16(th[2:]))
		if !epOK(ep) || ep&0x0f == 0 {
			return 0, false
		}
	default:
		return 0, true
	}
	in := ep&0x80 != 0
	if isRequest(d) != in { // OUT request or IN response: the data is there
		return length, true
	}
	return 0, true
}

// headerLen is the length of a packet's header: the hello has the short one.
func headerLen(typ uint32) int {
	if typ == TypeHello {
		return HelloHeaderLen
	}
	return HeaderLen
}

// AppendPacket appends a whole packet: header, the type-specific header th and the data. The hello is the only packet with a 32-bit
// id (and a 12-byte header); AppendHello builds it.
func AppendPacket(dst []byte, typ uint32, id uint64, th, data []byte) []byte {
	dst = binary.LittleEndian.AppendUint32(dst, typ)
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(th)+len(data)))
	dst = binary.LittleEndian.AppendUint64(dst, id)
	dst = append(dst, th...)
	return append(dst, data...)
}

// AppendHello appends a hello packet: a 12-byte header (the id is 32 bits wide), the 64-byte version text (cut or zero padded) and
// the capability word.
func AppendHello(dst []byte, version string, caps Caps) []byte {
	dst = binary.LittleEndian.AppendUint32(dst, TypeHello)
	dst = binary.LittleEndian.AppendUint32(dst, VersionLen+4)
	dst = binary.LittleEndian.AppendUint32(dst, 0)
	v := make([]byte, VersionLen)
	copy(v[:VersionLen-1], version)
	dst = append(dst, v...)
	return binary.LittleEndian.AppendUint32(dst, uint32(caps))
}

// helloCaps reads the capability words of a hello body (the version text and then words) and returns the first word.
func helloCaps(body []byte) (Caps, error) {
	if len(body) < VersionLen || (len(body)-VersionLen)%4 != 0 || len(body) > VersionLen+4*MaxHelloCaps {
		return 0, protoErr("hello of %d bytes", len(body))
	}
	if len(body) == VersionLen {
		return 0, nil
	}
	return Caps(le32(body[VersionLen:])), nil
}
