package scriptspice

import (
	"encoding/binary"
	"errors"
	"math"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// servePlayback reads what the viewer sends on the playback channel (acknowledgements and pongs, which the server
// ignores) until it ends.
func (ss *session) servePlayback(c *conn) error {
	for {
		if _, _, err := spice.ReadMessage(c.c, c.mini); err != nil {
			return err
		}
	}
}

func (s *Server) playConn() (*conn, error) {
	ss := s.Current()
	if ss == nil {
		return nil, errors.New("no session")
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.play == nil {
		return nil, errors.New("no playback channel")
	}
	return ss.play, nil
}

// AudioOpus reports whether the playback channel was linked with Opus on both sides.
func (s *Server) PlaybackOpus() bool {
	ss := s.Current()
	if ss == nil {
		return false
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.opus
}

// AudioStart sends START (S16, the rate and channels) and then, when mode is not 0, the MODE message with no data.
func (s *Server) AudioStart(channels, rate int, mode uint16) error {
	c, err := s.playConn()
	if err != nil {
		return err
	}
	if mode != 0 {
		if err := c.send(spice.MsgPlaybackMode, spice.PlaybackData{Mode: mode}.EncodeMode()); err != nil {
			return err
		}
	}
	return c.send(spice.MsgPlaybackStart, spice.PlaybackStart{Channels: uint32(channels), Format: spice.AudioFmtS16, Frequency: uint32(rate)}.Encode())
}

// AudioData sends one data message (raw S16LE interleaved samples, or an Opus packet in Opus mode).
func (s *Server) AudioData(data []byte) error {
	c, err := s.playConn()
	if err != nil {
		return err
	}
	return c.send(spice.MsgPlaybackData, spice.PlaybackData{Data: data}.Encode())
}

// AudioMessage sends any message of the playback channel, for hostile ones.
func (s *Server) AudioMessage(typ uint16, body []byte) error {
	c, err := s.playConn()
	if err != nil {
		return err
	}
	return c.send(typ, body)
}

func (s *Server) AudioStop() error { return s.AudioMessage(spice.MsgPlaybackStop, nil) }

// Tone returns ms milliseconds of a sine wave of freq Hz as interleaved S16LE samples, at a quarter of full scale.
func Tone(channels, rate, ms int, freq float64) []byte {
	n := rate * ms / 1000
	out := make([]byte, 0, n*channels*2)
	for i := 0; i < n; i++ {
		v := int16(8000 * math.Sin(2*math.Pi*freq*float64(i)/float64(rate)))
		for ch := 0; ch < channels; ch++ {
			out = binary.LittleEndian.AppendUint16(out, uint16(v))
		}
	}
	return out
}
