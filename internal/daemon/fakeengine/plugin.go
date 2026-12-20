package fakeengine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/mux"
	"github.com/moriyoshi/wei/internal/egress/fakeguest"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin"
	"github.com/moriyoshi/wei/internal/plugin/imagecheck"
)

// PluginDirEnv names a folder where the fake engine writes where each relay of a plugin is in a machine ("<env>.<machine>.<relay>", one line:
// the Unix socket's path, or host:port for a loopback relay on the daemon's computer). A scenario of the fake target reads it to act as a
// program in the machine. The machine's guest agent is the real one, in the daemon's process.
const PluginDirEnv = "WEI_FAKE_PLUGIN_DIR"

// plugFake is the fake engine with the plugin feature's side. A plugin's "container" is a record with its own real guest agent (for the
// callback relay) and the plugin's own code running in the daemon's process on loopback ports of the daemon's computer; the agent's
// "tcp/1" dial of a port of the container is a map from the container's port to that address. A plugin is never a machine of the fake.
type plugFake struct {
	*volFake
	pmu   sync.Mutex
	reg   *plugin.Registry
	insts map[string]*fakeInst
	root  string
	dir   string
}

var (
	_ engine.Plugger = (*plugFake)(nil)
	_ interface {
		SetPluginRegistry(*plugin.Registry)
	} = (*plugFake)(nil)
)

func newPlugFake(v *volFake) *plugFake {
	return &plugFake{volFake: v, insts: map[string]*fakeInst{}, dir: os.Getenv(PluginDirEnv)}
}

// SetPluginRegistry is how the daemon gives the engine the plugins it ships (the fake runs their code instead of an image).
func (e *plugFake) SetPluginRegistry(r *plugin.Registry) {
	e.pmu.Lock()
	e.reg = r
	e.pmu.Unlock()
}

type fakeInst struct {
	env, name, hash, id string
	pkg                 string
	running             bool
	disks               []engine.PluginDisk
	guest               *fakeguest.Guest
	gdir                string
	jobs                map[string]*fakeJob
	ports               map[int]string
	cancelAll           context.CancelFunc
	// box is the fingerprint of the box the container was made from; pushed counts the programs put in it, by path.
	box    string
	pushed map[string]int
}

type fakeJob struct {
	state string
	code  int
	done  chan struct{}
}

func (e *plugFake) dataRoot() (string, error) {
	if e.root == "" {
		d, err := os.MkdirTemp("", "wei-fake-plugins-")
		if err != nil {
			return "", err
		}
		e.root = d
	}
	return e.root, nil
}

// PluginInstances implements engine.Plugger.
func (e *plugFake) PluginInstances(context.Context) ([]engine.PluginInstance, error) {
	e.pmu.Lock()
	defer e.pmu.Unlock()
	var out []engine.PluginInstance
	for _, in := range e.insts {
		out = append(out, engine.PluginInstance{Env: in.env, Name: in.name, Hash: in.hash, ID: in.id, Running: in.running})
	}
	return out, nil
}

// PluginEnsure implements engine.Plugger.
func (e *plugFake) PluginEnsure(ctx context.Context, m engine.PluginMake) (engine.PluginInstance, error) {
	e.pmu.Lock()
	defer e.pmu.Unlock()
	k := m.Env + "/" + m.Name
	in := e.insts[k]
	if in != nil && (in.hash != m.Hash || in.pkg != m.Package) {
		e.removeLocked(in)
		in = nil
	}
	if in == nil {
		if m.Box != nil || m.Sandbox != nil {
			// What the engine does with a box or a package: the container is made, looked at, and removed when it is not a plugin's.
			if ps := imagecheck.CheckInstance(e.describeInstance(m)); len(ps) > 0 {
				return engine.PluginInstance{}, ps
			}
		}
		in = &fakeInst{env: m.Env, name: m.Name, hash: m.Hash, pkg: m.Package, id: fmt.Sprintf("%s-%d", k, time.Now().UnixNano()), jobs: map[string]*fakeJob{}, ports: map[int]string{}, pushed: map[string]int{}}
		if m.Box != nil {
			in.box = m.Box.Fingerprint
		}
		e.insts[k] = in
	}
	in.disks = m.Disks
	switch {
	case m.Run && !in.running:
		root, err := e.dataRoot()
		if err != nil {
			return engine.PluginInstance{}, err
		}
		in.gdir = filepath.Join(root, "inst-"+strconv.FormatInt(time.Now().UnixNano(), 36))
		g, err := fakeguest.New(in.gdir)
		if err != nil {
			return engine.PluginInstance{}, err
		}
		in.guest, in.running = g, true
		in.jobs, in.ports = map[string]*fakeJob{}, map[int]string{}
		ctx, cancel := context.WithCancel(context.Background())
		_ = ctx
		in.cancelAll = cancel
	case !m.Run && in.running:
		e.stopLocked(in)
	}
	return engine.PluginInstance{Env: in.env, Name: in.name, Hash: in.hash, ID: in.id, Running: in.running}, nil
}

