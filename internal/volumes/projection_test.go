package volumes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/guest"
	"github.com/moriyoshi/wei/internal/agent/host"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/egress/fakeguest"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/volumes"
)

// fakeMachine is a machine of the environment "shop": a real guest agent runs in this process while it is "running", on a directory
// that is the machine's disk (it stays when the machine is stopped and started).
type fakeMachine struct {
	running bool
	dir     string
	g       *fakeguest.Guest
	os      agentapi.GuestOS
	old     bool // an agent without volumes/1
}

// projHost is a volumes.Host and volumes.Projecting over such machines.
type projHost struct {
	t  *testing.T
	mu sync.Mutex
	ms map[string]*fakeMachine
	// gone: the environment was removed (the engine knows no such environment).
	gone bool
	// unsupported says why a machine can't have a shared volume (Support); a machine not in it can.
	unsupported map[string]string
}

func newProjHost(t *testing.T, names ...string) *projHost {
	h := &projHost{t: t, ms: map[string]*fakeMachine{}}
	for _, n := range names {
		h.ms[n] = &fakeMachine{dir: t.TempDir()}
	}
	t.Cleanup(func() {
		for _, m := range h.ms {
			if m.g != nil {
				m.g.Close()
			}
		}
	})
	return h
}

func (h *projHost) start(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.ms[name]
	g, err := fakeguest.New(m.dir)
	if err != nil {
		h.t.Fatal(err)
	}
	m.g, m.running = g, true
}

func (h *projHost) stop(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.ms[name]
	if m.g != nil {
		m.g.Close()
		m.g = nil
	}
	m.running = false
}

// file reads a path of the machine's file system.
func (h *projHost) file(name, p string) (string, error) {
	b, err := os.ReadFile(filepath.Join(h.ms[name].g0().FSRoot, p))
	return string(b), err
}

func (m *fakeMachine) g0() *fakeguest.Guest {
	if m.g != nil {
		return m.g
	}
	return &fakeguest.Guest{FSRoot: filepath.Join(m.dir, "fs")}
}

func (h *projHost) exists(name, p string) bool {
	_, err := os.Lstat(filepath.Join(h.ms[name].g0().FSRoot, p))
	return err == nil
}

func (h *projHost) Machines(_ context.Context, env string) ([]volumes.MachineInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if env != "shop" || h.gone {
		return nil, volumes.ErrNoEnvironment
	}
	var out []volumes.MachineInfo
	for n, m := range h.ms {
		out = append(out, volumes.MachineInfo{Name: n, Type: api.MachineContainer, Running: m.running})
	}
	return out, nil
}
func (h *projHost) Apply(context.Context, string, string) ([]engine.VolumeAttach, error) {
	return nil, nil
}
func (h *projHost) Support(_ context.Context, _, name string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.unsupported[name]
}

func (h *projHost) guest(name string) (*fakeguest.Guest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.ms[name]
	if m == nil || !m.running || m.g == nil {
		return nil, engine.Conflict("machine %q is not running", name)
	}
	if m.old {
		return nil, errOld
	}
	return m.g, nil
}

var errOld = fmt.Errorf("%w (agent said: no such route)", host.ErrAgentTooOld)

func (h *projHost) Attach(ctx context.Context, _, name string) (*mux.Session, error) {
	g, err := h.guest(name)
	if err != nil {
		return nil, err
	}
	return g.AttachVolumes(ctx, mux.Config{})
}
func (h *projHost) Project(ctx context.Context, _, name, vol string, p agentapi.VolumeProjection) (*agentapi.VolumeProjected, error) {
	g, err := h.guest(name)
	if err != nil {
		return nil, err
	}
	return g.PutVolume(ctx, vol, p)
}
func (h *projHost) Unproject(ctx context.Context, _, name, vol string) error {
	g, err := h.guest(name)
	if err != nil {
		return err
	}
	return g.DeleteVolume(ctx, vol)
}
func (h *projHost) OS(_ context.Context, _, name string) agentapi.GuestOS {
	if h.ms[name].os != "" {
		return h.ms[name].os
	}
	return agentapi.OSLinux
}
func (h *projHost) Changes(context.Context) <-chan struct{} { return nil }

// lockedBuf is a log sink that may be written from several goroutines.
type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

type rig struct {
	t    *testing.T
	h    *projHost
	s    *volumes.Service
	dir  string
	logs *lockedBuf
	cl   *changelog.Log
	// tweak changes the service's options (a test of a setting).
	tweak func(*volumes.Options)
}

