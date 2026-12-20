//go:build !windows

package desktop

import (
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor"
)

// How the desktop answers questions about applications and windows: which
// applications there are and which of them run, starting one and getting its
// window, switching to a window, closing one, and telling when the list of
// windows changes.

const (
	openPoll      = 40 * time.Millisecond
	openExitGrace = 1500 * time.Millisecond // after the program ended: handing over to a running instance takes a moment
	openExisting  = 300 * time.Millisecond  // an existing window that was shown, if no new one follows
	watchPoll     = 50 * time.Millisecond
	entriesMaxAge = 30 * time.Second
)

// entries returns the desktop entries, rescanned when they are old.
func (d *state) entries() []*Entry {
	d.mu.Lock()
	fresh := d.apps != nil && time.Since(d.appsAt) < entriesMaxAge
	es := d.apps
	d.mu.Unlock()
	if fresh {
		return es
	}
	return d.scan(true)
}

// linker makes a Linker for the windows as they are now.
func (d *state) linker(entries []*Entry) *Linker {
	starts := d.launcher.Starts()
	var toks []string
	for _, s := range starts {
		if s.Token != "" {
			toks = append(toks, s.Token)
		}
	}
	return NewLinker(entries, starts, d.comp.TokensWindows(toks))
}

// describe makes the API's windows of the compositor's, with their
// application and process.
func (d *state) describe(infos []compositor.WindowInfo) []api.DesktopWindow {
	lk := d.linker(d.entries())
	out := make([]api.DesktopWindow, 0, len(infos))
	for _, wi := range infos {
		out = append(out, describeWindow(wi, lk.Link(wi)))
	}
	return out
}

func describeWindow(wi compositor.WindowInfo, l WindowLink) api.DesktopWindow {
	w := apiWindow(wi)
	w.Process, w.PID = cleanText(l.Process, 64), l.PID
	w.App, w.AppMatch, w.AppAlso = l.App, l.Match, l.Also
	return w
}

// windows lists the windows that are shown, the lowest first. The lowest are
// left out when there are more than api.MaxDesktopWindows.
func (d *state) windows() *api.DesktopWindows {
	w, h := d.comp.Size()
	infos := shown(d.comp.Windows())
	out := &api.DesktopWindows{Width: w, Height: h, Windows: []api.DesktopWindow{}, Revision: d.revisionOf(infos)}
	if n := len(infos); n > api.MaxDesktopWindows {
		infos = infos[n-api.MaxDesktopWindows:]
		out.Truncated = true
	}
	out.Windows = d.describe(infos)
	return out
}

func shown(in []compositor.WindowInfo) []compositor.WindowInfo {
	out := in[:0:0]
	for _, wi := range in {
		if wi.Mapped {
			out = append(out, wi)
		}
	}
	return out
}

// revisionOf numbers the state of the windows: it grows when anything in the
// list changes (the list's own order, titles, rectangles, states, who has the
// keyboard, when it was last used).
func (d *state) revisionOf(infos []compositor.WindowInfo) uint64 {
	h := fnv.New64a()
	for _, wi := range infos {
		fmt.Fprintf(h, "%d/%d/%q/%q/%v/%v/%v/%v/%v/%d/%d/%v\n", wi.ID, wi.ParentID, wi.Title, wi.AppID, wi.Rect, wi.Active,
			wi.Maximized, wi.Fullscreen, wi.Modal, wi.PID, wi.LastUse, wi.Mapped)
	}
	sum := h.Sum64()
	d.revMu.Lock()
	defer d.revMu.Unlock()
	if d.revN == 0 || sum != d.revSum {
		d.revN++
		d.revSum = sum
	}
	return d.revN
}

// watchWindows answers a list, after waiting for it to change when the
// caller holds the current revision.
func (d *state) watchWindows(wt api.WindowsWatch) *api.DesktopWindows {
	deadline := time.Now().Add(time.Duration(wt.WaitMS) * time.Millisecond)
	for {
		infos := shown(d.comp.Windows())
		rev := d.revisionOf(infos)
		if wt.After == 0 || wt.After != rev || !time.Now().Before(deadline) || d.cctx.Err() != nil {
			return d.windows()
		}
		time.Sleep(watchPoll)
	}
}

