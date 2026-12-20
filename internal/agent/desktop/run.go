//go:build !windows

package desktop

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor"
	"github.com/moriyoshi/wei/internal/screen/compositor/keymaps"
	"github.com/moriyoshi/wei/internal/screen/spiceserver"
)

// File names inside the runtime directory.
const (
	SpiceSocket = "spice.sock"
	CtlSocket   = "ctl.sock"
	LockFile    = "desktop.lock"
	DBusSocket  = "bus"
	// PulseDir and PulseSocket are where the desktop's sound server listens, in the runtime directory, as libpulse looks for it.
	PulseDir    = "pulse"
	PulseSocket = "native"
	DefaultDisp = "wayland-0"
)

// geteuid is replaced by tests to behave as root.
var geteuid = os.Geteuid

// ErrRoot is returned when the desktop is asked to run as root.
var ErrRoot = errors.New("the desktop must not run as root: it parses input from untrusted programs")

// Options configure a desktop process.
type Options struct {
	RuntimeDir string
	Display    string
	Width      int
	Height     int
	Keymap     string
	Locale     string
	Verbose    bool
	Log        *log.Logger
	// Fonts lists font files for window titles; empty means the guest's.
	Fonts []string
	// GraceStop is how long programs get to end after SIGTERM (3s).
	GraceStop time.Duration
}

