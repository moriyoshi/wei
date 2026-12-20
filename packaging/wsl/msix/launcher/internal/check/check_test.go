package check

import (
	"os"
	"path/filepath"
	"testing"
)

func TestImagePresent(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "launcher.exe")
	if ImagePresent(exe) {
		t.Fatal("accepted missing image")
	}
	for _, name := range []string{"other.wsl", ImageName} {
		data := []byte("image")
		if name == ImageName {
			data = nil
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		if ImagePresent(exe) {
			t.Fatalf("accepted after writing %s", name)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ImageName), []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	if !ImagePresent(exe) {
		t.Fatal("missed sibling image")
	}
}
