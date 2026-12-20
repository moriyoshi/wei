//go:build !windows

package guest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
)

// The SSH server of the machine, watched for the host (target "ssh-watch", see internal/agent/api/sshwatch.go). One loop for each
// stream: it says the state at once, and again when it changed or when sshWatchRefresh has passed without a change. It looks with
// the cheapest checks there are, on a timer and without inotify (a file's watch would not tell that a server started or stopped,
// and the guests we know nothing about may have no inotify at all): whether an `sshd` program is in the usual places, whether
// something listens on the port (read from the kernel's socket table: a connection would be logged by sshd each time, so the
// watch makes none), and the host key files. The dearer ones (`sshd -T` for the port, the init system for "enabled") run when one
// of those changed. It never starts, stops or installs anything.

// sshWatchEvery and sshWatchRefresh are the waits (variables, so that the tests shorten them).
var (
	sshWatchEvery   = api.SSHWatchEverySeconds * time.Second
	sshWatchRefresh = api.SSHWatchRefreshSeconds * time.Second
)

// sshWatchStreams limits the loops: the host opens one stream for the session, and a second would only repeat it.
var sshWatchStreams atomic.Int32

const maxSSHWatchStreams = 4

func sshWatchFeatures() []string { return []string{api.CapSSHWatch} }

// newProbe makes the probe of a stream (the tests give another).
var newProbe = newSSHProbe

// sshProbe reads the state of the SSH server. Its fields are the checks, which the tests replace.
type sshProbe struct {
	look    func() (string, error)         // finds the sshd program
	port    func(ctx context.Context) int  // the port from the server's own configuration (dear)
	running func(port int) bool            // the server takes connections on the port (without making one, where the system lets us look)
	enabled func(ctx context.Context) bool // set to start at boot (dear)
	keys    func() []string                // the host's public keys
	conf    func() string                  // a stamp of the server's configuration files (their names and times)

	sig  sshSig
	have bool
	last api.SSHState
}

// sshSig is what is looked at every time; when it changes the dear checks run again.
type sshSig struct {
	path    string
	running bool
	port    int
	keys    []string
	conf    string
}

// quietRunning is the watch's "does the server take connections": the kernel's table of listeners, which costs a read and leaves
// no line in sshd's log. Where there is no such table (a Unix system that is not Linux) it connects, which sshd logs each time, so
// it does that at the slow pace of the refresh and says what it saw last in between.
func quietRunning() func(port int) bool {
	var at time.Time
	var seen bool
	var seenPort int
	return func(port int) bool {
		if ok, err := listeningOn(port); err == nil {
			return ok
		}
		if !at.IsZero() && seenPort == port && time.Since(at) < sshWatchRefresh {
			return seen
		}
		seen, seenPort, at = bannerAt(port), port, time.Now()
		return seen
	}
}

func newSSHProbe() *sshProbe {
	return &sshProbe{
		look:    func() (string, error) { return lookTool("sshd") },
		port:    sshPort,
		running: quietRunning(),
		enabled: func(ctx context.Context) bool { return sshEnabled(ctx, detectInit()) },
		conf:    sshConfStamp,
		keys: func() []string {
			var out []string
			for _, f := range hostKeyFiles() {
				if k := publicKeyLine(f); k != "" {
					out = append(out, k)
				}
			}
			return out
		},
	}
}