// changes is the change log of the environment "shop", newest first.
func (r *rig) changes() api.ChangeList {
	r.t.Helper()
	l, err := r.cl.List(changelog.Query{Environment: "shop", Limit: 500})
	if err != nil {
		r.t.Fatal(err)
	}
	return l
}

func newRig(t *testing.T, machines ...string) *rig { return newRigWith(t, nil, machines...) }

func newRigWith(t *testing.T, tweak func(*volumes.Options), machines ...string) *rig {
	t.Helper()
	r := &rig{t: t, h: newProjHost(t, machines...), dir: t.TempDir(), logs: &lockedBuf{}, tweak: tweak}
	r.reopen()
	for _, m := range machines {
		r.h.start(m)
	}
	return r
}

// reopen starts a new service on the same state directory, as a restart of the daemon does.
func (r *rig) reopen() {
	r.t.Helper()
	lg := slog.New(slog.NewTextHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if r.cl != nil {
		r.cl.Close()
	}
	cl, err := changelog.Open(changelog.Options{Dir: r.dir, Log: lg})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(cl.Close)
	r.cl = cl
	o := volumes.Options{Dir: r.dir, Storage: volumes.NewMemStorage(), Host: r.h, Every: time.Hour, Retry: 20 * time.Millisecond, Log: lg, Changes: cl}
	if r.tweak != nil {
		r.tweak(&o)
	}
	s, err := volumes.New(o)
	if err != nil {
		r.t.Fatal(err)
	}
	r.s = s
}

func s(v string) *string { return &v }

func (r *rig) create(req api.VolumeRequest) api.Volume {
	r.t.Helper()
	v, err := r.s.Create(context.Background(), "shop", req, "person")
	if err != nil {
		r.t.Fatalf("create %s: %v", req.Name, err)
	}
	return v
}

// eventually runs f until it returns "" or the time is up.
func eventually(t *testing.T, what string, f func() string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var last string
	for time.Now().Before(deadline) {
		if last = f(); last == "" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s: %s", what, last)
}

func (r *rig) wantFile(machine, path, content string) {
	r.t.Helper()
	eventually(r.t, machine+":"+path, func() string {
		got, err := r.h.file(machine, path)
		if err != nil {
			return err.Error()
		}
		if got != content {
			return "has " + got + ", want " + content
		}
		return ""
	})
}

func (r *rig) wantGone(machine, path string) {
	r.t.Helper()
	eventually(r.t, machine+":"+path+" is gone", func() string {
		if r.h.exists(machine, path) {
			return "still there"
		}
		return ""
	})
}

func (r *rig) state(vol, machine string) api.VolumeAttachment {
	r.t.Helper()
	v, err := r.s.Get(context.Background(), "shop", vol)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, a := range v.Attachments {
		if string(a.Machine) == machine {
			return a
		}
	}
	r.t.Fatalf("no attachment of %s on %s: %+v", vol, machine, v.Attachments)
	return api.VolumeAttachment{}
}

func TestAConfigVolumeIsProjectedAndUpdated(t *testing.T) {
	r := newRig(t, "web", "db")
	v := r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig,
		Members: []api.VolumeMemberSpec{{Machine: "web", Path: "/etc-app/conf"}, {Machine: "db"}},
		Files:   []api.VolumeFileRequest{{Key: "app.yml", Content: s("a: 1\n")}, {Key: "bin.dat", ContentBase64: s("AAEC")}}})
	if v.Kind != api.VolumeConfig || v.Generation != 1 || len(v.Files) != 2 || v.Files[0].Key != "app.yml" || v.Files[0].SHA256 == "" {
		t.Fatalf("the volume: %+v", v)
	}
	r.wantFile("web", "/etc-app/conf/app.yml", "a: 1\n")
	r.wantFile("db", "/mnt/volumes/app/app.yml", "a: 1\n")
	if got, _ := r.h.file("db", "/mnt/volumes/app/bin.dat"); got != "\x00\x01\x02" {
		t.Fatalf("binary: %q", got)
	}
	a := r.state("app", "web")
	if a.State != api.AttachAttached || a.Generation != 1 || a.Access != api.VolumeRO {
		t.Fatalf("attachment: %+v", a)
	}
	// An update reaches the running members, and only what changed is written.
	_, err := r.s.Patch(context.Background(), "shop", "app", api.VolumePatch{Files: []api.VolumeFileRequest{{Key: "app.yml", Content: s("a: 2\n")}, {Key: "new", Content: s("n")}}}, "person")
	if err != nil {
		t.Fatal(err)
	}
	r.wantFile("web", "/etc-app/conf/app.yml", "a: 2\n")
	r.wantFile("db", "/mnt/volumes/app/new", "n")
	eventually(t, "the generation is the volume's", func() string {
		if a := r.state("app", "db"); a.Generation != 2 || a.State != api.AttachAttached {
			return "attachment " + a.State
		}
		return ""
	})
	// The same contents again are no change: no new generation, no new push.
	v2, err := r.s.Patch(context.Background(), "shop", "app", api.VolumePatch{Files: []api.VolumeFileRequest{{Key: "app.yml", Content: s("a: 2\n")}}}, "person")
	if err != nil || v2.Generation != 2 {
		t.Fatalf("the same contents: generation %d, %v", v2.Generation, err)
	}
	// The files are read-only in the machine: a link into ..data, mode 0444.
	fi, err := os.Stat(filepath.Join(r.h.ms["web"].g.FSRoot, "/etc-app/conf/app.yml"))
	if err != nil || fi.Mode().Perm() != 0o444 {
		t.Fatalf("mode: %v %v", fi, err)
	}
	// GET .../files returns a config volume's contents.
	files, err := r.s.Files(context.Background(), "shop", "app")
	if err != nil || len(files.Files) != 3 || files.Files[0].Content == nil || *files.Files[0].Content != "a: 2\n" || files.Files[1].ContentBase64 == nil {
		t.Fatalf("files: %+v %v", files, err)
	}
}

