package usbredir

import "encoding/binary"

// Decoder turns a byte stream of one direction into whole packets and refuses, as soon as a header shows it, what the shape does not
// allow: a type that does not travel this way, a length that is not the one the type has, data that its own header does not
// account for. It is the one parser of the daemon's Guard and of the usb-host Host, so that what the daemon passes on is what a
// host would accept.
//
// The first packet must be the hello (12-byte header); after it every header is 16 bytes (the shape has 64-bit ids). The decoder
// does not look at what the hello offers; the caller does (CheckPeerHello).
type Decoder struct {
	dir   Dir
	buf   []byte
	hello bool
	caps  Caps
	err   error
}

// NewDecoder returns a Decoder for packets that travel in direction d.
func NewDecoder(d Dir) *Decoder { return &Decoder{dir: d} }

// HelloCaps returns the capabilities of the hello, once it has been read.
func (d *Decoder) HelloCaps() (Caps, bool) { return d.caps, d.hello }

// Pending is how many bytes of an incomplete packet it holds.
func (d *Decoder) Pending() int { return len(d.buf) }

// Write adds bytes and returns the packets that are whole now. After an error it returns that error forever; the packets before the
// bad one are still returned with it.
func (d *Decoder) Write(p []byte) ([]Packet, error) {
	if d.err != nil {
		return nil, d.err
	}
	d.buf = append(d.buf, p...)
	var out []Packet
	for {
		pk, n, err := d.next()
		if err != nil {
			d.err = err
			d.buf = nil
			return out, err
		}
		if n == 0 {
			break
		}
		out = append(out, pk)
		d.buf = d.buf[n:]
	}
	if len(d.buf) == 0 {
		d.buf = nil // let a large buffer go
	}
	return out, nil
}

// next reads one packet from the front of the buffer: n is its length, 0 when it is not whole yet.
func (d *Decoder) next() (Packet, int, error) {
	hl := HeaderLen
	if !d.hello {
		hl = HelloHeaderLen
	}
	if len(d.buf) < hl {
		return Packet{}, 0, nil
	}
	typ := le32(d.buf)
	length := int(le32(d.buf[4:]))
	if length < 0 || le32(d.buf[4:]) > uint32(MaxData+64+MaxFilter) {
		return Packet{}, 0, protoErr("a packet of %d bytes", le32(d.buf[4:]))
	}
	var id uint64
	if d.hello {
		id = binary.LittleEndian.Uint64(d.buf[8:])
	} else {
		id = uint64(le32(d.buf[8:]))
		if typ != TypeHello {
			return Packet{}, 0, protoErr("the first packet %s is not a hello (type %d)", d.dir, typ)
		}
		if length < VersionLen || (length-VersionLen)%4 != 0 || length > VersionLen+4*MaxHelloCaps {
			return Packet{}, 0, protoErr("hello of %d bytes", length)
		}
	}
	if d.hello {
		ti, ok := table(d.dir)[typ]
		if !ok {
			if typ == TypeHello {
				return Packet{}, 0, protoErr("a second hello")
			}
			return Packet{}, 0, protoErr("packet type %d is not allowed %s", typ, d.dir)
		}
		switch {
		case ti.free:
			if length < ti.th || length > ti.th+ti.maxData {
				return Packet{}, 0, protoErr("packet type %d of %d bytes", typ, length)
			}
		case ti.data:
			max := ti.maxData
			if max == 0 {
				max = MaxData
			}
			if length < ti.th || length > ti.th+max {
				return Packet{}, 0, protoErr("packet type %d of %d bytes", typ, length)
			}
		default:
			if length != ti.th {
				return Packet{}, 0, protoErr("packet type %d of %d bytes, not %d", typ, length, ti.th)
			}
		}
	}
	if len(d.buf) < hl+length {
		return Packet{}, 0, nil
	}
	raw := append([]byte(nil), d.buf[:hl+length]...)
	pk := Packet{Type: typ, ID: id, Raw: raw, Body: raw[hl:]}
	if !d.hello {
		caps, err := helloCaps(pk.Body)
		if err != nil {
			return Packet{}, 0, err
		}
		d.hello, d.caps = true, caps
		return pk, hl + length, nil
	}
	ti := table(d.dir)[typ]
	if ti.data {
		n, ok := dataLen(typ, d.dir, pk.Body[:ti.th])
		if !ok {
			return Packet{}, 0, protoErr("packet type %d names an endpoint that does not exist", typ)
		}
		if length != ti.th+n {
			return Packet{}, 0, protoErr("packet type %d has %d bytes of data, its header says %d", typ, length-ti.th, n)
		}
	}
	return pk, hl + length, nil
}

// CheckPeerHello says whether a peer that offered caps can speak the one shape with a usb-host that offers OurCaps. For the
// usb-guest (QEMU) this is RequiredPeerCaps; for a usb-host that wants to pass through the daemon, caps must be exactly OurCaps.
func CheckPeerHello(dir Dir, caps Caps) error {
	switch dir {
	case ToHost: // the machine's usb-redir device
		if caps&RequiredPeerCaps != RequiredPeerCaps {
			return &ProtocolError{Reason: "the machine's usb-redir lacks capabilities that its xHCI controller needs", Kind: ErrCaps}
		}
	case ToGuest: // the usb-host
		if caps != OurCaps {
			return &ProtocolError{Reason: "the usb host offers capabilities other than the ones this daemon passes", Kind: ErrCaps}
		}
	}
	return nil
}