// state reads the SSH server's state now.
func (p *sshProbe) state(ctx context.Context) api.SSHState {
	path, err := p.look()
	if err != nil {
		p.have, p.sig = false, sshSig{}
		p.last = api.SSHState{Detail: "no SSH server is installed in this machine"}
		return p.last
	}
	refreshPort := !p.have || p.sig.path != path
	port := p.sig.port
	if refreshPort {
		port = p.port(ctx)
	}
	cur := sshSig{path: path, running: p.running(port), port: port, keys: p.keys(), conf: p.conf()}
	if p.have && p.sig.path == cur.path && p.sig.running == cur.running && p.sig.port == cur.port && p.sig.conf == cur.conf && slices.Equal(p.sig.keys, cur.keys) {
		return p.last
	}
	// Something changed. A server that came up or went down, or whose configuration was edited, may have been given another
	// port: it is read again, and so is "enabled" (below), which cost an exec each and are why this is not done on every look.
	if !refreshPort && (p.sig.running != cur.running || p.sig.conf != cur.conf) {
		if np := p.port(ctx); np != port {
			cur.port, cur.running = np, p.running(np)
		}
	}
	st := api.SSHState{Available: true, Running: cur.running, Port: cur.port, HostKeys: cur.keys, Enabled: p.enabled(ctx)}
	p.sig, p.have, p.last = cur, true, st
	return st
}

// sshConfStamp is a stamp of the files that say which port the server takes: the names and modification times of
// /etc/ssh/sshd_config and of what is in /etc/ssh/sshd_config.d. It changes when somebody edits them, so that a server that is
// installed and stopped, and then given another port and started, is found on the new one.
func sshConfStamp() string {
	var b strings.Builder
	add := func(p string) {
		if fi, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%s %d %d;", p, fi.ModTime().UnixNano(), fi.Size())
		}
	}
	add("/etc/ssh/sshd_config")
	if es, err := os.ReadDir("/etc/ssh/sshd_config.d"); err == nil {
		for _, e := range es {
			add("/etc/ssh/sshd_config.d/" + e.Name())
		}
	}
	return b.String()
}

// watchSSH calls send with the state at once and then whenever it changed, and with the same state again when refresh has passed
// since the last time it was sent. It returns when ctx ends or send fails.
func watchSSH(ctx context.Context, p *sshProbe, every, refresh time.Duration, send func(api.SSHState) error) error {
	var prev api.SSHState
	var sentAt time.Time
	first := true
	tick := time.NewTimer(0)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		st := p.state(ctx)
		if first || !reflect.DeepEqual(st, prev) || time.Since(sentAt) >= refresh {
			if err := send(st); err != nil {
				return err
			}
			prev, sentAt, first = st, time.Now(), false
		}
		tick.Reset(every)
	}
}

// serveSSHWatch serves one stream until the host closes it.
func serveSSHWatch(st *mux.Stream, logf func(string, ...any)) {
	defer func() { _ = st.Close() }()
	br := bufio.NewReaderSize(st, 4<<10)
	line, err := readLogsLine(br)
	if err != nil {
		logf("ssh-watch: reading the open request: %v", err)
		return
	}
	say := func(ev api.SSHWatchEvent) error {
		b, _ := json.Marshal(ev)
		_, err := st.Write(append(b, '\n'))
		return err
	}
	var open api.SSHWatchOpen
	if err := json.Unmarshal(line, &open); err != nil || open.V != api.SSHWatchProto {
		_ = say(api.SSHWatchEvent{Unsupported: "this agent does not speak that version of the SSH watch protocol"})
		lingerLogs(st, br)
		return
	}
	if sshWatchStreams.Add(1) > maxSSHWatchStreams {
		sshWatchStreams.Add(-1)
		_ = say(api.SSHWatchEvent{Unsupported: "too many SSH watch streams are open on this machine"})
		lingerLogs(st, br)
		return
	}
	defer sshWatchStreams.Add(-1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // the end of the host's side ends the loop
		defer wg.Done()
		defer cancel()
		for {
			if _, err := readLogsLine(br); err != nil {
				return
			}
		}
	}()
	err = watchSSH(ctx, newProbe(), sshWatchEvery, sshWatchRefresh, func(s api.SSHState) error {
		return say(api.SSHWatchEvent{SSH: s})
	})
	if err != nil && ctx.Err() == nil {
		logf("ssh-watch: %v", err)
	}
	cancel()
	_ = st.CloseWrite()
	wg.Wait()
}
