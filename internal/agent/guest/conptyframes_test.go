package guest

import (
	"bytes"
	"io"
	"testing"
)

func TestConptyFramesRoundTrip(t *testing.T) {
	var b bytes.Buffer
	b.Write(conptyDataFrame([]byte("dir\r")))
	b.Write(conptyResizeFrame(200, 50))
	b.Write(conptyDataFrame(nil))
	k, d, _, _, err := readConptyFrame(&b)
	if err != nil || k != conptyData || string(d) != "dir\r" {
		t.Fatalf("data: %c %q %v", k, d, err)
	}
	k, _, c, r, err := readConptyFrame(&b)
	if err != nil || k != conptyResize || c != 200 || r != 50 {
		t.Fatalf("resize: %c %d %d %v", k, c, r, err)
	}
	if k, d, _, _, err = readConptyFrame(&b); err != nil || k != conptyData || len(d) != 0 {
		t.Fatalf("empty: %c %q %v", k, d, err)
	}
	if _, _, _, _, err = readConptyFrame(&b); err != io.EOF {
		t.Fatalf("end: %v", err)
	}
}

func TestConptyFramesRefuseBadInput(t *testing.T) {
	if _, _, _, _, err := readConptyFrame(bytes.NewReader([]byte("x"))); err == nil {
		t.Error("unknown frame accepted")
	}
	if _, _, _, _, err := readConptyFrame(bytes.NewReader([]byte{'d', 0xff, 0xff, 0xff, 0xff})); err == nil {
		t.Error("huge frame accepted")
	}
	if _, _, _, _, err := readConptyFrame(bytes.NewReader([]byte{'d', 0, 0, 0, 5, 'a'})); err == nil {
		t.Error("short frame accepted")
	}
}