func TestPatchSemanticsOfFiles(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "sec", Kind: api.VolumeSecret, Members: []api.VolumeMemberSpec{{Machine: "web"}},
		Files: []api.VolumeFileRequest{{Key: "a", Content: s("one")}, {Key: "b", Content: s("two")}}})
	// A key that is not listed stays; a listed one is replaced; an explicit remove removes; removing what is not there is fine.
	v, err := r.s.Patch(ctx, "shop", "sec", api.VolumePatch{Files: []api.VolumeFileRequest{{Key: "a", Content: s("ONE")}, {Key: "b", Remove: true}, {Key: "nothere", Remove: true}}}, "person")
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Files) != 1 || v.Files[0].Key != "a" || v.Generation != 2 {
		t.Fatalf("files: %+v generation %d", v.Files, v.Generation)
	}
	r.wantFile("web", "/mnt/volumes/sec/a", "ONE")
	r.wantGone("web", "/mnt/volumes/sec/b")
	// A patch without files keeps them (members only).
	v, err = r.s.Patch(ctx, "shop", "sec", api.VolumePatch{Members: []api.VolumeMemberSpec{{Machine: "web"}}}, "person")
	if err != nil || len(v.Files) != 1 || v.Generation != 2 {
		t.Fatalf("a patch without files: %+v %v", v, err)
	}
	// A refused patch changes nothing.
	huge := strings.Repeat("x", api.MaxVolumeFileBytes)
	_, err = r.s.Patch(ctx, "shop", "sec", api.VolumePatch{Files: []api.VolumeFileRequest{{Key: "ok", Content: s("fine")}, {Key: "big1", Content: &huge}, {Key: "big2", Content: &huge}, {Key: "big3", Content: &huge}, {Key: "big4", Content: &huge}}}, "person")
	var ee *engine.Error
	if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid || !strings.Contains(ee.Message, "/files") {
		t.Fatalf("over the volume's limit: %v", err)
	}
	if got, _ := r.s.Get(ctx, "shop", "sec"); len(got.Files) != 1 || got.Generation != 2 {
		t.Fatalf("a refused patch changed the volume: %+v", got)
	}
	// Single-file calls.
	if _, err := r.s.SetFile(ctx, "shop", "sec", "c", api.VolumeFileBody{Content: s("3")}, "person"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.s.RemoveFile(ctx, "shop", "sec", "nope", "person"); err == nil {
		t.Fatal("removing a key that is not there is a 404")
	} else if !errors.As(err, &ee) || ee.Kind != engine.KindNotFound {
		t.Fatalf("%v", err)
	}
	if _, err := r.s.RemoveFile(ctx, "shop", "sec", "c", "person"); err != nil {
		t.Fatal(err)
	}
	// A shared volume has no files through the daemon.
	r.create(api.VolumeRequest{Name: "sh"})
	if _, err := r.s.SetFile(ctx, "shop", "sh", "x", api.VolumeFileBody{Content: s("v")}, "person"); err == nil || !errors.As(err, &ee) || ee.Code != api.CodeVolumeNotFiles {
		t.Fatalf("files of a shared volume: %v", err)
	}
	if _, err := r.s.Files(ctx, "shop", "sh"); err == nil {
		t.Fatal("files of a shared volume")
	}
	if _, err := r.s.Patch(ctx, "shop", "sec", api.VolumePatch{SizeBytes: 2 << 20}, "person"); err == nil {
		t.Fatal("a size for a secret volume")
	}
}

