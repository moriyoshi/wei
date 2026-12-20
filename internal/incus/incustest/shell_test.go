package incustest

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/incus"
)

func TestFakeShellIsNoContactWithTheIncusAgent(t *testing.T) {
	f := New()
	w := NewWorld(f)
	f.Seed(api.Instance{Name: "w", Type: "virtual-machine", StatusCode: api.Running, Status: "Running",
		Config: map[string]string{"image.os": "Windows Server 2025"}})
	f.StallWindowsAgentAfter(2)
	ctx := context.Background()
	p := w.Provider()
	a, _, err := p.Ensure(ctx, "w")
	if err != nil {
		t.Fatal(err)
	}
	before := f.WindowsAgentContacts("w")
	sh, err := a.(incus.ShellAgent).OpenShell(ctx, host.ShellSpec{User: "u", Cols: 90, Rows: 20})
	if err != nil {
		t.Fatal(err)
	}
	sh.Write([]byte("dir\r"))
	buf := make([]byte, 10)
	if n, _ := sh.Read(buf); string(buf[:n]) != "dir\r" {
		t.Fatalf("echo %q", buf[:n])
	}
	sh.Resize(100, 30)
	if c, r := w.WindowSizeOf("w"); c != 100 || r != 30 {
		t.Fatalf("%dx%d", c, r)
	}
	sh.Write([]byte("exit\r"))
	sh.Read(buf)
	if _, err := sh.Read(buf); err != io.EOF {
		t.Fatal(err)
	}
	if code, err := sh.Wait(); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	if f.WindowsAgentContacts("w") != before || f.WindowsAgentDeaf("w") {
		t.Fatalf("a terminal is not a contact: %d -> %d", before, f.WindowsAgentContacts("w"))
	}

	sh2, _ := a.(incus.ShellAgent).OpenShell(ctx, host.ShellSpec{User: "u"})
	w.DropShells("w")
	if _, err := sh2.Read(buf); !errors.Is(err, host.ErrUnreachable) {
		t.Fatalf("%v", err)
	}
	if w.ShellsOpen("w") != 0 {
		t.Fatal("still open")
	}
}