// stopLocked stops the container: the processes end, the agent goes, the data stays.
func (e *plugFake) stopLocked(in *fakeInst) {
	if in.cancelAll != nil {
		in.cancelAll()
	}
	for _, j := range in.jobs {
		e.pmu.Unlock()
		<-j.done
		e.pmu.Lock()
	}
	if in.guest != nil {
		in.guest.Close()
	}
	in.guest, in.running, in.cancelAll = nil, false, nil
	in.jobs, in.ports = map[string]*fakeJob{}, map[int]string{}
}

func (e *plugFake) removeLocked(in *fakeInst) {
	e.stopLocked(in)
	delete(e.insts, in.env+"/"+in.name)
}

// PluginRemove implements engine.Plugger.
func (e *plugFake) PluginRemove(_ context.Context, env, name string) error {
	e.pmu.Lock()
	defer e.pmu.Unlock()
	if in := e.insts[env+"/"+name]; in != nil {
		e.removeLocked(in)
	}
	return nil
}

// PluginVolumeGone is told that a plugin's data volume was deleted: the fake's data folder goes (a container's disk is its volume).
func (e *plugFake) PluginVolumeGone(env, source string) {
	e.pmu.Lock()
	root, _ := e.dataRoot()
	e.pmu.Unlock()
	_ = os.RemoveAll(filepath.Join(root, "data", env, source))
}

func (e *plugFake) dataDirOf(in *fakeInst) string {
	root, _ := e.dataRoot()
	src := "none"
	if len(in.disks) > 0 {
		src = in.disks[0].Source
	}
	return filepath.Join(root, "data", in.env, src)
}

// shareDirs gives a plugin the folders of the volumes its container has besides its data: the fake's volumes are folders of the host that the plugin's
// code, running in this process, reads and writes. A fake machine can't see them (fake volumes are records), so what a machine drops in an inbox is not
// there; a plugin that is tested with a machine's files is tested on its own, and by the scenarios on a real Incus.
func (e *plugFake) shareDirs(in *fakeInst, senv *plugin.ServeEnv) {
	root, _ := e.dataRoot()
	senv.NoMountCheck = true
	for _, d := range in.disks {
		dir := filepath.Join(root, "data", in.env, d.Source)
		switch {
		case d.Path == api.GossipPluginExportPath:
			_ = os.MkdirAll(dir, 0o755)
			senv.ExportDir = dir
		case strings.HasPrefix(d.Path, api.GossipPluginInboxPath+"/"):
			if senv.InboxRoot == "" {
				senv.InboxRoot = filepath.Join(root, "share", in.env, in.name, "inbox")
				_ = os.MkdirAll(senv.InboxRoot, 0o755)
			}
			_ = os.MkdirAll(dir, 0o755)
			link := filepath.Join(senv.InboxRoot, filepath.Base(d.Path))
			_ = os.Remove(link)
			_ = os.Symlink(dir, link)
		}
	}
	if senv.ExportDir == "" && senv.InboxRoot == "" {
		// No volume of a template: nothing is shared (the plugin must not look at the container paths of a real one).
		senv.ExportDir = filepath.Join(root, "share", in.env, in.name, "no-export")
		senv.InboxRoot = filepath.Join(root, "share", in.env, in.name, "no-inbox")
	}
}