// A planted secret value is in the daemon's secrets file and in the machine, and nowhere else: not in an API answer, an event, the
// audit, the daemon's log, the records' file, an error.
func TestASecretValueIsNeverLoggedShownOrKeptInTheRecords(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	const planted = "PLANTED-hunter2-9c1f7e"
	all := &strings.Builder{}
	seen := func(what string, v any) {
		b, _ := json.Marshal(v)
		all.WriteString(what + ": " + string(b) + "\n")
	}
	v := r.create(api.VolumeRequest{Name: "pw", Kind: api.VolumeSecret, Members: []api.VolumeMemberSpec{{Machine: "web", Mode: "0440"}},
		Files: []api.VolumeFileRequest{{Key: "token", Content: s(planted)}, {Key: "b64", ContentBase64: s("UExBTlRFRC1odW50ZXIyLTljMWY3ZQ==")}}})
	seen("create", v)
	r.wantFile("web", "/mnt/volumes/pw/token", planted)
	v, err := r.s.Patch(ctx, "shop", "pw", api.VolumePatch{Files: []api.VolumeFileRequest{{Key: "more", Content: s(planted + "-2")}}}, "person")
	if err != nil {
		t.Fatal(err)
	}
	seen("patch", v)
	if _, err := r.s.SetFile(ctx, "shop", "pw", "set", api.VolumeFileBody{Content: s(planted)}, "person"); err != nil {
		t.Fatal(err)
	}
	// A refused request with the value in it: the error must not quote it.
	_, err = r.s.SetFile(ctx, "shop", "pw", "bad/key", api.VolumeFileBody{Content: s(planted)}, "person")
	if err != nil {
		all.WriteString("error: " + err.Error() + "\n")
	}
	_, err = r.s.SetFile(ctx, "shop", "pw", "k", api.VolumeFileBody{ContentBase64: s(planted)}, "person")
	if err != nil {
		all.WriteString("error: " + err.Error() + "\n")
	}
	fs, err := r.s.Files(ctx, "shop", "pw")
	if err != nil {
		t.Fatal(err)
	}
	seen("files", fs)
	for _, f := range fs.Files {
		if f.Content != nil || f.ContentBase64 != nil || f.SHA256 != "" {
			t.Fatalf("a secret's file carries more than its key and size: %+v", f)
		}
	}
	vl, _ := r.s.List(ctx, "shop")
	seen("list", vl)
	seen("overview", r.s.Overview(ctx))
	mv, _ := r.s.MachineVolumes(ctx, "shop", "web")
	seen("machine", mv)
	seen("log", r.changes())
	all.WriteString("daemon log: " + r.logs.String())
	if _, err := r.s.Mount(ctx, "shop", "web", "pw", "/etc/x", "guest"); err != nil {
		all.WriteString("error: " + err.Error() + "\n")
	}
	if strings.Contains(all.String(), planted) || strings.Contains(all.String(), "UExBTlRFRC1odW50ZXIyLTljMWY3ZQ") {
		t.Fatalf("the secret's value is in what the daemon shows or logs:\n%s", all)
	}
	// The files on disk: the values are in volumes-secrets.json (0600), and not in volumes.json.
	rec, err := os.ReadFile(filepath.Join(r.dir, "volumes.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rec, []byte(planted)) || bytes.Contains(rec, []byte("UExBTlRF")) {
		t.Fatal("a secret's value is in volumes.json")
	}
	// The change log is a file of its own: it has the names of the keys, and no value.
	cf, err := os.ReadFile(filepath.Join(r.dir, changelog.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(cf, []byte(planted)) || bytes.Contains(cf, []byte("UExBTlRF")) {
		t.Fatalf("a secret's value is in the change log:\n%s", cf)
	}
	if !bytes.Contains(cf, []byte(`"action":"files"`)) {
		t.Fatalf("the change of the secret's files is not in the change log:\n%s", cf)
	}
	sf := filepath.Join(r.dir, "volumes-secrets.json")
	fi, err := os.Stat(sf)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("volumes-secrets.json: %v %v", fi, err)
	}
	if b, _ := os.ReadFile(sf); !bytes.Contains(b, []byte("UExBTlRFRC1odW50ZXIyLTljMWY3ZQ")) { // base64 of the value, as encoding/json writes []byte
		t.Fatalf("the values are not where they should be: %s", b)
	}
	// Restarting the daemon keeps them, and a volume that is deleted loses them.
	r.reopen()
	if got, err := r.s.Files(ctx, "shop", "pw"); err != nil || len(got.Files) != 4 {
		t.Fatalf("after a restart: %+v %v", got, err)
	}
	if err := r.s.Delete(ctx, "shop", "pw", "person"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(sf); bytes.Contains(b, []byte("UExBTlRF")) {
		t.Fatalf("a deleted volume's secrets are still on disk: %s", b)
	}
	r.wantGone("web", "/mnt/volumes/pw/token")
}

func TestRevocationRemovesTheFiles(t *testing.T) {
	r := newRig(t, "web", "db")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web"}, {Machine: "db"}}, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	r.wantFile("web", "/mnt/volumes/app/k", "v")
	r.wantFile("db", "/mnt/volumes/app/k", "v")
	// A member removed: its files go at once, the other member's stay.
	if _, err := r.s.RemoveMember(ctx, "shop", "app", "db", "person"); err != nil {
		t.Fatal(err)
	}
	r.wantGone("db", "/mnt/volumes/app/k")
	r.wantFile("web", "/mnt/volumes/app/k", "v")
	// A member removed while its machine is stopped: the files go when it starts, though the daemon was restarted in between.
	r.h.stop("web")
	if _, err := r.s.RemoveMember(ctx, "shop", "app", "web", "person"); err != nil {
		t.Fatal(err)
	}
	if !r.h.exists("web", "/mnt/volumes/app/k") {
		t.Fatal("a stopped machine can't have had its files removed")
	}
	r.reopen()
	r.h.start("web")
	r.s.Reconcile(ctx)
	r.wantGone("web", "/mnt/volumes/app/k")
	// The volume deleted: its members' files go.
	r.create(api.VolumeRequest{Name: "two", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web", Path: "/srv/two"}}, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	r.wantFile("web", "/srv/two/k", "v")
	if err := r.s.Delete(ctx, "shop", "two", "person"); err != nil {
		t.Fatal(err)
	}
	r.wantGone("web", "/srv/two/k")
	if _, err := os.Stat(filepath.Join(r.h.ms["web"].g.FSRoot, "/srv/two")); err == nil {
		t.Fatal("the mount point the agent made is still there")
	}
}

func TestAStoppedMachineIsBroughtUpToDateWhenItStarts(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	r.h.stop("web")
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web"}}, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v1")}}})
	if a := r.state("app", "web"); a.State != api.AttachPendingRestart || !strings.Contains(a.Reason, "starts") {
		t.Fatalf("a stopped machine: %+v", a)
	}
	r.h.start("web")
	r.s.Reconcile(ctx)
	r.wantFile("web", "/mnt/volumes/app/k", "v1")
	// The machine stops, the files change, it starts: the new files, not the old ones that are on its disk.
	r.h.stop("web")
	if _, err := r.s.SetFile(ctx, "shop", "app", "k", api.VolumeFileBody{Content: s("v2")}, "person"); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.h.file("web", "/mnt/volumes/app/k"); got != "v1" {
		t.Fatalf("the disk of a stopped machine: %q", got)
	}
	r.h.start("web")
	r.s.Reconcile(ctx)
	r.wantFile("web", "/mnt/volumes/app/k", "v2")
}

