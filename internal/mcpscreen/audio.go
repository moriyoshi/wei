package mcpscreen

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"sync"
	"time"

	scrclient "github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

// The machine's sound for an AI client: a bounded clip of what the machine plays, never a microphone and never the host's sound.
// The daemon's own viewer of the screen opens the playback channel for the length of the clip (so it works whether or not a
// person's browser has Sound on) and closes it again. The clip is kept in memory for the call only; nothing is written to disk or
// to a log.

const (
	// MaxAudioSeconds is the longest clip; DefaultAudioSeconds the default.
	MaxAudioSeconds     = 30
	DefaultAudioSeconds = 5
	// MaxAudioBytes bounds the WAV file of a clip (and so the reply).
	MaxAudioBytes = 4 << 20
	// audioSourceKeep bounds what is held before it is converted: 30 s of 48 kHz stereo.
	audioSourceKeep = 30 * 48000 * 2 * 2
	// silentPeak is the loudest sample (of 32768) a clip may have and still be called silent: -60 dBFS.
	silentPeak = 33
)

var (
	// ErrAudioBusy: a capture is already running on this screen.
	ErrAudioBusy = errors.New("a capture is already running on this screen")
	// ErrNoSound: the machine has no sound device (or, on a desktop, no sound server).
	ErrNoSound = errors.New("this machine has no sound device")
)

// AudioSpec says what clip to make.
type AudioSpec struct {
	Seconds  int // 1 to MaxAudioSeconds
	Rate     int // 16000 or 48000
	Channels int // 1 or 2
}

// AudioBytes is the size of the WAV file a spec makes.
func (a AudioSpec) AudioBytes() int { return 44 + a.Seconds*a.Rate*a.Channels*2 }

// AudioClip is a finished capture.
type AudioClip struct {
	WAV []byte
	// SoundSeconds is how much of the clip the machine really played (the rest is silence it did not send).
	SoundSeconds float64
	// PeakDB and RMSDB are levels in dBFS (0 is full scale), of the clip; -Inf for a clip of pure silence.
	PeakDB, RMSDB float64
	Silent        bool
	SourceRate    int
	SourceChans   int
}

// audioSink collects what the viewer hands over while a capture runs.
type audioSink struct {
	mu       sync.Mutex
	on       bool
	chans    int
	rate     int
	mode     uint16
	pcm      []byte // interleaved S16LE at rate, with silence where the machine sent nothing
	soundB   int
	start    time.Time
	nextAt   time.Time // where the sound received so far ends, in wall time
	dropped  int
	avail    bool
	known    bool
	availSig chan struct{}
}

func newAudioSink() *audioSink { return &audioSink{availSig: make(chan struct{})} }

func (a *audioSink) setAvail(v bool) {
	a.mu.Lock()
	a.avail, a.known = v, true
	select {
	case <-a.availSig:
	default:
		close(a.availSig)
	}
	a.mu.Unlock()
}

func (a *audioSink) isAvail() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.avail }

func (a *audioSink) AudioStart(ch, rate int, mode uint16) {
	a.mu.Lock()
	a.chans, a.rate, a.mode = ch, rate, mode
	a.mu.Unlock()
}

func (a *audioSink) AudioData(b []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.on || a.chans == 0 || a.rate == 0 || a.mode != spice.AudioModeRaw {
		return
	}
	frame := a.chans * 2
	b = b[:len(b)/frame*frame]
	now := time.Now()
	// silence for the time the machine sent nothing (it stops sending when it plays nothing)
	if gap := now.Sub(a.nextAt); !a.nextAt.IsZero() && gap > 60*time.Millisecond {
		n := int(gap.Seconds()*float64(a.rate)) * frame
		n = min(n, audioSourceKeep-len(a.pcm))
		if n > 0 {
			a.pcm = append(a.pcm, make([]byte, n)...)
		}
	} else if a.nextAt.IsZero() {
		n := min(int(now.Sub(a.start).Seconds()*float64(a.rate))*frame, audioSourceKeep)
		if n > 0 {
			a.pcm = append(a.pcm, make([]byte, n)...)
		}
	}
	room := audioSourceKeep - len(a.pcm)
	if len(b) > room {
		a.dropped += len(b) - room
		b = b[:max(room, 0)]
	}
	a.pcm = append(a.pcm, b...)
	a.soundB += len(b)
	dur := time.Duration(float64(len(b)/frame) / float64(a.rate) * float64(time.Second))
	if a.nextAt.Before(now) {
		a.nextAt = now
	}
	a.nextAt = a.nextAt.Add(dur)
}

func (a *audioSink) AudioStop()           {}
func (a *audioSink) AudioVolume([]uint16) {}
func (a *audioSink) AudioMute(bool)       {}

// audioOptions are the client options that make the viewer able to capture.
func (s *Session) audioOptions(o *scrclient.Options) {
	s.aud = newAudioSink()
	o.Audio = s.aud
	o.AudioModes = []uint16{spice.AudioModeRaw}
	o.OnAudioAvailable = s.aud.setAvail
}

