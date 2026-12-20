package pulse

import "math"

// stream is one playback stream of a client: a program playing into the sink. Everything here runs with the server's lock held.
type stream struct {
	c     *conn
	idx   uint32 // the stream's channel and its sink input: the same number
	props map[string]string
	ss    sampleSpec
	cmap  []uint8
	frame int // bytes of a frame in the client's format
	// The mix of a frame of the client's channels into left and right.
	mixL, mixR []float32

	maxlen, tlen, prebuf, minreq int
	adjust, early                bool

	queue []byte // the client's bytes, queue[qoff:] is what has not played
	qoff  int
	pos   float64   // the position of the next output frame in the first frame of the queue (resampling)
	sc    []float32 // decoded frames, reused

	writeIdx, readIdx int64 // bytes the client wrote (with seeks), bytes played or flushed
	outstanding       int   // bytes requested and not yet written
	corked            bool
	playing           bool // false: waiting for the prebuffer, or run dry
	forceStart        bool
	everPlayed        bool
	vol               []uint32
	mute              bool
	drains            []uint32
	playingFor        uint64
	underrunFor       uint64
}

func (st *stream) queued() int { return len(st.queue) - st.qoff }

// layout computes the channel mix from the channel map.
func (st *stream) layout() {
	n := int(st.ss.Channels)
	st.mixL, st.mixR = make([]float32, n), make([]float32, n)
	m := st.cmap
	for c := 0; c < n; c++ {
		var pos uint8 = posMono
		if c < len(m) {
			pos = m[c]
		}
		st.mixL[c], st.mixR[c] = downmix(pos, n)
	}
	// Keep a surround mix from clipping where it adds up: scale by the loudest sum.
	var sl, sr float32
	for c := 0; c < n; c++ {
		sl += st.mixL[c]
		sr += st.mixR[c]
	}
	if m := max(sl, sr); m > 2 {
		for c := 0; c < n; c++ {
			st.mixL[c] *= 2 / m
			st.mixR[c] *= 2 / m
		}
	}
}

// fixAttr gives the buffer attributes the values the server will use: PulseAudio's rules (fix_playback_buffer_attr), with a target
// of 250 ms and a request size of 20 ms.
func (st *stream) fixAttr(maxlength, tlength, prebuf, minreq uint32) {
	fs := st.frame
	rate := int(st.ss.Rate)
	bytesOf := func(ms int) int { return (rate*ms/1000 + 1) * fs }
	align := func(v int) int { return v - v%fs }
	maxl := maxStreamBuffer / fs * fs
	if maxlength != invalidIndex && int(maxlength) < maxl {
		maxl = int(maxlength)
	}
	if maxl < fs {
		maxl = fs
	}
	tl := bytesOf(250)
	if tlength != invalidIndex {
		tl = int(tlength)
	}
	tl = align(tl)
	if tl <= 0 {
		tl = fs
	}
	tl = min(tl, align(maxl))
	mr := int(minreq)
	if minreq == invalidIndex {
		mr = min(bytesOf(20), align(tl/4))
	}
	mr = align(mr)
	if mr <= 0 {
		mr = fs
	}
	if tl < mr+fs {
		tl = mr + fs
	}
	if tl > maxl {
		maxl = tl
	}
	pb := tl
	if prebuf != invalidIndex {
		pb = int(prebuf)
	}
	pb = align(min(pb, tl))
	st.maxlen, st.tlen, st.prebuf, st.minreq = maxl, tl, pb, mr
}

// topUp asks the client for what it is missing, when that is at least a request.
func (st *stream) topUp() {
	missing := st.tlen - st.queued() - st.outstanding
	if missing >= st.minreq && missing > 0 {
		st.outstanding += missing
		st.c.sendPacket(new(tagWriter).u32(cmdRequest).u32(invalidIndex).u32(st.idx).u32(uint32(missing)).b)
	}
}

// write takes data of the client. It returns what did not fit.
func (st *stream) write(p []byte, seek int, off int64) {
	s := st.c.s
	if off > 0 && seek == seekRelative {
		// A seek forward leaves silence.
		pad := int(min(off, int64(st.maxlen)))
		if pad > st.maxlen-st.queued() {
			pad = max(0, st.maxlen-st.queued())
		}
		pad -= pad % st.frame
		if pad > 0 && s.queuedTotal+pad <= maxQueuedTotal {
			st.queue = append(st.queue, make([]byte, pad)...)
			s.queuedTotal += pad
			st.writeIdx += int64(pad)
		}
	}
	room := min(st.maxlen-st.queued(), maxQueuedTotal-s.queuedTotal)
	if room < 0 {
		room = 0
	}
	if len(p) > room {
		s.dropped += int64(len(p) - room)
		p = p[:room]
		st.c.sendPacket(new(tagWriter).u32(cmdOverflow).u32(invalidIndex).u32(st.idx).b)
	}
	if len(p) == 0 {
		return
	}
	st.queue = append(st.queue, p...)
	s.queuedTotal += len(p)
	st.writeIdx += int64(len(p))
	st.outstanding = max(0, st.outstanding-len(p))
}