func TestAnOldAgentMakesTheMemberUnsupported(t *testing.T) {
	r := newRig(t, "web")
	r.h.ms["web"].old = true
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web"}}, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	if a := r.state("app", "web"); a.State != api.AttachUnsupported || !strings.Contains(a.Reason, "update") {
		t.Fatalf("an old agent: %+v", a)
	}
}

// An agent that does not say which start of the machine it is can't tell the daemon whether a grant that was made for one start still
// stands, so it is too old (it was lenient before: its grants were never ended by a start the daemon did not see). The member is
// unsupported, with a reason that says to update the agent, and no control session is kept.
func TestAnAgentThatSaysNoStartIsTooOld(t *testing.T) {
	r := newRig(t, "web")
	r.h.ms["web"].g.Srv.SetVolumesStartID(func() string { return "" })
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web"}}, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	a := r.state("app", "web")
	if a.State != api.AttachUnsupported || !strings.Contains(a.Reason, "which start") || !strings.Contains(a.Reason, "update") {
		t.Fatalf("an agent without a start identity: %+v", a)
	}
	if r.h.exists("web", "/mnt/volumes/app/k") {
		t.Error("an agent that is too old was given the files")
	}
}

func TestWindowsMachinesGetAWindowsPath(t *testing.T) {
	r := newRig(t, "win")
	rec := &recordingHost{projHost: r.h, os: agentapi.OSWindows}
	s2, err := volumes.New(volumes.Options{Storage: volumes.NewMemStorage(), Host: rec, Every: time.Hour, Retry: 20 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := s2.Create(ctx, "shop", api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "win"}},
		Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}}, "person"); err != nil {
		t.Fatal(err)
	}
	if got := rec.paths["app"]; got != `C:\ProgramData\wei\volumes\app` {
		t.Fatalf("the default path on Windows: %q", got)
	}
	// A secret on Windows: projected too (the agent says how it is protected), to the member's own Windows path.
	if _, err := s2.Create(ctx, "shop", api.VolumeRequest{Name: "pw", Kind: api.VolumeSecret, Members: []api.VolumeMemberSpec{{Machine: "win", Path: `D:\secrets\pw`}},
		Files: []api.VolumeFileRequest{{Key: "t", Content: s("v")}}}, "person"); err != nil {
		t.Fatal(err)
	}
	if got := rec.paths["pw"]; got != `D:\secrets\pw` {
		t.Fatalf("the member's Windows path: %q", got)
	}
	// A Unix path for a Windows machine is a state that says so, and nothing is sent.
	if _, err := s2.Create(ctx, "shop", api.VolumeRequest{Name: "bad", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "win", Path: "/srv/x"}}}, "person"); err != nil {
		t.Fatal(err)
	}
	v, _ := s2.Get(ctx, "shop", "bad")
	if len(v.Attachments) != 1 || v.Attachments[0].State != api.AttachError || !strings.Contains(v.Attachments[0].Reason, "Windows path") {
		t.Fatalf("a Unix path on Windows: %+v", v.Attachments)
	}
	if _, sent := rec.paths["bad"]; sent {
		t.Fatal("a path of the wrong system was sent to the agent")
	}
}

