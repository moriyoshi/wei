package api

import (
	"bytes"
	"strings"
	"testing"
)

func TestOTLPFrames(t *testing.T) {
	var b bytes.Buffer
	if err := WriteOTLPFrame(&b, OTLPFrameLogs, OTLPFlagJSON, []byte("abc")); err != nil {
		t.Fatal(err)
	}
	typ, fl, p, err := ReadOTLPFrame(&b, 0)
	if err != nil || typ != OTLPFrameLogs || fl != OTLPFlagJSON || string(p) != "abc" {
		t.Fatal(typ, fl, p, err)
	}
	// a length the guest made up is not allocated
	b.Write([]byte{'L', 0, 0xff, 0xff, 0xff, 0xff})
	if _, _, _, err := ReadOTLPFrame(&b, 0); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatal(err)
	}
	b.Reset()
	WriteOTLPFrame(&b, OTLPFrameLogs, 0, make([]byte, 100))
	if _, _, _, err := ReadOTLPFrame(&b, 50); err == nil {
		t.Fatal("over the host's own limit")
	}
	b.Reset()
	b.Write([]byte{'L', 0, 0, 0, 0, 5, 1})
	if _, _, _, err := ReadOTLPFrame(&b, 0); err == nil {
		t.Fatal("a cut frame")
	}
	if err := WriteOTLPFrame(&b, 'L', 0, make([]byte, MaxOTLPBody+1)); err == nil {
		t.Fatal("too large to write")
	}
}
