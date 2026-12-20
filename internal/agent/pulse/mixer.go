package pulse

import (
	"encoding/binary"
	"math"
)

// The output of the sound server: 48 kHz, stereo, 16 bits, in chunks of 20 ms.
const (
	OutRate     = 48000
	OutChannels = 2
	// ChunkFrames is the frames of one chunk (20 ms); ChunkBytes its size as S16LE.
	ChunkFrames = OutRate / 50
	ChunkBytes  = ChunkFrames * OutChannels * 2
)

// bytesPer is the size of one sample of a format, or 0 for a format that is not supported (A-law and mu-law).
func bytesPer(f uint8) int {
	switch f {
	case fmtU8:
		return 1
	case fmtS16LE, fmtS16BE:
		return 2
	case fmtS24LE, fmtS24BE:
		return 3
	case fmtF32LE, fmtF32BE, fmtS32LE, fmtS32BE, fmtS24_32LE, fmtS24_32BE:
		return 4
	}
	return 0
}

func formatName(f uint8) string {
	switch f {
	case fmtU8:
		return "u8"
	case fmtALaw:
		return "alaw"
	case fmtULaw:
		return "ulaw"
	case fmtS16LE:
		return "s16le"
	case fmtS16BE:
		return "s16be"
	case fmtF32LE:
		return "float32le"
	case fmtF32BE:
		return "float32be"
	case fmtS32LE:
		return "s32le"
	case fmtS32BE:
		return "s32be"
	case fmtS24LE:
		return "s24le"
	case fmtS24BE:
		return "s24be"
	case fmtS24_32LE:
		return "s24-32le"
	case fmtS24_32BE:
		return "s24-32be"
	}
	return "invalid"
}

// sample decodes the sample at b as a float in -1..1.
func sample(f uint8, b []byte) float32 {
	switch f {
	case fmtU8:
		return (float32(b[0]) - 128) / 128
	case fmtS16LE:
		return float32(int16(binary.LittleEndian.Uint16(b))) / 32768
	case fmtS16BE:
		return float32(int16(binary.BigEndian.Uint16(b))) / 32768
	case fmtS24LE:
		v := int32(uint32(b[0])<<8|uint32(b[1])<<16|uint32(b[2])<<24) >> 8
		return float32(v) / 8388608
	case fmtS24BE:
		v := int32(uint32(b[2])<<8|uint32(b[1])<<16|uint32(b[0])<<24) >> 8
		return float32(v) / 8388608
	case fmtS32LE:
		return float32(int32(binary.LittleEndian.Uint32(b))) / 2147483648
	case fmtS32BE:
		return float32(int32(binary.BigEndian.Uint32(b))) / 2147483648
	case fmtS24_32LE:
		return float32(int32(binary.LittleEndian.Uint32(b))<<8>>8) / 8388608
	case fmtS24_32BE:
		return float32(int32(binary.BigEndian.Uint32(b))<<8>>8) / 8388608
	case fmtF32LE:
		return finite(math.Float32frombits(binary.LittleEndian.Uint32(b)))
	case fmtF32BE:
		return finite(math.Float32frombits(binary.BigEndian.Uint32(b)))
	}
	return 0
}

// finite keeps NaN and infinities out of the mix.
func finite(v float32) float32 {
	if v != v || v > 1e6 || v < -1e6 {
		return 0
	}
	return v
}

// Channel positions of PulseAudio (PA_CHANNEL_POSITION_*) that matter for the downmix.
const (
	posMono = 0
	posFL   = 1
	posFR   = 2
	posFC   = 3
	posRC   = 4
	posRL   = 5
	posRR   = 6
	posLFE  = 7
	posFLC  = 8
	posFRC  = 9
	posSL   = 10
	posSR   = 11
	posAux0 = 12
	posAuxN = 43
	posTC   = 44
	posTFL  = 45
	posTFR  = 46
	posTFC  = 47
	posTRL  = 48
	posTRR  = 49
	posTRC  = 50
)

// downmix says how much of a channel goes to the left and to the right output.
func downmix(pos uint8, channels int) (l, r float32) {
	if channels == 1 {
		return 1, 1
	}
	const c = 0.7071
	switch {
	case pos == posFL || pos == posFLC:
		return 1, 0
	case pos == posFR || pos == posFRC:
		return 0, 1
	case pos == posRL || pos == posSL || pos == posTFL || pos == posTRL:
		return 0.8, 0
	case pos == posRR || pos == posSR || pos == posTFR || pos == posTRR:
		return 0, 0.8
	case pos == posMono || pos == posFC || pos == posRC || pos == posTC || pos == posTFC || pos == posTRC:
		return c, c
	case pos == posLFE:
		return 0, 0
	case pos >= posAux0 && pos <= posAuxN:
		if (pos-posAux0)%2 == 0 {
			return 1, 0
		}
		return 0, 1
	}
	return c, c
}

// defaultMap is the channel map libpulse would use for n channels (pa_channel_map_init_auto, ALSA style).
func defaultMap(n int) []uint8 {
	switch n {
	case 1:
		return []uint8{posMono}
	case 2:
		return []uint8{posFL, posFR}
	case 3:
		return []uint8{posFL, posFR, posFC}
	case 4:
		return []uint8{posFL, posFR, posRL, posRR}
	case 5:
		return []uint8{posFL, posFR, posRL, posRR, posFC}
	case 6:
		return []uint8{posFL, posFR, posRL, posRR, posFC, posLFE}
	case 7:
		return []uint8{posFL, posFR, posFC, posLFE, posRC, posSL, posSR}
	case 8:
		return []uint8{posFL, posFR, posRL, posRR, posFC, posLFE, posSL, posSR}
	}
	m := make([]uint8, n)
	for i := range m {
		m[i] = uint8(posAux0 + i)
	}
	return m
}

// gain turns a volume of PulseAudio (65536 is 100 %, and the scale is cubic) into a factor, at most 4 (+12 dB).
func gain(v uint32) float32 {
	f := float64(v) / volumeNorm
	if f > 1.5874 {
		f = 1.5874
	}
	return float32(f * f * f)
}

// meanGain is the gain of a stream, whatever its channels: the mean of the gains of its volumes.
func meanGain(vols []uint32) float32 {
	if len(vols) == 0 {
		return 1
	}
	var s float32
	for _, v := range vols {
		s += gain(v)
	}
	return s / float32(len(vols))
}

// toS16 clamps a mixed sample and converts it.
func toS16(v float32) int16 {
	switch {
	case v >= 1:
		return 32767
	case v <= -1:
		return -32768
	}
	return int16(v * 32767)
}
