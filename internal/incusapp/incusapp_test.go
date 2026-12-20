package incusapp

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	osapi "github.com/lxc/incus-os/incus-osd/api"
	incusapi "github.com/lxc/incus/v7/shared/api"

	"github.com/moriyoshi/wei/internal/system"
)

type reply struct {
	out string
	err error
}

type fakeRunner struct {
	mu    sync.Mutex
	calls [][]string
	r     map[string]reply // by "name arg0 arg1..." prefix, longest wins
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := append([]string{name}, args...)
	f.calls = append(f.calls, call)
	key, best := strings.Join(call, " "), ""
	for k := range f.r {
		if strings.HasPrefix(key, k) && len(k) > len(best) {
			best = k
		}
	}
	rp := f.r[best]
	return []byte(rp.out), rp.err
}

func (f *fakeRunner) called(prefix ...string) int {
	n := 0
	for _, c := range f.calls {
		if len(c) >= len(prefix) && reflect.DeepEqual(c[:len(prefix)], prefix) {
			n++
		}
	}
	return n
}

type fakeServer struct {
	srv *incusapi.Server
	err error
}

func (f fakeServer) GetServer() (*incusapi.Server, string, error) { return f.srv, "etag", f.err }
func (fakeServer) Disconnect()                                    {}

const dpkgOK = "ii |1:7.7-202612101200\n"

func newMgr(r *fakeRunner, srv fakeServer) *Manager {
	return New(Options{Runner: r, Connect: func(context.Context) (Server, error) {
		if srv.err != nil && srv.srv == nil {
			return nil, srv.err
		}
		return srv, nil
	}, Now: func() time.Time { return time.Unix(1000, 0) }})
}

func TestPackageVersion(t *testing.T) {
	notInstalled := &system.CommandError{Name: "dpkg-query", ExitCode: 1, Err: errors.New("exit status 1")}
	tests := []struct {
		name string
		rep  reply
		want string
		err  bool
	}{
		{"installed", reply{out: dpkgOK}, "1:7.7-202612101200", false},
		{"removed but config remains", reply{out: "rc |1:7.7\n"}, "", false},
		{"unknown package", reply{err: notInstalled}, "", false},
		{"hostile version string", reply{out: "ii |1 --evil\n"}, "", false},
		{"dpkg broken", reply{err: &system.CommandError{Name: "dpkg-query", ExitCode: 2, Err: errors.New("exit status 2")}}, "", true},
		{"garbage", reply{out: "nonsense"}, "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{r: map[string]reply{"dpkg-query": tt.rep}}
			got, err := newMgr(r, fakeServer{}).packageVersion(context.Background())
			if (err != nil) != tt.err || got != tt.want {
				t.Fatalf("got %q, %v", got, err)
			}
			want := []string{"dpkg-query", "--show", "--showformat=${db:Status-Abbrev}|${Version}\n", "--", "incus"}
			if !reflect.DeepEqual(r.calls[0], want) {
				t.Fatalf("argv = %q", r.calls[0])
			}
		})
	}
}

