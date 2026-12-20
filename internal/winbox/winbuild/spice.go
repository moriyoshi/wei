package winbuild

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"time"

	"github.com/moriyoshi/wei/internal/incus"
	scrclient "github.com/moriyoshi/wei/internal/screen/client"
)

// Console is what the build asks of the installation machine's screen: a key
// press that answers "Press any key to boot from CD or DVD", and a look at the
// picture to tell a working Windows Setup from a stuck one.
type Console interface {
	// PressEnter presses Enter every `every` for `d` from the moment it has the
	// console. It must be started at once after the machine starts.
	PressEnter(ctx context.Context, vm string, d, every time.Duration) error
	// Sample says what the picture looks like now, as a hash. inUse is true
	// when someone else (the person watching the installation) holds the
	// console: the picture then can't be read, and someone is looking at it.
	Sample(ctx context.Context, vm string) (hash string, inUse bool, err error)
}

// SpiceConsole is the Console over Incus's VGA console and the SPICE client
// that the screen feature uses.
type SpiceConsole struct {
	Incus incus.API
	// Hold is how long a key stays down (default 60 ms: the trial lost keys
	// with less).
	Hold time.Duration
}

type spiceSession struct {
	con incus.Console
	cl  *scrclient.Client
}

func (s *spiceSession) close() {
	s.cl.Close()
	s.con.Close()
}

// open connects to the machine's console. The console isn't there for the
// first moments of a start, so it is asked for again for up to 15 seconds.
// force takes the console over from another session.
func (c *SpiceConsole) open(ctx context.Context, vm string, force bool, wait time.Duration) (*spiceSession, error) {
	var con incus.Console
	var err error
	end := time.Now().Add(wait)
	for {
		con, err = c.Incus.OpenVGAConsole(ctx, vm, force)
		if err == nil || incus.IsConsoleInUse(err) || time.Now().After(end) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err != nil {
		return nil, err
	}
	cl := scrclient.New(scrclient.Options{
		Dial: func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) {
			front, back, err := bufferedPair()
			if err != nil {
				return nil, err
			}
			go func() { _ = con.Channel(ctx, back) }()
			return front, nil
		},
	})
	s := &spiceSession{con: con, cl: cl}
	errc := make(chan error, 1)
	go func() { errc <- cl.Run(ctx) }()
	select {
	case err := <-errc:
		if err != nil {
			con.Close()
			return nil, err
		}
	case <-time.After(30 * time.Second):
		cl.Close()
		con.Close()
		return nil, errors.New("the console didn't come up in 30 seconds")
	case <-ctx.Done():
		cl.Close()
		con.Close()
		return nil, ctx.Err()
	}
	return s, nil
}

// PressEnter implements Console.
func (c *SpiceConsole) PressEnter(ctx context.Context, vm string, d, every time.Duration) error {
	s, err := c.open(ctx, vm, false, 15*time.Second)
	if incus.IsConsoleInUse(err) {
		// Nobody can have the console of a machine that has just been made,
		// but the press can't wait for the person to let go.
		s, err = c.open(ctx, vm, true, 15*time.Second)
	}
	if err != nil {
		return fmt.Errorf("open the console: %w", err)
	}
	defer s.close()
	hold := c.Hold
	if hold <= 0 {
		hold = 60 * time.Millisecond
	}
	for end := time.Now().Add(15 * time.Second); !s.cl.InputReady(); {
		if time.Now().After(end) {
			return errors.New("the console's input channel didn't come up")
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop := time.Now().Add(d)
	for time.Now().Before(stop) {
		if err := s.cl.Key("Enter", true); err != nil {
			return err
		}
		time.Sleep(hold)
		if err := s.cl.Key("Enter", false); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.cl.Done():
			return fmt.Errorf("the console ended: %v", s.cl.Err())
		case <-time.After(every):
		}
	}
	// Without a pause the last key may be lost when the connection closes.
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
	return nil
}

// Sample implements Console.
func (c *SpiceConsole) Sample(ctx context.Context, vm string) (string, bool, error) {
	s, err := c.open(ctx, vm, false, 5*time.Second)
	if incus.IsConsoleInUse(err) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	defer s.close()
	// A new session first shows what the display had when it joined, and the
	// pieces that have changed since arrive after it. Read the picture once
	// it has stopped changing for half a second (at most 4 seconds), or the
	// same unfinished picture is read every time and a Setup that is working
	// looks stuck. An animated spinner never settles, which is also fine: the
	// picture is then different at each look.
	read := func() string {
		var sum string
		s.cl.Frame(func(pix []byte, w, h int) {
			if len(pix) == 0 {
				return
			}
			f := fnv.New64a()
			f.Write(pix)
			sum = fmt.Sprintf("%dx%d:%x", w, h, f.Sum64())
		})
		return sum
	}
	var last string
	var since time.Time
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		sum := read()
		if sum == "" {
			continue
		}
		if sum != last {
			last, since = sum, time.Now()
			continue
		}
		if time.Since(since) >= 500*time.Millisecond {
			return sum, false, nil
		}
	}
	if last != "" {
		return last, false, nil
	}
	return "", false, errors.New("the console shows no picture")
}

// bufferedPair is a connected pair of sockets with kernel buffers (net.Pipe
// has none, and two sides that both write first would wait for each other).
func bufferedPair() (a, b net.Conn, err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	defer ln.Close()
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() { c, err := ln.Accept(); ch <- res{c, err} }()
	a, err = net.Dial("tcp", ln.Addr().String())
	if err != nil {
		return nil, nil, err
	}
	r := <-ch
	if r.err != nil {
		a.Close()
		return nil, nil, r.err
	}
	return a, r.c, nil
}