// find answers a search of the applications.
func (d *state) find(q api.DesktopAppsQuery) *api.DesktopApps {
	entries := d.entries()
	infos := shown(d.comp.Windows())
	lk := d.linker(entries)
	running := map[string][]uint32{}
	unlisted := map[string]*api.DesktopApp{}
	var order []string
	for _, wi := range infos {
		l := lk.Link(wi)
		switch {
		case l.App != "":
			running[l.App] = append(running[l.App], wi.ID)
		case len(l.Also) > 0:
			for _, id := range l.Also {
				running[id] = append(running[id], wi.ID)
			}
		default:
			name := cleanText(l.Process, 64)
			if name == "" {
				name = "?"
			}
			u := unlisted[name]
			if u == nil {
				u = &api.DesktopApp{Name: name, Process: name, Unlisted: true, Running: true}
				unlisted[name] = u
				order = append(order, name)
			}
			u.Windows = append(u.Windows, wi.ID)
		}
	}
	big := q
	big.Limit = 1 << 30
	found, total := Find(entries, big, running)
	var apps []api.DesktopApp
	for _, f := range found {
		apps = append(apps, AppOf(f))
	}
	// programs that are not in the menu: after the applications that run
	words := strings.Fields(fold(q.Query))
	sort.Strings(order)
	at := 0
	for at < len(apps) && apps[at].Running {
		at++
	}
	var extra []api.DesktopApp
	for _, name := range order {
		u := unlisted[name]
		fn := fold(name)
		ok := true
		for _, w := range words {
			if !strings.Contains(fn, w) {
				ok = false
			}
		}
		if ok {
			u.Windows = capWindows(u.Windows)
			extra = append(extra, *u)
		}
	}
	total += len(extra)
	apps = slices.Insert(apps, at, extra...)
	limit := q.Limit
	if limit <= 0 {
		limit = api.DefaultAppsLimit
	}
	if len(apps) > limit {
		apps = apps[:limit]
	}
	if apps == nil {
		apps = []api.DesktopApp{}
	}
	return &api.DesktopApps{Apps: apps, Searched: true, Total: total}
}

// resolveStart turns an application ID or a command into what to start.
func (d *state) resolveStart(app string, command []string) (name string, argv []string, dir string, err error) {
	if (app == "") == (len(command) == 0) {
		return "", nil, "", errors.New("exactly one of app and command is required")
	}
	if app == "" {
		return cleanText(baseName(command[0]), 64), command, "", nil
	}
	return ResolveApp(d.scan(true), app)
}

// ResolveApp finds an application of the menu by its ID and says what to
// start: its name, its argument vector and its working directory ("" for the
// home directory).
func ResolveApp(entries []*Entry, app string) (name string, argv []string, dir string, err error) {
	for _, e := range entries {
		if e.ID != app {
			continue
		}
		switch {
		case e.Hidden != "":
			return "", nil, "", fmt.Errorf("%s is not available: %s", e.Name, e.Hidden)
		case e.Terminal:
			return "", nil, "", fmt.Errorf("%s needs a terminal (Terminal=true) and cannot be started from here", e.Name)
		}
		argv, err := ExecArgs(e)
		if err != nil {
			return "", nil, "", fmt.Errorf("%s: %w", e.Name, err)
		}
		return e.Name, argv, e.WorkDir, nil
	}
	return "", nil, "", fmt.Errorf("no application %q", cleanText(app, 64))
}

func baseName(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 && i+1 < len(p) {
		return p[i+1:]
	}
	return p
}

// open starts an application and waits for the window that belongs to this
// start (see api.DesktopOpened).
func (d *state) open(r CtlRequest) CtlReply {
	o := r.Open
	if o == nil {
		return CtlReply{Error: "open: no request"}
	}
	if err := o.Validate(); err != nil {
		return CtlReply{Error: err.Error()}
	}
	wait := time.Duration(o.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultOpenWaitMS * time.Millisecond
	}
	name, argv, dir, err := d.resolveStart(o.App, o.Command)
	if err != nil {
		return CtlReply{Error: err.Error()}
	}
	entries := d.entries()
	base := d.comp.LastWindowID()
	before := map[uint32]uint64{}
	for _, wi := range d.comp.Windows() {
		before[wi.ID] = wi.LastUse
	}
	token := d.comp.NewActivationToken()
	prog, err := d.launcher.StartProgram(StartSpec{Name: name, App: o.App, Argv: argv, Dir: dir, Token: token}, 0)
	if err != nil {
		return CtlReply{Error: err.Error()}
	}
	pid := prog.PID()
	deadline := time.Now().Add(wait)
	var exitedAt, existingAt time.Time
	for {
		out := d.openState(o.App, token, pid, base, before, entries)
		ended := false
		select {
		case <-prog.Done():
			ended = true
			if exitedAt.IsZero() {
				exitedAt = time.Now()
			}
		default:
		}
		switch {
		case len(out.Windows) > 0:
			return d.openReply(out, prog, api.OpenWindow)
		case out.existing != nil:
			if existingAt.IsZero() {
				existingAt = time.Now()
			}
			// the new window of a program that was handed over to comes a moment after
			if time.Since(existingAt) >= openExisting || ended {
				return d.openReply(out, prog, api.OpenExisting)
			}
		}
		now := time.Now()
		if ended && now.Sub(exitedAt) >= openExitGrace {
			return d.openReply(out, prog, api.OpenExited)
		}
		if !now.Before(deadline) {
			if ended {
				return d.openReply(out, prog, api.OpenExited)
			}
			return d.openReply(out, prog, api.OpenNothing)
		}
		time.Sleep(openPoll)
	}
}

// openFound is what a start has found so far.
type openFound struct {
	Windows  []api.DesktopWindow // new windows of this start
	existing *api.DesktopWindow  // a window that was there before and was shown for this start
	via      string
}