func TestGet(t *testing.T) {
	good := fakeServer{srv: &incusapi.Server{Environment: incusapi.ServerEnvironment{ServerVersion: "7.7"}}}
	tests := []struct {
		name  string
		r     map[string]reply
		srv   fakeServer
		check func(t *testing.T, a osapi.ApplicationIncus, err error)
	}{
		{"running and pinned", map[string]reply{"dpkg-query": {out: dpkgOK}, "apt-mark showhold": {out: "incus\n"}}, good,
			func(t *testing.T, a osapi.ApplicationIncus, err error) {
				if err != nil || !a.State.IsPrimary || !a.State.Initialized || a.State.Version != "1:7.7-202612101200" ||
					a.State.FriendlyVersion != "7.7" || !a.Config.PinCurrentVersions || a.State.AvailableVersions == nil {
					t.Fatalf("%+v %v", a, err)
				}
			}},
		{"server not answering", map[string]reply{"dpkg-query": {out: dpkgOK}}, fakeServer{err: errors.New("connection refused")},
			func(t *testing.T, a osapi.ApplicationIncus, err error) {
				if err != nil || a.State.Initialized || a.State.FriendlyVersion != "1:7.7-202612101200" || a.Config.PinCurrentVersions {
					t.Fatalf("%+v %v", a, err)
				}
			}},
		{"not installed", map[string]reply{"dpkg-query": {err: &system.CommandError{ExitCode: 1, Err: errors.New("x")}}}, good,
			func(t *testing.T, a osapi.ApplicationIncus, err error) {
				if !errors.Is(err, ErrNotInstalled) {
					t.Fatalf("err = %v", err)
				}
			}},
		{"dpkg failure", map[string]reply{"dpkg-query": {err: errors.New("boom")}}, good,
			func(t *testing.T, a osapi.ApplicationIncus, err error) {
				if err == nil || errors.Is(err, ErrNotInstalled) {
					t.Fatalf("err = %v", err)
				}
			}},
		{"another package is held, not ours", map[string]reply{"dpkg-query": {out: dpkgOK}, "apt-mark showhold": {out: "incus-extra\n"}}, good,
			func(t *testing.T, a osapi.ApplicationIncus, err error) {
				if a.Config.PinCurrentVersions {
					t.Fatal("pinned by a different package's hold")
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := newMgr(&fakeRunner{r: tt.r}, tt.srv).Get(context.Background())
			tt.check(t, a, err)
		})
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name string
		cfg  osapi.ApplicationIncusConfig
		bad  []string
	}{
		{"all off", osapi.ApplicationIncusConfig{}, nil},
		{"pin only", osapi.ApplicationIncusConfig{ApplicationConfig: osapi.ApplicationConfig{PinCurrentVersions: true}}, nil},
		{"debug", osapi.ApplicationIncusConfig{Logging: osapi.ApplicationIncusConfigLogging{Debug: true}}, []string{"logging.debug"}},
		{"everything", osapi.ApplicationIncusConfig{
			Logging: osapi.ApplicationIncusConfigLogging{Debug: true, Verbose: true},
			LXCFS:   osapi.ApplicationIncusConfigLXCFS{CPUShares: true, LoadAverage: true},
		}, []string{"logging.debug", "logging.verbose", "lxcfs.cpu_shares", "lxcfs.load_average"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(tt.cfg)
			var ue *UnsupportedError
			switch {
			case tt.bad == nil && err != nil:
				t.Fatal(err)
			case tt.bad != nil && (!errors.As(err, &ue) || !reflect.DeepEqual(ue.Fields, tt.bad)):
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestUpdateConfig(t *testing.T) {
	pin := osapi.ApplicationIncusConfig{ApplicationConfig: osapi.ApplicationConfig{PinCurrentVersions: true}}
	tests := []struct {
		name    string
		held    string
		cfg     osapi.ApplicationIncusConfig
		want    []string // the apt-mark verb, "" for none
		wantErr bool
	}{
		{"pin", "", pin, []string{"apt-mark", "hold", "incus"}, false},
		{"unpin", "incus\n", osapi.ApplicationIncusConfig{}, []string{"apt-mark", "unhold", "incus"}, false},
		{"already pinned", "incus\n", pin, nil, false},
		{"already unpinned", "", osapi.ApplicationIncusConfig{}, nil, false},
		{"unsupported setting changes nothing", "", osapi.ApplicationIncusConfig{Logging: osapi.ApplicationIncusConfigLogging{Debug: true}}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{r: map[string]reply{"apt-mark showhold": {out: tt.held}}}
			err := newMgr(r, fakeServer{}).UpdateConfig(context.Background(), tt.cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v", err)
			}
			var mutations [][]string
			for _, c := range r.calls {
				if c[0] == "apt-mark" && c[1] != "showhold" {
					mutations = append(mutations, c)
				}
			}
			switch {
			case tt.want == nil && len(mutations) != 0:
				t.Fatalf("unexpected commands %q", mutations)
			case tt.want != nil && (len(mutations) != 1 || !reflect.DeepEqual(mutations[0], tt.want)):
				t.Fatalf("commands = %q", mutations)
			}
		})
	}
}

func TestStartRestartActive(t *testing.T) {
	r := &fakeRunner{r: map[string]reply{
		"systemctl is-active": {out: "active\n"},
	}}
	m := newMgr(r, fakeServer{})
	ctx := context.Background()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"systemctl", "start", "--", "incus.socket", "incus.service"},
		{"systemctl", "restart", "--", "incus.service"},
	}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %q", r.calls)
	}
	if !m.Active(ctx) {
		t.Fatal("not active")
	}
	// is-active exits non-zero for inactive units but still prints the state.
	r.r["systemctl is-active"] = reply{out: "inactive\n", err: errors.New("exit status 3")}
	if m.Active(ctx) {
		t.Fatal("inactive reported active")
	}
	r.r["systemctl restart"] = reply{err: errors.New("failed")}
	if err := m.Restart(ctx); err == nil {
		t.Fatal("restart error swallowed")
	}
}

const madison = ` incus | 1:7.7-202612101200 | https://pkgs.zabbly.com/incus/stable trixie/main amd64 Packages
 incus | 1:7.7-202612101200 | https://pkgs.zabbly.com/incus/stable trixie/main arm64 Packages
 incus | 1:7.6-202611011200 | https://pkgs.zabbly.com/incus/stable trixie/main amd64 Packages
 incus | not a version! | x
 garbage
`

func TestParseMadison(t *testing.T) {
	got := ParseMadison(madison)
	want := []string{"1:7.7-202612101200", "1:7.6-202611011200"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
	if got := ParseMadison(""); got != nil {
		t.Fatalf("got %q", got)
	}
}

func TestCheckUpdate(t *testing.T) {
	tests := []struct {
		name      string
		installed reply
		madison   reply
		wantNote  string
		wantVers  []string
		wantErr   bool
	}{
		{"up to date", reply{out: dpkgOK}, reply{out: madison}, "up to date (1:7.7-202612101200)", []string{"1:7.7-202612101200", "1:7.6-202611011200"}, false},
		{"update available", reply{out: "ii |1:7.6-202611011200\n"}, reply{out: madison}, "update available: 1:7.7-202612101200 (installed 1:7.6-202611011200)", []string{"1:7.7-202612101200", "1:7.6-202611011200"}, false},
		{"installed version not in lists", reply{out: "ii |1:7.5-local\n"}, reply{out: madison}, "installed 1:7.5-local isn't in apt's lists; newest known is 1:7.7-202612101200", []string{"1:7.7-202612101200", "1:7.6-202611011200"}, false},
		{"no apt data", reply{out: dpkgOK}, reply{out: ""}, "no versions of incus are known to apt", nil, false},
		{"not installed", reply{err: &system.CommandError{ExitCode: 1, Err: errors.New("x")}}, reply{out: madison}, "not installed; apt offers 1:7.7-202612101200", []string{"1:7.7-202612101200", "1:7.6-202611011200"}, false},
		{"apt-cache fails", reply{out: dpkgOK}, reply{err: errors.New("no apt")}, "", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &fakeRunner{r: map[string]reply{"dpkg-query": tt.installed, "apt-cache": tt.madison}}
			m := newMgr(r, fakeServer{})
			if last, note := m.UpdateStatus(); !last.IsZero() || !strings.Contains(note, "no check has run") {
				t.Fatalf("before any check: %v %q", last, note)
			}
			err := m.CheckUpdate(context.Background())
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v", err)
			}
			if tt.wantErr {
				if last, _ := m.UpdateStatus(); !last.IsZero() {
					t.Fatal("failed check recorded as done")
				}
				return
			}
			last, note := m.UpdateStatus()
			if note != tt.wantNote || last != time.Unix(1000, 0) {
				t.Fatalf("note = %q last = %v", note, last)
			}
			if got := m.availableVersions(); !reflect.DeepEqual(got, append([]string{}, tt.wantVers...)) {
				t.Fatalf("versions = %q", got)
			}
			// Nothing was installed or refreshed.
			for _, c := range r.calls {
				if c[0] == "apt-get" || c[0] == "apt" || (c[0] == "apt-cache" && c[1] != "madison") {
					t.Fatalf("unexpected command %q", c)
				}
			}
			if r.called("apt-cache", "madison", "incus") != 1 {
				t.Fatalf("calls = %q", r.calls)
			}
		})
	}
}

func TestServerConfig(t *testing.T) {
	m := newMgr(&fakeRunner{}, fakeServer{srv: &incusapi.Server{
		ServerPut:   incusapi.ServerPut{Config: map[string]string{"core.https_address": "127.0.0.1:8443"}},
		Environment: incusapi.ServerEnvironment{ServerVersion: "7.7"}}})
	cfg, ver, err := m.ServerConfig(context.Background())
	if err != nil || cfg["core.https_address"] != "127.0.0.1:8443" || ver != "7.7" {
		t.Fatalf("%v %q %v", cfg, ver, err)
	}
	m = newMgr(&fakeRunner{}, fakeServer{err: errors.New("down")})
	if _, _, err := m.ServerConfig(context.Background()); err == nil {
		t.Fatal("want an error")
	}
}
