package host

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// movingBox is a machine whose agent is the one of the name before wei: it
// is installed under the old path, and the new path does not exist until the new
// program's `install` moves it there (what the guest does; cmd/wei-agent).
type movingBox struct {
	mu      sync.Mutex
	oldHash string
	newHash string
	moved   bool
	execs   []string
	written map[string]string
	connect *handlerExec
}

func newMovingBox(old string) *movingBox {
	b := &movingBox{oldHash: old, written: map[string]string{}}
	b.connect = &handlerExec{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		h, path := b.oldHash, api.LegacyInstallPath
		if b.moved {
			h, path = b.newHash, api.InstallPath
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(api.Info{AgentVersion: "x", APIVersion: api.APIVersion, ExeSHA256: h, InstalledSHA256: h, InstallPath: path, Init: "systemd", Root: true})
	})}
	return b
}

func (b *movingBox) Exec(ctx context.Context, inst string, cmd Command, io IO) (int, error) {
	if len(cmd.Argv) < 2 {
		return 127, nil
	}
	b.mu.Lock()
	b.execs = append(b.execs, strings.Join(cmd.Argv, " "))
	moved, bin := b.moved, cmd.Argv[0]
	b.mu.Unlock()
	live := api.LegacyInstallPath
	if moved {
		live = api.InstallPath
	}
	switch cmd.Argv[1] {
	case "connect":
		if bin != live {
			return 127, nil
		}
		return b.connect.Exec(ctx, inst, cmd, io)
	case "version":
		if bin != live {
			return 127, nil
		}
		h := b.oldHash
		if moved {
			h = b.newHash
		}
		out, _ := json.Marshal(api.VersionInfo{Version: "x", APIVersion: api.APIVersion, SHA256: h, Path: bin})
		io.Stdout.Write(out)
		return 0, nil
	case "install":
		b.mu.Lock()
		defer b.mu.Unlock()
		h, ok := b.written[bin]
		if !ok {
			return 1, nil
		}
		b.newHash, b.moved = h, true
		return 0, nil
	}
	return 127, nil
}

func (b *movingBox) WriteFile(_ context.Context, _ string, path string, r io.Reader, _ FileMeta) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.written[path] = hashOf(data)
	b.mu.Unlock()
	return nil
}
func (b *movingBox) ReadFile(context.Context, string, string, int64) ([]byte, error) {
	return nil, ErrNotExist
}

// An agent that still has the names of before wei is spoken to where it is, the new program is
// uploaded to the new place, and afterwards the machine is spoken to there.
func TestEnsureMovesAnAgentThatHasTheOldNames(t *testing.T) {
	shortInstallWait(t)
	old := hashOf([]byte("the old agent"))
	want := hashOf([]byte("the new agent"))
	b := newMovingBox(old)
	m := NewManager(b, WithBinary(func() ([]byte, error) { return []byte("the new agent"), nil }),
		WithClientOptions(Options{CallTimeout: 2 * time.Second}))
	c, res, err := m.Ensure(context.Background(), "m")
	if err != nil || !res.Installed || res.Info.ExeSHA256 != want {
		t.Fatalf("%v %+v", err, res)
	}
	for p := range b.written {
		if !strings.HasPrefix(p, api.InstallDir+"/") {
			t.Errorf("the new program was uploaded to %s, not to the new place", p)
		}
	}
	lay, _ := c.Layout(context.Background())
	if lay.Legacy || lay.InstallPath != api.InstallPath {
		t.Fatalf("the client still talks to the old paths: %+v", lay)
	}
	if _, res, err = m.Ensure(context.Background(), "m"); err != nil || res.Installed || res.Info.ExeSHA256 != want {
		t.Fatalf("a second Ensure: %v %+v", err, res)
	}
}

func TestEnsureTalksToAnOldNamedAgentWithJobsAndLeavesItBe(t *testing.T) {
	shortInstallWait(t)
	b := newMovingBox(hashOf([]byte("the old agent")))
	b.connect = &handlerExec{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(api.Info{AgentVersion: "x", APIVersion: api.APIVersion, ExeSHA256: b.oldHash, InstalledSHA256: b.oldHash, InstallPath: api.LegacyInstallPath, RunningJobs: 1, Init: "systemd", Root: true})
	})}
	m := NewManager(b, WithBinary(func() ([]byte, error) { return []byte("the new agent"), nil }),
		WithClientOptions(Options{CallTimeout: 2 * time.Second}))
	_, res, err := m.Ensure(context.Background(), "m")
	if err != nil || !res.Deferred || b.moved {
		t.Fatalf("%v %+v moved=%v", err, res, b.moved)
	}
}
