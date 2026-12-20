//go:build !linux

package worker

import (
	"errors"
	"io"
)

// ProbeArgs is the Linux probe's; there is none elsewhere.
type ProbeArgs struct {
	Filtered    bool
	Reads       []string
	Dir, Victim string
	Pid         int
}

func Probe(a ProbeArgs, out io.Writer) int {
	io.WriteString(out, errors.New("linux only").Error()+"\n")
	return 1
}
func ProbeFDs(out io.Writer) int { return Probe(ProbeArgs{}, out) }
