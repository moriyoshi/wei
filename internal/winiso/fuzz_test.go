package winiso

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/udf"
	. "github.com/moriyoshi/wei/internal/udf/udftest"
)

// The input is the bytes of install.wim. It is put on a small disc, so that the
// whole path is run: the checks here, go-winio, and the walk to the licence.
func FuzzInspectWIM(f *testing.F) {
	imgs := stdImages()
	f.Add(makeWIM(imgs, wimOpts{}))
	f.Add(makeWIM(imgs, wimOpts{chunked: true}))
	f.Add(makeWIM(imgs, wimOpts{lzx: true}))
	f.Add(makeWIM(imgs[:1], wimOpts{chunked: true}))
	f.Add([]byte("MSWIM\x00\x00\x00"))
	f.Fuzz(func(t *testing.T, w []byte) {
		if len(w) > 1<<20 {
			return
		}
		inTime(t, func() { fuzzWIM(t, w) })
	})
}

func fuzzWIM(t *testing.T, w []byte) {
	{
		im := Build(Opts{}, DirNode("", DirNode("sources", FileNode("install.wim", w))))
		d, err := Inspect(im, im.Size())
		if err != nil {
			return
		}
		for _, e := range d.Editions {
			if rtf, _, err := d.Licence(e.Index); err == nil && len(rtf) > maxLicenceBytes {
				t.Fatalf("a licence of %d bytes", len(rtf))
			}
		}
		d.Close()
	}
}

// inTime fails the test if f takes more than a few seconds, so that the fuzzer
// keeps an input that is slow as it keeps one that crashes.
func inTime(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("takes more than 5 seconds")
	}
}

// The input is a compact UDF image (see udftest.Image.Compact) with a WIM in it.
func FuzzInspectDisc(f *testing.F) {
	for _, o := range []wimOpts{{}, {chunked: true}, {lzx: true}} {
		im := Build(Opts{}, DirNode("", DirNode("sources", FileNode("install.wim", makeWIM(stdImages(), o)))))
		f.Add(im.Compact())
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		inTime(t, func() {
			im := Expand(data)
			d, err := Inspect(im, im.Size())
			if err != nil {
				return
			}
			for _, e := range d.Editions {
				d.Licence(e.Index)
			}
		})
	})
}

// Every error that Inspect gives is one of ours.
func TestErrorKinds(t *testing.T) {
	known := []error{ErrNotWindows, ErrESD, ErrSplit, ErrIncomplete, ErrDamaged, ErrUnsupported, ErrNoLicence, udf.ErrNotUDF}
	w := makeWIM(stdImages(), wimOpts{chunked: true})
	for i := 0; i < len(w); i += 97 {
		for _, cut := range []bool{false, true} {
			b := bytes.Clone(w)
			b[i] ^= 0x55
			if cut {
				b = b[:i]
			}
			im := Build(Opts{}, DirNode("", DirNode("sources", FileNode("install.wim", b))))
			d, err := Inspect(im, im.Size())
			if err == nil {
				for _, e := range d.Editions {
					_, _, err = d.Licence(e.Index)
					if err != nil {
						break
					}
				}
			}
			if err == nil {
				continue
			}
			ok := false
			for _, k := range known {
				ok = ok || errors.Is(err, k)
			}
			if !ok {
				t.Fatalf("byte %d (cut %v): %v", i, cut, err)
			}
		}
	}
}
