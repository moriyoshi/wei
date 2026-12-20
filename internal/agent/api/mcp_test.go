package api

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

// reference frames input the plain way: lines split at "\n", a "\r" before it dropped, empty lines skipped, a line over max too large.
func reference(data []byte, max int) (msgs []string, ok bool) {
	for len(data) > 0 {
		i := bytes.IndexByte(data, '\n')
		if i < 0 {
			return msgs, false // the end of input inside a line
		}
		line := data[:i]
		data = data[i+1:]
		line = bytes.TrimSuffix(line, []byte("\r"))
		switch {
		case len(line) == 0:
		case len(line) > max:
			msgs = append(msgs, "<too large>")
		default:
			msgs = append(msgs, string(line))
		}
	}
	return msgs, true
}

func readAll(data []byte, max, bufSize int) (msgs []string, clean bool) {
	br := bufio.NewReaderSize(bytes.NewReader(data), bufSize)
	for {
		msg, _, err := ReadMCPMessage(br, max)
		switch {
		case err == nil:
			msgs = append(msgs, string(msg))
		case errors.Is(err, ErrMCPTooLarge):
			msgs = append(msgs, "<too large>")
		case errors.Is(err, io.EOF):
			return msgs, true
		default:
			return msgs, false
		}
	}
}

func TestReadMCPMessageFramesLikeTheReference(t *testing.T) {
	for _, c := range []struct {
		in  string
		max int
	}{
		{"", 10}, {"\n\n", 10}, {"a\nb\n", 10}, {"a\r\nb\r\n", 10}, {"abcdefghij\n", 10}, {"abcdefghijk\n", 10}, {"abcdefghij\r\n", 10}, {"abcdefghijk\r\nok\n", 10},
		{strings.Repeat("x", 100000) + "\nafter\n", 1000}, {"\r\n\r\nx\n", 10}, {"a\nb", 10}, {"\r", 10}, {strings.Repeat("y", 70000) + "\n", 100000},
	} {
		for _, buf := range []int{16, 4096} {
			want, wantClean := reference([]byte(c.in), c.max)
			got, gotClean := readAll([]byte(c.in), c.max, buf)
			if strings.Join(got, "|") != strings.Join(want, "|") || gotClean != wantClean {
				t.Errorf("%.40q (max %d, buffer %d): got %q %v, want %q %v", c.in, c.max, buf, got, gotClean, want, wantClean)
			}
		}
	}
}

func FuzzReadMCPMessage(f *testing.F) {
	for _, s := range []string{"", "a\n", "a\r\nb\n\n", strings.Repeat("z", 300) + "\nq\n", "\r\n", "x"} {
		f.Add([]byte(s), 20)
	}
	f.Fuzz(func(t *testing.T, data []byte, max int) {
		if max < 1 || max > 1<<16 {
			return
		}
		for _, buf := range []int{16, 4096} {
			want, wantClean := reference(data, max)
			got, gotClean := readAll(data, max, buf)
			if strings.Join(got, "\x00") != strings.Join(want, "\x00") || gotClean != wantClean {
				t.Fatalf("buffer %d: got %q %v, want %q %v", buf, got, gotClean, want, wantClean)
			}
		}
	})
}