// PluginRun implements engine.Plugger: the plugin's code starts in this process, serving on loopback ports that the container's ports
// map to.
func (e *plugFake) PluginRun(ctx context.Context, env, name, id string, argv []string, extra map[string]string) error {
	e.pmu.Lock()
	defer e.pmu.Unlock()
	in := e.insts[env+"/"+name]
	if in == nil || !in.running {
		return engine.Conflict("the plugin's container is not running")
	}
	if in.jobs[id] != nil {
		return nil
	}
	p := e.reg.Get(name)
	if in.pkg != "" {
		p = e.reg.ByPackage(in.pkg)
	}
	if p == nil || p.Serve == nil {
		return fmt.Errorf("the fake engine has no code for the plugin %s", name)
	}
	if len(argv) == 0 || !strings.HasPrefix(argv[0], "/") {
		return errors.New("the plugin's command is not an absolute path")
	}
	m := p.Manifest.Normalize()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	senv := plugin.ServeEnv{DataDir: e.dataDirOf(in), Environment: env, Settings: settingsOfArgv(argv)}
	// What the container's job environment holds for a plugin that ships with the daemon: its settings (WEI_SETTING_*) and the host's memory.
	for k, v := range extra {
		if n, ok := strings.CutPrefix(k, "WEI_SETTING_"); ok {
			senv.Settings[strings.ToLower(n)] = v
		}
	}
	if v := extra["WEI_HOST_MEMORY_MIB"]; v != "" {
		senv.HostMiB, _ = strconv.ParseInt(v, 10, 64)
	}
	e.shareDirs(in, &senv)
	if extra["WEI_PLUGIN_PROXY"] != "" && in.guest != nil {
		// The container's own proxy: the fake's guest listens on a port of the daemon's computer that the system chose, and the plugin's code runs in this
		// process, so it is given that address (a real container's job is given the fixed port on its own loopback).
		if addr, err := in.guest.ProxyAddr(); err == nil {
			senv.Proxy = "http://" + addr
		}
		g := in.guest
		senv.CAFile = func() string { return fakeCAFile(g) }
	}
	if len(m.Callbacks) > 0 {
		senv.CallbackSocket = agentapi.RelaySocket(filepath.Join(in.gdir, "relay", plugin.CallbackRelay), plugin.CallbackRelay)
	}
	for _, ep := range m.Endpoints {
		if ep.PluginPort != 0 && senv.StreamListener == nil {
			sl, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				_ = ln.Close()
				return err
			}
			senv.StreamListener = sl
			in.ports[ep.PluginPort] = sl.Addr().String()
		}
	}
	in.ports[m.Port] = ln.Addr().String()
	j := &fakeJob{state: "running", done: make(chan struct{})}
	in.jobs[id] = j
	ctx2, cancel := context.WithCancel(context.Background())
	prev := in.cancelAll
	in.cancelAll = func() { cancel(); prev() }
	plugin.SetInProcess()
	go func() {
		err := p.Serve(ctx2, ln, senv)
		_ = ln.Close()
		if senv.StreamListener != nil {
			_ = senv.StreamListener.Close()
		}
		e.pmu.Lock()
		j.state, j.code = "exited", 0
		if err != nil {
			j.code = 3
		}
		e.pmu.Unlock()
		close(j.done)
	}()
	return nil
}

// PluginJobState implements engine.Plugger.
func (e *plugFake) PluginJobState(_ context.Context, env, name, id string) (engine.PluginJob, error) {
	e.pmu.Lock()
	defer e.pmu.Unlock()
	in := e.insts[env+"/"+name]
	if in == nil || !in.running {
		return engine.PluginJob{}, engine.Conflict("the plugin's container is not running")
	}
	j := in.jobs[id]
	if j == nil {
		return engine.PluginJob{State: "none"}, nil
	}
	return engine.PluginJob{State: j.state, ExitCode: j.code}, nil
}

