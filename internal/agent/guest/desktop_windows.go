//go:build windows

package guest

// A Windows VM's console is its desktop, so there is no desktop of ours to
// start. What this manager does is applications and windows: a service can't
// see a person's windows (it is in session 0), so it starts a helper of the
// agent in the signed-in session, as that user, on that user's desktop, and asks
// it (windesk.go, windesk_rpc.go, desktop_helper_windows.go). The helper's
// standard input and output are pipes that the service made and nobody else
// can open. If nobody is signed in the answer is no_session; if a screen that
// programs can't be driven on is showing (UAC, the lock screen) it is
// secure_desktop. UNPROVEN: never run on a Windows.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	osuser "os/user"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/moriyoshi/wei/internal/agent/api"
)

type desktopManager struct {
	extraEnv []string
	log      logger

	mu   sync.Mutex // one session, one request to its helper at a time
	sess *helperSession
	rev  uint64
	hash [32]byte
}

type helperSession struct {
	sid    uint32
	user   string // the user's SID as text
	client *helperClient
	proc   windows.Handle
	job    *jobObject
	in     *os.File
	out    *os.File
}

func newDesktopManager(stateDir, base string, self func(args ...string) *exec.Cmd, lg logger) *desktopManager {
	return &desktopManager{log: lg}
}

func init() {
	extraCapabilities = append(extraCapabilities, api.CapCommandUser, api.CapWindowArrange, api.CapClipboardWindows)
}

// sidOfUser resolves an account name to its SID text as Windows does.
func sidOfUser(name string) (string, error) {
	sid, err := lookupUserSID(name)
	if err != nil {
		return "", err
	}
	return sid.String(), nil
}

func (m *desktopManager) watch(ctx context.Context) {
	<-ctx.Done()
	m.mu.Lock()
	m.dropLocked()
	m.mu.Unlock()
}

func (m *desktopManager) rememberUser(string) {}

func (s *helperSession) close() {
	if s.job != nil {
		_ = s.job.terminate()
		s.job.close()
	}
	if s.proc != 0 {
		windows.CloseHandle(s.proc)
	}
	s.in.Close()
	s.out.Close()
}

func (m *desktopManager) dropLocked() {
	if m.sess != nil {
		m.sess.close()
		m.sess = nil
	}
}

// errNoUser is what signedIn reports when nobody is signed in.
var errNoUser = errCoded{http.StatusConflict, api.CodeNoSession, "nobody is signed in to the machine"}

// signedIn finds the console session and its user's SID text, or errNoUser.
func signedIn() (sid uint32, user string, tok windows.Token, err error) {
	sid = windows.WTSGetActiveConsoleSessionId()
	if sid == 0xFFFFFFFF {
		return 0, "", 0, errNoUser
	}
	if err := windows.WTSQueryUserToken(sid, &tok); err != nil {
		if errors.Is(err, windows.ERROR_NO_TOKEN) {
			return 0, "", 0, errNoUser
		}
		return 0, "", 0, fmt.Errorf("find the signed-in user: %w", err)
	}
	u, err := tok.GetTokenUser()
	if err != nil {
		tok.Close()
		return 0, "", 0, err
	}
	return sid, u.User.Sid.String(), tok, nil
}

func helperExe() string {
	if exe := selfExe(); exe != "" {
		if _, err := os.Stat(exe); err == nil {
			return exe
		}
	}
	return api.WindowsInstallPath
}

// helperLocked returns the helper of the signed-in session, started if need be.
func (m *desktopManager) helperLocked() (*helperSession, error) {
	sid, user, tok, err := signedIn()
	if err != nil {
		m.dropLocked() // a helper of a session that ended has nothing to say
		return nil, err
	}
	defer tok.Close()
	if s := m.sess; s != nil {
		if s.sid == sid && s.user == user && s.client.alive() {
			return s, nil
		}
		m.dropLocked()
	}
	s, err := startHelper(tok)
	if err != nil {
		return nil, fmt.Errorf("start the session helper: %w", err)
	}
	s.sid, s.user = sid, user
	m.sess = s
	return s, nil
}

func inheritable() *windows.SecurityAttributes {
	sa := &windows.SecurityAttributes{InheritHandle: 1}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	return sa
}

func startHelper(tok windows.Token) (*helperSession, error) {
	p, err := startPiped(tok, "desktop-helper")
	if err != nil {
		return nil, err
	}
	s := &helperSession{proc: p.proc, job: p.job, in: p.in, out: p.out}
	s.client = newHelperClient(s.out, s.in)
	return s, nil
}

