package spice

import "testing"

func TestPlaybackRoundTrip(t *testing.T) {
	s, err := DecodePlaybackStart(PlaybackStart{Channels: 2, Format: AudioFmtS16, Frequency: 48000, Time: 7}.Encode())
	if err != nil || s.Channels != 2 || s.Frequency != 48000 {
		t.Fatalf("%+v %v", s, err)
	}
	d, err := DecodePlaybackData(PlaybackData{Time: 3, Mode: AudioModeOpus, Data: []byte{1, 2, 3}}.EncodeMode(), true)
	if err != nil || d.Mode != AudioModeOpus || len(d.Data) != 3 {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestPlaybackLimits(t *testing.T) {
	for _, st := range []PlaybackStart{{0, 1, 48000, 0}, {9, 1, 48000, 0}, {2, 2, 48000, 0}, {2, 1, 100, 0}, {2, 1, 1 << 31, 0}} {
		if _, err := DecodePlaybackStart(st.Encode()); err == nil {
			t.Errorf("%+v accepted", st)
		}
	}
	if _, err := DecodePlaybackData(PlaybackData{Data: make([]byte, MaxAudioPacket+1)}.Encode(), false); err == nil {
		t.Error("oversized packet accepted")
	}
}

func FuzzPlaybackDecoders(f *testing.F) {
	f.Add([]byte{2, 0, 0, 0, 1, 0, 0x80, 0xbb, 0, 0, 0, 0, 0, 0})
	f.Add([]byte{4, 1, 0, 2, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		if m, err := DecodePlaybackStart(b); err == nil && (m.Channels > MaxAudioChannels || m.Frequency > MaxAudioRate) {
			t.Fatal("out of bounds start accepted")
		}
		for _, w := range []bool{false, true} {
			if m, err := DecodePlaybackData(b, w); err == nil && len(m.Data) > MaxAudioPacket {
				t.Fatal("oversized data accepted")
			}
		}
		if v, err := DecodePlaybackVolume(b); err == nil && len(v) > MaxAudioChannels {
			t.Fatal("too many volumes")
		}
		_, _ = DecodePlaybackMute(b)
	})
}
