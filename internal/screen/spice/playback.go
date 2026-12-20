package spice

// The playback channel: sound from the machine to the viewer (spice-protocol, enums.h).

// Playback channel capabilities (channel caps, bit numbers).
const (
	PlaybackCapCelt051 = 0
	PlaybackCapVolume  = 1
	PlaybackCapLatency = 2
	PlaybackCapOpus    = 3
)

// Playback channel, server to client.
const (
	MsgPlaybackData    uint16 = 101
	MsgPlaybackMode    uint16 = 102
	MsgPlaybackStart   uint16 = 103
	MsgPlaybackStop    uint16 = 104
	MsgPlaybackVolume  uint16 = 105
	MsgPlaybackMute    uint16 = 106
	MsgPlaybackLatency uint16 = 107
)

// Audio data modes (the mode of a playback or record channel).
const (
	AudioModeInvalid uint16 = 0
	AudioModeRaw     uint16 = 1 // interleaved little-endian signed 16-bit samples
	AudioModeCelt    uint16 = 2
	AudioModeOpus    uint16 = 3
)

// AudioFmtS16 is the only sample format of the protocol.
const AudioFmtS16 uint16 = 1

// Limits of what a playback channel may say. They are bounds on what a server (which is a guest, so
// untrusted) can make a viewer do, not what a machine normally sends.
const (
	MaxAudioChannels = 8
	MinAudioRate     = 8000
	MaxAudioRate     = 192000
	// MaxAudioPacket is the most one data message may carry: 1 s of 48 kHz stereo S16 is 192000 bytes.
	MaxAudioPacket = 256 << 10
)

// PlaybackStart is the body of MsgPlaybackStart.
type PlaybackStart struct {
	Channels  uint32
	Format    uint16
	Frequency uint32
	Time      uint32
}

func (m PlaybackStart) Encode() []byte {
	var w Writer
	w.U32(m.Channels)
	w.U16(m.Format)
	w.U32(m.Frequency)
	w.U32(m.Time)
	return w.B
}

// DecodePlaybackStart reads and checks a start message.
func DecodePlaybackStart(b []byte) (PlaybackStart, error) {
	r := NewReader(b)
	m := PlaybackStart{r.U32(), r.U16(), r.U32(), r.U32()}
	if err := r.Err(); err != nil {
		return m, err
	}
	if m.Channels < 1 || m.Channels > MaxAudioChannels || m.Format != AudioFmtS16 || m.Frequency < MinAudioRate || m.Frequency > MaxAudioRate {
		return m, ErrTooLarge
	}
	return m, nil
}

// PlaybackData is MsgPlaybackData (and, with a mode, MsgPlaybackMode).
type PlaybackData struct {
	Time uint32
	Mode uint16 // 0 for MsgPlaybackData: the mode set before
	Data []byte
}

func (m PlaybackData) Encode() []byte {
	var w Writer
	w.U32(m.Time)
	w.Bytes(m.Data)
	return w.B
}

func (m PlaybackData) EncodeMode() []byte {
	var w Writer
	w.U32(m.Time)
	w.U16(m.Mode)
	w.Bytes(m.Data)
	return w.B
}

// DecodePlaybackData reads a data message; withMode says it is the one that names the mode. The data is a
// view of b, not a copy, and at most MaxAudioPacket bytes.
func DecodePlaybackData(b []byte, withMode bool) (PlaybackData, error) {
	r := NewReader(b)
	m := PlaybackData{Time: r.U32()}
	if withMode {
		m.Mode = r.U16()
	}
	m.Data = r.Rest()
	if err := r.Err(); err != nil {
		return m, err
	}
	if len(m.Data) > MaxAudioPacket {
		return m, ErrTooLarge
	}
	return m, nil
}

// EncodePlaybackVolume is the body of MsgPlaybackVolume: one 16-bit level per channel.
func EncodePlaybackVolume(v []uint16) []byte {
	var w Writer
	w.U8(uint8(len(v)))
	for _, x := range v {
		w.U16(x)
	}
	return w.B
}

func DecodePlaybackVolume(b []byte) ([]uint16, error) {
	r := NewReader(b)
	n := int(r.U8())
	if n > MaxAudioChannels {
		return nil, ErrTooLarge
	}
	v := make([]uint16, 0, n)
	for i := 0; i < n; i++ {
		v = append(v, r.U16())
	}
	return v, r.Err()
}

func EncodePlaybackMute(mute bool) []byte {
	if mute {
		return []byte{1}
	}
	return []byte{0}
}

func DecodePlaybackMute(b []byte) (bool, error) {
	r := NewReader(b)
	v := r.U8()
	return v != 0, r.Err()
}
