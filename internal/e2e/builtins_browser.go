package e2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.starlark.net/starlark"
)

// The page_* builtins drive a real browser through the driver (browser.go,
// test/browser). A page is a browser context of its own, logged in by a real
// login link like a person's, and everything is found the way a person finds
// it: by role and accessible name. There is no way to run JavaScript.

type browserState struct {
	mu    sync.Mutex
	cl    *BrowserClient
	pages map[string]*pageRec
	// problems that no allowance named, in the order they came
	unexpected []BrowserProblem
}

type pageRec struct {
	id     string
	closed bool
	allow  []*pageAllowance
}

func (s *Session) browserState() *browserState {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.brw == nil {
		s.brw = &browserState{pages: map[string]*pageRec{}}
		s.cleanups = append(s.cleanups, cleanup{early: true, what: "the browser pages the scenario opened", do: func(ctx context.Context) error {
			s.browserClose()
			s.browserAdopt(ctx)
			return nil
		}})
	}
	return s.brw
}

// browser returns the connection to the driver, made on first use.
func (s *Session) browserConn(ctx context.Context) (*BrowserClient, error) {
	if s.cfg.Browser == nil {
		return nil, fmt.Errorf("no browser: %s", s.caps.Missing(CapBrowser))
	}
	st := s.browserState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.cl == nil {
		c, err := DialBrowser(ctx, *s.cfg.Browser)
		if err != nil {
			return nil, err
		}
		st.cl = c
	}
	return st.cl, nil
}

// browserClose ends the connection, which makes the driver close every browser
// context this scenario opened. It is how pages end however the scenario does.
func (s *Session) browserClose() {
	s.mu.Lock()
	st := s.brw
	s.mu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	cl := st.cl
	st.cl = nil
	for _, p := range st.pages {
		p.closed = true
	}
	st.mu.Unlock()
	if cl != nil {
		_ = cl.Close()
	}
}

