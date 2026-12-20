package client

import (
	"fmt"
	"slices"

	"github.com/moriyoshi/wei/internal/screen/spice"
)

// AudioSink receives the sound of the machine (the playback channel). Its methods are called on the goroutine of that
// channel and must be quick; AudioData's slice is the client's, so what is kept must be copied. What it is given is
// bounded: at most spice.MaxAudioChannels channels, a rate between spice.MinAudioRate and MaxAudioRate and a packet
// of at most spice.MaxAudioPacket bytes. The client opens the channel only while SetAudio(true) is in force.
type AudioSink interface {
	// AudioStart says that sound is about to come, in the mode (spice.AudioModeRaw: interleaved S16LE, or AudioModeOpus:
	// one Opus packet a message). It is said again when the mode changes.
	AudioStart(channels, rate int, mode uint16)
	AudioData(data []byte)
	AudioStop()
	// AudioVolume is the machine's own volume per channel (0 to 65535); AudioMute its mute switch.
	AudioVolume(v []uint16)
	AudioMute(mute bool)
}

func audioCaps(modes []uint16) []int {
	bits := []int{spice.PlaybackCapVolume}
	if slices.Contains(modes, spice.AudioModeOpus) {
		bits = append(bits, spice.PlaybackCapOpus)
	}
	return bits
}

// noteAudioChannel reads the machine's channel list for a playback channel and says what it found (each time a list comes).
func (c *Client) noteAudioChannel(l spice.ChannelsList) {
	if c.opt.Audio == nil {
		return
	}
	avail := false
	var id uint8
	for _, e := range l.Channels {
		if e.Type == spice.ChannelPlayback && !avail {
			avail, id = true, e.ID
		}
	}
	c.mu.Lock()
	c.audioAvail, c.audioID = avail, id
	c.mu.Unlock()
	if c.opt.OnAudioAvailable != nil {
		c.opt.OnAudioAvailable(avail)
	}
}

// RefreshAudio asks the machine for its channel list again, for a machine whose sound came up after the screen was opened (the
// sound server of a desktop starts a moment after the desktop does). The answer reaches OnAudioAvailable.
func (c *Client) RefreshAudio() error {
	c.mu.Lock()
	m := c.mainCh
	c.mu.Unlock()
	if m == nil || c.opt.Audio == nil {
		return nil
	}
	return m.send(spice.MsgcMainAttachChannels, nil)
}

// AudioAvailable reports whether the machine offers a playback channel (known once the connection is up).
func (c *Client) AudioAvailable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.audioAvail
}

// SetAudio opens the playback channel (on) or closes it. It is the person's switch: the machine is not asked for sound
// until it is on, and a machine without a sound device is not an error here (see AudioAvailable and OnAudioAvailable).
func (c *Client) SetAudio(on bool) {
	if c.opt.Audio == nil {
		return
	}
	c.mu.Lock()
	c.audioWanted = on
	c.mu.Unlock()
	c.syncAudio()
}

func (c *Client) syncAudio() {
	c.mu.Lock()
	open, have := c.audioWanted && c.audioAvail && c.ctx != nil && c.ctx.Err() == nil, c.audioCh
	if open && have == nil && !c.audioOpening {
		c.audioOpening = true
		sid := c.sessionID
		c.mu.Unlock()
		go c.runAudio(sid)
		return
	}
	if !c.audioWanted && have != nil {
		c.audioCh = nil
		c.mu.Unlock()
		have.close()
		c.opt.Audio.AudioStop()
		return
	}
	c.mu.Unlock()
}

func (c *Client) runAudio(sid uint32) {
	ch, err := c.openChannel(c.ctx, spice.ChannelPlayback, c.audioID, sid)
	c.mu.Lock()
	c.audioOpening = false
	if err != nil || !c.audioWanted {
		c.mu.Unlock()
		if ch != nil {
			ch.close()
		}
		if err != nil && c.ctx.Err() == nil {
			c.logf("audio: %v", err)
			c.audioFailed(err)
		}
		return
	}
	c.audioCh = ch
	c.extra = append(c.extra, ch)
	c.mu.Unlock()
	err = ch.loop(c.handleAudio)
	c.mu.Lock()
	if c.audioCh == ch {
		c.audioCh = nil
	}
	c.audioMode = 0
	c.audioStarted = false
	c.audioChs, c.audioRate = 0, 0
	c.mu.Unlock()
	c.opt.Audio.AudioStop()
	if err != nil && c.ctx.Err() == nil {
		// A broken sound channel ends the sound, not the session.
		c.logf("audio: %v", err)
		c.audioFailed(err)
	}
}

func (c *Client) audioFailed(err error) {
	c.mu.Lock()
	c.audioWanted = false
	c.mu.Unlock()
	if c.opt.OnAudioEnd != nil {
		c.opt.OnAudioEnd(err)
	}
}

func (c *Client) handleAudio(ch *channel, typ uint16, body []byte) error {
	sink := c.opt.Audio
	switch typ {
	case spice.MsgPlaybackStart:
		m, err := spice.DecodePlaybackStart(body)
		if err != nil {
			return fmt.Errorf("playback start: %w", err)
		}
		c.mu.Lock()
		c.audioChs, c.audioRate, c.audioStarted = int(m.Channels), int(m.Frequency), true
		if c.audioMode == 0 {
			c.audioMode = spice.AudioModeRaw
		}
		mode := c.audioMode
		c.mu.Unlock()
		sink.AudioStart(int(m.Channels), int(m.Frequency), mode)
	case spice.MsgPlaybackMode, spice.MsgPlaybackData:
		m, err := spice.DecodePlaybackData(body, typ == spice.MsgPlaybackMode)
		if err != nil {
			return fmt.Errorf("playback data: %w", err)
		}
		c.mu.Lock()
		if typ == spice.MsgPlaybackMode {
			if m.Mode != spice.AudioModeRaw && !(m.Mode == spice.AudioModeOpus && slices.Contains(c.opt.AudioModes, spice.AudioModeOpus)) {
				c.mu.Unlock()
				return fmt.Errorf("playback mode %d is not one this viewer plays (raw, and opus where the browser decodes it)", m.Mode)
			}
			changed := c.audioMode != m.Mode
			c.audioMode = m.Mode
			chs, rate, started := c.audioChs, c.audioRate, c.audioStarted
			c.mu.Unlock()
			if changed && started {
				sink.AudioStart(chs, rate, m.Mode)
			}
		} else {
			started := c.audioStarted
			c.mu.Unlock()
			if !started {
				return nil
			}
		}
		if len(m.Data) > 0 {
			c.Stats.AudioBytes.Add(int64(len(m.Data)))
			sink.AudioData(m.Data)
		}
	case spice.MsgPlaybackStop:
		c.mu.Lock()
		c.audioStarted = false
		c.mu.Unlock()
		sink.AudioStop()
	case spice.MsgPlaybackVolume:
		v, err := spice.DecodePlaybackVolume(body)
		if err != nil {
			return fmt.Errorf("playback volume: %w", err)
		}
		sink.AudioVolume(v)
	case spice.MsgPlaybackMute:
		m, err := spice.DecodePlaybackMute(body)
		if err != nil {
			return fmt.Errorf("playback mute: %w", err)
		}
		sink.AudioMute(m)
	case spice.MsgPlaybackLatency:
	default:
		c.logf("playback: ignoring message %d", typ)
	}
	return nil
}
