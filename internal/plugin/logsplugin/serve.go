package logsplugin

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/moriyoshi/wei/internal/logstore"
	"github.com/moriyoshi/wei/internal/logstore/logsrv"
	"github.com/moriyoshi/wei/internal/logstore/memstore"
	"github.com/moriyoshi/wei/internal/plugin"
)

// memories are the memory stores of the plugins that run in the daemon's process (the fake engine), by the folder of their data: a plugin that is stopped and
// started again finds what it kept, as one on a volume does. The marker file in the folder says which incarnation of the folder it is: a folder that was
// emptied (the plugin's data deleted) has none, and gets a new store.
var (
	memMu    sync.Mutex
	memories = map[string]*memEntry{}
)

type memEntry struct {
	id string
	st logstore.Store
}

func memoryStoreFor(dir string, o logsrv.Options) (logstore.Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	marker := filepath.Join(dir, "memory-store.id")
	b, _ := os.ReadFile(marker)
	memMu.Lock()
	defer memMu.Unlock()
	if e := memories[dir]; e != nil && len(b) > 0 && string(b) == e.id {
		return e.st, nil
	}
	raw := make([]byte, 8)
	_, _ = rand.Read(raw)
	id := hex.EncodeToString(raw)
	if err := os.WriteFile(marker, []byte(id), 0o600); err != nil {
		return nil, err
	}
	e := &memEntry{id: id, st: memstore.New(logstore.Options{Retention: o.Retention, MaxBytes: o.MaxBytes})}
	memories[dir] = e
	return e.st, nil
}

// Serve runs the plugin in the daemon's process, over the memory store (the fake engine: IMBH is a program of its own, in the box of a real container).
func Serve(ctx context.Context, ln net.Listener, env plugin.ServeEnv) error {
	dir := env.DataDir
	if dir == "" {
		dir = DataPath
	}
	st, err := memoryStoreFor(dir, logsrv.OptionsOf(env.Settings))
	if err != nil {
		return err
	}
	return logsrv.ServeHandler(ctx, ln, &logsrv.Handler{Store: st, Log: log.New(os.Stderr, "logs: ", log.LstdFlags)})
}