// PluginDial implements engine.Plugger: a connection to a port of the container's loopback, which only the plugin's own listeners are on.
func (e *plugFake) PluginDial(ctx context.Context, env, name string, port int) (net.Conn, error) {
	e.pmu.Lock()
	in := e.insts[env+"/"+name]
	var addr string
	if in != nil && in.running {
		addr = in.ports[port]
	}
	e.pmu.Unlock()
	if addr == "" {
		return nil, fmt.Errorf("nothing listens on port %d of the plugin's container", port)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

// PluginRelayAttach implements engine.Plugger: the callback relay in the plugin's container.
func (e *plugFake) PluginRelayAttach(ctx context.Context, env, name, relay string, cfg agentapi.RelayConfig) (*mux.Session, error) {
	e.pmu.Lock()
	in := e.insts[env+"/"+name]
	var g *fakeguest.Guest
	if in != nil && in.running {
		g = in.guest
	}
	e.pmu.Unlock()
	if g == nil {
		return nil, engine.Conflict("the plugin's container is not running")
	}
	sess, err := g.AttachRelay(ctx, relay, mux.Config{})
	if err != nil {
		return nil, err
	}
	cfg.User = fakeUser()
	if _, err := g.PutRelay(ctx, relay, cfg); err != nil {
		_ = sess.Close()
		return nil, err
	}
	return sess, nil
}

// PluginRelayDetach implements engine.Plugger.
func (e *plugFake) PluginRelayDetach(ctx context.Context, env, name, relay string) error {
	e.pmu.Lock()
	in := e.insts[env+"/"+name]
	var g *fakeguest.Guest
	if in != nil && in.running {
		g = in.guest
	}
	e.pmu.Unlock()
	if g == nil {
		return nil
	}
	return g.DeleteRelay(ctx, relay)
}

// ---- box images ----
//
// The fake has no images, so a box is described: the fake catalogue's built box (enginetest) with a fingerprint that changes at each build, and a
// flaw that a scenario can ask for with a file named FlawFile in the folder of ProxiesDirEnv (its text names the flaw), so that the plugin
// service's checks run on the fake against an image that is not a good one. The program runs in the daemon's process, so PluginPush only counts.

// FlawFile is the file, in the folder of ProxiesDirEnv, whose text is the flaw the next box looked at has: vm, arch, unmarked (the
// image); profile, nic, raw-lxc, device (the container made from it); no-git, old-git, no-account, init-starting, nics, no-loopback (what the
// program says of the inside). Empty or absent: a good box.
const FlawFile = "plugin-box-flaw"

// OfflineFile is the file whose presence makes every build of the catalogue fail as it does on a host with no network.
const OfflineFile = "catalog-offline"

func flaw() string {
	d := os.Getenv(ProxiesDirEnv)
	if d == "" {
		return ""
	}
	b, _ := os.ReadFile(filepath.Join(d, FlawFile))
	return strings.TrimSpace(string(b))
}

func (e *plugFake) describeInstance(m engine.PluginMake) *imagecheck.Instance {
	in := &imagecheck.Instance{Profiles: []string{}, Config: map[string]string{"boot.autostart": "false"}, Devices: map[string]map[string]string{"root": {"type": "disk"}}}
	for _, d := range m.Disks {
		in.Devices[d.Device] = map[string]string{"type": "disk"}
	}
	switch flaw() {
	case "profile":
		in.Profiles = []string{"default"}
	case "nic":
		in.Devices["eth0"] = map[string]string{"type": "nic"}
	case "device":
		in.Devices["tty"] = map[string]string{"type": "unix-char"}
	case "raw-lxc":
		in.Config["raw.lxc"] = "lxc.cap.drop ="
	}
	return in
}

// PluginFolders implements engine.Plugger: the fake's data folders are folders of the host (a plugin's container is a record), and its root is one too,
// so that the soft disk limit is kept on the fake target as on a `dir` pool. A scenario that has to write into them reads where they are from the
// file "<env>.<plugin>.folders" of the folder of PluginDirEnv: one line, "root <path>", and one "volume <name> <path>" for each volume.
func (e *plugFake) PluginFolders(_ context.Context, env, name string, disks []engine.PluginDisk) (engine.PluginFolders, error) {
	e.pmu.Lock()
	root, err := e.dataRoot()
	e.pmu.Unlock()
	if err != nil {
		return engine.PluginFolders{}, err
	}
	out := engine.PluginFolders{Root: filepath.Join(root, "rootfs", env, name), Volumes: map[string]string{}}
	lines := []string{"root " + out.Root}
	if err := os.MkdirAll(out.Root, 0o755); err != nil {
		return engine.PluginFolders{}, err
	}
	for _, d := range disks {
		dir := filepath.Join(root, "data", env, d.Source)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return engine.PluginFolders{}, err
		}
		out.Volumes[d.Source] = dir
		lines = append(lines, "volume "+d.Source+" "+dir)
	}
	if e.dir != "" {
		_ = os.WriteFile(filepath.Join(e.dir, env+"."+name+".folders"), []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	}
	return out, nil
}

// PoolFile is the file, in the folder of ProxiesDirEnv, whose text is the storage driver the fake's pool has ("dir", the default, or "btrfs"): a pool
// that enforces disk limits or not, for the scenarios of the review.
const PoolFile = "plugin-pool"

// PluginPoolDriver implements engine.Plugger.
func (e *plugFake) PluginPoolDriver(context.Context) (string, error) {
	d := os.Getenv(ProxiesDirEnv)
	if d != "" {
		if b, err := os.ReadFile(filepath.Join(d, PoolFile)); err == nil && strings.TrimSpace(string(b)) != "" {
			return strings.TrimSpace(string(b)), nil
		}
	}
	return "dir", nil
}

// PluginBoxFind implements engine.Plugger.
func (e *plugFake) PluginBoxFind(_ context.Context, entry string) (engine.PluginBox, error) {
	b, err := e.CatalogPluginBox(entry)
	if err != nil || !b.Built {
		return b, err
	}
	switch flaw() {
	case "vm":
		b.Image.Type = "virtual-machine"
	case "arch":
		b.Image.Architecture = "s390x"
	case "unmarked":
		delete(b.Image.Properties, imagecheck.PropPluginImage)
	}
	return b, nil
}

// PluginBoxBuild implements engine.Plugger.
func (e *plugFake) PluginBoxBuild(ctx context.Context, entry string, progress func(string)) error {
	if progress != nil {
		progress("building the box of " + entry)
	}
	return e.BuildCatalogBox(ctx, entry)
}

// PluginPush implements engine.Plugger.
func (e *plugFake) PluginPush(_ context.Context, env, name, file string, program []byte) error {
	e.pmu.Lock()
	defer e.pmu.Unlock()
	in := e.insts[env+"/"+name]
	if in == nil || !in.running {
		return engine.Conflict("the plugin's container is not running")
	}
	if len(program) == 0 || !strings.HasPrefix(file, "/") {
		return errors.New("a program with a path was expected")
	}
	in.pushed[file]++
	return nil
}

// PluginSelftest implements engine.Plugger: the facts of a good box, with the flaw the scenario asked for.
func (e *plugFake) PluginSelftest(_ context.Context, env, name string, argv []string) ([]byte, error) {
	if len(argv) == 0 {
		return nil, errors.New("no program to run")
	}
	e.pmu.Lock()
	in := e.insts[env+"/"+name]
	running := in != nil && in.running
	pushed := in != nil && in.pushed[argv[0]] > 0
	e.pmu.Unlock()
	if !running {
		return nil, engine.Conflict("the plugin's container is not running")
	}
	if !pushed {
		return nil, errors.New("the program is not in the container: nothing was pushed to " + argv[0])
	}
	var st imagecheck.Selftest
	st.Schema, st.Plugin, st.Arch = imagecheck.SelftestSchema, path.Base(argv[0]), "amd64"
	st.Account.Found, st.Account.Name, st.Account.UID, st.Account.GID = true, imagecheck.Account, imagecheck.AccountUID, imagecheck.AccountGID
	st.Account.Home, st.Account.Shell, st.Home = imagecheck.AccountHome, "/usr/sbin/nologin", true
	st.Init.Name, st.Init.State, st.Loopback, st.NICs = "systemd", "running", true, []string{}
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] != "--need" {
			continue
		}
		n, err := imagecheck.ParseNeed(argv[i+1])
		if err != nil {
			return nil, err
		}
		st.Programs = append(st.Programs, imagecheck.Found{Name: n.Name, Path: "/usr/bin/" + n.Name, Version: "2.47.3"})
	}
	switch flaw() {
	case "no-git":
		for i := range st.Programs {
			st.Programs[i].Path, st.Programs[i].Version, st.Programs[i].Error = "", "", "not found"
		}
	case "old-git":
		for i := range st.Programs {
			st.Programs[i].Version = "1.9.1"
		}
	case "no-account":
		st.Account.Found = false
	case "init-starting":
		st.Init.State = "starting"
	case "nics":
		st.NICs = []string{"eth0"}
	case "no-loopback":
		st.Loopback = false
	}
	return json.Marshal(st)
}