// recordingHost answers as a Windows machine whose agent accepts everything, and says what it was sent.
type recordingHost struct {
	*projHost
	os    agentapi.GuestOS
	mu    sync.Mutex
	paths map[string]string
}

func (r *recordingHost) OS(context.Context, string, string) agentapi.GuestOS { return r.os }
func (r *recordingHost) Attach(ctx context.Context, env, name string) (*mux.Session, error) {
	return r.projHost.Attach(ctx, env, name)
}
func (r *recordingHost) Project(_ context.Context, _, _, vol string, p agentapi.VolumeProjection) (*agentapi.VolumeProjected, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.paths == nil {
		r.paths = map[string]string{}
	}
	r.paths[vol] = p.Path
	return &agentapi.VolumeProjected{Name: vol, Kind: p.Kind, Path: p.Path, Changed: true, Protection: "on disk, in a folder that only SYSTEM and the Administrators can open"}, nil
}
func (r *recordingHost) Unproject(context.Context, string, string, string) error { return nil }

// A program in the machine asks for volumes through the agent's socket (wei-agent volume ...): membership is the permission.
func TestAProgramInTheMachineMountsWhatItIsAMemberOf(t *testing.T) {
	r := newRig(t, "web", "other")
	ctx := context.Background()
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web", Mount: api.MountOnDemand, Path: "/srv/app"}},
		Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	r.create(api.VolumeRequest{Name: "private", Kind: api.VolumeSecret, Members: []api.VolumeMemberSpec{{Machine: "other"}}, Files: []api.VolumeFileRequest{{Key: "k", Content: s("v")}}})
	if r.h.exists("web", "/srv/app/k") {
		t.Fatal("an on-demand member has its files before it asks")
	}
	if a := r.state("app", "web"); a.State != api.AttachDetached {
		t.Fatalf("%+v", a)
	}
	r.s.Reconcile(ctx) // attaches the agent's control stream: the program's request comes in through it
	cmd := func(machine string, args ...string) (int, string, string) {
		sock := r.h.ms[machine].g.VolumesSocket()
		var out, errb bytes.Buffer
		code := guest.VolumeMain(append([]string{"--socket", sock}, args...), &out, &errb, func(string) string { return "" })
		return code, out.String(), errb.String()
	}
	eventually(t, "the agent's control stream is attached", func() string {
		if code, out, errb := cmd("web", "list"); code != 0 {
			return out + errb
		}
		return ""
	})
	code, out, errb := cmd("web", "mount", "app")
	if code != 0 || !strings.Contains(out, "mounted at /srv/app") {
		t.Fatalf("mount: %d %q %q", code, out, errb)
	}
	r.wantFile("web", "/srv/app/k", "v")
	code, out, _ = cmd("web", "list")
	if code != 0 || !strings.Contains(out, "app") || !strings.Contains(out, "attached") || strings.Contains(out, "private") {
		t.Fatalf("list: %d %q", code, out)
	}
	// A volume it is not a member of is refused, naming the volume; its files are not there.
	code, out, errb = cmd("web", "mount", "private")
	if code == 0 || !strings.Contains(errb, "private") || !strings.Contains(errb, "volume_not_member") || r.h.exists("web", "/mnt/volumes/private") {
		t.Fatalf("a non-member: %d %q %q", code, out, errb)
	}
	// A path in a system directory is refused, and the request is in the audit with who asked.
	code, _, errb = cmd("web", "mount", "app", "/etc/evil")
	if code == 0 || !strings.Contains(errb, "/etc/evil") {
		t.Fatalf("a system path: %d %q", code, errb)
	}
	// Unmounting removes the files.
	if code, out, errb = cmd("web", "unmount", "app"); code != 0 {
		t.Fatalf("unmount: %d %q %q", code, out, errb)
	}
	r.wantGone("web", "/srv/app/k")
	// The machine is the one whose session asked: a request names no machine, so "other" asking for app is a non-member.
	r.s.Reconcile(ctx)
	eventually(t, "other's stream", func() string {
		if code, _, errb := cmd("other", "list"); code != 0 {
			return errb
		}
		return ""
	})
	if code, _, errb = cmd("other", "mount", "app"); code == 0 || !strings.Contains(errb, "app") {
		t.Fatalf("another machine asks for app: %d %q", code, errb)
	}
	var kinds []string
	for _, e := range r.changes().Entries {
		if e.ByClass == api.ByMachine {
			if len(e.Machines) != 1 || e.By != "machine:"+e.Machines[0] {
				t.Errorf("a machine's request is not named as the machine's: %+v", e)
			}
			kinds = append(kinds, e.Action+"/"+e.Outcome+"/"+e.Machines[0])
			if e.Action == "request" && !strings.Contains(e.Detail, "asked by") {
				t.Errorf("a request line does not say who asked: %+v", e)
			}
		}
	}
	for _, want := range []string{"request/ok/web", "mount/ok/web", "refuse/refused/web", "unmount/ok/web", "refuse/refused/other"} {
		found := false
		for _, k := range kinds {
			found = found || k == want
		}
		if !found {
			t.Errorf("no audit line %q in %v", want, kinds)
		}
	}
}