// browserEvidence saves what helps to see why a scenario failed, for every
// page still open: a picture, the page as a screen reader reads it, the console
// and, where traces are allowed, Playwright's trace. Called before anything is
// cleaned up.
func (s *Session) browserEvidence(ctx context.Context) {
	s.mu.Lock()
	st := s.brw
	s.mu.Unlock()
	if st == nil || !s.failed {
		return
	}
	st.mu.Lock()
	cl := st.cl
	var ids []string
	for id, p := range st.pages {
		if !p.closed {
			ids = append(ids, id)
		}
	}
	st.mu.Unlock()
	if cl == nil {
		return
	}
	dir := s.outputFile(filepath.Join("evidence", s.sc.Name))
	for _, id := range ids {
		raw, _, err := cl.Call(ctx, "evidence", map[string]any{"page": id, "trace": s.cfg.Browser != nil && s.cfg.Browser.Trace}, 60*time.Second)
		if err != nil {
			s.logf("evidence of page %s: %v", id, err)
			continue
		}
		var ev struct {
			Path       string   `json:"path"`
			Console    []string `json:"console"`
			PNG        string   `json:"png"`
			PNGError   string   `json:"png_error"`
			Aria       string   `json:"aria"`
			AriaError  string   `json:"aria_error"`
			TraceSize  int64    `json:"trace_size"`
			TraceError string   `json:"trace_error"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil {
			continue
		}
		_ = os.MkdirAll(dir, 0o755)
		var saved []string
		write := func(name string, data []byte) {
			if len(data) == 0 {
				return
			}
			if os.WriteFile(filepath.Join(dir, name), data, 0o644) == nil {
				saved = append(saved, name)
			}
		}
		if b, err := base64.StdEncoding.DecodeString(ev.PNG); err == nil {
			write(id+"-screenshot.png", b)
		}
		write(id+"-page.txt", []byte(fmt.Sprintf("address: %s\n\n%s\n", ev.Path, ev.Aria)))
		write(id+"-console.txt", []byte(strings.Join(ev.Console, "\n")+"\n"))
		if ev.TraceSize > 0 {
			const max = 512 << 20
			if ev.TraceSize > max {
				ev.TraceError = fmt.Sprintf("the trace is %d MB, more than the %d MB that are kept", ev.TraceSize>>20, max>>20)
			} else if b, err := s.fetchTrace(ctx, cl, id, ev.TraceSize); err != nil {
				ev.TraceError = err.Error()
			} else {
				write(id+"-trace.zip", b)
			}
			_, _, _ = cl.Call(ctx, "evidence_trace", map[string]any{"page": id, "done": true}, 10*time.Second)
		}
		s.logf("evidence of page %s (at %s) saved in %s: %s", id, ev.Path, dir, strings.Join(saved, ", "))
		if ev.PNGError != "" || ev.AriaError != "" || ev.TraceError != "" {
			s.logf("  (not everything could be read: %s %s %s)", ev.PNGError, ev.AriaError, ev.TraceError)
		}
	}
}

// fetchTrace reads a trace the driver kept in a file, in pieces that fit in a reply.
func (s *Session) fetchTrace(ctx context.Context, cl *BrowserClient, id string, size int64) ([]byte, error) {
	var out []byte
	for int64(len(out)) < size {
		raw, _, err := cl.Call(ctx, "evidence_trace", map[string]any{"page": id, "offset": len(out), "length": 8 << 20}, 60*time.Second)
		if err != nil {
			return nil, err
		}
		var r struct {
			Data string `json:"data"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		b, err := base64.StdEncoding.DecodeString(r.Data)
		if err != nil || len(b) == 0 {
			return nil, fmt.Errorf("the trace ended after %d of %d bytes", len(out), size)
		}
		out = append(out, b...)
	}
	return out, nil
}

// browserCheck runs at the end of a scenario that did not fail by itself: what
// the pages did on their own and nobody expected fails it, and so does an
// expectation that never came true.
func (s *Session) browserCheck(ctx context.Context) error {
	s.mu.Lock()
	st := s.brw
	s.mu.Unlock()
	if st == nil {
		return nil
	}
	st.mu.Lock()
	cl := st.cl
	var ids []string
	for id, p := range st.pages {
		if !p.closed {
			ids = append(ids, id)
		}
	}
	st.mu.Unlock()
	if cl != nil && len(ids) > 0 {
		if _, probs, err := cl.Call(ctx, "drain", nil, 10*time.Second); err == nil {
			s.notePageProblems(probs)
		}
	}
	return s.pageTrouble("at the end of the scenario", true)
}

// pageTrouble reports the unexpected problems so far (and forgets them), and
// with unused set the allowances that never matched.
var hashInMessage = regexp.MustCompile(`'(?:sha(?:256|384|512)-[A-Za-z0-9+/=]+|nonce-[^']*)'`)

func (s *Session) pageTrouble(when string, unused bool) error {
	st := s.browserState()
	st.mu.Lock()
	defer st.mu.Unlock()
	// The same thing over and over (a CSP violation per element) is said once, with how often. The text is cut at the
	// first unique-looking part of a CSP message (the hash or nonce), so those count as one.
	var lines []string
	count := map[string]int{}
	for _, p := range st.unexpected {
		l := fmt.Sprintf("%s: %s", p.Page, p)
		key := hashInMessage.ReplaceAllString(l, "'sha256-...'")
		if count[key]++; count[key] == 1 {
			lines = append(lines, key)
		}
	}
	for i, l := range lines {
		if n := count[l]; n > 1 {
			lines[i] = fmt.Sprintf("%s (x%d)", l, n)
		}
	}
	if len(lines) > 12 {
		lines = append(lines[:12], fmt.Sprintf("... and %d more kinds", len(lines)-12))
	}
	st.unexpected = nil
	if unused {
		for _, p := range st.pages {
			for _, a := range p.allow {
				if a.never() {
					lines = append(lines, fmt.Sprintf("%s: expected %s, which never happened", p.id, a))
				}
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return fmt.Errorf("the page had trouble %s that the scenario did not expect (say what is expected with page_allow):\n  %s", when, strings.Join(lines, "\n  "))
}

// notePageProblems sorts what a page did on its own into the expected and the rest.
func (s *Session) notePageProblems(probs []BrowserProblem) {
	if len(probs) == 0 {
		return
	}
	st := s.browserState()
	st.mu.Lock()
	defer st.mu.Unlock()
next:
	for _, p := range probs {
		if rec := st.pages[p.Page]; rec != nil {
			for _, a := range rec.allow {
				if a.matches(p) {
					a.used++
					s.logf("  page %s: expected %s", p.Page, p)
					continue next
				}
			}
		}
		st.unexpected = append(st.unexpected, p)
	}
}

// pageCall sends a command about a page and sorts the answer: an error from
// the driver, or trouble the page got into by itself.
func (s *Session) pageCall(cmd string, pr *pageRec, args map[string]any, wait time.Duration) (json.RawMessage, error) {
	cl, err := s.browserConn(s.ctx)
	if err != nil {
		return nil, err
	}
	if args == nil {
		args = map[string]any{}
	}
	if pr != nil {
		args["page"] = pr.id
	}
	if wait > 0 {
		args["wait_ms"] = wait.Milliseconds()
	}
	raw, probs, err := cl.Call(s.ctx, cmd, args, wait+15*time.Second)
	s.notePageProblems(probs)
	if err != nil {
		if trouble := s.pageTrouble("before that", false); trouble != nil {
			return nil, fmt.Errorf("%w\n  and %v", err, trouble)
		}
		return nil, err
	}
	if trouble := s.pageTrouble("while "+cmd+" ran", false); trouble != nil {
		return nil, trouble
	}
	return raw, nil
}

func (s *Session) pageArg(v starlark.Value) (*pageRec, error) {
	d, ok := v.(*starlark.Dict)
	if !ok {
		return nil, fmt.Errorf("expected a page from browser_open, got %s", v.Type())
	}
	id := dictString(d, "id")
	st := s.browserState()
	st.mu.Lock()
	defer st.mu.Unlock()
	p := st.pages[id]
	if p == nil || p.closed {
		return nil, fmt.Errorf("the page %q is closed", id)
	}
	return p, nil
}

// elementArgs unpacks the arguments that say which element, the same for every
// builtin that acts on one.
type elementArgs struct {
	role, name string
	exact      bool
	within     *starlark.Dict
	timeout    number
}

func (e *elementArgs) args() (map[string]any, error) {
	m := map[string]any{"role": e.role, "name": e.name, "exact": e.exact}
	if e.within != nil {
		w, err := fromStarlark(e.within)
		if err != nil {
			return nil, fmt.Errorf("within: %v", err)
		}
		m["within"] = w
	}
	return m, nil
}

func (e *elementArgs) wait() time.Duration {
	if e.timeout <= 0 {
		return 10 * time.Second
	}
	return time.Duration(float64(e.timeout) * float64(time.Second))
}

var pageKinds = []string{"script", "csp", "console", "request", "http", "websocket", "crash"}

func browserBuiltins() []builtinDef {
	const el = "role (a button, link, tab, heading, textbox, dialog, ...) and name (its accessible name: the text a person reads, exactly; exact=False takes a part of it); within={\"role\": ..., \"name\": ...} looks inside another element. Zero matches wait up to `timeout` seconds; several matches are an error that lists them"
	return []builtinDef{
		{Name: "browser_open", Usage: `browser_open(login=True, locale="", size=None, path="/", timeout=60)`, Needs: CapBrowser, API: true,
			Doc: "Opens a new, separate browser session (its own storage, nothing shared with another) and returns the page: {id, path}. With login=True it is signed in by a real one-time login link, as a person's browser is, and the page waits for the web UI's first heading; the link is never written to a log or a report. locale is the browser's language (\"ja-JP\"), size [width, height] its window (default 1280x900), path the first page. A page that is still open when the scenario ends is closed, however it ends, and a failed scenario keeps a picture, the page's text and the console (and on podman Playwright's trace) in the report folder.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var login = true
				var locale, path = "", "/"
				var size starlark.Value = starlark.None
				var timeout number = 60
				if err := starlark.UnpackArgs("browser_open", args, kwargs, "login?", &login, "locale?", &locale, "size?", &size, "path?", &path, "timeout?", &timeout); err != nil {
					return nil, err
				}
				if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
					return nil, fmt.Errorf("path is a path on the web UI, such as /environments")
				}
				a := map[string]any{"login": login}
				if locale != "" {
					a["locale"] = locale
				}
				if size != starlark.None {
					sz, err := fromStarlark(size)
					l, ok := sz.([]any)
					if err != nil || !ok || len(l) != 2 {
						return nil, fmt.Errorf("size is [width, height]")
					}
					a["size"] = l
				}
				if s.cfg.Browser != nil && s.cfg.Browser.Trace {
					a["trace"] = true
				}
				ac, err := s.cl()
				if err != nil {
					return nil, err
				}
				s.noteBoxes(s.ctx) // a box that a person adds in the page is removed with the scenario
				link, err := ac.c.CreateLoginLink(s.ctx)
				if err != nil {
					return nil, fmt.Errorf("the daemon would not make a login link (is the web UI on?): %w", apiErr(err))
				}
				u, err := url.Parse(link.URL)
				if err != nil || u.Host == "" {
					return nil, errors.New("the login link the daemon made is not an address")
				}
				if login {
					u.Path = path
					a["url"] = u.String() // with the fragment that holds the token
				} else {
					a["url"] = u.Scheme + "://" + u.Host + path
				}
				raw, err := s.pageCall("open", nil, a, time.Duration(float64(timeout)*float64(time.Second)))
				if err != nil {
					return nil, err
				}
				var out struct {
					Page string `json:"page"`
					Path string `json:"path"`
				}
				if err := json.Unmarshal(raw, &out); err != nil {
					return nil, err
				}
				st := s.browserState()
				st.mu.Lock()
				st.pages[out.Page] = &pageRec{id: out.Page}
				st.mu.Unlock()
				return dictOf("id", out.Page, "path", out.Path), nil
			}},
		{Name: "page_goto", Usage: "page_goto(page, path)", Needs: CapBrowser,
			Doc: "Goes to a path on the web UI (\"/environments/shop/machines/web\") and returns the path it ends on. Only paths of the web UI: the browser has no other address.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var path string
				if err := starlark.UnpackArgs("page_goto", args, kwargs, "page", &pv, "path", &path); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				raw, err := s.pageCall("goto", p, map[string]any{"path": path}, 60*time.Second)
				if err != nil {
					return nil, err
				}
				return pathResult(raw)
			}},
		{Name: "page_reload", Usage: "page_reload(page)", Needs: CapBrowser,
			Doc: "Reloads the page, as the browser's reload button does (a screen session then ends with it, as a person's would), and returns the path.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				if err := starlark.UnpackArgs("page_reload", args, kwargs, "page", &pv); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				raw, err := s.pageCall("reload", p, nil, 60*time.Second)
				if err != nil {
					return nil, err
				}
				return pathResult(raw)
			}},
		{Name: "page_url", Usage: "page_url(page)", Needs: CapBrowser,
			Doc: "The path the page is at, without a query or a fragment (they can hold tokens).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				if err := starlark.UnpackArgs("page_url", args, kwargs, "page", &pv); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				raw, err := s.pageCall("url", p, nil, 10*time.Second)
				if err != nil {
					return nil, err
				}
				v, err := pathResult(raw)
				if err != nil {
					return nil, err
				}
				return v, nil
			}},
		{Name: "page_resize", Usage: "page_resize(page, width, height)", Needs: CapBrowser,
			Doc: "Changes the size of the browser window, as a person dragging its corner does.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var w, h int
				if err := starlark.UnpackArgs("page_resize", args, kwargs, "page", &pv, "width", &w, "height", &h); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				if w < 200 || h < 200 || w > 4000 || h > 4000 {
					return nil, fmt.Errorf("a window is from 200x200 to 4000x4000 pixels")
				}
				_, err = s.pageCall("resize", p, map[string]any{"width": w, "height": h}, 10*time.Second)
				return starlark.None, err
			}},
		{Name: "page_close", Usage: "page_close(page)", Needs: CapBrowser,
			Doc: "Closes the page's browser session. Trouble the page got into that the scenario did not expect fails here, and so does an expectation (page_allow) that never came true.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				if err := starlark.UnpackArgs("page_close", args, kwargs, "page", &pv); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				_, err = s.pageCall("close", p, nil, 30*time.Second)
				st := s.browserState()
				st.mu.Lock()
				p.closed = true
				st.mu.Unlock()
				if err != nil {
					return nil, err
				}
				st.mu.Lock()
				var unused []string
				for _, a := range p.allow {
					if a.never() {
						unused = append(unused, fmt.Sprintf("%s: expected %s, which never happened", p.id, a))
					}
				}
				st.mu.Unlock()
				if len(unused) > 0 {
					return nil, fmt.Errorf("page_close: %s", strings.Join(unused, "; "))
				}
				return starlark.None, nil
			}},

		elementBuiltin("page_click", `page_click(page, role, name="", exact=True, within=None, timeout=10)`, "Clicks an element, once it can be clicked (visible, enabled, still). "+el+".", "click", nil),
		elementBuiltin("page_fill", `page_fill(page, role, name="", text="", exact=True, within=None, timeout=10)`, "Replaces the text of a text box, as a person selecting all and typing does. "+el+".", "fill", func(s *Session, kw map[string]starlark.Value) (map[string]any, error) {
			t, _ := starlark.AsString(kw["text"])
			return map[string]any{"text": t}, nil
		}),
		elementBuiltin("page_select", `page_select(page, role, name="", option="", exact=True, within=None, timeout=10)`, "Chooses an option of a list (role \"combobox\" for a select) by the text a person reads. "+el+".", "select", func(s *Session, kw map[string]starlark.Value) (map[string]any, error) {
			t, _ := starlark.AsString(kw["option"])
			return map[string]any{"option": t}, nil
		}),
		elementBuiltin("page_check", `page_check(page, role, name="", checked=True, exact=True, within=None, timeout=10)`, "Ticks or unticks a checkbox (or radio). "+el+".", "check", func(s *Session, kw map[string]starlark.Value) (map[string]any, error) {
			b := true
			if v, ok := kw["checked"]; ok {
				if bv, ok := v.(starlark.Bool); ok {
					b = bool(bv)
				}
			}
			return map[string]any{"checked": b}, nil
		}),
		{Name: "page_press", Usage: `page_press(page, key, role="", name="", exact=True, within=None, timeout=10)`, Needs: CapBrowser,
			Doc: "Presses a key or a chord (\"Enter\", \"Escape\", \"Control+a\") on an element, or on whatever has the focus when role is empty.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var key string
				var e elementArgs
				e.exact = true
				var within starlark.Value = starlark.None
				if err := starlark.UnpackArgs("page_press", args, kwargs, "page", &pv, "key", &key, "role?", &e.role, "name?", &e.name, "exact?", &e.exact, "within?", &within, "timeout?", &e.timeout); err != nil {
					return nil, err
				}
				if err := e.setWithin(within); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				m, err := e.args()
				if err != nil {
					return nil, err
				}
				m["key"] = key
				_, err = s.pageCall("press", p, m, e.wait())
				return starlark.None, err
			}},
		{Name: "page_key_down", Usage: "page_key_down(page, key)", Needs: CapBrowser,
			Doc: "Holds a key down (\"Shift\", \"Control\", \"Alt\", \"a\") on whatever has the focus, until page_key_up lets it go: for what happens while a modifier is held, such as clicking a tab with Shift down. A key still held when the page closes is released with it.",
			Fn:  keyUpDown("page_key_down", "key_down")},
		{Name: "page_key_up", Usage: "page_key_up(page, key)", Needs: CapBrowser,
			Doc: "Lets a key that page_key_down holds go.",
			Fn:  keyUpDown("page_key_up", "key_up")},
		{Name: "page_sockets", Usage: "page_sockets(page)", Needs: CapBrowser,
			Doc: "The WebSockets the page has opened since it loaded, oldest first: {path, open, session}, where `path` has no query (a ticket is in it), `open` is whether it is still open, and `session` is the screen session in /screens/<id>/channel (or empty). A page that kept its screen across a change of tab has the same session before and after, and no new socket.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				if err := starlark.UnpackArgs("page_sockets", args, kwargs, "page", &pv); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				raw, err := s.pageCall("sockets", p, nil, 10*time.Second)
				if err != nil {
					return nil, err
				}
				var out struct {
					Sockets json.RawMessage `json:"sockets"`
				}
				if err := json.Unmarshal(raw, &out); err != nil {
					return nil, err
				}
				return jsonToStarlark(out.Sockets)
			}},
		{Name: "page_expect", Usage: `page_expect(page, role="", name="", text="", state="visible", count=-1, exact=True, within=None, timeout=10)`, Needs: CapBrowser,
			Doc: "Waits until something is true, or fails with what it saw. With a role: an element found by " + el + "; state is visible (the default), hidden, gone (not in the page at all), present, enabled, disabled, checked, unchecked, editable or focused; text must be part of its text (when several elements have that role and name, the ones with that text are the ones meant: \"the alert that says ...\"); count says how many elements must match (and then they are not required to be one). Without a role: the page's text must contain `text` (state=\"gone\" waits until it does not). Returns {matches}.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var e elementArgs
				e.exact = true
				var within starlark.Value = starlark.None
				var text, state = "", "visible"
				count := -1
				if err := starlark.UnpackArgs("page_expect", args, kwargs, "page", &pv, "role?", &e.role, "name?", &e.name, "text?", &text, "state?", &state, "count?", &count, "exact?", &e.exact, "within?", &within, "timeout?", &e.timeout); err != nil {
					return nil, err
				}
				if err := e.setWithin(within); err != nil {
					return nil, err
				}
				if e.role == "" && text == "" {
					return nil, errors.New("page_expect needs a role (and a name), or text")
				}
				if e.role == "" && e.name != "" {
					return nil, errors.New("a name needs a role: page_expect(p, role = \"button\", name = ...)")
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				m, err := e.args()
				if err != nil {
					return nil, err
				}
				m["text"], m["state"], m["count"] = text, state, count
				raw, err := s.pageCall("expect", p, m, e.wait())
				if err != nil {
					return nil, err
				}
				v, err := jsonToStarlark(raw)
				return v, err
			}},
		{Name: "page_text", Usage: `page_text(page, role="", name="", exact=True, within=None, timeout=10)`, Needs: CapBrowser,
			Doc: "Reads the text of an element now (of the whole page without a role). An element that is not there is waited for up to `timeout` seconds; what is read is read once, so use page_expect to wait for a text. " + el + ".",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var e elementArgs
				e.exact = true
				var within starlark.Value = starlark.None
				if err := starlark.UnpackArgs("page_text", args, kwargs, "page", &pv, "role?", &e.role, "name?", &e.name, "exact?", &e.exact, "within?", &within, "timeout?", &e.timeout); err != nil {
					return nil, err
				}
				if err := e.setWithin(within); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				m, err := e.args()
				if err != nil {
					return nil, err
				}
				raw, err := s.pageCall("text", p, m, e.wait())
				if err != nil {
					return nil, err
				}
				var out struct{ Text string }
				if err := json.Unmarshal(raw, &out); err != nil {
					return nil, err
				}
				return starlark.String(out.Text), nil
			}},
		{Name: "page_count", Usage: `page_count(page, role, name="", exact=True, within=None)`, Needs: CapBrowser,
			Doc: "How many elements match now, hidden ones included. It does not wait.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var e elementArgs
				e.exact = true
				var within starlark.Value = starlark.None
				if err := starlark.UnpackArgs("page_count", args, kwargs, "page", &pv, "role", &e.role, "name?", &e.name, "exact?", &e.exact, "within?", &within); err != nil {
					return nil, err
				}
				if err := e.setWithin(within); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				m, err := e.args()
				if err != nil {
					return nil, err
				}
				raw, err := s.pageCall("count", p, m, 10*time.Second)
				if err != nil {
					return nil, err
				}
				var out struct{ Count int }
				if err := json.Unmarshal(raw, &out); err != nil {
					return nil, err
				}
				return starlark.MakeInt(out.Count), nil
			}},
		{Name: "page_type", Usage: "page_type(page, text, delay_ms=5)", Needs: CapBrowser,
			Doc: "Presses the keys of a US keyboard that type `text` into whatever has the focus, holding Shift where a person would: a capital or a symbol such as $ goes as Shift and the physical key, which is what a guest's keyboard sees. A character that has no key there (Japanese, accents) is refused by name: it goes through page_compose.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var text string
				delay := 5
				if err := starlark.UnpackArgs("page_type", args, kwargs, "page", &pv, "text", &text, "delay_ms?", &delay); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				if len(text) > 20000 {
					return nil, errors.New("page_type takes at most 20000 characters")
				}
				wait := 15*time.Second + time.Duration(len(text)*(delay+30))*time.Millisecond
				_, err = s.pageCall("type", p, map[string]any{"text": text, "delay_ms": delay}, wait)
				return starlark.None, err
			}},
		{Name: "page_compose", Usage: `page_compose(page, steps, commit="", timeout=30)`, Needs: CapBrowser,
			Doc: "Text from an input method, the way a person typing Japanese makes it: each of `steps` is the composition so far (\"に\", \"にほん\"), shown underlined while it is being made, and `commit` is what is finally chosen (\"日本語\"). It goes to the element that has the focus through the browser's own input-method events, not as key presses. Without commit the composition is cancelled. It waits up to `timeout` seconds for something that takes text to have the focus: a guest's text field gets the viewer's input method only while the guest has a text cursor and the viewer has the keyboard.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var steps *starlark.List
				var commit string
				var timeout number = 30
				if err := starlark.UnpackArgs("page_compose", args, kwargs, "page", &pv, "steps", &steps, "commit?", &commit, "timeout?", &timeout); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				var st []string
				for i := 0; i < steps.Len(); i++ {
					t, ok := starlark.AsString(steps.Index(i))
					if !ok {
						return nil, errors.New("steps are strings")
					}
					st = append(st, t)
				}
				_, err = s.pageCall("compose", p, map[string]any{"steps": st, "commit": commit}, time.Duration(float64(timeout)*float64(time.Second)))
				return starlark.None, err
			}},
		{Name: "page_commit_burst", Usage: `page_commit_burst(page, texts, timeout=30)`, Needs: CapBrowser,
			Doc: "Commits several texts of an input method one right after the other, with no pause between them (a fast typist or a conversion that commits a phrase in pieces). Like page_compose it waits up to `timeout` seconds for something that takes text to have the focus. What reaches the program is the texts in order, all of them: a check that texts committed within milliseconds are not lost.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var texts *starlark.List
				var timeout number = 30
				if err := starlark.UnpackArgs("page_commit_burst", args, kwargs, "page", &pv, "texts", &texts, "timeout?", &timeout); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				var list []string
				for i := 0; i < texts.Len(); i++ {
					t, ok := starlark.AsString(texts.Index(i))
					if !ok {
						return nil, errors.New("texts are strings")
					}
					list = append(list, t)
				}
				if len(list) == 0 {
					return nil, errors.New("texts is empty")
				}
				_, err = s.pageCall("compose", p, map[string]any{"burst": list}, time.Duration(float64(timeout)*float64(time.Second)))
				return starlark.None, err
			}},
		{Name: "page_clipboard", Usage: "page_clipboard(page)", Needs: CapBrowser,
			Doc: "Reads the browser's clipboard (the page may, as the browser was given permission).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				if err := starlark.UnpackArgs("page_clipboard", args, kwargs, "page", &pv); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				raw, err := s.pageCall("clipboard_get", p, nil, 10*time.Second)
				if err != nil {
					return nil, err
				}
				var out struct{ Text string }
				_ = json.Unmarshal(raw, &out)
				return starlark.String(out.Text), nil
			}},
		{Name: "page_clipboard_set", Usage: "page_clipboard_set(page, text)", Needs: CapBrowser,
			Doc: "Puts text on the browser's clipboard, as another program's copy would.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var text string
				if err := starlark.UnpackArgs("page_clipboard_set", args, kwargs, "page", &pv, "text", &text); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				_, err = s.pageCall("clipboard_set", p, map[string]any{"text": text}, 10*time.Second)
				return starlark.None, err
			}},
		{Name: "page_picture", Usage: "page_picture(page, name)", Needs: CapBrowser,
			Doc: "Saves a picture of the page with the report (evidence/<scenario>/<name>.png) and returns its path. For a person reading the report; scenarios check what a picture must contain, never against a saved one.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				var name string
				if err := starlark.UnpackArgs("page_picture", args, kwargs, "page", &pv, "name", &name); err != nil {
					return nil, err
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				if !regexp.MustCompile(`^[A-Za-z0-9._-]{1,60}$`).MatchString(name) {
					return nil, errors.New("the name of a picture is letters, digits, . _ and -")
				}
				raw, err := s.pageCall("picture", p, nil, 20*time.Second)
				if err != nil {
					return nil, err
				}
				var out struct{ PNG string }
				if err := json.Unmarshal(raw, &out); err != nil {
					return nil, err
				}
				b, err := base64.StdEncoding.DecodeString(out.PNG)
				if err != nil {
					return nil, err
				}
				dir := s.outputFile(filepath.Join("evidence", s.sc.Name))
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return nil, err
				}
				f := filepath.Join(dir, name+".png")
				if err := os.WriteFile(f, b, 0o644); err != nil {
					return nil, err
				}
				return starlark.String(f), nil
			}},
		{Name: "page_allow", Usage: `page_allow(page, kind, status=0, method="", path="", text="", why="", required=True)`, Needs: CapBrowser,
			Doc: "Says that the page is going to do something that would fail the scenario, and what: without this, a script error (kind \"script\"), a blocked resource (\"csp\"), an error message in the console (\"console\"), a request that failed (\"request\"), an HTTP response of 400 or more (\"http\", with status, method and a part of the path), a WebSocket error (\"websocket\") or a crash of the page fail the scenario by themselves. `text` is a regular expression for the message. What was expected must happen: an expectation that never comes true fails the scenario too, unless it says required=False (the thing is allowed, not required: it depends on timing the scenario cannot decide), which needs `why` to say why. `why` is for the reader of the scenario.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var pv starlark.Value
				a := &pageAllowance{}
				var text string
				required := true
				if err := starlark.UnpackArgs("page_allow", args, kwargs, "page", &pv, "kind", &a.Kind, "status?", &a.Status, "method?", &a.Method, "path?", &a.Path, "text?", &text, "why?", &a.Why, "required?", &required); err != nil {
					return nil, err
				}
				a.Optional = !required
				if a.Optional && a.Why == "" {
					return nil, errors.New("required=False needs why: say why this may or may not happen")
				}
				if !contains(pageKinds, a.Kind) {
					return nil, fmt.Errorf("kind is one of %s", strings.Join(pageKinds, ", "))
				}
				if text != "" {
					re, err := regexp.Compile(text)
					if err != nil {
						return nil, fmt.Errorf("text: %v", err)
					}
					a.Text = re
				}
				if a.Status == 0 && a.Method == "" && a.Path == "" && text == "" && a.Kind != "crash" {
					return nil, errors.New("name what is expected: a status, a method, a path or a text")
				}
				p, err := s.pageArg(pv)
				if err != nil {
					return nil, err
				}
				st := s.browserState()
				st.mu.Lock()
				p.allow = append(p.allow, a)
				st.mu.Unlock()
				return starlark.None, nil
			}},
	}
}