// settingsOfArgv reads the settings the shim would pass to the plugin as WEI_SETTING_* in its environment: `--setting NAME=VALUE` before the `--`.
func settingsOfArgv(argv []string) map[string]string {
	out := map[string]string{}
	for i := 0; i < len(argv); i++ {
		switch {
		case argv[i] == "--":
			return out
		case argv[i] == "--setting" && i+1 < len(argv):
			if k, v, ok := strings.Cut(argv[i+1], "="); ok {
				out[strings.ReplaceAll(k, "-", "_")] = v
			}
			i++
		}
	}
	return out
}

// fakeCAFile is the CA certificate of the environment's inspection that the fake container's agent put in its (rooted) trust store, or "".
func fakeCAFile(g *fakeguest.Guest) string {
	for _, pat := range []string{"usr/local/share/ca-certificates/*.crt", "etc/pki/ca-trust/source/anchors/*.crt", "etc/ca-certificates/trust-source/anchors/*.crt"} {
		if m, _ := filepath.Glob(filepath.Join(g.Root, pat)); len(m) > 0 {
			return m[0]
		}
	}
	return ""
}

// ---- the plugin's way out ----

func (e *plugFake) pluginGuest(env, subject string) (*fakeguest.Guest, error) {
	name, ok := api.PluginOfSubject(subject)
	if !ok {
		return nil, engine.NotFound("no machine named %q in environment %q", subject, env)
	}
	e.pmu.Lock()
	defer e.pmu.Unlock()
	in := e.insts[env+"/"+name]
	if in == nil {
		return nil, engine.NotFound("the plugin %s of environment %s has no container", name, env)
	}
	if !in.running || in.guest == nil {
		return nil, engine.Conflict("the plugin's container is not running")
	}
	return in.guest, nil
}

