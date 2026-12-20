// Package probe is the plugin that proves the plugin mechanism (.agents/docs/design/plugins.md): the stub that `certs` was in phase 1, kept
// for what tests still need of it. It issues nothing and means nothing; it answers what the mechanism's tests ask: who the daemon said was
// calling (`status`, `echo`), what it kept in its data volume (`data`, and the count of its starts), what the daemon told it about the
// environment (`machines`, through the callback), the limits of an endpoint (`big`), a crash (`crash`) and a stream (`lines`).
//
// It is compiled into the daemons of the end-to-end tests only (build tag egress_test, internal/plugin/builtin); a daemon that is shipped
// has `certs` and nothing else, and scripts/check-release.sh looks for this one in it.
package probe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// Name is the plugin's name.
const Name = "probe"

// BoxName is the name of the same plugin with a box image (a second manifest for the tests of the image kind): the same program and the same
// endpoints, from a box of the catalogue (the entry probe-image) with the program pushed into it.
const BoxName = "probebox"

// Port is where the plugin's HTTP API listens in its container; DataPath is where its volume is.
const (
	Port     = 9001
	DataPath = "/var/lib/wei-plugin/data"
)

// MaxBig is the most `POST /v1/big` answers with: its endpoint's limit on the answer is smaller still, which is what the scenarios check.
const MaxBig = 8 << 20

// Manifest is the plugin's manifest.
func Manifest() plugin.Manifest {
	return plugin.Manifest{
		Name:        Name,
		Title:       "Probe (tests only)",
		Description: "Answers the calls that the tests of the plugin mechanism make, and issues nothing. Only the daemons of the end-to-end tests have it.",
		Command:     []string{"/usr/lib/wei-plugin/probe"},
		Port:        Port,
		Volumes:     []plugin.Volume{{Name: "data", Path: DataPath, QuotaBytes: 64 << 20}},
		Endpoints: []plugin.Endpoint{
			{Name: "status", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerMachine, api.PluginCallerPerson, api.PluginCallerDaemon},
				Methods: []string{"GET"}, Path: "/v1/status", Listener: plugin.Listener{Kind: plugin.ListenSocket}},
			{Name: "echo", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerMachine, api.PluginCallerPerson},
				Methods: []string{"GET", "POST"}, Path: "/v1/echo", Listener: plugin.Listener{Kind: plugin.ListenSocket}, MaxRequest: 4096, MaxResponse: 64 << 10, Rate: 120, Concurrent: 4},
			{Name: "data", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerPerson},
				Methods: []string{"GET", "PUT"}, Path: "/v1/data", Listener: plugin.Listener{Kind: plugin.ListenSocket}, MaxRequest: 64 << 10},
			{Name: "big", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerMachine, api.PluginCallerPerson},
				Methods: []string{"GET"}, Path: "/v1/big", Listener: plugin.Listener{Kind: plugin.ListenSocket}, MaxResponse: 256 << 10},
			// A plugin that sets the response headers it is told to (`?h=Name: Value`, repeated, and `status`): what the daemon makes of a hostile plugin's headers.
			{Name: "headers", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerMachine, api.PluginCallerPerson},
				Methods: []string{"GET"}, Path: "/v1/headers", Listener: plugin.Listener{Kind: plugin.ListenSocket}, MaxResponse: 4096},
			{Name: "machines", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerPerson, api.PluginCallerMachine},
				Methods: []string{"GET"}, Path: "/v1/machines", Listener: plugin.Listener{Kind: plugin.ListenSocket}},
			{Name: "crash", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerPerson},
				Methods: []string{"POST"}, Path: "/v1/crash", Listener: plugin.Listener{Kind: plugin.ListenSocket}},
			// The health the daemon asks for (a probe test plugin's own checks), and a way for a test to set what it answers: a report of
			// its own (even a bad one, to see what the daemon makes of it), and a delay (to see the daemon give up).
			{Name: "health", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerDaemon, api.PluginCallerPerson},
				Methods: []string{"GET"}, Path: "/v1/health", Listener: plugin.Listener{Kind: plugin.ListenSocket}, MaxResponse: api.MaxHealthBodyBytes},
			{Name: "health-set", Kind: api.PluginEndpointHTTP, Callers: []string{api.PluginCallerPerson},
				Methods: []string{"PUT", "DELETE"}, Path: "/v1/health", Listener: plugin.Listener{Kind: plugin.ListenSocket}, MaxRequest: 64 << 10},
			{Name: "lines", Kind: api.PluginEndpointStream, Callers: []string{api.PluginCallerMachine},
				Listener: plugin.Listener{Kind: plugin.ListenLoopback, Port: 5100}, PluginPort: 9002, IdleSeconds: 30, Concurrent: 4},
		},
		Callbacks: []string{plugin.CallbackMachinesList},
		Needs:     nil,
		MemoryMiB: 64,
		CPUs:      1,
		Health:    "health",
		Permissions: []string{"volume:data", "callback:machines.list", "serves-machines:status", "serves-machines:echo", "serves-machines:big", "serves-machines:machines", "serves-machines:headers",
			"serves-machines:lines"},
	}
}