// A request the agent relays is judged on its own: a hostile line is refused, and the machine it names (it names none) can't be chosen.
func TestHostileRequestsOnTheControlStreamAreRefused(t *testing.T) {
	r := newRig(t, "web")
	r.create(api.VolumeRequest{Name: "app", Kind: api.VolumeConfig, Members: []api.VolumeMemberSpec{{Machine: "web", Mount: api.MountOnDemand}}})
	r.s.Reconcile(context.Background())
	sock := r.h.ms["web"].g.VolumesSocket()
	ask := func(line string) agentapi.VolumesReply {
		c, err := dialUnix(sock)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		_, _ = c.Write([]byte(line + "\n"))
		l, err := agentapi.ReadVolumesLine(c)
		if err != nil {
			t.Fatal(err)
		}
		var rep agentapi.VolumesReply
		_ = json.Unmarshal(l, &rep)
		return rep
	}
	eventually(t, "attached", func() string {
		if rep := ask(`{"op":"list"}`); !rep.OK {
			return rep.Reason
		}
		return ""
	})
	for _, line := range []string{`not json`, `{"op":"rm"}`, `{"op":"mount"}`, `{"op":"mount","volume":"../../etc"}`, `{"op":"mount","volume":"app","path":"` + strings.Repeat("a", 300) + `"}`, `{"op":"list","volume":"app"}`, `{"op":"unmount","volume":"app","path":"/x"}`} {
		if rep := ask(line); rep.OK || rep.Code == "" {
			t.Errorf("%s: %+v", line, rep)
		}
	}
	// A request that names another machine has no field to say it in: an unknown field is ignored and the session's machine is used.
	rep := ask(`{"op":"mount","volume":"app","machine":"db","environment":"other"}`)
	if !rep.OK {
		t.Errorf("the request of a member: %+v", rep)
	}
}

