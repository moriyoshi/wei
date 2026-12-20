package winbuild

import "time"

// hangDetector tells a Windows Setup that is working from one that is stuck:
// working shows as a disk that grows or a picture that changes. Both flat for
// the whole window means stuck. Someone watching the console counts as a
// change: the picture can't be read then, and a person is looking at it.
type hangDetector struct {
	window time.Duration

	started bool
	mark    time.Time
	peak    int64
	hash    string
}

// minGrowth is how much the disk must grow to count (Windows writes a little
// all the time).
const minGrowth = 1 << 20

// Observe records a look at the machine and says how long nothing has changed,
// and whether that is the window. disk is the bytes the root disk uses (0 when
// Incus can't say), hash the picture ("" when it couldn't be read).
func (h *hangDetector) Observe(now time.Time, disk int64, hash string, watched bool) (still time.Duration, hung bool) {
	if !h.started {
		h.started, h.mark, h.peak, h.hash = true, now, disk, hash
		return 0, false
	}
	changed := watched
	if disk > h.peak+minGrowth {
		changed = true
	}
	if disk > h.peak {
		h.peak = disk
	}
	if hash != "" && hash != h.hash {
		changed = true
	}
	if hash != "" {
		h.hash = hash
	}
	if changed {
		h.mark = now
	}
	still = now.Sub(h.mark)
	return still, still >= h.window
}
