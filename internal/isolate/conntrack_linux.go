package isolate

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"syscall"
	"time"

	"github.com/vishvananda/netlink/nl"
	"golang.org/x/sys/unix"
)

// NetlinkConntrack is the Conntrack of the kernel: ctnetlink, through the netlink package the program already links. The package's own
// ConntrackDeleteFilters reads the whole table into memory before it deletes anything (measured, S-P3: 165 MiB for a full table of 262,144
// flows, where the unit is held to 128 MiB) and waits for an answer to each delete (12.7 s for the same table), so this reads the dump as it
// comes, deletes on a second socket in batches, and keeps nothing but the batch.
// The deletes of a batch are one send and their answers are read after it.
type NetlinkConntrack struct{}

var _ Conntrack = NetlinkConntrack{}

const (
	nfnlSubsysCT = unix.NFNL_SUBSYS_CTNETLINK
	ctGet        = nfnlSubsysCT<<8 | nl.IPCTNL_MSG_CT_GET
	ctDelete     = nfnlSubsysCT<<8 | nl.IPCTNL_MSG_CT_DELETE
	nlaTypeMask  = 0x3fff
	ctaICMPType  = 5 // CTA_PROTO_ICMP_TYPE
	// cutBatch is how many deletes are sent before their answers are read: the answers must fit the socket's buffer (256 of them did not, in a
	// private namespace: "no buffer space available"; with the original message left out of each they are small, and 64 leaves room).
	cutBatch = 64
	// cutTimeout is how long a cut may take (a table that is full of connections takes a few seconds).
	cutTimeout = 20 * time.Second
	recvWait   = 5 * time.Second
)

func newCtSocket() (*nl.NetlinkSocket, error) {
	s, err := nl.Subscribe(unix.NETLINK_NETFILTER)
	if err != nil {
		return nil, fmt.Errorf("opening the netlink socket of the connection tracking: %w", err)
	}
	_ = s.SetReceiveTimeout(&unix.Timeval{Sec: int64(recvWait / time.Second)})
	// An acknowledgement that does not repeat the request is what is wanted (and is a kernel's option since 4.3; a kernel without it ignores us).
	_ = unix.SetsockoptInt(s.GetFd(), unix.SOL_NETLINK, unix.NETLINK_CAP_ACK, 1)
	return s, nil
}

func dumpRequest() *nl.NetlinkRequest {
	req := nl.NewNetlinkRequest(ctGet, unix.NLM_F_DUMP)
	req.AddData(&nl.Nfgenmsg{NfgenFamily: unix.AF_INET, Version: nl.NFNETLINK_V0})
	return req
}

// Available implements Conntrack: it asks for the table and reads the first answer.
func (NetlinkConntrack) Available() error {
	s, err := newCtSocket()
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.Send(dumpRequest()); err != nil {
		return err
	}
	msgs, _, err := s.Receive()
	if err != nil {
		return fmt.Errorf("asking the kernel for its tracked connections: %w", err)
	}
	for _, m := range msgs {
		if m.Header.Type == unix.NLMSG_ERROR {
			return fmt.Errorf("the kernel's tracked connections can't be read: %w", ctErr(m))
		}
	}
	return nil
}

// ctErr is the error of an NLMSG_ERROR message (nil for an acknowledgement).
func ctErr(m syscall.NetlinkMessage) error {
	if len(m.Data) < 4 {
		return errors.New("a short error from the kernel")
	}
	code := int32(nl.NativeEndian().Uint32(m.Data[:4]))
	if code == 0 {
		return nil
	}
	return syscall.Errno(-code)
}

