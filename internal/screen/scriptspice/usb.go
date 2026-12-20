package scriptspice

import (
	"io"

	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/usbredir"
)

// usbSlot is one of the machine's usb-redir devices: one client at a time, and a scripted usb-guest behind it.
type usbSlot struct {
	guest *usbredir.FakeGuest
	c     *conn
}

// vmcWriter carries what the usb-guest writes as SPICEVMC_DATA messages, one packet a message (a real server may chunk differently:
// the daemon reassembles).
type vmcWriter struct{ c *conn }

func (w vmcWriter) Write(b []byte) (int, error) {
	if err := w.c.send(spice.MsgSpiceVMCData, b); err != nil {
		return 0, err
	}
	return len(b), nil
}

// serveUSB serves a usbredir channel as QEMU's usb-redir device does with spice-server's spicevmc behind it: the guest says hello at
// once, and a second client of a channel in use is linked and then gets nothing (found on a real Incus).
func (s *Server) serveUSB(c *conn, id uint8) error {
	s.mu.Lock()
	if s.usb[id] != nil {
		s.mu.Unlock()
		s.event("usbredir %d: second client, ignored", id)
		_, err := io.Copy(io.Discard, c.c)
		return err
	}
	g := usbredir.NewFakeGuest(vmcWriter{c}, s.opt.Logf)
	slot := &usbSlot{guest: g, c: c}
	s.usb[id] = slot
	s.mu.Unlock()
	s.event("channel usbredir %d linked", id)
	pr, pw := io.Pipe()
	defer func() {
		_ = pw.Close()
		s.mu.Lock()
		if s.usb[id] == slot {
			delete(s.usb, id)
		}
		s.mu.Unlock()
		s.event("channel usbredir %d closed", id)
	}()
	go func() {
		err := g.Serve(pr)
		if err != nil && g.AbortReason() != "" {
			// QEMU's parser gave up: the machine is gone.
			s.event("qemu aborted: usbredirparser: %s", g.AbortReason())
			s.mu.Lock()
			s.aborts = append(s.aborts, g.AbortReason())
			s.mu.Unlock()
			s.Stop()
		}
	}()
	for {
		h, body, err := spice.ReadMessage(c.c, c.mini)
		if err != nil {
			return err
		}
		if h.Type == spice.MsgcSpiceVMCData {
			if _, err := pw.Write(body); err != nil {
				return err
			}
		}
	}
}

// USBGuest returns the scripted usb-guest behind usbredir channel id, or nil when no client has linked it.
func (s *Server) USBGuest(id uint8) *usbredir.FakeGuest {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sl := s.usb[id]; sl != nil {
		return sl.guest
	}
	return nil
}

// Aborts returns the messages of the QEMU aborts so far: a usb-host packet of a wrong length stops the machine.
func (s *Server) Aborts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.aborts...)
}

// Stop ends every channel at once, with no message: a machine that stopped, or was killed. The console's control socket is not
// touched here, as on a real Incus (it stays open after a stop).
func (s *Server) Stop() {
	s.mu.Lock()
	conns := make([]interface{ Close() error }, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	s.event("machine stopped")
	for _, c := range conns {
		_ = c.Close()
	}
}