// CaptureAudio records the machine's sound for spec.Seconds and returns it as a WAV file. It returns ErrNoSound when the machine has no
// sound device, and ErrAudioBusy when a capture is already running on this screen.
func (s *Session) CaptureAudio(ctx context.Context, spec AudioSpec) (*AudioClip, error) {
	if !s.audMu.TryLock() {
		return nil, ErrAudioBusy
	}
	defer s.audMu.Unlock()
	v, a := s.viewer, s.aud
	if v == nil || a == nil {
		return nil, ErrNoSound
	}
	select {
	case <-a.availSig:
	case <-time.After(3 * time.Second):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if !a.isAvail() {
		// The machine's sound may have come up after the screen opened (a desktop's sound server starts a moment after the
		// desktop): ask for the channel list again, once.
		_ = v.RefreshAudio()
		for i := 0; i < 30 && !a.isAvail(); i++ {
			select {
			case <-time.After(50 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	if !a.isAvail() {
		return nil, ErrNoSound
	}
	a.mu.Lock()
	a.on, a.pcm, a.soundB, a.dropped, a.nextAt, a.start = true, nil, 0, 0, time.Time{}, time.Now()
	a.mu.Unlock()
	v.SetAudio(true)
	defer func() {
		v.SetAudio(false)
		a.mu.Lock()
		a.on, a.pcm = false, nil
		a.mu.Unlock()
	}()
	select {
	case <-time.After(time.Duration(spec.Seconds) * time.Second):
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		return nil, ErrEnded
	}
	a.mu.Lock()
	src, chans, rate, soundB := a.pcm, a.chans, a.rate, a.soundB
	a.on = false
	a.mu.Unlock()
	if chans == 0 || rate == 0 {
		// The machine never started playing: a clip of silence, said as such.
		chans, rate = 2, 48000
	}
	clip := MakeClip(src, chans, rate, spec)
	if rate > 0 && chans > 0 {
		clip.SoundSeconds = math.Min(float64(spec.Seconds), float64(soundB)/float64(chans*2)/float64(rate))
	}
	return clip, nil
}

// MakeClip converts interleaved S16LE at srcRate and srcChans to spec's rate and channels, makes it exactly spec.Seconds long (silence
// is added at the end if the source is shorter) and wraps it as a WAV file with the levels.
func MakeClip(src []byte, srcChans, srcRate int, spec AudioSpec) *AudioClip {
	n := len(src) / 2 / max(srcChans, 1)
	left := make([]float64, n)
	right := make([]float64, n)
	for i := 0; i < n; i++ {
		l := float64(int16(binary.LittleEndian.Uint16(src[(i*srcChans)*2:])))
		r := l
		if srcChans > 1 {
			r = float64(int16(binary.LittleEndian.Uint16(src[(i*srcChans+1)*2:])))
		}
		left[i], right[i] = l, r
	}
	outN := spec.Seconds * spec.Rate
	l := resample(left, srcRate, spec.Rate, outN)
	r := resample(right, srcRate, spec.Rate, outN)
	wav := make([]byte, 44, 44+outN*spec.Channels*2)
	var peak int
	var sumSq float64
	count := 0
	put := func(v float64) {
		x := int(math.Round(v))
		x = max(-32768, min(32767, x))
		if ax := abs(x); ax > peak {
			peak = ax
		}
		sumSq += float64(x) * float64(x)
		count++
		wav = binary.LittleEndian.AppendUint16(wav, uint16(int16(x)))
	}
	for i := 0; i < outN; i++ {
		if spec.Channels == 1 {
			put((l[i] + r[i]) / 2)
		} else {
			put(l[i])
			put(r[i])
		}
	}
	dataLen := outN * spec.Channels * 2
	copy(wav[0:], "RIFF")
	binary.LittleEndian.PutUint32(wav[4:], uint32(36+dataLen))
	copy(wav[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:], 16)
	binary.LittleEndian.PutUint16(wav[20:], 1)
	binary.LittleEndian.PutUint16(wav[22:], uint16(spec.Channels))
	binary.LittleEndian.PutUint32(wav[24:], uint32(spec.Rate))
	binary.LittleEndian.PutUint32(wav[28:], uint32(spec.Rate*spec.Channels*2))
	binary.LittleEndian.PutUint16(wav[32:], uint16(spec.Channels*2))
	binary.LittleEndian.PutUint16(wav[34:], 16)
	copy(wav[36:], "data")
	binary.LittleEndian.PutUint32(wav[40:], uint32(dataLen))
	db := func(x float64) float64 {
		if x <= 0 {
			return math.Inf(-1)
		}
		return 20 * math.Log10(x/32768)
	}
	rms := 0.0
	if count > 0 {
		rms = math.Sqrt(sumSq / float64(count))
	}
	return &AudioClip{WAV: wav, PeakDB: db(float64(peak)), RMSDB: db(rms), Silent: peak <= silentPeak, SourceRate: srcRate, SourceChans: srcChans}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// resample takes outN samples at dst from src at srcRate: an average over the span each output sample covers when reducing the
// rate, linear interpolation when raising it; samples past the end of src are silence.
func resample(src []float64, srcRate, dstRate, outN int) []float64 {
	out := make([]float64, outN)
	if len(src) == 0 || srcRate <= 0 {
		return out
	}
	ratio := float64(srcRate) / float64(dstRate)
	for i := range out {
		a := float64(i) * ratio
		b := a + ratio
		if int(a) >= len(src) {
			break
		}
		if ratio > 1 {
			lo, hi := int(a), min(int(math.Ceil(b)), len(src))
			sum := 0.0
			for j := lo; j < hi; j++ {
				sum += src[j]
			}
			out[i] = sum / float64(max(hi-lo, 1))
			continue
		}
		j := int(a)
		f := a - float64(j)
		v := src[j]
		if j+1 < len(src) {
			v = v*(1-f) + src[j+1]*f
		}
		out[i] = v
	}
	return out
}
