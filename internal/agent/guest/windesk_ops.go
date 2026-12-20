package guest

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// appID is the opaque ID of a start menu entry: it carries no path, so that a
// caller can never name a file with it; the helper looks it up in the entries
// it lists itself. It has no slash (DesktopLaunch refuses one).
func appID(rel string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(rel)))
	return "lnk." + hex.EncodeToString(sum[:12])
}

// listApps gives the applications with their windows.
func (m *deskModel) listApps(q api.DesktopAppsQuery) (*api.DesktopApps, error) {
	apps, err := m.sys.Apps()
	if err != nil {
		return nil, err
	}
	s, serr := m.look()
	byApp := map[string][]uint32{}
	var unlisted []api.DesktopApp
	if serr == nil {
		seen := map[string]bool{}
		for _, id := range s.order {
			w := s.byID(id)
			if w == nil || w.ParentID != 0 {
				continue
			}
			if w.App != "" {
				byApp[w.App] = append(byApp[w.App], id)
			} else if w.Process != "" && !seen[w.Process] {
				seen[w.Process] = true
				unlisted = append(unlisted, api.DesktopApp{Name: w.Process, Process: w.Process, Unlisted: true, Running: true})
			}
		}
		for i := range unlisted {
			for _, id := range s.order {
				if w := s.byID(id); w != nil && w.ParentID == 0 && w.App == "" && w.Process == unlisted[i].Process {
					unlisted[i].Windows = append(unlisted[i].Windows, id)
				}
			}
		}
	} else if !isCoded(serr, api.CodeSecureDesktop) {
		return nil, serr
	}
	var out []api.DesktopApp
	for _, a := range apps {
		d := api.DesktopApp{ID: a.ID, Name: cut(a.Name, 128), Comment: cut(a.Comment, 256)}
		if ws := byApp[a.ID]; len(ws) > 0 {
			d.Running, d.Windows = true, ws
		}
		out = append(out, d)
	}
	out = append(out, unlisted...)
	return searchApps(out, q), nil
}

func isCoded(err error, code string) bool {
	var c errCoded
	return errors.As(err, &c) && c.code == code
}

func foldWord(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		return unicode.ToLower(r)
	}, s)
}

// searchApps does what DesktopAppsQuery says: every word of the query must be
// in the ID, the name or the comment; a name that starts with the query comes
// first, then other names, then the rest; running applications before the
// others.
func searchApps(apps []api.DesktopApp, q api.DesktopAppsQuery) *api.DesktopApps {
	words := strings.Fields(foldWord(q.Query))
	type hit struct {
		app  api.DesktopApp
		rank int
	}
	var hits []hit
	for _, a := range apps {
		if q.Running && !a.Running {
			continue
		}
		name := foldWord(a.Name)
		hay := name + " " + foldWord(a.Comment) + " " + strings.ToLower(a.ID)
		ok := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		rank := 2
		switch {
		case len(words) > 0 && strings.HasPrefix(name, strings.Join(words, " ")):
			rank = 0
		case len(words) > 0 && strings.Contains(name, words[0]):
			rank = 1
		}
		if a.Running {
			rank -= 10
		}
		hits = append(hits, hit{a, rank})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].rank != hits[j].rank {
			return hits[i].rank < hits[j].rank
		}
		return strings.ToLower(hits[i].app.Name) < strings.ToLower(hits[j].app.Name)
	})
	limit := q.Limit
	if limit == 0 {
		limit = api.DefaultAppsLimit
	}
	res := &api.DesktopApps{Searched: true, Total: len(hits), Apps: []api.DesktopApp{}}
	for i, h := range hits {
		if i >= limit {
			break
		}
		res.Apps = append(res.Apps, h.app)
	}
	return res
}

// pollEvery is how often open and close look at the desktop.
var pollEvery = 100 * time.Millisecond

