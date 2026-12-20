//go:build !windows

package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/moriyoshi/wei/internal/agent/pulse"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
)

// The desktop's sound. The programs of the desktop play into a sound server of ours (internal/agent/pulse), which speaks the
// native protocol of PulseAudio on $XDG_RUNTIME_DIR/pulse/native of the desktop, mixes what they play into 48 kHz stereo 16-bit
// chunks of 20 ms and hands them to the SPICE server, which relays them to the viewer as the machine's playback channel. Nothing
// is installed in the machine and no sound card is needed: PulseAudio and PipeWire have nothing to play into in a container,
// and WirePlumber wants a session bus that the machine does not have (JOURNAL, "Sound without a sound server").
//
// The mixer runs while a program plays, whether or not a viewer listens (the programs need the clock), and its output is
// dropped when nobody has the Sound switch on. The sound is never written to disk or to the log.

// soundServer is the desktop's sound server, and the spiceserver.AudioSource.
type soundServer struct {
	rd   string
	user string
	logf func(string, ...any)
	srv  *pulse.Server

	mu     sync.Mutex
	reason string
}

var _ spiceserver.AudioSource = (*soundServer)(nil)

func newSoundServer(rd, user string, logf func(string, ...any)) *soundServer {
	host, _ := os.Hostname()
	return &soundServer{rd: rd, user: user, logf: logf,
		srv: pulse.New(pulse.Config{Logf: logf, User: user, Host: host, AllowPeer: pulse.PeerIsUser})}
}

func (s *soundServer) socket() string { return filepath.Join(s.rd, PulseDir, PulseSocket) }

// Reason says why there is no sound, or "".
func (s *soundServer) Reason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reason
}

// Available says whether the sound server is up.
func (s *soundServer) Available() bool { return s.srv.Available() }

// Start starts the sound server for the life of ctx. It listens before it returns, so the socket is there when the desktop is
// ready. When a sound server of the machine already owns the socket, it is left alone and its sound is not captured.
func (s *soundServer) Start(ctx context.Context, wg *sync.WaitGroup) {
	if err := s.srv.Listen(s.socket()); err != nil {
		s.mu.Lock()
		if errors.Is(err, pulse.ErrInUse) {
			s.reason = "this machine's own sound server is in use on " + s.socket() + "; the desktop's sound is not captured"
		} else {
			s.reason = "the sound server could not listen: " + err.Error()
		}
		s.mu.Unlock()
		return
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		s.srv.Serve(ctx)
	}()
}

// Open starts delivering the mix to one viewer.
func (s *soundServer) Open(deliver func([]byte)) (spiceserver.AudioStream, error) {
	remove := s.srv.AddListener(deliver)
	return spiceserver.AudioStream{Channels: pulse.OutChannels, Rate: pulse.OutRate, Close: remove}, nil
}
