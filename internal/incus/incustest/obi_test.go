package incustest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/lxc/incus/v7/shared/api"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/incus"
	"github.com/moriyoshi/wei/internal/obi"
)

func obiFake(t *testing.T) *World {
	t.Helper()
	f := New()
	w := NewWorld(f)
	f.Seed(api.Instance{Name: "l", Type: "virtual-machine", StatusCode: api.Running, Status: "Running", Config: map[string]string{"image.os": "Debian"}})
	f.Seed(api.Instance{Name: "w", Type: "virtual-machine", StatusCode: api.Running, Status: "Running", Config: map[string]string{"image.os": "Windows Server 2025"}})
	return w
}

func obiAgent(t *testing.T, w *World, name string) incus.OBIAgent {
	t.Helper()
	a, _, err := w.Provider().Ensure(context.Background(), name)
	if err != nil {
		t.Fatal(err)
	}
	oa, ok := a.(incus.OBIAgent)
	if !ok {
		t.Fatalf("%T is not an OBIAgent", a)
	}
	return oa
}

func obiProg(n int) ([]byte, agentapi.OBIOpen) {
	b := bytes.Repeat([]byte{7}, n)
	s := sha256.Sum256(b)
	return b, agentapi.OBIOpen{Version: "1.0.1", SHA256: hex.EncodeToString(s[:]), Size: int64(n), Arch: "amd64"}
}

func reader(b []byte) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }
}

func TestFakeOBIBehavesLikeTheAgent(t *testing.T) {
	w := obiFake(t)
	a := obiAgent(t, w, "l")
	ctx := context.Background()
	prog, open := obiProg(obi.MinSize)

	s, err := a.OpenOBI(ctx, open, reader(prog))
	if err != nil {
		t.Fatal(err)
	}
	if !w.OBIRunning("l") || w.OBIBytesReceived("l") != int64(len(prog)) {
		t.Fatalf("running %v, %d bytes", w.OBIRunning("l"), w.OBIBytesReceived("l"))
	}
	for _, want := range []string{"starting", "running"} {
		if st, err := s.Next(); err != nil || st.State != want {
			t.Fatalf("%+v %v, want %s", st, err, want)
		}
	}
	// the stream is one at a time, as the agent's is
	if _, err := a.OpenOBI(ctx, open, reader(prog)); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("a second stream: %v", err)
	}
	if err := w.OBISend("l", agentapi.OBIState{State: "failing", Reason: "boom\x1b", Restarts: 1}); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Next(); st.State != "failing" || st.Restarts != 1 {
		t.Errorf("%+v", st)
	}
	s.Close()
	if w.OBIRunning("l") {
		t.Error("still running after the host closed the stream")
	}
	if err := w.OBISend("l", agentapi.OBIState{State: "running"}); !errors.Is(err, ErrNoOBIStream) {
		t.Errorf("%v", err)
	}

	// the agent kept the program: no bytes the second time, until it is told to forget
	s, err = a.OpenOBI(ctx, open, func() (io.ReadCloser, error) {
		t.Error("the program was asked for again")
		return nil, errors.New("no")
	})
	if err != nil {
		t.Fatal(err)
	}
	w.OBIEnd("l")
	if _, err := s.Next(); err != nil { // starting
		t.Fatal(err)
	}
	s.Next()
	if _, err := s.Next(); !errors.Is(err, io.EOF) {
		t.Errorf("the agent ended the stream: %v", err)
	}
	w.OBIForget("l")
	if s, err = a.OpenOBI(ctx, open, reader(prog)); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if w.OBIBytesReceived("l") != 2*int64(len(prog)) || len(w.OBIOpens("l")) != 4 {
		t.Errorf("%d bytes, %d opens", w.OBIBytesReceived("l"), len(w.OBIOpens("l")))
	}
}

func TestFakeOBIRefusesWhatTheAgentRefuses(t *testing.T) {
	w := obiFake(t)
	a := obiAgent(t, w, "l")
	ctx := context.Background()
	prog, open := obiProg(obi.MinSize)

	// a program that is not the one the daemon stated
	bad := bytes.Clone(prog)
	bad[0] ^= 1
	var fe *host.OBIFailedError
	if _, err := a.OpenOBI(ctx, open, reader(bad)); !errors.As(err, &fe) || !strings.Contains(fe.Reason, "does not match the checksum") {
		t.Errorf("%v", err)
	}
	if w.OBIRunning("l") {
		t.Error("a program that did not match was run")
	}
	// the wrong number of bytes
	if _, err := a.OpenOBI(ctx, open, reader(prog[:len(prog)-1])); err == nil || !strings.Contains(err.Error(), "shorter") {
		t.Errorf("%v", err)
	}
	// a request that is not valid
	o := open
	o.SHA256 = "abc"
	if _, err := a.OpenOBI(ctx, o, reader(prog)); !errors.As(err, &fe) || !strings.Contains(fe.Reason, "sha256") {
		t.Errorf("%v", err)
	}
	// a machine that can't, by script, and a Windows one
	w.SetOBI("l", OBIScript{Unsupported: "the kernel is 5.4; OBI needs 5.8 or newer"})
	var ue *host.OBIUnsupportedError
	if _, err := a.OpenOBI(ctx, open, reader(prog)); !errors.As(err, &ue) || !strings.Contains(ue.Reason, "5.4") {
		t.Errorf("%v", err)
	}
	if _, err := obiAgent(t, w, "w").OpenOBI(ctx, open, reader(prog)); !errors.As(err, &ue) || !strings.Contains(ue.Reason, "Linux only") {
		t.Errorf("a Windows machine: %v", err)
	}
	// a failure after the bytes
	w.SetOBI("l", OBIScript{Fail: "no space left on device"})
	if _, err := a.OpenOBI(ctx, open, reader(prog)); !errors.As(err, &fe) || fe.Reason != "no space left on device" {
		t.Errorf("%v", err)
	}
	// an agent from before OBI
	w.OldOBI(true)
	if _, err := a.OpenOBI(ctx, open, reader(prog)); !errors.Is(err, host.ErrOBIUnsupported) {
		t.Errorf("%v", err)
	}
}

func TestFakeOBIStatesAreTheScriptsAndTheCapabilityIsSaid(t *testing.T) {
	w := obiFake(t)
	a := obiAgent(t, w, "l")
	prog, open := obiProg(obi.MinSize)
	w.SetOBI("l", OBIScript{States: []agentapi.OBIState{{State: "starting"}, {State: "failing", Reason: "x\ny", Restarts: 3}}})
	s, err := a.OpenOBI(context.Background(), open, reader(prog))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if st, _ := s.Next(); st.State != "starting" {
		t.Errorf("%+v", st)
	}
	if st, _ := s.Next(); st.State != "failing" || st.Reason != "x?y" || st.Restarts != 3 {
		t.Errorf("%+v", st)
	}
	found := false
	for _, c := range w.capsFor("l") {
		found = found || c == agentapi.CapOBI
	}
	if !found {
		t.Error("the fake agent does not say it has OBI")
	}
}