// pipedProc is a program started with its standard input and output as pipes that only the service holds the ends of.
type pipedProc struct {
	proc    windows.Handle
	job     *jobObject
	in, out *os.File // the service writes to in and reads from out
}

// startPiped starts this program with the argument as the user of the token, in the token's session, on winsta0\default.
// The handles the program has are inherited, anonymous ends of two pipes: nothing else can open them.
func startPiped(tok windows.Token, arg string) (*pipedProc, error) {
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, inheritable(), 0); err != nil {
		return nil, err
	}
	if err := windows.CreatePipe(&outR, &outW, inheritable(), 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, err
	}
	// The service's ends are not inherited by anything it starts.
	windows.SetHandleInformation(inW, windows.HANDLE_FLAG_INHERIT, 0)
	windows.SetHandleInformation(outR, windows.HANDLE_FLAG_INHERIT, 0)
	nul, err := windows.CreateFile(windows.StringToUTF16Ptr("NUL"), windows.GENERIC_WRITE, windows.FILE_SHARE_WRITE, inheritable(), windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		nul = 0
	}
	defer func() {
		windows.CloseHandle(inR)
		windows.CloseHandle(outW)
		if nul != 0 {
			windows.CloseHandle(nul)
		}
	}()
	fail := func(err error) (*pipedProc, error) {
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, err
	}

	var blk *uint16
	if err := windows.CreateEnvironmentBlock(&blk, tok, false); err != nil {
		return fail(fmt.Errorf("CreateEnvironmentBlock: %w", err))
	}
	defer windows.DestroyEnvironmentBlock(blk)
	cwd, _ := tok.GetUserProfileDirectory()
	if cwd == "" {
		cwd = `C:\`
	}
	exe := helperExe()
	cmdline, _ := windows.UTF16PtrFromString(`"` + exe + `" ` + arg)
	app, _ := windows.UTF16PtrFromString(exe)
	cwdp, _ := windows.UTF16PtrFromString(cwd)
	si := windows.StartupInfo{
		Desktop: windows.StringToUTF16Ptr(`winsta0\default`),
		Flags:   windows.STARTF_USESTDHANDLES, StdInput: inR, StdOutput: outW, StdErr: nul,
	}
	si.Cb = uint32(unsafe.Sizeof(si))
	var pi windows.ProcessInformation
	if err := windows.CreateProcessAsUser(tok, app, cmdline, nil, nil, true,
		windows.CREATE_UNICODE_ENVIRONMENT|windows.CREATE_NO_WINDOW, blk, cwdp, &si, &pi); err != nil {
		return fail(fmt.Errorf("CreateProcessAsUser: %w", err))
	}
	windows.CloseHandle(pi.Thread)
	p := &pipedProc{proc: pi.Process}
	if j, err := newKillOnCloseJob(); err == nil {
		if j.add(int(pi.ProcessId)) == nil {
			p.job = j
		} else {
			j.close()
		}
	}
	p.in = os.NewFile(uintptr(inW), arg+"-in")
	p.out = os.NewFile(uintptr(outR), arg+"-out")
	return p, nil
}

// call asks the helper of the signed-in session.
func (m *desktopManager) call(req helperReq, out any, wait time.Duration) error {
	return m.callChecked(req, out, wait, nil)
}

// callChecked is call with a check of who the helper runs as, made under the
// same lock and right before the request goes: the helper is the one that
// starts the program, so what is checked is what will start it.
func (m *desktopManager) callChecked(req helperReq, out any, wait time.Duration, check func(sessionSID string) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, err := m.helperLocked()
	if err != nil {
		return err
	}
	if check != nil {
		if err := check(s.user); err != nil {
			return err
		}
	}
	err = s.client.call(req, out, wait)
	if !s.client.alive() {
		m.dropLocked()
	}
	return err
}

// ---- what the handlers ask for ----

func (m *desktopManager) status(ctx context.Context) api.DesktopStatus {
	var w api.DesktopWindows
	err := m.call(helperReq{Op: "list"}, &w, 10*time.Second)
	switch {
	case err == nil:
		return api.DesktopStatus{Running: true, Enabled: true, User: m.userName(), Width: w.Width, Height: w.Height}
	case isCoded(err, api.CodeSecureDesktop):
		return api.DesktopStatus{Running: true, Enabled: true, User: m.userName(), Error: "a screen that programs can't be driven on is showing"}
	}
	return api.DesktopStatus{Error: err.Error()}
}

// userName is the account that is signed in, without its domain. The host
// accepts only plain names in a running desktop's status, so a name with
// spaces or capitals is shown as "windows": the name is for display only (the
// helper runs as the user whatever it is called).
func (m *desktopManager) userName() string {
	m.mu.Lock()
	sid := ""
	if m.sess != nil {
		sid = m.sess.user
	}
	m.mu.Unlock()
	if u, err := osuser.LookupId(sid); err == nil {
		name := u.Username
		if i := strings.LastIndexByte(name, '\\'); i >= 0 {
			name = name[i+1:]
		}
		if api.ValidUserName(name) && name != "root" {
			return name
		}
	}
	return "windows"
}

func (m *desktopManager) apps(ctx context.Context) ([]api.DesktopApp, error) {
	r, err := m.find(ctx, api.DesktopAppsQuery{Limit: api.MaxAppsLimit})
	if err != nil {
		return nil, err
	}
	return r.Apps, nil
}

func (m *desktopManager) find(ctx context.Context, q api.DesktopAppsQuery) (*api.DesktopApps, error) {
	var r api.DesktopApps
	if err := m.call(helperReq{Op: "apps", Apps: &q}, &r, 20*time.Second); err != nil {
		return nil, err
	}
	return &r, nil
}

func (m *desktopManager) windows(ctx context.Context) (*api.DesktopWindows, error) {
	var w api.DesktopWindows
	if err := m.call(helperReq{Op: "list"}, &w, 10*time.Second); err != nil {
		return nil, err
	}
	if w.Windows == nil {
		w.Windows = []api.DesktopWindow{}
	}
	// The revision is the service's: it is counted on every look and changes
	// when the list does, whichever helper made it.
	b, _ := json.Marshal(w.Windows)
	h := sha256.Sum256(b)
	m.mu.Lock()
	if m.rev == 0 || h != m.hash {
		m.rev++
		m.hash = h
	}
	w.Revision = m.rev
	m.mu.Unlock()
	return &w, nil
}

func (m *desktopManager) watchWindows(ctx context.Context, wt api.WindowsWatch) (*api.DesktopWindows, error) {
	deadline := time.Now().Add(time.Duration(wt.WaitMS) * time.Millisecond)
	for {
		w, err := m.windows(ctx)
		if err != nil || wt.After == 0 || w.Revision != wt.After || !time.Now().Before(deadline) {
			return w, err
		}
		select {
		case <-ctx.Done():
			return w, nil
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (m *desktopManager) launch(ctx context.Context, l api.DesktopLaunch) error {
	if err := l.Validate(); err != nil {
		return badf("%v", err)
	}
	var r api.DesktopOpened
	return m.call(helperReq{Op: "open", Open: &api.DesktopOpen{App: l.App, Command: l.Command, WaitMS: 1}}, &r, 30*time.Second)
}

func (m *desktopManager) open(ctx context.Context, req api.DesktopOpen) (*api.DesktopOpened, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	wait := time.Duration(req.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultOpenWaitMS * time.Millisecond
	}
	if err := refuseConsoleTarget(req.Target); err != nil {
		return nil, err
	}
	var r api.DesktopOpened
	check := func(sessionSID string) error { return checkCommandUser(req, sessionSID, sidOfUser) }
	if err := m.callChecked(helperReq{Op: "open", Open: &req}, &r, wait+15*time.Second, check); err != nil {
		return nil, err
	}
	return &r, nil
}

func (m *desktopManager) arrange(ctx context.Context, req api.WindowArrange) (*api.DesktopWindow, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	var r api.DesktopWindow
	// The helper waits for the program up to ArrangeWait for each step (a
	// window that is maximized or minimized is restored first), and answers.
	if err := m.call(helperReq{Op: "arrange", Arrange: &req}, &r, 2*api.ArrangeWait+15*time.Second); err != nil {
		return nil, err
	}
	return &r, nil
}

func (m *desktopManager) clipboard(ctx context.Context, req api.ClipboardRequest) (*api.ClipboardReply, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	var r api.ClipboardReply
	// The helper waits for another program up to two seconds and for the
	// owner of the data three more.
	if err := m.call(helperReq{Op: "clipboard", Clipboard: &req}, &r, 15*time.Second); err != nil {
		return nil, err
	}
	return &r, nil
}

func (m *desktopManager) switchWindow(ctx context.Context, req api.WindowSwitch) (*api.DesktopSwitched, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	var r api.DesktopSwitched
	if err := m.call(helperReq{Op: "switch", Switch: &req}, &r, 15*time.Second); err != nil {
		return nil, err
	}
	return &r, nil
}

func (m *desktopManager) closeWindow(ctx context.Context, req api.WindowClose) (*api.DesktopClosed, error) {
	if err := req.Validate(); err != nil {
		return nil, badf("%v", err)
	}
	wait := time.Duration(req.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultCloseWaitMS * time.Millisecond
	}
	var r api.DesktopClosed
	if err := m.call(helperReq{Op: "close", Close: &req}, &r, wait+15*time.Second); err != nil {
		return nil, err
	}
	return &r, nil
}

// ---- routes ----

func (s *Server) desktopRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+api.PathDesktop, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, s.desk.status(r.Context()))
	})
	refuse := func(what string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			fail(w, badf("%s: not available on a Windows machine: its desktop is its console", what))
		}
	}
	mux.HandleFunc("POST "+api.PathDesktop, refuse("desktop"))
	mux.HandleFunc("DELETE "+api.PathDesktop, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, s.desk.status(r.Context()))
	})
	mux.HandleFunc("POST "+api.PathDesktopInstallDeps, refuse("install-deps"))
	mux.HandleFunc("POST "+api.PathDesktopCapture, refuse("capture"))
	mux.HandleFunc("GET "+api.PathDesktopApps, func(w http.ResponseWriter, r *http.Request) {
		if err := refuseConsoleTarget(r.URL.Query().Get("target")); err != nil {
			fail(w, err)
			return
		}
		if q, ok, err := api.ParseAppsQuery(r.URL.Query()); err != nil {
			fail(w, badf("%v", err))
			return
		} else if ok {
			res, err := s.desk.find(r.Context(), q)
			if err != nil {
				fail(w, err)
				return
			}
			writeJSON(w, 200, res)
			return
		}
		apps, err := s.desk.apps(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		if apps == nil {
			apps = []api.DesktopApp{}
		}
		writeJSON(w, 200, api.DesktopApps{Apps: apps})
	})
	mux.HandleFunc("GET "+api.PathDesktopWindows, func(w http.ResponseWriter, r *http.Request) {
		wt, err := api.ParseWindowsWatch(r.URL.Query())
		if err != nil {
			fail(w, badf("%v", err))
			return
		}
		res, err := s.desk.watchWindows(r.Context(), wt)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, res)
	})
	mux.HandleFunc("POST "+api.PathDesktopLaunch, func(w http.ResponseWriter, r *http.Request) {
		var l api.DesktopLaunch
		if err := readBody(w, r, &l); err != nil {
			fail(w, err)
			return
		}
		if err := s.desk.launch(r.Context(), l); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	post := func(h func(ctx context.Context, w http.ResponseWriter, r *http.Request) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			res, err := h(r.Context(), w, r)
			if err != nil {
				fail(w, err)
				return
			}
			writeJSON(w, 200, res)
		}
	}
	mux.HandleFunc("POST "+api.PathDesktopOpen, post(func(ctx context.Context, w http.ResponseWriter, r *http.Request) (any, error) {
		var req api.DesktopOpen
		if err := readBody(w, r, &req); err != nil {
			return nil, err
		}
		return s.desk.open(ctx, req)
	}))
	mux.HandleFunc("POST "+api.PathDesktopArrange, post(func(ctx context.Context, w http.ResponseWriter, r *http.Request) (any, error) {
		var req api.WindowArrange
		if err := readBody(w, r, &req); err != nil {
			return nil, err
		}
		return s.desk.arrange(ctx, req)
	}))
	mux.HandleFunc("POST "+api.PathDesktopClipboard, post(func(ctx context.Context, w http.ResponseWriter, r *http.Request) (any, error) {
		var req api.ClipboardRequest
		if err := readBody(w, r, &req); err != nil {
			return nil, err
		}
		return s.desk.clipboard(ctx, req)
	}))
	mux.HandleFunc("POST "+api.PathDesktopSwitch, post(func(ctx context.Context, w http.ResponseWriter, r *http.Request) (any, error) {
		var req api.WindowSwitch
		if err := readBody(w, r, &req); err != nil {
			return nil, err
		}
		return s.desk.switchWindow(ctx, req)
	}))
	mux.HandleFunc("POST "+api.PathDesktopClose, post(func(ctx context.Context, w http.ResponseWriter, r *http.Request) (any, error) {
		var req api.WindowClose
		if err := readBody(w, r, &req); err != nil {
			return nil, err
		}
		return s.desk.closeWindow(ctx, req)
	}))
}

var _ = syscall.Errno(0)
