// Package agentupdate is the daemon's side of the guests' update of their own agent over the network (internal/agent/update).
//
// What it is allowed to do, and nothing else:
//   - it listens only on the gateway address of Incus bridges that this daemon made (a bridge it did not make is never
//     looked at, its address never bound), so a guest reaches it and nothing outside the bridge does;
//   - it serves only the agent programs that this daemon carries, and the signed manifest that lists them: GET of five fixed
//     kinds of path, no listing, no other file, no write;
//   - it limits each guest address and the downloads in all.
//
// The daemon creates no firewall rule for it. A host firewall that drops what comes in from the bridge keeps guests from
// reaching it; then the host's own way (Ensure, through Incus's agent) is what updates the agent.
package agentupdate

import (
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/update"
)

// Source is what the endpoint serves.
type Source interface {
	// Manifest returns the manifest and its signature.
	Manifest() (manifest, sig []byte, err error)
	// File returns the program the manifest lists under name (the endpoint checks the name against the manifest first).
	File(name string) ([]byte, error)
}

// Limits of the endpoint.
const (
	smallPerMinute = 30 // manifest and signature requests of one address
	filePerMinute  = 4  // program downloads of one address
	maxDownloads   = 4  // downloads at once
)

type limiter struct {
	mu    sync.Mutex
	small map[string][]time.Time
	files map[string][]time.Time
	busy  int
	now   func() time.Time
}

func (l *limiter) allow(m map[string][]time.Time, ip string, max int) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := m[ip][:0]
	for _, t := range m[ip] {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	if len(kept) >= max {
		m[ip] = kept
		return false
	}
	m[ip] = append(kept, now)
	if len(m) > 1024 { // addresses that came and went
		for k, v := range m {
			if len(v) == 0 || now.Sub(v[len(v)-1]) >= time.Minute {
				delete(m, k)
			}
		}
	}
	return true
}

// Handler is the endpoint.
func Handler(src Source) http.Handler { return handlerWith(src, time.Now) }

func handlerWith(src Source, now func() time.Time) http.Handler {
	l := &limiter{small: map[string][]time.Time{}, files: map[string][]time.Time{}, now: now}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "read only", http.StatusMethodNotAllowed)
			return
		}
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		path := r.URL.Path
		switch {
		case path == update.PathManifest || path == update.PathSig:
			if !l.allow(l.small, ip, smallPerMinute) {
				http.Error(w, "too many requests", http.StatusTooManyRequests)
				return
			}
			m, sig, err := src.Manifest()
			if err != nil {
				http.Error(w, "no update to give", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			if path == update.PathManifest {
				_, _ = w.Write(m)
			} else {
				_, _ = w.Write(sig)
			}
		case strings.HasPrefix(path, update.PathFiles):
			name := strings.TrimPrefix(path, update.PathFiles)
			mb, sig, err := src.Manifest()
			if err != nil {
				http.Error(w, "no update to give", http.StatusServiceUnavailable)
				return
			}
			// Only a name the manifest lists, and only a manifest that is signed as it should be: the daemon does not serve
			// a program the signature does not cover.
			man, err := decode(mb)
			if err != nil || len(sig) == 0 {
				http.Error(w, "no update to give", http.StatusServiceUnavailable)
				return
			}
			if _, ok := man.File(name); !ok {
				http.NotFound(w, r)
				return
			}
			if !l.allow(l.files, ip, filePerMinute) {
				http.Error(w, "too many requests", http.StatusTooManyRequests)
				return
			}
			l.mu.Lock()
			if l.busy >= maxDownloads {
				l.mu.Unlock()
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
			l.busy++
			l.mu.Unlock()
			defer func() { l.mu.Lock(); l.busy--; l.mu.Unlock() }()
			b, err := src.File(name)
			if err != nil {
				http.Error(w, "no update to give", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	})
}