// BoxManifest is the manifest of the plugin with a box image: what Manifest says, from the box of the entry probe-image. Its machine-side port
// for the stream is its own, so that both can be on in one environment.
func BoxManifest() plugin.Manifest {
	m := Manifest()
	m.Name = BoxName
	m.Title = "Probe from a box (tests only)"
	m.Description = "The probe plugin made from a box of the catalogue instead of the daemon's own image: it proves that a plugin's container can come from a recipe, with the program pushed in at every start. Only the daemons of the end-to-end tests have it."
	m.Image = plugin.Image{Kind: api.PluginImageBox, Entry: "probe-image", NeedsPrograms: []string{"git>=2.30"}}
	m.Command = []string{imagecheck.ProgramPath(BoxName)}
	for i := range m.Endpoints {
		if m.Endpoints[i].Name == "lines" {
			m.Endpoints[i].Listener.Port = 5101
		}
	}
	return m
}

// BoxPlugin returns it as the daemon registers it.
func BoxPlugin(program func() ([]byte, string, error), recipe func(plugin, entry string) (string, error)) *plugin.Plugin {
	return &plugin.Plugin{Manifest: BoxManifest(), Program: program, Recipe: recipe, Serve: Serve}
}

// Plugin returns the plugin as the daemon registers it: image builds the plugin's image from the binaries the daemon carries (builtin), serve
// is how the fake engine runs it inside the daemon's process.
func Plugin(image func() ([]byte, string, error)) *plugin.Plugin {
	return &plugin.Plugin{Manifest: Manifest(), Image: image, Serve: Serve}
}

// Serve runs the plugin: the HTTP API on ln, the stream on its own port next to it (when ln is on a port, the stream's is the manifest's
// 9002 on the same address; a test that serves on a free port has no stream), the data in dir.
func Serve(ctx context.Context, ln net.Listener, env plugin.ServeEnv) error {
	h := &handler{dir: env.DataDir, callback: env.CallbackSocket, settings: env.Settings}
	if h.dir == "" {
		h.dir = DataPath
	}
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return err
	}
	h.start()
	if env.StreamListener != nil {
		go h.serveLines(ctx, env.StreamListener)
	}
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
		_ = srv.Close()
		return nil
	case err := <-h.crash:
		_ = srv.Close()
		return err
	case err := <-errc:
		return err
	}
}

type handler struct {
	dir      string
	callback string
	crash    chan error
	starts   int
	// settings are the values of the settings the manifest declares, as the daemon gave them (WEI_SETTING_*): `status` shows them, so that a scenario sees
	// that a person's value reached the plugin and that it was started again to read it.
	settings map[string]string

	mu       sync.Mutex
	override []byte        // what GET /v1/health answers instead of the plugin's own, when a test set it
	delay    time.Duration // how long it waits before answering
}

// start counts the starts in the data volume: the file is how the scenarios see that the data outlives the container.
func (h *handler) start() {
	h.crash = make(chan error, 1)
	p := filepath.Join(h.dir, "starts")
	b, _ := os.ReadFile(p)
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	h.starts = n + 1
	_ = os.WriteFile(p, []byte(strconv.Itoa(h.starts)+"\n"), 0o600)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// ServeHTTP answers. The Wei-* headers are what the daemon says of the caller: the plugin trusts them, because only the daemon can reach it.
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/status":
		out := map[string]any{"plugin": Name, "phase": "probe", "starts": h.starts, "caller": r.Header.Get("Wei-Caller"), "machine": r.Header.Get("Wei-Machine"), "person": r.Header.Get("Wei-Person")}
		if len(h.settings) > 0 {
			out["settings"] = h.settings
		}
		writeJSON(w, 200, out)
	case "/v1/echo":
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8192))
		hs := map[string][]string{}
		for k, v := range r.Header {
			hs[k] = v
		}
		writeJSON(w, 200, map[string]any{"method": r.Method, "headers": hs, "body_bytes": len(body), "query": r.URL.RawQuery})
	case "/v1/data":
		p := filepath.Join(h.dir, "value")
		switch r.Method {
		case "PUT":
			b, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
			if err := os.WriteFile(p, b, 0o600); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 200, map[string]any{"stored": len(b)})
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				writeJSON(w, 404, map[string]string{"error": "nothing stored"})
				return
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(b)
		}
	case "/v1/big":
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		n = max(0, min(n, MaxBig))
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte(strings.Repeat("x", n)))
	case "/v1/headers":
		for _, kv := range r.URL.Query()["h"] {
			if k, v, ok := strings.Cut(kv, ":"); ok {
				w.Header().Add(strings.TrimSpace(k), strings.TrimSpace(v))
			}
		}
		code, _ := strconv.Atoi(r.URL.Query().Get("status"))
		if code == 0 {
			code = 200
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte("ok\n"))
	case "/v1/machines":
		writeJSON(w, 200, h.machines())
	case "/v1/health":
		h.health(w, r)
	case "/v1/attack":
		h.attack(w, r)
	case "/v1/crash":
		writeJSON(w, 202, map[string]string{"crashing": "now"})
		go func() {
			time.Sleep(100 * time.Millisecond)
			h.die()
		}()
	default:
		writeJSON(w, 404, map[string]string{"error": "no such path"})
	}
}

