package remote

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
)

var autoK = logstore.Key{Env: "e", Machine: "m"}

func autoRec() []api.LogRecord {
	return []api.LogRecord{{ReceivedAt: time.Now().UTC(), Severity: api.LogInfo, Message: "hello", Unit: "u"}}
}

// logs.store: auto is registered, and opens nothing until it is used.
func TestAutoIsRegistered(t *testing.T) {
	st, err := logstore.Open("auto", logstore.OpenOptions{Socket: sock(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, ok := st.(*Auto); !ok {
		t.Fatalf("%T", st)
	}
	if _, ok := st.(logstore.Describer); !ok {
		t.Fatal("it does not describe itself")
	}
}

// Without the package nothing is at the socket: every call says "not installed" and how to install it, as an
// ErrUnavailable (so the API answers 503 and the machines' status says why); nothing is stored or lost, and
// destroying a machine is not an error.
func TestAutoWithoutThePackage(t *testing.T) {
	a := NewAuto(sock(t))
	defer a.Close()
	ctx := context.Background()
	for name, call := range map[string]func() error{
		"usage":        func() error { _, err := a.Usage(ctx); return err },
		"machineUsage": func() error { _, err := a.MachineUsage(ctx, autoK); return err },
		"query":        func() error { _, err := a.Query(ctx, autoK, logstore.Query{}); return err },
		"checkpoint":   func() error { _, _, err := a.Checkpoint(ctx, autoK); return err },
		"append":       func() error { _, _, err := a.Append(ctx, autoK, autoRec(), nil); return err },
	} {
		err := call()
		if !errors.Is(err, logstore.ErrUnavailable) || !errors.Is(err, ErrNotInstalled) {
			t.Errorf("%s: %v", name, err)
		} else if !strings.Contains(err.Error(), "not installed") || !strings.Contains(err.Error(), InstallHint) {
			t.Errorf("%s says %q", name, err)
		}
	}
	if r := a.Reason(); !strings.HasPrefix(r, "not installed") || !strings.Contains(r, InstallHint) {
		t.Errorf("the reason says %q", r)
	}
	if d, err := a.DeleteMachine(ctx, autoK); err != nil || d.Records != 0 {
		t.Errorf("destroying a machine with no store: %+v %v", d, err)
	}
}

// The package is installed while the daemon runs: the next call finds the socket, with no restart. Then it is
// removed: calls say "not installed" and nothing else breaks; installed again, it works again.
func TestAutoFollowsThePackage(t *testing.T) {
	p := sock(t)
	a := NewAuto(p)
	defer a.Close()
	ctx := context.Background()
	if _, err := a.Usage(ctx); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("before: %v", err)
	}

	mem := memstore.New(logstore.Options{})
	s := serve(t, mem, p)
	if _, _, err := a.Append(ctx, autoK, autoRec(), &logstore.Checkpoint{Cursor: "c1"}); err != nil {
		t.Fatalf("after the package came: %v", err)
	}
	if r := a.Reason(); r != "" {
		t.Errorf("up, and the reason says %q", r)
	}
	if u, err := a.MachineUsage(ctx, autoK); err != nil || u.Records != 1 {
		t.Fatalf("%+v %v", u, err)
	}

	// removed while the daemon runs: the program stops and its socket file goes
	_ = s.Close()
	for _, err := range []error{
		func() error { _, err := a.Usage(ctx); return err }(),
		func() error { _, err := a.Query(ctx, autoK, logstore.Query{}); return err }(),
	} {
		if !errors.Is(err, ErrNotInstalled) {
			t.Errorf("after removal: %v", err)
		}
	}
	if r := a.Reason(); !strings.HasPrefix(r, "not installed") {
		t.Errorf("after removal the reason says %q", r)
	}
	if d, err := a.DeleteMachine(ctx, autoK); err != nil || d.Records != 0 {
		t.Errorf("destroy after removal: %+v %v", d, err)
	}

	// installed again (the data was kept): found again, with what was kept
	serve(t, mem, p)
	if cp, ok, err := a.Checkpoint(ctx, autoK); err != nil || !ok || cp.Cursor != "c1" {
		t.Fatalf("after installing again: %+v %v %v", cp, ok, err)
	}
}

// A store program that is installed but not running (the socket file is there, nobody answers) is "not running", not
// "not installed": the package is there and there is nothing to install.
func TestAutoInstalledButDown(t *testing.T) {
	p := sock(t)
	// the process died and its socket file stayed (what a crash leaves; systemd's socket would still answer)
	ln, err := net.Listen("unix", p)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	a := NewAuto(p)
	defer a.Close()
	_, err = a.Usage(context.Background())
	if !errors.Is(err, logstore.ErrUnavailable) || errors.Is(err, ErrNotInstalled) {
		t.Fatalf("%v", err)
	}
	if r := a.Reason(); r == "" || strings.HasPrefix(r, "not installed") {
		t.Errorf("the reason says %q", r)
	}
}

func TestAutoCloses(t *testing.T) {
	a := NewAuto(sock(t))
	_ = a.Close()
	if _, err := a.Usage(context.Background()); !errors.Is(err, logstore.ErrClosed) {
		t.Fatalf("%v", err)
	}
}