// openState looks at the windows now: which are new and belong to this start,
// and which old one was shown for it.
func (d *state) openState(app, token string, pid int, base uint32, before map[uint32]uint64, entries []*Entry) openFound {
	infos := shown(d.comp.Windows())
	lk := d.linker(entries)
	toks := lk.tokens[token]
	var out openFound
	best := ""
	rank := func(v string) int {
		switch v {
		case api.ViaToken:
			return 0
		case api.ViaProcess:
			return 1
		}
		return 2
	}
	for _, wi := range infos {
		l := lk.Link(wi)
		via := ""
		switch {
		case slices.Contains(toks, wi.ID):
			via = api.ViaToken
		case l.Start != nil && l.Start.PID == pid:
			via = api.ViaProcess
		case app != "" && l.App == app:
			via = api.ViaApp
		}
		if wi.ID > base {
			if via == "" {
				continue
			}
			if len(out.Windows) < api.MaxOpenWindows {
				out.Windows = append(out.Windows, describeWindow(wi, l))
			}
			if best == "" || rank(via) < rank(best) {
				best = via
			}
			continue
		}
		// an old window: shown for this start if it passed the token, or, for a
		// program that does not, if it is of the application and was used since
		if out.existing == nil && (via == api.ViaToken || (via == api.ViaApp && wi.LastUse > before[wi.ID])) {
			w := describeWindow(wi, l)
			out.existing = &w
			out.via = via
		}
	}
	if best != "" {
		out.via = best
	}
	return out
}

func (d *state) openReply(f openFound, prog *program, outcome string) CtlReply {
	o := &api.DesktopOpened{Outcome: outcome, PID: prog.PID(), Via: f.via}
	select {
	case <-prog.Done():
		o.Exited = true
		code, sig := prog.Exit()
		o.ExitCode, o.Signal = code, sig
		o.Output = cleanText(prog.Output(), api.MaxOpenOutput)
	default:
		o.Running = true
	}
	switch outcome {
	case api.OpenWindow:
		o.Windows = f.Windows
		o.Window = &f.Windows[0]
		for i := range f.Windows {
			if f.Windows[i].ParentID == 0 {
				o.Window = &f.Windows[i]
				break
			}
		}
	case api.OpenExisting:
		o.Window = f.existing
	default:
		o.Via = ""
	}
	return CtlReply{OK: true, Opened: o}
}

// switchWindow raises a window and gives it the keyboard.
func (d *state) switchWindow(r CtlRequest) CtlReply {
	s := r.Switch
	if s == nil {
		return CtlReply{Error: "switch: no request"}
	}
	if err := s.Validate(); err != nil {
		return CtlReply{Error: err.Error()}
	}
	res, err := d.comp.Switch(s.ID)
	if rep, bad := windowError(err, s.ID); bad {
		return rep
	}
	lk := d.linker(d.entries())
	out := &api.DesktopSwitched{Raised: res.Raised, Popups: res.Popups}
	out.Window = describeWindow(res.Window, lk.Link(res.Window))
	out.Focus = out.Window
	if res.Focus.ID != res.Window.ID {
		out.Focus = describeWindow(res.Focus, lk.Link(res.Focus))
	}
	for _, c := range res.Children {
		if len(out.Children) < api.MaxSwitchChildren {
			out.Children = append(out.Children, describeWindow(c, lk.Link(c)))
		}
	}
	return CtlReply{OK: true, Switched: out}
}

// closeWindow asks a window to close and waits for what comes of it.
func (d *state) closeWindow(r CtlRequest) CtlReply {
	c := r.Close
	if c == nil {
		return CtlReply{Error: "close: no request"}
	}
	if err := c.Validate(); err != nil {
		return CtlReply{Error: err.Error()}
	}
	wait := time.Duration(c.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultCloseWaitMS * time.Millisecond
	}
	res, err := d.comp.Close(c.ID, wait)
	if rep, bad := windowError(err, c.ID); bad {
		return rep
	}
	lk := d.linker(d.entries())
	out := &api.DesktopClosed{Outcome: api.CloseClosed}
	if !res.Closed {
		w := describeWindow(res.Window, lk.Link(res.Window))
		out.Window = &w
		out.Outcome = api.CloseNothing
		for _, di := range res.Dialogs {
			if len(out.Dialogs) < api.MaxOpenWindows {
				out.Dialogs = append(out.Dialogs, describeWindow(di, lk.Link(di)))
			}
		}
		if len(out.Dialogs) > 0 {
			out.Outcome = api.CloseDialog
		}
	}
	return CtlReply{OK: true, Closed: out}
}

// windowError turns the compositor's errors about a window into replies.
func windowError(err error, id uint32) (CtlReply, bool) {
	switch {
	case err == nil:
		return CtlReply{}, false
	case errors.Is(err, compositor.ErrNoWindow):
		return CtlReply{Error: fmt.Sprintf("no window with id %d: it may have been closed", id), Code: api.CodeNoWindow}, true
	case errors.Is(err, compositor.ErrUserBusy):
		return CtlReply{Error: fmt.Sprintf("window %d: %s; try again when they are done", id, err), Code: api.CodeUserBusy}, true
	}
	return CtlReply{Error: err.Error()}, true
}