// die ends the process the way a crash does; in the daemon's process (the fake engine) it ends Serve with an error instead.
func (h *handler) die() {
	if plugin.InProcess() {
		select {
		case h.crash <- errors.New("crashed on request"):
		default:
		}
		return
	}
	os.Exit(3)
}

// machines asks the daemon, through the callback relay's socket, which machines the environment has.
func (h *handler) machines() any {
	if h.callback == "" {
		return map[string]string{"error": "no callback socket"}
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", h.callback)
	}, DisableKeepAlives: true}
	c := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	resp, err := c.Get("http://daemon/v1/machines")
	if err != nil {
		return map[string]string{"error": err.Error()}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var v any
	if json.Unmarshal(b, &v) != nil {
		return map[string]any{"status": resp.StatusCode, "body": string(b)}
	}
	return map[string]any{"status": resp.StatusCode, "answer": v}
}

// serveLines is the stream endpoint: the daemon sends one line saying who calls, then the machine's bytes; the plugin answers each line with
// the caller's name and the line.
func (h *handler) serveLines(ctx context.Context, ln net.Listener) {
	go func() { <-ctx.Done(); _ = ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			defer c.Close()
			br := io.Reader(c)
			var line []byte
			one := make([]byte, 1)
			for len(line) < 1024 {
				if _, err := br.Read(one); err != nil {
					return
				}
				if one[0] == '\n' {
					break
				}
				line = append(line, one[0])
			}
			var pre plugin.Preamble
			if json.Unmarshal(line, &pre) != nil || pre.Caller == "" {
				return
			}
			who := pre.Caller
			if pre.Machine != "" {
				who += ":" + pre.Machine
			}
			buf := make([]byte, 4096)
			for {
				n, err := c.Read(buf)
				if n > 0 {
					for _, l := range strings.SplitAfter(string(buf[:n]), "\n") {
						if l != "" {
							fmt.Fprintf(c, "%s> %s", who, l)
						}
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}
}

// health answers the daemon's probe. By default the plugin has one check of its own: whether its data volume can be written. A test sets
// another answer with PUT /v1/health (the body is the answer as it is, so that a bad one can be tried), and PUT ?delay_ms=N makes the plugin
// slow to answer; DELETE puts it back.
func (h *handler) health(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case "PUT":
		b, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		h.mu.Lock()
		if d := r.URL.Query().Get("delay_ms"); d != "" {
			n, _ := strconv.Atoi(d)
			h.delay = time.Duration(max(0, min(n, 60000))) * time.Millisecond
		}
		if len(b) > 0 {
			h.override = b
		}
		h.mu.Unlock()
		writeJSON(w, 200, map[string]any{"set": len(b)})
	case "DELETE":
		h.mu.Lock()
		h.override, h.delay = nil, 0
		h.mu.Unlock()
		writeJSON(w, 200, map[string]any{"set": 0})
	default:
		h.mu.Lock()
		over, delay := h.override, h.delay
		h.mu.Unlock()
		if delay > 0 {
			time.Sleep(delay)
		}
		w.Header().Set("Content-Type", "application/json")
		if over != nil {
			_, _ = w.Write(over)
			return
		}
		rep := plugin.Report{Status: api.PluginHealthOK, Checks: []plugin.Check{{Name: "data", State: api.PluginHealthOK, Detail: "the data volume is writable"}}}
		if f, err := os.CreateTemp(h.dir, ".health-*"); err != nil {
			rep.Status = api.PluginHealthFailing
			rep.Checks[0].State, rep.Checks[0].Detail = api.PluginHealthFailing, "the data volume is not writable"
		} else {
			f.Close()
			os.Remove(f.Name())
		}
		_ = json.NewEncoder(w).Encode(rep)
	}
}
