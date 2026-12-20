package screentest

import (
	"math"
	"sync"
	"sync/atomic"

	"github.com/moriyoshi/wei/internal/screen/spiceserver"
)

// Sound is a fake sound device of a display: off until Enable, and Play puts sound into whatever viewer has the playback channel open.
// It is what a machine's sound looks like to the SPICE server, without a sound server or a guest.
type Sound struct {
	mu      sync.Mutex
	avail   bool
	deliver func([]byte)
	// Opens counts the viewers that opened the sound, and Closes the ones that closed it.
	Opens, Closes atomic.Int32
}

var _ spiceserver.AudioSource = (*Sound)(nil)

// Enable says whether the machine has a sound device.
func (s *Sound) Enable(on bool) { s.mu.Lock(); s.avail = on; s.mu.Unlock() }

func (s *Sound) Available() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.avail }

func (s *Sound) Open(d func([]byte)) (spiceserver.AudioStream, error) {
	s.Opens.Add(1)
	s.mu.Lock()
	s.deliver = d
	s.mu.Unlock()
	return spiceserver.AudioStream{Channels: 2, Rate: 48000, Close: func() {
		s.Closes.Add(1)
		s.mu.Lock()
		s.deliver = nil
		s.mu.Unlock()
	}}, nil
}

// Listening says whether a viewer has the sound open.
func (s *Sound) Listening() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.deliver != nil }

// Play delivers interleaved S16LE stereo 48 kHz sound to the viewer, if there is one.
func (s *Sound) Play(pcm []byte) {
	s.mu.Lock()
	d := s.deliver
	s.mu.Unlock()
	if d != nil {
		d(pcm)
	}
}

// Tone is ms milliseconds of a sine wave of freq Hz as stereo S16LE at 48 kHz, with the given amplitude (0 to 32767).
func Tone(ms int, freq float64, amp int) []byte {
	n := 48 * ms
	out := make([]byte, 0, n*4)
	for i := 0; i < n; i++ {
		v := int16(float64(amp) * math.Sin(2*math.Pi*freq*float64(i)/48000))
		out = append(out, byte(v), byte(v>>8), byte(v), byte(v>>8))
	}
	return out
}