// EgressAttach implements engine.Egresser: the subject of a plugin is the proxy of its container's own agent; any other name is a machine's.
func (e *plugFake) EgressAttach(ctx context.Context, env, name string, p agentapi.EgressProxy) (*mux.Session, *agentapi.EgressStatus, error) {
	if !api.IsPluginSubject(name) {
		return e.volFake.EgressAttach(ctx, env, name, p)
	}
	g, err := e.pluginGuest(env, name)
	if err != nil {
		return nil, nil, err
	}
	return g.Attach(ctx, p, mux.Config{})
}

// EgressDetach implements engine.Egresser.
func (e *plugFake) EgressDetach(ctx context.Context, env, name string) error {
	if !api.IsPluginSubject(name) {
		return e.volFake.EgressDetach(ctx, env, name)
	}
	g, err := e.pluginGuest(env, name)
	if err != nil {
		return nil
	}
	return g.Detach(ctx)
}

// EgressInstallCA implements engine.Egresser.
func (e *plugFake) EgressInstallCA(ctx context.Context, env, name, kind string, ca agentapi.EgressCAConfig) (*agentapi.EgressCAStatus, error) {
	if !api.IsPluginSubject(name) {
		return e.volFake.EgressInstallCA(ctx, env, name, kind, ca)
	}
	g, err := e.pluginGuest(env, name)
	if err != nil {
		return nil, err
	}
	return g.PutCA(ctx, kind, ca)
}

// EgressRemoveCA implements engine.Egresser.
func (e *plugFake) EgressRemoveCA(ctx context.Context, env, name, kind string) error {
	if !api.IsPluginSubject(name) {
		return e.volFake.EgressRemoveCA(ctx, env, name, kind)
	}
	g, err := e.pluginGuest(env, name)
	if err != nil {
		return nil
	}
	return g.DeleteCA(ctx, kind)
}