// advance drops n bytes that played.
func (st *stream) advance(n int) {
	st.qoff += n
	st.c.s.queuedTotal -= n
	st.readIdx += int64(n)
	if st.qoff == len(st.queue) {
		st.queue, st.qoff = st.queue[:0], 0
	} else if st.qoff >= 1<<16 && st.qoff > len(st.queue)/2 {
		k := copy(st.queue, st.queue[st.qoff:])
		st.queue, st.qoff = st.queue[:k], 0
	}
}

// flush drops everything that has not played.
func (st *stream) flush() {
	n := st.queued()
	st.c.s.queuedTotal -= n
	st.queue, st.qoff = st.queue[:0], 0
	st.readIdx = st.writeIdx
	st.pos = 0
	st.playing = false
	st.forceStart = false
	st.outstanding = 0
}

// release gives back what the stream holds.
func (st *stream) release() {
	st.c.s.queuedTotal -= st.queued()
	st.queue, st.qoff = nil, 0
	st.sc = nil
}

// step plays one chunk of the stream into mix. It says whether the stream put anything in.
func (st *stream) step(mix []float32) bool {
	if st.corked {
		return false
	}
	if !st.playing {
		need := max(st.prebuf, st.frame)
		if !st.forceStart && st.queued() < need {
			return false
		}
		st.forceStart = false
		st.playing = true
		st.everPlayed = true
		st.playingFor = 0
		st.underrunFor = math.MaxUint64
		if st.c.version >= 13 {
			st.c.sendPacket(new(tagWriter).u32(cmdStarted).u32(invalidIndex).u32(st.idx).b)
		}
	}
	g := meanGain(st.vol)
	if st.mute {
		g = 0
	}
	produced, consumed := st.render(mix, g)
	st.advance(consumed)
	st.playingFor += uint64(consumed)
	if produced < ChunkFrames {
		// Run dry.
		st.playing = false
		st.pos = 0
		st.underrunFor = 0
		if len(st.drains) > 0 {
			for _, tag := range st.drains {
				st.c.sendPacket(new(tagWriter).u32(cmdReply).u32(tag).b)
			}
			st.drains = nil
		} else {
			w := new(tagWriter).u32(cmdUnderflow).u32(invalidIndex).u32(st.idx)
			if st.c.version >= 23 {
				w.s64(st.readIdx)
			}
			st.c.sendPacket(w.b)
		}
	}
	st.topUp()
	return produced > 0
}

// render mixes up to one chunk of the queue, resampled to 48 kHz, into mix. It returns the frames made and the bytes of the queue used.
func (st *stream) render(mix []float32, g float32) (produced, consumed int) {
	fs := st.frame
	data := st.queue[st.qoff:]
	avail := len(data) / fs
	if avail == 0 {
		return 0, 0
	}
	step := float64(st.ss.Rate) / OutRate
	need := int(st.pos+step*ChunkFrames) + 2
	if need > avail {
		need = avail
	}
	f := st.ss.Format
	bps := bytesPer(f)
	ch := int(st.ss.Channels)
	if cap(st.sc) < 2*need {
		st.sc = make([]float32, 2*need)
	}
	sc := st.sc[:2*need]
	for i := 0; i < need; i++ {
		var l, r float32
		base := i * fs
		for c := 0; c < ch; c++ {
			v := sample(f, data[base+c*bps:])
			l += v * st.mixL[c]
			r += v * st.mixR[c]
		}
		sc[2*i], sc[2*i+1] = l, r
	}
	pos := st.pos
	for produced < ChunkFrames {
		i := int(pos)
		if i >= need {
			break
		}
		var l, r float32
		if step > 1 {
			i1 := min(int(pos+step), need)
			if i1 <= i {
				i1 = i + 1
			}
			for k := i; k < i1; k++ {
				l += sc[2*k]
				r += sc[2*k+1]
			}
			n := float32(i1 - i)
			l, r = l/n, r/n
		} else {
			frac := float32(pos - float64(i))
			j := i + 1
			if j >= need {
				j = i
			}
			l = sc[2*i]*(1-frac) + sc[2*j]*frac
			r = sc[2*i+1]*(1-frac) + sc[2*j+1]*frac
		}
		mix[2*produced] += l * g
		mix[2*produced+1] += r * g
		pos += step
		produced++
	}
	used := int(pos)
	if used >= avail {
		used = avail
		pos = 0
	} else {
		pos -= float64(used)
	}
	st.pos = pos
	return produced, used * fs
}
