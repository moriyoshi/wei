package spiceserver_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/spice"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
)

// fakeAudio is a machine's sound: Push plays a chunk into whatever viewer has the channel open.
type fakeAudio struct {
	avail   bool
	mu      sync.Mutex
	deliver func([]byte)
	opens   atomic.Int32
	closes  atomic.Int32
}

func (f *fakeAudio) Available() bool { return f.avail }
func (f *fakeAudio) Open(d func([]byte)) (spiceserver.AudioStream, error) {
	f.opens.Add(1)
	f.mu.Lock()
	f.deliver = d
	f.mu.Unlock()
	return spiceserver.AudioStream{Channels: 2, Rate: 48000, Close: func() { f.closes.Add(1) }}, nil
}
func (f *fakeAudio) Push(b []byte) {
	f.mu.Lock()
	d := f.deliver
	f.mu.Unlock()
	if d != nil {
		d(b)
	}
}

type sink struct {
	mu    sync.Mutex
	data  bytes.Buffer
	start [3]int
}

func (s *sink) AudioStart(c, r int, m uint16) {
	s.mu.Lock()
	s.start = [3]int{c, r, int(m)}
	s.mu.Unlock()
}
func (s *sink) AudioData(b []byte)   { s.mu.Lock(); s.data.Write(b); s.mu.Unlock() }
func (s *sink) AudioStop()           {}
func (s *sink) AudioVolume([]uint16) {}
func (s *sink) AudioMute(bool)       {}
func (s *sink) len() int             { s.mu.Lock(); defer s.mu.Unlock(); return s.data.Len() }

func audioServer(t *testing.T, a *fakeAudio, ro bool) (dial func() (net.Conn, error)) {
	dir := t.TempDir()
	comp := compositor.New(compositor.Config{Width: 800, Height: 600}, nil)
	srv := spiceserver.New(comp, spiceserver.Options{Audio: a, ReadOnly: ro})
	sock := filepath.Join(dir, "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { comp.Run(ctx); close(done) }()
	go srv.Serve(ctx, l)
	t.Cleanup(func() { cancel(); l.Close(); <-done; os.RemoveAll(dir) })
	return func() (net.Conn, error) { return net.Dial("unix", sock) }
}

func audioClient(t *testing.T, dial func() (net.Conn, error), s *sink) (*client.Client, chan bool) {
	avail := make(chan bool, 1)
	c := client.New(client.Options{
		Dial:  func(ctx context.Context, typ, id uint8) (io.ReadWriteCloser, error) { return dial() },
		Audio: s, AudioModes: []uint16{spice.AudioModeRaw},
		OnAudioAvailable: func(a bool) {
			select {
			case avail <- a:
			default:
			}
		},
	})
	if err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c, avail
}

func eventually(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; i < 200; i++ {
		if f() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out: %s", what)
}

func TestPlaybackRelaysTheSourcesSoundWhileTheViewerHasItOn(t *testing.T) {
	a := &fakeAudio{avail: true}
	s := &sink{}
	c, avail := audioClient(t, audioServer(t, a, false), s)
	if !<-avail {
		t.Fatal("no playback channel offered")
	}
	if a.opens.Load() != 0 {
		t.Fatal("the machine's sound was opened before the viewer turned it on")
	}
	c.SetAudio(true)
	eventually(t, "open", func() bool { return a.opens.Load() == 1 })
	want := bytes.Repeat([]byte{1, 2, 3, 4}, 960)
	for i := 0; i < 5; i++ {
		a.Push(want)
	}
	eventually(t, "data", func() bool { return s.len() == 5*len(want) })
	s.mu.Lock()
	if s.start != [3]int{2, 48000, int(spice.AudioModeRaw)} {
		t.Errorf("start %v", s.start)
	}
	s.mu.Unlock()
	c.SetAudio(false)
	eventually(t, "closed", func() bool { return a.closes.Load() == 1 })
}

func TestPlaybackNotOfferedWithoutASource(t *testing.T) {
	for name, tc := range map[string]struct {
		a  *fakeAudio
		ro bool
	}{"no sound": {&fakeAudio{}, false}, "read only": {&fakeAudio{avail: true}, true}} {
		t.Run(name, func(t *testing.T) {
			c, avail := audioClient(t, audioServer(t, tc.a, tc.ro), &sink{})
			if <-avail {
				t.Fatal("offered")
			}
			c.SetAudio(true)
			time.Sleep(200 * time.Millisecond)
			if tc.a.opens.Load() != 0 {
				t.Fatal("opened")
			}
		})
	}
}
