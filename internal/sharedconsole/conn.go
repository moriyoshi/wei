package sharedconsole

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// errDisconnecting: the server said it is going away.
var errDisconnecting = errors.New("the machine's SPICE server is disconnecting")

// Conn is one SPICE channel connection that the daemon itself linked: the console's main channel, or a usbredir channel of a USB
// redirection.
type Conn struct {
	typ, id   uint8
	rw        io.ReadWriteCloser
	rd        *bufio.Reader
	mini      bool
	cancel    context.CancelFunc
	closeOnce sync.Once

	wmu    sync.Mutex
	serial uint64

	// ackWindow and ackCount are the flow control of the channel: after the window's worth of messages an ACK goes back, or the
	// server stops sending.
	ackWindow, ackCount uint32
}

// dial opens one more connection of the screen and links it as channel typ/id of the connection id connID.
func dial(ctx context.Context, scr engine.Screen, typ, id uint8, connID uint32, caps []uint32, timeout time.Duration, logf func(string, ...any)) (*Conn, error) {
	front, back := net.Pipe()
	cctx, cancel := context.WithCancel(context.Background())
	go func() {
		if err := scr.Channel(cctx, back); err != nil && cctx.Err() == nil {
			logf("console: the screen's channel %d/%d ended: %v", typ, id, err)
		}
		_ = front.Close()
	}()
	c := &Conn{typ: typ, id: id, rw: front, rd: bufio.NewReaderSize(front, 64<<10), cancel: cancel}
	_ = front.SetDeadline(time.Now().Add(timeout))
	stop := context.AfterFunc(ctx, func() { _ = front.Close() })
	defer stop()
	if err := c.link(connID, caps, scr.Password()); err != nil {
		c.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	_ = front.SetDeadline(time.Time{})
	return c, nil
}

// link does the SPICE link and authentication of a channel.
func (c *Conn) link(connID uint32, caps []uint32, password string) error {
	lm := spice.LinkMess{ConnectionID: connID, ChannelType: c.typ, ChannelID: c.id,
		CommonCaps:  spice.CapWords(spice.CommonCapProtocolAuthSelection, spice.CommonCapMiniHeader),
		ChannelCaps: caps}
	if _, err := c.rw.Write(lm.Encode()); err != nil {
		return err
	}
	reply, err := spice.ReadLinkReply(c.rd)
	if err != nil {
		return err
	}
	if reply.Error != spice.LinkOK {
		return fmt.Errorf("the machine's console refused the channel (code %d)", reply.Error)
	}
	c.mini = spice.HasCap(reply.CommonCaps, spice.CommonCapMiniHeader)
	var auth []byte
	if spice.HasCap(reply.CommonCaps, spice.CommonCapProtocolAuthSelection) {
		auth = spice.EncodeU32(spice.AuthSpice)
	}
	ticket, err := spice.EncryptTicket(reply.PubKey, password)
	if err != nil {
		return err
	}
	if _, err := c.rw.Write(append(auth, ticket...)); err != nil {
		return err
	}
	var res [4]byte
	if _, err := io.ReadFull(c.rd, res[:]); err != nil {
		return err
	}
	if code := uint32(res[0]) | uint32(res[1])<<8 | uint32(res[2])<<16 | uint32(res[3])<<24; code != spice.LinkOK {
		return fmt.Errorf("the machine's console refused the channel (code %d)", code)
	}
	return nil
}

// Close closes the channel's connection.
func (c *Conn) Close() {
	c.closeOnce.Do(func() {
		c.cancel()
		_ = c.rw.Close()
	})
}

// Send writes one message.
func (c *Conn) Send(typ uint16, body []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.serial++
	_, err := c.rw.Write(spice.Marshal(typ, body, c.serial, c.mini))
	return err
}

// Next reads the next message that belongs to the channel itself: the messages every channel has (acknowledgement window, ping,
// notices) are dealt with here.
func (c *Conn) Next(logf func(string, ...any)) (spice.Header, []byte, error) {
	for {
		hdr, body, err := spice.ReadMessage(c.rd, c.mini)
		if err != nil {
			return hdr, nil, err
		}
		if c.ackWindow > 0 {
			c.ackCount++
			if c.ackCount >= c.ackWindow {
				c.ackCount = 0
				if err := c.Send(spice.MsgcAck, nil); err != nil {
					return hdr, nil, err
				}
			}
		}
		switch hdr.Type {
		case spice.MsgSetAck:
			m, err := spice.DecodeSetAck(body)
			if err != nil {
				return hdr, nil, err
			}
			c.ackWindow, c.ackCount = m.Window, 0
			if err := c.Send(spice.MsgcAckSync, m.EncodeAckSync()); err != nil {
				return hdr, nil, err
			}
		case spice.MsgPing:
			m, err := spice.DecodePing(body)
			if err != nil {
				return hdr, nil, err
			}
			if err := c.Send(spice.MsgcPong, m.EncodePong()); err != nil {
				return hdr, nil, err
			}
		case spice.MsgNotify:
			if m, err := spice.DecodeNotify(body); err == nil {
				logf("console: channel %d/%d says: severity %d", c.typ, c.id, m.Severity) // the text is the guest's side's: not logged
			}
		case spice.MsgDisconnecting:
			return hdr, nil, errDisconnecting
		case spice.MsgWaitForChannels, spice.MsgMigrate, spice.MsgMigrateData, spice.MsgList:
		default:
			return hdr, body, nil
		}
	}
}
