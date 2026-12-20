package builtin

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
)

// The same program is the same image, byte for byte: its digest is what an imported image is found by.
func TestAnImageIsTheSameForTheSameProgram(t *testing.T) {
	a, err := Image("certs", []byte("program"))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Image("certs", []byte("program"))
	c, _ := Image("certs", []byte("program2"))
	if !bytes.Equal(a, b) || bytes.Equal(a, c) {
		t.Fatal("an image is not a function of its program")
	}
	zr, err := gzip.NewReader(bytes.NewReader(a))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	got := map[string]int64{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got[h.Name] = h.Mode
	}
	for _, want := range []string{"metadata.yaml", "rootfs/sbin/init", "rootfs/usr/lib/wei-plugin/certs", "rootfs/etc/passwd", "rootfs/run/"} {
		if _, ok := got[want]; !ok {
			t.Errorf("%s is not in the image: %v", want, got)
		}
	}
	if got["rootfs/sbin/init"] != 0o755 {
		t.Errorf("init is not executable: %o", got["rootfs/sbin/init"])
	}
}

// The registry validates every manifest the daemon ships.
func TestTheShippedManifestsAreValid(t *testing.T) {
	r, err := Registry()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"certs", "gossip", "imbh"} {
		if r.Get(n) == nil {
			t.Fatalf("%s is not shipped", n)
		}
	}
}

// Every first-party plugin the daemon ships is a name no machine can have (api.FirstPartyPluginNames), and the reserved list names no plugin that is not
// shipped: the two are kept together by this test. Test-only plugins (probe) are not first-party.
func TestEveryShippedPluginNameIsReservedForMachines(t *testing.T) {
	for _, reg := range []func() (*plugin.Registry, error){Registry, FakeRegistry} {
		r, err := reg()
		if err != nil {
			t.Fatal(err)
		}
		shipped := map[string]bool{}
		for _, p := range r.List() {
			n := p.Manifest.Name
			if n == "probe" || n == "probebox" {
				continue
			}
			shipped[n] = true
			if !api.IsFirstPartyPluginName(n) {
				t.Errorf("the plugin %s is shipped and a machine may be called that", n)
			}
		}
		for _, n := range api.FirstPartyPluginNames {
			if !shipped[n] {
				t.Errorf("%s is reserved as a machine name and is not a shipped plugin", n)
			}
		}
	}
}