// flowOf reads the tuple of the first packet of a tracked connection out of its dump message: the addresses, the protocol, the destination port
// of tcp and udp and the type of icmp, and the raw attribute of the tuple (what a delete names the connection by). ok is false for a message that
// is not an IPv4 connection.
func flowOf(data []byte) (f Flow, tuple []byte, ok bool) {
	if len(data) < 4 {
		return Flow{}, nil, false
	}
	attrs, err := nl.ParseRouteAttr(data[4:])
	if err != nil {
		return Flow{}, nil, false
	}
	for _, a := range attrs {
		if a.Attr.Type&nlaTypeMask != nl.CTA_TUPLE_ORIG {
			continue
		}
		inner, err := nl.ParseRouteAttr(a.Value)
		if err != nil {
			return Flow{}, nil, false
		}
		var haveSrc, haveDst, haveProto bool
		for _, in := range inner {
			sub, err := nl.ParseRouteAttr(in.Value)
			if err != nil {
				return Flow{}, nil, false
			}
			switch in.Attr.Type & nlaTypeMask {
			case nl.CTA_TUPLE_IP:
				for _, s := range sub {
					switch s.Attr.Type & nlaTypeMask {
					case nl.CTA_IP_V4_SRC:
						if addr, ok := netip.AddrFromSlice(s.Value); ok && len(s.Value) == 4 {
							f.Src, haveSrc = addr, true
						}
					case nl.CTA_IP_V4_DST:
						if addr, ok := netip.AddrFromSlice(s.Value); ok && len(s.Value) == 4 {
							f.Dst, haveDst = addr, true
						}
					}
				}
			case nl.CTA_TUPLE_PROTO:
				for _, s := range sub {
					switch s.Attr.Type & nlaTypeMask {
					case nl.CTA_PROTO_NUM:
						if len(s.Value) >= 1 {
							f.Proto, haveProto = s.Value[0], true
						}
					case nl.CTA_PROTO_DST_PORT:
						if len(s.Value) >= 2 {
							f.DstPort = binary.BigEndian.Uint16(s.Value)
						}
					case ctaICMPType:
						if len(s.Value) >= 1 {
							f.ICMPType = s.Value[0]
						}
					}
				}
			}
		}
		if !haveSrc || !haveDst || !haveProto {
			return Flow{}, nil, false
		}
		// the attribute as it was (header, payload, padding): a delete names the connection by it
		raw := make([]byte, 4+len(a.Value))
		nl.NativeEndian().PutUint16(raw[0:2], uint16(len(raw)))
		nl.NativeEndian().PutUint16(raw[2:4], a.Attr.Type)
		copy(raw[4:], a.Value)
		for len(raw)%4 != 0 {
			raw = append(raw, 0)
		}
		return f, raw, true
	}
	return Flow{}, nil, false
}

// Cut implements Conntrack.
func (NetlinkConntrack) Cut(ctx context.Context, prefix netip.Prefix, keep func(Flow) bool) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, cutTimeout)
	defer cancel()
	dump, err := newCtSocket()
	if err != nil {
		return 0, err
	}
	defer dump.Close()
	del, err := newCtSocket()
	if err != nil {
		return 0, err
	}
	defer del.Close()
	if err := dump.Send(dumpRequest()); err != nil {
		return 0, err
	}
	var (
		batch   [][]byte
		deleted int
		failed  int
	)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		var buf []byte
		for _, tuple := range batch {
			req := nl.NewNetlinkRequest(ctDelete, unix.NLM_F_ACK)
			req.AddData(&nl.Nfgenmsg{NfgenFamily: unix.AF_INET, Version: nl.NFNETLINK_V0})
			req.AddRawData(tuple)
			buf = append(buf, req.Serialize()...)
		}
		if err := unix.Sendto(del.GetFd(), buf, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
			return fmt.Errorf("deleting tracked connections: %w", err)
		}
		for acked := 0; acked < len(batch); {
			msgs, _, err := del.Receive()
			if err != nil {
				return fmt.Errorf("deleting tracked connections: %w", err)
			}
			for _, m := range msgs {
				if m.Header.Type != unix.NLMSG_ERROR {
					continue
				}
				acked++
				switch err := ctErr(m); {
				case err == nil:
					deleted++
				case errors.Is(err, syscall.ENOENT):
					// it was gone already
				default:
					failed++
				}
			}
		}
		batch = batch[:0]
		return nil
	}
	for done := false; !done; {
		if err := ctx.Err(); err != nil {
			return deleted, fmt.Errorf("cutting the tracked connections took too long: %w", err)
		}
		msgs, _, err := dump.Receive()
		if err != nil {
			return deleted, fmt.Errorf("reading the tracked connections: %w", err)
		}
		for _, m := range msgs {
			switch m.Header.Type {
			case unix.NLMSG_DONE:
				done = true
				continue
			case unix.NLMSG_ERROR:
				return deleted, fmt.Errorf("reading the tracked connections: %w", ctErr(m))
			}
			f, tuple, ok := flowOf(m.Data)
			if !ok || !prefix.Contains(f.Src) || !prefix.Contains(f.Dst) || keep(f) {
				continue
			}
			batch = append(batch, tuple)
			if len(batch) >= cutBatch {
				if err := flush(); err != nil {
					return deleted, err
				}
			}
		}
	}
	if err := flush(); err != nil {
		return deleted, err
	}
	if failed > 0 {
		return deleted, fmt.Errorf("the kernel refused to delete %d tracked connections", failed)
	}
	return deleted, nil
}
