package client_test

import (
	"bytes"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/scriptspice"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

type fakeSink struct {
	mu      sync.Mutex
	starts  [][3]int
	data    bytes.Buffer
	stops   int
	mutes   []bool
	volumes [][]uint16
}

func (f *fakeSink) AudioStart(c, r int, m uint16) {
	f.mu.Lock()
	f.starts = append(f.starts, [3]int{c, r, int(m)})
	f.mu.Unlock()
}
func (f *fakeSink) AudioData(b []byte) { f.mu.Lock(); f.data.Write(b); f.mu.Unlock() }
func (f *fakeSink) AudioStop()         { f.mu.Lock(); f.stops++; f.mu.Unlock() }
func (f *fakeSink) AudioVolume(v []uint16) {
	f.mu.Lock()
	f.volumes = append(f.volumes, v)
	f.mu.Unlock()
}
func (f *fakeSink) AudioMute(m bool)       { f.mu.Lock(); f.mutes = append(f.mutes, m); f.mu.Unlock() }
func (f *fakeSink) get(fn func(*fakeSink)) { f.mu.Lock(); fn(f); f.mu.Unlock() }

func audioRig(t *testing.T, so scriptspice.Options, modes []uint16) (*rig, *fakeSink, chan bool, chan error) {
	sink := &fakeSink{}
	avail, ended := make(chan bool, 1), make(chan error, 1)
	so.Audio = true
	r := newRig(t, so, client.Options{Audio: sink, AudioModes: modes,
		OnAudioAvailable: func(a bool) {
			select {
			case avail <- a:
			default:
			}
		},
		OnAudioEnd: func(err error) { ended <- err }})
	return r, sink, avail, ended
}

func TestPlaybackRawReachesTheSinkOnlyWhileOn(t *testing.T) {
	r, sink, avail, _ := audioRig(t, scriptspice.Options{}, []uint16{spice.AudioModeRaw})
	r.run()
	if a := <-avail; !a {
		t.Fatal("playback channel not offered")
	}
	if _, ok := r.srv.WaitEvent("channel playback", 0, 300*time.Millisecond); ok {
		t.Fatal("the channel was opened before the person turned sound on")
	}
	r.cl.SetAudio(true)
	if _, ok := r.srv.WaitEvent("channel playback linked", 0, 3*time.Second); !ok {
		t.Fatal("no playback channel after SetAudio(true)")
	}
	waitFor(t, "playback conn", func() bool { return r.srv.AudioStart(2, 48000, 0) == nil })
	tone := scriptspice.Tone(2, 48000, 20, 440)
	if err := r.srv.AudioData(tone); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "data", func() bool { n := 0; sink.get(func(s *fakeSink) { n = s.data.Len() }); return n == len(tone) })
	sink.get(func(s *fakeSink) {
		if len(s.starts) != 1 || s.starts[0] != [3]int{2, 48000, int(spice.AudioModeRaw)} {
			t.Errorf("starts = %v", s.starts)
		}
	})
	_ = r.srv.AudioMessage(spice.MsgPlaybackMute, spice.EncodePlaybackMute(true))
	_ = r.srv.AudioMessage(spice.MsgPlaybackVolume, spice.EncodePlaybackVolume([]uint16{100, 200}))
	_ = r.srv.AudioStop()
	waitFor(t, "stop, mute and volume", func() bool {
		ok := false
		sink.get(func(s *fakeSink) { ok = s.stops >= 1 && len(s.mutes) == 1 && s.mutes[0] && len(s.volumes) == 1 })
		return ok
	})
	r.cl.SetAudio(false)
	waitFor(t, "channel closed", func() bool { _, ok := r.srv.WaitEvent("channel playback closed", 0, 10*time.Millisecond); return ok })
	if got := r.cl.Stats.AudioBytes.Load(); got != int64(len(tone)) {
		t.Errorf("audioBytes = %d", got)
	}
}

func TestPlaybackOpusOnlyWhenTheSinkPlaysIt(t *testing.T) {
	r, _, _, _ := audioRig(t, scriptspice.Options{AudioOpus: true}, []uint16{spice.AudioModeRaw})
	r.run()
	r.cl.SetAudio(true)
	waitFor(t, "channel", func() bool {
		_, ok := r.srv.WaitEvent("channel playback linked opus=false", 0, 10*time.Millisecond)
		return ok
	})
	r2, sink, _, _ := audioRig(t, scriptspice.Options{AudioOpus: true}, []uint16{spice.AudioModeRaw, spice.AudioModeOpus})
	r2.run()
	r2.cl.SetAudio(true)
	waitFor(t, "channel", func() bool {
		_, ok := r2.srv.WaitEvent("channel playback linked opus=true", 0, 10*time.Millisecond)
		return ok
	})
	waitFor(t, "start", func() bool { return r2.srv.AudioStart(2, 48000, spice.AudioModeOpus) == nil })
	waitFor(t, "mode", func() bool { n := 0; sink.get(func(s *fakeSink) { n = len(s.starts) }); return n > 0 })
	sink.get(func(s *fakeSink) {
		if s.starts[len(s.starts)-1][2] != int(spice.AudioModeOpus) {
			t.Errorf("starts = %v", s.starts)
		}
	})
}

func TestPlaybackHostileMessagesEndTheSoundNotTheSession(t *testing.T) {
	for name, m := range map[string]struct {
		typ  uint16
		body []byte
	}{
		"zero channels":     {spice.MsgPlaybackStart, spice.PlaybackStart{Channels: 0, Format: 1, Frequency: 48000}.Encode()},
		"huge rate":         {spice.MsgPlaybackStart, spice.PlaybackStart{Channels: 2, Format: 1, Frequency: 1 << 30}.Encode()},
		"truncated start":   {spice.MsgPlaybackStart, []byte{1, 2}},
		"celt":              {spice.MsgPlaybackMode, spice.PlaybackData{Mode: spice.AudioModeCelt}.EncodeMode()},
		"oversized packet":  {spice.MsgPlaybackData, make([]byte, spice.MaxAudioPacket+8)},
		"too many volumes":  {spice.MsgPlaybackVolume, append([]byte{200}, make([]byte, 400)...)},
		"truncated volumes": {spice.MsgPlaybackVolume, []byte{4, 1, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			r, _, _, ended := audioRig(t, scriptspice.Options{}, []uint16{spice.AudioModeRaw})
			r.run()
			r.cl.SetAudio(true)
			waitFor(t, "channel", func() bool { return r.srv.AudioStart(2, 48000, 0) == nil })
			_ = r.srv.AudioMessage(m.typ, m.body)
			select {
			case <-ended:
			case <-time.After(3 * time.Second):
				t.Fatal("the sound channel was not ended")
			}
			select {
			case <-r.cl.Done():
				t.Fatal("the session ended with the sound channel")
			default:
			}
		})
	}
}

func TestNoSoundDevice(t *testing.T) {
	sink := &fakeSink{}
	avail := make(chan bool, 1)
	r := newRig(t, scriptspice.Options{}, client.Options{Audio: sink, AudioModes: []uint16{spice.AudioModeRaw}, OnAudioAvailable: func(a bool) { avail <- a }})
	r.run()
	if <-avail {
		t.Fatal("offered")
	}
	r.cl.SetAudio(true)
	if _, ok := r.srv.WaitEvent("channel playback", 0, 300*time.Millisecond); ok {
		t.Fatal("opened a channel the machine does not have")
	}
	if r.cl.AudioAvailable() {
		t.Fatal("AudioAvailable")
	}
}