// open starts an application or a command and waits for the window that
// belongs to this start.
func (m *deskModel) open(req api.DesktopOpen) (*api.DesktopOpened, error) {
	before, err := m.look()
	if err != nil {
		return nil, err
	}
	known := map[uint64]bool{}
	for _, id := range before.order {
		known[before.hwnd[id]] = true
	}
	fgBefore := m.sys.Foreground()

	var proc startedProc
	var target string
	if req.App != "" {
		apps, err := m.sys.Apps()
		if err != nil {
			return nil, err
		}
		var found *appEntry
		for i := range apps {
			if apps[i].ID == req.App {
				found = &apps[i]
			}
		}
		if found == nil {
			return nil, badf("app: no application with this id")
		}
		target = strings.ToLower(found.Target)
		proc, err = m.sys.StartApp(*found)
		if err != nil {
			return nil, err
		}
	} else {
		proc, err = m.sys.StartCommand(req.Command)
		if err != nil {
			return nil, badf("command: %v", err)
		}
	}
	wait := time.Duration(req.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultOpenWaitMS * time.Millisecond
	}
	deadline := time.Now().Add(wait)
	res := &api.DesktopOpened{PID: proc.PID()}
	var exitedAt time.Time
	for {
		s, err := m.look()
		if err != nil {
			return nil, err
		}
		tree := m.sys.Tree(uint32(proc.PID()))
		var mine []api.DesktopWindow
		via := ""
		for _, id := range s.order {
			w := s.raw[id]
			if known[w.HWND] {
				continue
			}
			switch {
			case tree[w.PID]:
				via = firstNonEmpty(via, api.ViaProcess)
			case target != "" && strings.ToLower(w.Exe) == target:
				via = firstNonEmpty(via, api.ViaApp)
			default:
				continue
			}
			mine = append(mine, *s.byID(id))
		}
		if len(mine) > 0 {
			res.Outcome, res.Via = api.OpenWindow, via
			res.Windows = mine[:min(len(mine), api.MaxOpenWindows)]
			for i := range res.Windows {
				if res.Windows[i].ParentID == 0 {
					w := res.Windows[i]
					res.Window = &w
					break
				}
			}
			if res.Window == nil {
				w := res.Windows[0]
				res.Window = &w
			}
			done, _ := proc.Done()
			res.Running = !done
			return res, nil
		}
		done, code := proc.Done()
		if done && exitedAt.IsZero() {
			exitedAt = time.Now()
			res.Exited, res.ExitCode = true, code
		}
		// A program that handed over to a running instance ends at once and
		// shows nothing new: a window of its application that came to the
		// front is that window.
		if fg := m.sys.Foreground(); fg != 0 && fg != fgBefore && target != "" {
			for _, id := range s.order {
				if w := s.raw[id]; w.HWND == fg && strings.ToLower(w.Exe) == target {
					res.Outcome, res.Via, res.Running = api.OpenExisting, api.ViaApp, !done
					ww := *s.byID(id)
					res.Window, res.Windows = &ww, []api.DesktopWindow{ww}
					return res, nil
				}
			}
		}
		// An ended program is still waited for a little.
		if !time.Now().Before(deadline) || (!exitedAt.IsZero() && time.Since(exitedAt) > 2*time.Second) {
			res.Running = !done
			if done {
				res.Outcome = api.OpenExited
				res.Output = cut(sanitizeOut(proc.Output()), api.MaxOpenOutput)
			} else {
				res.Outcome = api.OpenNothing
			}
			return res, nil
		}
		time.Sleep(pollEvery)
	}
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// closeWindow asks a window to close, as its close button does.
func (m *deskModel) closeWindow(req api.WindowClose) (*api.DesktopClosed, error) {
	s, err := m.look()
	if err != nil {
		return nil, err
	}
	h, ok := s.hwnd[req.ID]
	if !ok {
		return nil, errNoWindow
	}
	pid := s.raw[req.ID].PID
	known := map[uint64]bool{}
	for _, id := range s.order {
		known[s.hwnd[id]] = true
	}
	if err := m.sys.CloseWindow(h); err != nil {
		return nil, err
	}
	wait := time.Duration(req.WaitMS) * time.Millisecond
	if wait == 0 {
		wait = api.DefaultCloseWaitMS * time.Millisecond
	}
	deadline := time.Now().Add(wait)
	for {
		time.Sleep(pollEvery)
		now, err := m.look()
		if err != nil {
			return nil, err
		}
		var dialogs []api.DesktopWindow
		for _, id := range now.order {
			if w := now.raw[id]; !known[w.HWND] && w.PID == pid {
				dialogs = append(dialogs, *now.byID(id))
			}
		}
		if _, still := now.hwnd[req.ID]; !still {
			return &api.DesktopClosed{Outcome: api.CloseClosed}, nil
		}
		if len(dialogs) > 0 {
			w := *now.byID(req.ID)
			return &api.DesktopClosed{Outcome: api.CloseDialog, Window: &w, Dialogs: dialogs[:min(len(dialogs), api.MaxOpenWindows)]}, nil
		}
		if !time.Now().Before(deadline) {
			w := *now.byID(req.ID)
			return &api.DesktopClosed{Outcome: api.CloseNothing, Window: &w}, nil
		}
	}
}