// Main is `wei-agent desktop run`.
func Main(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("desktop run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o Options
	var size string
	fs.StringVar(&o.RuntimeDir, "runtime-dir", "", "private runtime directory (0700, owned by this user)")
	fs.StringVar(&o.Display, "display", DefaultDisp, "Wayland socket name")
	fs.StringVar(&size, "size", "1920x1080", "screen size WxH")
	fs.StringVar(&o.Keymap, "keymap", "us", "keyboard layout, xkb's name (us, de, de(nodeadkeys), ...)")
	fs.StringVar(&o.Locale, "locale", "", "locale for application names and LANG")
	fs.BoolVar(&o.Verbose, "v", false, "log protocol errors")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if _, err := fmt.Sscanf(size, "%dx%d", &o.Width, &o.Height); err != nil {
		fmt.Fprintln(stderr, "bad -size")
		return 2
	}
	o.Log = log.New(stderr, "desktop: ", log.LstdFlags)
	closeInherited()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	signal.Ignore(syscall.SIGHUP, syscall.SIGPIPE)
	code := 0
	func() {
		defer func() {
			if x := recover(); x != nil {
				o.Log.Printf("CRASH: panic: %v\n%s", x, debug.Stack())
				code = 3
			}
		}()
		if err := Run(ctx, o); err != nil {
			o.Log.Printf("exiting: %v", err)
			code = 1
			if errors.Is(err, ErrRoot) {
				code = 4
			}
			return
		}
		o.Log.Printf("exiting: asked to stop")
	}()
	return code
}

func checkRuntimeDir(dir string) error {
	if !filepath.IsAbs(dir) {
		return fmt.Errorf("runtime directory %q is not absolute", dir)
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !st.IsDir() || !ok {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if int(sys.Uid) != os.Geteuid() {
		return fmt.Errorf("%s is not owned by this user", dir)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s must not be accessible to others (mode %o)", dir, st.Mode().Perm())
	}
	return nil
}

// Run runs the desktop until ctx ends or it is told to quit.
func Run(ctx context.Context, o Options) error {
	if geteuid() == 0 || os.Getuid() == 0 {
		return ErrRoot
	}
	if o.Log == nil {
		o.Log = log.New(os.Stderr, "desktop: ", log.LstdFlags)
	}
	if o.Display == "" {
		o.Display = DefaultDisp
	}
	if strings.ContainsAny(o.Display, "/\x00") {
		return fmt.Errorf("bad Wayland display name")
	}
	if o.Width < api.DesktopMinSize || o.Height < api.DesktopMinSize || o.Width > api.DesktopMaxSize || o.Height > api.DesktopMaxSize {
		return fmt.Errorf("size %dx%d out of range", o.Width, o.Height)
	}
	if o.Keymap == "" {
		o.Keymap = "us"
	}
	if o.GraceStop == 0 {
		o.GraceStop = 3 * time.Second
	}
	rd := o.RuntimeDir
	if err := checkRuntimeDir(rd); err != nil {
		return err
	}
	// Limits for the whole process. Programs inherit the core limit: a crash
	// of an application must not leave a dump of its memory around.
	_ = unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{})
	debug.SetMemoryLimit(1 << 30)

	lock, err := os.OpenFile(filepath.Join(rd, LockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return fmt.Errorf("a desktop already runs in %s", rd)
	}

	u, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil {
		return fmt.Errorf("looking up the current user: %w", err)
	}
	home := u.HomeDir
	username := u.Username
	if h := os.Getenv("HOME"); h != "" && filepath.IsAbs(h) {
		home = h
	}
	shell := os.Getenv("SHELL")

	logf := func(string, ...any) {}
	if o.Verbose {
		logf = o.Log.Printf
	}
	comp := compositor.New(compositor.Config{Width: o.Width, Height: o.Height, Keymap: o.Keymap, Logf: logf, Fonts: o.Fonts}, nil)
	sock := filepath.Join(rd, o.Display)
	_ = os.Remove(sock)
	if err := comp.Listen(sock); err != nil {
		return fmt.Errorf("listening on %s: %w", sock, err)
	}
	_ = os.Chmod(sock, 0o600)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _ = comp.Run(cctx) }()

	// The desktop's sound: our own sound server, which speaks PulseAudio's protocol (see audio.go).
	snd := newSoundServer(rd, username, o.Log.Printf)
	snd.Start(cctx, &wg)
	if why := snd.Reason(); why != "" {
		o.Log.Printf("no sound for this desktop: %s", why)
	}
	srv := spiceserver.New(comp, spiceserver.Options{Logf: o.Log.Printf, Audio: snd})
	sl, err := listenUnix(filepath.Join(rd, SpiceSocket))
	if err != nil {
		return err
	}
	go func() { _ = srv.Serve(cctx, sl) }()

	d := &state{o: o, comp: comp, srv: srv, home: home, user: username, shell: shell, rd: rd, cancel: cancel}
	d.cctx, d.wg = cctx, &wg
	// A private session bus, when D-Bus is installed.
	d.ensureBus()
	d.launcher = &Launcher{Env: d.env, Home: home, Log: o.Log.Writer(), Logf: o.Log.Printf}
	d.refreshNotice()

	cl, err := listenUnix(filepath.Join(rd, CtlSocket))
	if err != nil {
		return err
	}
	go serveCtl(cctx, cl, d.handle, o.Log.Printf)
	o.Log.Printf("ready: %dx%d keymap %s display %s in %s as %s", o.Width, o.Height, o.Keymap, o.Display, rd, u.Username)

	<-cctx.Done()
	d.launcher.Shutdown(o.GraceStop)
	cancel()
	sl.Close()
	cl.Close()
	wg.Wait()
	_ = os.Remove(sock)
	_ = os.Remove(filepath.Join(rd, SpiceSocket))
	_ = os.Remove(filepath.Join(rd, CtlSocket))
	return nil
}

func listenUnix(path string) (net.Listener, error) {
	_ = os.Remove(path)
	old := syscall.Umask(0o177)
	l, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	return l, nil
}

type state struct {
	o        Options
	comp     *compositor.Compositor
	srv      *spiceserver.Server
	launcher *Launcher
	home     string
	user     string
	shell    string
	rd       string
	dbus     string // guarded by mu
	cancel   context.CancelFunc
	cctx     context.Context
	wg       *sync.WaitGroup
	busMu    sync.Mutex // one bus is started at a time

	capMu    sync.Mutex // one capture at a time
	revMu    sync.Mutex // the revision of the window list
	revN     uint64
	revSum   uint64
	mu       sync.Mutex
	keymap   string
	apps     []*Entry
	appsAt   time.Time
	appCount int
}

func (d *state) env() []string {
	return ProgramEnv(EnvConfig{Home: d.home, User: d.user, Shell: d.shell, RuntimeDir: d.rd,
		Display: d.o.Display, Locale: d.o.Locale, DBusAddress: d.busAddr(), Parent: os.Environ()})
}

func (d *state) busAddr() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dbus
}

// missing names what the desktop wants and the machine lacks.
func (d *state) missing() []string {
	if d.busAddr() == "" {
		if _, err := exec.LookPath("dbus-daemon"); err != nil {
			return []string{api.DesktopDepDBus}
		}
	}
	return nil
}

// ensureBus starts the session bus if there is none and dbus-daemon is
// installed. It is what makes the bus start after the package was installed,
// without restarting the desktop. It returns the address, or "".
func (d *state) ensureBus() string {
	d.busMu.Lock()
	defer d.busMu.Unlock()
	if d.cctx.Err() != nil {
		return ""
	}
	if a := d.busAddr(); a != "" {
		return a
	}
	addr := d.startDBus(d.cctx, d.wg)
	if addr != "" {
		d.mu.Lock()
		d.dbus = addr
		d.mu.Unlock()
	}
	return addr
}

func (d *state) locales() []string {
	lang := os.Getenv("LANG")
	if d.o.Locale != "" {
		return Locales("", "", "", d.o.Locale)
	}
	return Locales(os.Getenv("LC_ALL"), os.Getenv("LC_MESSAGES"), os.Getenv("LANGUAGE"), lang)
}

// scan returns the current entries, rescanning at most every few seconds.
func (d *state) scan(force bool) []*Entry {
	d.mu.Lock()
	defer d.mu.Unlock()
	if force || d.apps == nil || time.Since(d.appsAt) > 3*time.Second {
		dirs := DataDirs(d.home, os.Getenv("XDG_DATA_HOME"), os.Getenv("XDG_DATA_DIRS"))
		var skipped []string
		d.apps, skipped = Scan(dirs, d.locales(), nil)
		d.appsAt = time.Now()
		for _, s := range skipped {
			if d.o.Verbose {
				d.o.Log.Printf("desktop entry skipped: %s", s)
			}
		}
		d.appCount = len(Apps(d.apps))
	}
	return d.apps
}

// refreshNotice sets what the empty desktop says.
func (d *state) refreshNotice() {
	d.scan(true)
	d.mu.Lock()
	n := d.appCount
	d.mu.Unlock()
	d.comp.SetNotice(EmptyNotice(d.rd, d.o.Display, n, d.locales(), d.missing()))
}

// EmptyNotice is the text drawn on a desktop without programs. langs are the
// locale names in order of preference; Japanese is the only translation.
func EmptyNotice(runtimeDir, display string, apps int, langs []string, missing []string) []string {
	ja := false
	for _, l := range langs {
		if l == "ja" || strings.HasPrefix(l, "ja_") {
			ja = true
			break
		}
		if l != "" && l != "C" && l != "POSIX" {
			break
		}
	}
	env := "  WAYLAND_DISPLAY=" + filepath.Join(runtimeDir, display) + " <program>"
	noBus := slices.Contains(missing, api.DesktopDepDBus)
	if ja {
		lines := []string{"このデスクトップで動いているプログラムはありません。"}
		if apps > 0 {
			lines = append(lines, fmt.Sprintf("この画面のアプリ一覧から起動してください（%d 個インストール済み）。", apps))
		} else {
			lines = append(lines, "グラフィカルなプログラムがまだインストールされていません。", "パッケージマネージャーでインストールしてから一覧を更新してください。")
		}
		lines = append(lines, "", "このマシンのシェルからは次のように起動できます:", env)
		if noBus {
			lines = append(lines, "", "D-Bus がインストールされていません。GTK などのプログラムが起動しないことがあります。", "この画面の「D-Bus をインストール」で入れられます。")
		}
		return lines
	}
	lines := []string{"This desktop has no programs running."}
	if apps > 0 {
		lines = append(lines, fmt.Sprintf("Start one from the application list of this screen (%d installed).", apps))
	} else {
		lines = append(lines, "No graphical programs are installed on this machine yet:", "install one with the machine's package manager, then reload the list.")
	}
	lines = append(lines, "", "From a shell on this machine, run a program with:", env)
	if noBus {
		lines = append(lines, "", "D-Bus is not installed, so GTK and other programs may fail to start.", "Install it with \"Install D-Bus\" on this screen's page.")
	}
	return lines
}

func (d *state) status() *CtlStatus {
	w, h := d.comp.Size()
	d.mu.Lock()
	km := d.keymap
	d.mu.Unlock()
	if km == "" {
		km = d.o.Keymap
	}
	_, _, wins, _ := d.comp.Counts()
	return &CtlStatus{PID: os.Getpid(), Width: w, Height: h, Keymap: km, Windows: wins, Programs: d.launcher.Running(), Viewers: d.srv.Viewers(), DBus: d.busAddr(), Missing: d.missing()}
}

// handle answers one request. Once the compositor's loop has ended (the
// desktop is going away) nothing it would say about the desktop is true, so
// the answer is that the desktop has ended, whatever the operation, and not an
// empty list or an empty clipboard.
func (d *state) handle(r CtlRequest) CtlReply {
	if r.Op == "quit" || !d.comp.Ended() {
		rep := d.handleOp(r)
		if r.Op == "quit" || !d.comp.Ended() {
			return rep
		}
	}
	return CtlReply{Error: compositor.ErrEnded.Error()}
}

func (d *state) handleOp(r CtlRequest) CtlReply {
	switch r.Op {
	case "status":
		return CtlReply{OK: true, Status: d.status()}
	case "apps":
		if r.Find != nil {
			if err := r.Find.Validate(); err != nil {
				return CtlReply{Error: err.Error()}
			}
			return CtlReply{OK: true, Found: d.find(*r.Find)}
		}
		return CtlReply{OK: true, Apps: Apps(d.scan(true))}
	case "open":
		return d.open(r)
	case "switch":
		return d.switchWindow(r)
	case "close":
		return d.closeWindow(r)
	case "launch":
		if err := d.launch(r); err != nil {
			return CtlReply{Error: err.Error()}
		}
		return CtlReply{OK: true}
	case "resize":
		if r.Width < api.DesktopMinSize || r.Height < api.DesktopMinSize || r.Width > api.DesktopMaxSize || r.Height > api.DesktopMaxSize {
			return CtlReply{Error: "size out of range"}
		}
		d.comp.Resize(r.Width, r.Height)
		return CtlReply{OK: true, Status: d.status()}
	case "keymap":
		if !keymaps.Has(r.Keymap) {
			return CtlReply{Error: "unsupported keymap " + strconv.Quote(r.Keymap)}
		}
		d.comp.SetKeymap(r.Keymap)
		d.mu.Lock()
		d.keymap = r.Keymap
		d.mu.Unlock()
		return CtlReply{OK: true, Status: d.status()}
	case "dbus":
		d.ensureBus()
		d.refreshNotice()
		return CtlReply{OK: true, Status: d.status()}
	case "windows":
		if r.Watch != nil {
			if err := r.Watch.Validate(); err != nil {
				return CtlReply{Error: err.Error()}
			}
			return CtlReply{OK: true, Windows: d.watchWindows(*r.Watch)}
		}
		return CtlReply{OK: true, Windows: d.windows()}
	case "capture":
		return d.capture(r)
	case "arrange":
		return d.arrange(r)
	case "clipboard":
		return d.clipboard(r)
	case "quit":
		go func() { time.Sleep(50 * time.Millisecond); d.cancel() }()
		return CtlReply{OK: true}
	}
	return CtlReply{Error: "unknown operation " + strconv.Quote(cleanText(r.Op, 32))}
}

func (d *state) launch(r CtlRequest) error {
	name, argv, dir, err := d.resolveStart(r.App, r.Command)
	if err != nil {
		return err
	}
	_, err = d.launcher.StartProgram(StartSpec{Name: name, App: r.App, Argv: argv, Dir: dir, Token: d.comp.NewActivationToken()}, 1200*time.Millisecond)
	return err
}

// startDBus runs a private session bus if dbus-daemon is installed, and keeps
// it running: when it ends it is started again (at most 5 times a minute).
// Programs that ended do not affect it: it is not their child.
func (d *state) startDBus(ctx context.Context, wg *sync.WaitGroup) string {
	if ctx == nil || ctx.Err() != nil {
		return ""
	}
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		return ""
	}
	path := filepath.Join(d.rd, DBusSocket)
	cmd, err := d.spawnBus(ctx, bin, path)
	if err != nil {
		d.o.Log.Printf("dbus-daemon: %v", err)
		return ""
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		var starts []time.Time
		for {
			err := cmd.Wait()
			d.o.Log.Printf("dbus-daemon ended: %v", err)
			if ctx.Err() != nil {
				return
			}
			now := time.Now()
			starts = append(starts, now)
			for len(starts) > 0 && now.Sub(starts[0]) > time.Minute {
				starts = starts[1:]
			}
			if len(starts) > 5 {
				d.o.Log.Printf("dbus-daemon keeps ending: giving up")
				d.mu.Lock()
				d.dbus = ""
				d.mu.Unlock()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			if cmd, err = d.spawnBus(ctx, bin, path); err != nil {
				d.o.Log.Printf("dbus-daemon: %v", err)
				d.mu.Lock()
				d.dbus = ""
				d.mu.Unlock()
				return
			}
		}
	}()
	return "unix:path=" + path
}

// spawnBus starts dbus-daemon and waits until its socket accepts connections.
func (d *state) spawnBus(ctx context.Context, bin, path string) (*exec.Cmd, error) {
	_ = os.Remove(path)
	cmd := exec.CommandContext(ctx, bin, "--session", "--nofork", "--nopidfile", "--address=unix:path="+path)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + d.home, "XDG_RUNTIME_DIR=" + d.rd}
	cmd.Stdout, cmd.Stderr = d.o.Log.Writer(), d.o.Log.Writer()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	for i := 0; i < 50; i++ {
		if c, err := net.DialTimeout("unix", path, 100*time.Millisecond); err == nil {
			c.Close()
			return cmd, nil
		}
		time.Sleep(40 * time.Millisecond)
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()
	return nil, errors.New("it did not start listening")
}

// closeInherited makes every file descriptor this process was started with
// (other than stdin, stdout and stderr) close when it starts a program, so the
// programs of the desktop do not hold on to what the agent's parent passed on:
// a lock, a pipe, a socket.
func closeInherited() {
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return
	}
	for _, e := range ents {
		if fd, err := strconv.Atoi(e.Name()); err == nil && fd > 2 {
			syscall.CloseOnExec(fd)
		}
	}
}
