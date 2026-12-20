package journal

import (
	"strconv"
	"strings"
)

// Cursor is the part of a journal cursor that says where in which series of
// sequence numbers an entry is. A cursor reads `s=<series>;i=<seq, hex>;b=<boot>;...`.
type Cursor struct {
	Series string
	Seq    uint64
	Boot   string
}

// ParseCursor reads a cursor. It is false for text that is not one (the
// journal's seek would then fail, or find something nearby by time).
func ParseCursor(c string) (Cursor, bool) {
	var out Cursor
	have := 0
	for _, part := range strings.Split(c, ";") {
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return Cursor{}, false
		}
		switch k {
		case "s":
			out.Series = strings.ToLower(v)
			have |= 1
		case "i":
			n, err := strconv.ParseUint(v, 16, 64)
			if err != nil {
				return Cursor{}, false
			}
			out.Seq = n
			have |= 2
		case "b":
			out.Boot = strings.ToLower(v)
		}
	}
	return out, have == 3 && out.Series != ""
}

// Verdict is what the journal's last entry says of a cursor.
type Verdict int

const (
	// Resume: the cursor can be used: the journal is of its series and has
	// reached it.
	Resume Verdict = iota
	// Behind: the journal is of the cursor's series but has not got as far as
	// the cursor: the machine was restored to an earlier state. journalctl
	// would say nothing at all (it waits for the numbers to pass the cursor's),
	// which would silently lose every entry until then.
	Behind
	// Gone: the cursor's series is not the journal's (a new journal after a
	// restart with a journal in memory, one that was cleared, a machine made
	// again), or the journal is empty. journalctl would, depending on the
	// version, say nothing or go on from the nearest time, which the guest
	// decides.
	Gone
)

func (v Verdict) String() string {
	return [...]string{"resume", "behind", "gone"}[v]
}

// Classify judges a cursor against the last entry of the journal (nil when it
// has none).
func Classify(c Cursor, tail *Entry) Verdict {
	switch {
	case tail == nil || tail.SeqID == "" && tail.Seq == 0:
		return Gone
	case !strings.EqualFold(tail.SeqID, c.Series):
		return Gone
	case tail.Seq < c.Seq:
		return Behind
	}
	return Resume
}