// keyUpDown is page_key_down and page_key_up.
func keyUpDown(name, cmd string) builtinFn {
	return func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var pv starlark.Value
		var key string
		if err := starlark.UnpackArgs(name, args, kwargs, "page", &pv, "key", &key); err != nil {
			return nil, err
		}
		p, err := s.pageArg(pv)
		if err != nil {
			return nil, err
		}
		_, err = s.pageCall(cmd, p, map[string]any{"key": key}, 10*time.Second)
		return starlark.None, err
	}
}

func pathResult(raw json.RawMessage) (starlark.Value, error) {
	var out struct{ Path string }
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return starlark.String(out.Path), nil
}

func (e *elementArgs) setWithin(v starlark.Value) error {
	if v == starlark.None || v == nil {
		return nil
	}
	d, ok := v.(*starlark.Dict)
	if !ok {
		return errors.New("within is {\"role\": ..., \"name\": ...}")
	}
	e.within = d
	return nil
}

// elementBuiltin defines page_click and its kind: the page, an element, and
// what the action adds.
func elementBuiltin(name, usage, doc, cmd string, extra func(s *Session, kw map[string]starlark.Value) (map[string]any, error)) builtinDef {
	return builtinDef{Name: name, Usage: usage, Needs: CapBrowser, Doc: doc,
		Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
			var pv starlark.Value
			var e elementArgs
			e.exact = true
			var within starlark.Value = starlark.None
			kw := map[string]starlark.Value{}
			var text, option starlark.Value = starlark.String(""), starlark.String("")
			var checked starlark.Value = starlark.True
			pairs := []any{"page", &pv, "role", &e.role, "name?", &e.name}
			switch cmd {
			case "fill":
				pairs = append(pairs, "text?", &text)
			case "select":
				pairs = append(pairs, "option?", &option)
			case "check":
				pairs = append(pairs, "checked?", &checked)
			}
			pairs = append(pairs, "exact?", &e.exact, "within?", &within, "timeout?", &e.timeout)
			if err := starlark.UnpackArgs(name, args, kwargs, pairs...); err != nil {
				return nil, err
			}
			kw["text"], kw["option"], kw["checked"] = text, option, checked
			if err := e.setWithin(within); err != nil {
				return nil, err
			}
			p, err := s.pageArg(pv)
			if err != nil {
				return nil, err
			}
			m, err := e.args()
			if err != nil {
				return nil, err
			}
			if extra != nil {
				x, err := extra(s, kw)
				if err != nil {
					return nil, err
				}
				for k, v := range x {
					m[k] = v
				}
			}
			_, err = s.pageCall(cmd, p, m, e.wait())
			return starlark.None, err
		}}
}

// browserAdopt makes what a person does in the web UI the scenario's to clean up:
// the environments and boxes that appeared during the scenario (launched from a
// box page, say) are removed with it, as if it had made them.
func (s *Session) browserAdopt(ctx context.Context) {
	ac, err := s.cl()
	if err != nil {
		return
	}
	before := map[string]bool{}
	for _, n := range s.world.Environments {
		before[n] = true
	}
	envs, err := ac.c.ListEnvironments(ctx)
	if err != nil {
		return
	}
	s.mu.Lock()
	known := map[string]bool{}
	for _, e := range s.envs {
		known[e.name] = true
	}
	s.mu.Unlock()
	for _, e := range envs {
		if !before[string(e.Name)] && !known[string(e.Name)] {
			s.logf("the web UI made the environment %s: it is removed with the scenario", string(e.Name))
			s.trackEnv(string(e.Name), ac.name)
		}
	}
}