// A file name is any ordinary name: Japanese, with a space and parentheses, reaches the machine's folder by that name, a name typed
// decomposed is stored composed (and is the same file), two that differ only in case are one folder entry on Windows and so are refused,
// and the change log names the keys as they are stored.
func TestFileNamesThatAreNotASCIIReachTheMachine(t *testing.T) {
	r := newRig(t, "web")
	ctx := context.Background()
	const jp = "レコーディング (2).m4a"
	const nfd, nfc = "école 1.txt", "école 1.txt"
	for _, kind := range []api.VolumeKind{api.VolumeConfig, api.VolumeSecret} {
		vol := "v-" + string(kind)
		v := r.create(api.VolumeRequest{Name: api.Name(vol), Kind: kind, Members: []api.VolumeMemberSpec{{Machine: "web"}},
			Files: []api.VolumeFileRequest{{Key: jp, Content: s("one")}, {Key: nfd, Content: s("two")}}})
		if len(v.Files) != 2 || v.Files[0].Key != nfc || v.Files[1].Key != jp {
			t.Fatalf("%s: the files are %+v", kind, v.Files)
		}
		r.wantFile("web", "/mnt/volumes/"+vol+"/"+jp, "one")
		r.wantFile("web", "/mnt/volumes/"+vol+"/"+nfc, "two")
		// The same name in the other form is the same file.
		if v, err := r.s.SetFile(ctx, "shop", vol, "école 1.txt", api.VolumeFileBody{Content: s("three")}, "person"); err != nil || len(v.Files) != 2 {
			t.Fatalf("%s: set in NFD: %+v %v", kind, v.Files, err)
		}
		r.wantFile("web", "/mnt/volumes/"+vol+"/"+nfc, "three")
		// A name in another case collides; a bad name is refused naming the key and what is wrong with it.
		var ee *engine.Error
		_, err := r.s.SetFile(ctx, "shop", vol, "ÉCOLE 1.txt", api.VolumeFileBody{Content: s("x")}, "person")
		if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid || !strings.Contains(ee.Message, "case") || !strings.HasPrefix(ee.Message, "/key:") {
			t.Fatalf("%s: a name in another case: %v", kind, err)
		}
		_, err = r.s.Patch(ctx, "shop", vol, api.VolumePatch{Files: []api.VolumeFileRequest{{Key: "ok", Content: s("1")}, {Key: "a/b", Content: s("x")}}}, "person")
		if !errors.As(err, &ee) || ee.Kind != engine.KindInvalid || !strings.HasPrefix(ee.Message, "/files/1/key:") || !strings.Contains(ee.Message, `contains "/"`) {
			t.Fatalf("%s: a slash: %v", kind, err)
		}
		// A rename that changes only the case is a removal and a new name in one change.
		v, err = r.s.Patch(ctx, "shop", vol, api.VolumePatch{Files: []api.VolumeFileRequest{{Key: "École 1.txt", Content: s("four")}, {Key: nfd, Remove: true}}}, "person")
		if err != nil || len(v.Files) != 2 || v.Files[0].Key != "École 1.txt" {
			t.Fatalf("%s: rename by case: %+v %v", kind, v.Files, err)
		}
		r.wantFile("web", "/mnt/volumes/"+vol+"/École 1.txt", "four")
		r.wantGone("web", "/mnt/volumes/"+vol+"/"+nfc)
	}
	// What the daemon keeps comes back the same after a restart, and the change log has the names as stored.
	r.reopen()
	for _, vol := range []string{"v-config", "v-secret"} {
		v, err := r.s.Get(ctx, "shop", vol)
		if err != nil || len(v.Files) != 2 || v.Files[1].Key != jp {
			t.Fatalf("%s after a restart: %+v %v", vol, v.Files, err)
		}
	}
	var lines []string
	for _, c := range r.changes().Entries {
		lines = append(lines, c.Detail)
	}
	if all := strings.Join(lines, "\n"); !strings.Contains(all, jp) || strings.Contains(all, "́") {
		t.Fatalf("the change log: %s", all)
	}
}
