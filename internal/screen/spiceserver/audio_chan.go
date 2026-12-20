package spiceserver

import (
	"sync"
	"sync/atomic"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// AudioSource is the machine's sound for a viewer's playback channel: what the programs of the desktop play, as PCM. The server
// relays it and decodes nothing.
type AudioSource interface {
	// Available says whether there is sound to offer (the viewer's channel list names a playback channel only then).
	Available() bool
	// Open starts the capture. deliver gets interleaved S16LE chunks; it may be called from any goroutine, never blocks, and the
	// chunk is the source's to reuse after it returns (the server copies it). The stream is closed when the channel ends.
	Open(deliver func(pcm []byte)) (AudioStream, error)
}

// AudioStream is an open capture.
type AudioStream struct {
	Channels, Rate int
	Close          func()
}

const (
	// audioQueueMs is the most sound held for a viewer that reads slowly: older sound is dropped for newer, so the delay stays bounded.
	audioQueueMs = 400
	// audioChunkBytes bounds one DATA message.
	audioChunkBytes = 16 << 10
)

// playbackChan sends the machine's sound to the viewer. The viewer opens it only while its Sound switch is on.
type playbackChan struct {
	s  *session
	ch *channel

	mu      sync.Mutex
	queue   [][]byte
	queued  int
	maxQ    int
	sig     chan struct{}
	stopped chan struct{}
	stream  AudioStream
	once    sync.Once
	// Dropped counts bytes dropped because the viewer was slow (a test and a log line read it; the sound never goes in a log).
	Dropped atomic.Int64
}

func (p *playbackChan) start() {
	src := p.s.srv.opt.Audio
	p.sig = make(chan struct{}, 1)
	p.stopped = make(chan struct{})
	if src == nil || p.s.srv.opt.ReadOnly {
		p.ch.conn.Close()
		return
	}
	st, err := src.Open(p.deliver)
	if err != nil || st.Channels < 1 || st.Channels > spice.MaxAudioChannels || st.Rate < spice.MinAudioRate || st.Rate > spice.MaxAudioRate {
		p.s.srv.opt.Logf("spice playback: the sound could not be opened: %v", err)
		p.ch.conn.Close()
		return
	}
	p.stream = st
	p.mu.Lock()
	p.maxQ = st.Rate * st.Channels * 2 * audioQueueMs / 1000
	p.mu.Unlock()
	if err := p.ch.send(spice.MsgPlaybackMode, spice.PlaybackData{Mode: spice.AudioModeRaw}.EncodeMode()); err != nil {
		p.stop()
		return
	}
	if err := p.ch.send(spice.MsgPlaybackStart, spice.PlaybackStart{Channels: uint32(st.Channels), Format: spice.AudioFmtS16, Frequency: uint32(st.Rate)}.Encode()); err != nil {
		p.stop()
		return
	}
	go p.loop()
}

func (p *playbackChan) stop() {
	p.once.Do(func() {
		close(p.stopped)
		if p.stream.Close != nil {
			p.stream.Close()
		}
	})
}

// deliver queues a chunk, dropping the oldest sound when the queue is over its bound.
func (p *playbackChan) deliver(pcm []byte) {
	if len(pcm) == 0 {
		return
	}
	if len(pcm) > audioChunkBytes {
		pcm = pcm[:audioChunkBytes]
	}
	b := append([]byte(nil), pcm...)
	p.mu.Lock()
	p.queue = append(p.queue, b)
	p.queued += len(b)
	for p.queued > p.maxQ && len(p.queue) > 1 {
		p.queued -= len(p.queue[0])
		p.Dropped.Add(int64(len(p.queue[0])))
		p.queue = p.queue[1:]
	}
	p.mu.Unlock()
	select {
	case p.sig <- struct{}{}:
	default:
	}
}

func (p *playbackChan) loop() {
	for {
		select {
		case <-p.stopped:
			return
		case <-p.sig:
		}
		for {
			p.mu.Lock()
			if len(p.queue) == 0 {
				p.mu.Unlock()
				break
			}
			b := p.queue[0]
			p.queue = p.queue[1:]
			p.queued -= len(b)
			p.mu.Unlock()
			if err := p.ch.send(spice.MsgPlaybackData, spice.PlaybackData{Data: b}.Encode()); err != nil {
				p.s.srv.opt.Logf("spice playback: %v", err)
				p.stop()
				p.ch.conn.Close()
				return
			}
		}
	}
}

// handle: a viewer has nothing to say on this channel but acknowledgements, which run() takes.
func (p *playbackChan) handle(typ uint16, body []byte) error { return nil }
