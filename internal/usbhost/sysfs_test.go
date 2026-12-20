package usbhost

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSysfsSerial(t *testing.T) {
	root := t.TempDir()
	put := func(dir string, kv map[string]string) {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
		for k, v := range kv {
			if err := os.WriteFile(filepath.Join(root, dir, k), []byte(v+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	put("1-1", map[string]string{"busnum": "1", "devnum": "3", "serial": "SPIKE0001"})
	put("1-1:1.0", map[string]string{"busnum": "1", "devnum": "3", "serial": "an interface has none"})
	put("2-4", map[string]string{"busnum": "2", "devnum": "5"}) // a device without a serial number
	old := SysRoot
	SysRoot = root
	t.Cleanup(func() { SysRoot = old })
	for _, c := range []struct {
		bus, addr uint64
		want      string
	}{{1, 3, "SPIKE0001"}, {2, 5, ""}, {7, 7, ""}} {
		if got := SysfsSerial(c.bus, c.addr); got != c.want {
			t.Errorf("%d-%d: %q, want %q", c.bus, c.addr, got, c.want)
		}
	}
	SysRoot = filepath.Join(root, "missing")
	if SysfsSerial(1, 3) != "" {
		t.Error("no sysfs: no serial, and no failure")
	}
}
