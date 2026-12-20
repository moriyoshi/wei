package scriptspice

import (
	"bufio"
	"io"
	"net"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// linkChannel links one channel of the scripted server the way a client does, and returns it linked (or the error of the link).
func linkChannel(t *testing.T, s *Server, typ, id uint8, connID uint32) (net.Conn, *bufio.Reader, error) {
	t.Helper()
	a, b := net.Pipe()
	go func() { _ = s.ServeConn(b) }()
	_ = a.SetDeadline(time.Now().Add(5 * time.Second))
	rd := bufio.NewReader(a)
	lm := spice.LinkMess{ConnectionID: connID, ChannelType: typ, ChannelID: id,
		CommonCaps: spice.CapWords(spice.CommonCapProtocolAuthSelection, spice.CommonCapMiniHeader)}
	if _, err := a.Write(lm.Encode()); err != nil {
		return nil, nil, err
	}
	reply, err := spice.ReadLinkReply(rd)
	if err != nil {
		_ = a.Close()
		return nil, nil, err
	}
	tk, err := spice.EncryptTicket(reply.PubKey, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Write(append(spice.EncodeU32(spice.AuthSpice), tk...)); err != nil {
		return nil, nil, err
	}
	var res [4]byte
	if _, err := io.ReadFull(rd, res[:]); err != nil {
		_ = a.Close()
		return nil, nil, err
	}
	_ = a.SetDeadline(time.Time{})
	return a, rd, nil
}

// mainInit reads the main channel's init message and returns the connection id it gives.
func mainInit(t *testing.T, rd *bufio.Reader) uint32 {
	t.Helper()
	h, body, err := spice.ReadMessage(rd, true)
	if err != nil || h.Type != spice.MsgMainInit {
		t.Fatalf("main init: %v, %v", h.Type, err)
	}
	mi, err := spice.DecodeMainInit(body)
	if err != nil {
		t.Fatal(err)
	}
	return mi.SessionID
}

// QEMU's SPICE server serves one client at a time: a new main channel is a new client, and every channel of the old one ends (found on
// a real Incus: a second USB redirection's own main channel ended the first one's usbredir channel).
func TestASecondMainChannelEndsTheFirstClient(t *testing.T) {
	s, err := New(Options{USB: 3})
	if err != nil {
		t.Fatal(err)
	}
	m1, rd1, err := linkChannel(t, s, spice.ChannelMain, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer m1.Close()
	id1 := mainInit(t, rd1)
	u1, rdu1, err := linkChannel(t, s, spice.ChannelUSBRedir, 0, id1)
	if err != nil {
		t.Fatal(err)
	}
	defer u1.Close()
	// The usbredir channel of the same client's id is fine; the guest speaks first.
	if _, _, err := spice.ReadMessage(rdu1, true); err != nil {
		t.Fatalf("the guest's hello: %v", err)
	}

	m2, rd2, err := linkChannel(t, s, spice.ChannelMain, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	id2 := mainInit(t, rd2)
	if id2 == id1 {
		t.Fatal("a new main channel is the same client")
	}
	// Both channels of the first client end with EOF and no message.
	for name, rd := range map[string]*bufio.Reader{"main": rd1, "usbredir": rdu1} {
		_ = m1.SetReadDeadline(time.Now().Add(3 * time.Second))
		_ = u1.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, _, err := spice.ReadMessage(rd, true); err == nil {
			t.Fatalf("the first client's %s channel still serves: %v", name, err)
		}
	}
	// Its connection id is nobody's now: a channel on it is refused, and the new client's is not.
	if c, rdc, err := linkChannel(t, s, spice.ChannelUSBRedir, 1, id1); err == nil {
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, _, err := spice.ReadMessage(rdc, true); err == nil {
			t.Fatal("a channel of an ended client is served")
		}
		c.Close()
	}
	u2, _, err := linkChannel(t, s, spice.ChannelUSBRedir, 1, id2)
	if err != nil {
		t.Fatalf("a channel of the live client: %v", err)
	}
	u2.Close()
}

// Incus gives a machine three usbredir channels; a fourth is refused at the link, as QEMU does (no reply: EOF).
func TestAUSBChannelBeyondTheThirdIsRefused(t *testing.T) {
	s, err := New(Options{USB: 5})
	if err != nil {
		t.Fatal(err)
	}
	m, rd, err := linkChannel(t, s, spice.ChannelMain, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	id := mainInit(t, rd)
	for i := uint8(0); i < MaxUSBChannels; i++ {
		c, _, err := linkChannel(t, s, spice.ChannelUSBRedir, i, id)
		if err != nil {
			t.Fatalf("channel %d: %v", i, err)
		}
		defer c.Close()
	}
	if c, rdc, err := linkChannel(t, s, spice.ChannelUSBRedir, MaxUSBChannels, id); err == nil {
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		if _, _, err := spice.ReadMessage(rdc, true); err == nil {
			t.Fatal("a fourth usbredir channel is served")
		}
		c.Close()
	}
}
