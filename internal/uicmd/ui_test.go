package uicmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

const testLink = "http://127.0.0.1:8460/#login=AbC-_123token456"

var testExpiry = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

type uiRig struct {
	t        *testing.T
	dir      string // fake openers live here, and PATH is just this
	env      map[string]string
	terminal bool
	events   []string
	link     string
	linkErr  error
	stdout   bytes.Buffer
	stderr   bytes.Buffer
}

// abs finds a system tool before PATH is narrowed to the fake openers.
func abs(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("%s not available", name)
	}
	return p
}

func newRig(t *testing.T) *uiRig {
	t.Helper()
	r := &uiRig{t: t, dir: t.TempDir(), env: map[string]string{}, terminal: true, link: testLink}
	t.Setenv("PATH", r.dir)
	return r
}

// opener installs an executable that records its arguments, one per line, in
// <name>.argv, then runs body.
func (r *uiRig) opener(name, body string) {
	r.t.Helper()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + filepath.Join(r.dir, name+".argv") + "'\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(script), 0o755); err != nil {
		r.t.Fatal(err)
	}
}

// argv returns what the opener was called with, and whether it ran at all.
func (r *uiRig) argv(name string) ([]string, bool) {
	b, err := os.ReadFile(filepath.Join(r.dir, name+".argv"))
	if err != nil {
		return nil, false
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"), true
}

func (r *uiRig) run(args ...string) int {
	r.t.Helper()
	env := uiEnv{
		Getenv: func(k string) string { return r.env[k] },
		LookPath: func(f string) (string, error) {
			r.events = append(r.events, "lookpath "+f)
			return exec.LookPath(f)
		},
		IsTerminal: func(w io.Writer) bool { return r.terminal },
		CreateLink: func(context.Context, string, string) (api.LoginLink, error) {
			r.events = append(r.events, "createlink")
			return api.LoginLink{URL: r.link, ExpiresAt: testExpiry}, r.linkErr
		},
		Grace: 2 * time.Second,
	}
	return ui(context.Background(), args, &r.stdout, &r.stderr, env)
}

func (r *uiRig) expiryLine() string {
	return "This link works once and expires at " + testExpiry.Local().Format(time.TimeOnly) + ".\n"
}

func (r *uiRig) wantPrintOnly(code int) {
	r.t.Helper()
	if code != 0 || r.stdout.String() != r.link+"\n" || r.stderr.String() != r.expiryLine() {
		r.t.Fatalf("code %d\nstdout %q\nstderr %q", code, r.stdout.String(), r.stderr.String())
	}
}

func TestUIPrintsOnlyByDefault(t *testing.T) {
	r := newRig(t)
	r.opener("xdg-open", "")
	r.opener("fake", "")
	r.wantPrintOnly(r.run()) // no $BROWSER: print only, even on a terminal
	for _, n := range []string{"xdg-open", "fake"} {
		if _, ran := r.argv(n); ran {
			t.Fatalf("%s ran", n)
		}
	}
	if len(r.events) != 1 || r.events[0] != "createlink" {
		t.Fatalf("looked for openers needlessly: %v", r.events)
	}
}

func TestUIOutputUnchangedWhenNotATerminal(t *testing.T) {
	r := newRig(t)
	r.opener("fake", "")
	r.env["BROWSER"] = "fake"
	r.terminal = false
	r.wantPrintOnly(r.run())
	if _, ran := r.argv("fake"); ran {
		t.Fatal("opened although stdout is not a terminal")
	}
}

func TestUIOpensWithBrowserOnATerminal(t *testing.T) {
	r := newRig(t)
	r.opener("fake", "")
	r.env["BROWSER"] = "fake"
	if code := r.run(); code != 0 {
		t.Fatal(code)
	}
	got, ran := r.argv("fake")
	if !ran || len(got) != 1 || got[0] != testLink {
		t.Fatalf("argv %q", got) // the #fragment with the token must arrive intact
	}
	if r.stdout.String() != testLink+"\n" {
		t.Fatalf("stdout %q", r.stdout.String())
	}
	for _, want := range []string{"Opened with fake", "works once", "ui again"} {
		if !strings.Contains(r.stderr.String(), want) {
			t.Fatalf("stderr %q lacks %q", r.stderr.String(), want)
		}
	}
	if strings.Contains(r.stderr.String(), testLink) {
		t.Fatal("the link was echoed on stderr")
	}
}

func TestUIBrowserFormats(t *testing.T) {
	for _, tc := range []struct {
		browser string
		want    []string
	}{
		{"fake", []string{testLink}},
		{"fake --new-window", []string{"--new-window", testLink}},
		{"fake --new-window %s", []string{"--new-window", testLink}},
		{"fake --url=%s --private", []string{"--url=" + testLink, "--private"}},
		{"fake %s %s", []string{testLink, testLink}},
		{"  fake \t -a   b  ", []string{"-a", "b", testLink}},
		{"missing:fake", []string{testLink}},
		{":::fake:::", []string{testLink}},
		{`fake "two words"`, []string{`"two`, `words"`, testLink}}, // no quoting: whitespace only
		{"fake %%s", []string{"%" + testLink}},                     // only %s is special
	} {
		t.Run(tc.browser, func(t *testing.T) {
			r := newRig(t)
			r.opener("fake", "")
			r.env["BROWSER"] = tc.browser
			if code := r.run(); code != 0 {
				t.Fatal(code, r.stderr.String())
			}
			got, ran := r.argv("fake")
			if !ran || strings.Join(got, "\x00") != strings.Join(tc.want, "\x00") {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUIListIsTriedInOrder(t *testing.T) {
	r := newRig(t)
	r.opener("first", "echo nope >&2; exit 3")
	r.opener("second", "")
	r.opener("third", "")
	r.env["BROWSER"] = "nothere:first:second:third"
	if code := r.run(); code != 0 {
		t.Fatal(code)
	}
	if _, ran := r.argv("first"); !ran {
		t.Fatal("first not tried")
	}
	if _, ran := r.argv("second"); !ran {
		t.Fatal("second not tried after first failed")
	}
	if _, ran := r.argv("third"); ran {
		t.Fatal("tried more than needed")
	}
	if !strings.Contains(r.stderr.String(), "Opened with second") {
		t.Fatal(r.stderr.String())
	}
}

func TestUIFailingOpenerStillPrintsTheLinkAndSucceeds(t *testing.T) {
	r := newRig(t)
	r.opener("fake", "echo 'no display' >&2; exit 3")
	r.env["BROWSER"] = "fake"
	if code := r.run(); code != 0 {
		t.Fatal(code)
	}
	if r.stdout.String() != testLink+"\n" {
		t.Fatalf("stdout %q", r.stdout.String())
	}
	e := r.stderr.String()
	for _, want := range []string{"Could not open a browser", "fake: exited with status 3: no display", r.expiryLine()} {
		if !strings.Contains(e, want) {
			t.Fatalf("stderr %q lacks %q", e, want)
		}
	}
	if strings.Contains(e, "Opened with") {
		t.Fatal("claimed success")
	}
}

func TestUIMissingOpener(t *testing.T) {
	r := newRig(t)
	r.env["BROWSER"] = "no-such-browser"
	if code := r.run(); code != 0 {
		t.Fatal(code)
	}
	if r.stdout.String() != testLink+"\n" || !strings.Contains(r.stderr.String(), "no-such-browser: not found") || !strings.Contains(r.stderr.String(), r.expiryLine()) {
		t.Fatalf("%q %q", r.stdout.String(), r.stderr.String())
	}
}

func TestUISlowOpenerDoesNotHang(t *testing.T) {
	r := newRig(t)
	// A graphical browser started in the foreground: it stays for as long as
	// the user keeps it open.
	r.opener("fake", "echo $$ > '"+filepath.Join(r.dir, "pid")+"'\nexec "+abs(t, "sleep")+" 30")
	r.env["BROWSER"] = "fake"
	t.Cleanup(func() {
		if b, err := os.ReadFile(filepath.Join(r.dir, "pid")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	start := time.Now()
	env := uiEnv{
		Getenv:     func(k string) string { return r.env[k] },
		LookPath:   exec.LookPath,
		IsTerminal: func(io.Writer) bool { return true },
		CreateLink: func(context.Context, string, string) (api.LoginLink, error) {
			return api.LoginLink{URL: r.link, ExpiresAt: testExpiry}, nil
		},
		Grace: 150 * time.Millisecond,
	}
	if code := ui(context.Background(), nil, &r.stdout, &r.stderr, env); code != 0 {
		t.Fatal(code)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %v", d)
	}
	if !strings.Contains(r.stderr.String(), "Opened with fake") {
		t.Fatal(r.stderr.String())
	}
	if _, ran := r.argv("fake"); !ran {
		t.Fatal("never ran")
	}
}

func TestUITextBrowserGetsTheTerminalAndIsWaitedFor(t *testing.T) {
	r := newRig(t)
	r.opener("lynx", abs(t, "sleep")+" 0.4\n"+abs(t, "touch")+" '"+filepath.Join(r.dir, "finished")+"'\necho screen")
	r.env["BROWSER"] = "lynx %s"
	env := uiEnv{
		Getenv:     func(k string) string { return r.env[k] },
		LookPath:   exec.LookPath,
		IsTerminal: func(io.Writer) bool { return true },
		CreateLink: func(context.Context, string, string) (api.LoginLink, error) {
			return api.LoginLink{URL: r.link, ExpiresAt: testExpiry}, nil
		},
		Grace: 50 * time.Millisecond, // far shorter than lynx runs
	}
	if code := ui(context.Background(), nil, &r.stdout, &r.stderr, env); code != 0 {
		t.Fatal(code)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "finished")); err != nil {
		t.Fatal("returned while the text browser was still running")
	}
	// The link comes first, then the browser's screen, on stdout.
	if r.stdout.String() != testLink+"\nscreen\n" {
		t.Fatalf("stdout %q", r.stdout.String())
	}
}

func TestUIOpenFlag(t *testing.T) {
	t.Run("xdg-open without BROWSER and without a terminal", func(t *testing.T) {
		r := newRig(t)
		r.terminal = false
		r.opener("xdg-open", "")
		if code := r.run("--open"); code != 0 {
			t.Fatal(code)
		}
		if got, ran := r.argv("xdg-open"); !ran || len(got) != 1 || got[0] != testLink {
			t.Fatalf("%q %v", got, ran)
		}
		if r.stdout.String() != testLink+"\n" {
			t.Fatalf("stdout %q", r.stdout.String())
		}
	})
	t.Run("BROWSER wins over xdg-open", func(t *testing.T) {
		r := newRig(t)
		r.opener("xdg-open", "")
		r.opener("fake", "")
		r.env["BROWSER"] = "fake"
		r.terminal = false
		r.run("--open")
		if _, ran := r.argv("fake"); !ran {
			t.Fatal("BROWSER ignored")
		}
		if _, ran := r.argv("xdg-open"); ran {
			t.Fatal("xdg-open used although BROWSER is set")
		}
	})
	t.Run("no opener at all", func(t *testing.T) {
		r := newRig(t)
		if code := r.run("--open"); code != 0 {
			t.Fatal(code)
		}
		if !strings.Contains(r.stderr.String(), "xdg-open: not found") || r.stdout.String() != testLink+"\n" {
			t.Fatalf("%q %q", r.stdout.String(), r.stderr.String())
		}
	})
}

func TestUINoOpenAndFlagConflict(t *testing.T) {
	r := newRig(t)
	r.opener("fake", "")
	r.env["BROWSER"] = "fake"
	r.wantPrintOnly(r.run("--no-open"))
	if _, ran := r.argv("fake"); ran {
		t.Fatal("opened despite --no-open")
	}

	r = newRig(t)
	r.opener("fake", "")
	r.env["BROWSER"] = "fake"
	if code := r.run("--open", "--no-open"); code != 2 {
		t.Fatalf("code %d", code)
	}
	if !strings.Contains(r.stderr.String(), "can't be used together") || r.stdout.Len() != 0 {
		t.Fatalf("%q", r.stderr.String())
	}
	if len(r.events) != 0 {
		t.Fatalf("a link was requested for a usage error: %v", r.events)
	}
	if code := r.run("extra"); code != 2 {
		t.Fatalf("positional argument: %d", code)
	}
}

func TestUIAsksForTheLinkAsLateAsPossible(t *testing.T) {
	r := newRig(t)
	r.opener("fake", "")
	r.env["BROWSER"] = "nothere:fake"
	r.run()
	want := []string{"lookpath nothere", "lookpath fake", "createlink"}
	if strings.Join(r.events, ",") != strings.Join(want, ",") {
		t.Fatalf("%v", r.events)
	}
}

func TestUIDaemonErrors(t *testing.T) {
	r := newRig(t)
	r.opener("fake", "")
	r.env["BROWSER"] = "fake"
	r.linkErr = errors.New("boom")
	if code := r.run(); code != 1 || r.stdout.Len() != 0 || !strings.Contains(r.stderr.String(), "could not get a login link: boom") {
		t.Fatalf("%d %q", code, r.stderr.String())
	}
	if _, ran := r.argv("fake"); ran {
		t.Fatal("opened without a link")
	}
}

func TestUIHostileBrowserValues(t *testing.T) {
	for _, value := range []string{
		"touch MARKER; fake",
		"$(touch MARKER)",
		"`touch MARKER`",
		"fake && touch MARKER",
		"fake | touch MARKER",
		"fake > MARKER",
		"touch MARKER\nfake",
		"%s",
		"%s fake",
		"",
		"   ",
		":::",
		"-rf",
		"--help",
		"fake\x00x",
		"./relative-not-here",
		"/nonexistent/dir/opener %s",
		strings.Repeat("a", 5000),
	} {
		t.Run(strings.NewReplacer("\n", "_", "\x00", "0", "/", "_").Replace(value[:min(len(value), 30)]), func(t *testing.T) {
			r := newRig(t)
			marker := filepath.Join(t.TempDir(), "MARKER")
			value = strings.ReplaceAll(value, "MARKER", marker)
			r.env["BROWSER"] = value
			r.opener("touch", "") // a "touch" that is found must not be run by a shell either
			if code := r.run(); code != 0 {
				t.Fatalf("code %d, stderr %q", code, r.stderr.String())
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("a shell command was executed")
			}
			if r.stdout.String() != testLink+"\n" {
				t.Fatalf("stdout %q", r.stdout.String())
			}
		})
	}
}

func TestUIBrowserWordsAreNotRunThroughAShell(t *testing.T) {
	// "touch" is found here, so it runs, but only ever with the words we split.
	r := newRig(t)
	r.opener("fake", "")
	r.env["BROWSER"] = "fake ;touch $(id) `id` &&"
	r.run()
	got, _ := r.argv("fake")
	want := []string{";touch", "$(id)", "`id`", "&&", testLink}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("got %q", got)
	}
}

func TestUIRefusesToHandOverAnythingButHTTP(t *testing.T) {
	for _, bad := range []string{"--evil", "file:///etc/passwd", "javascript:alert(1)", "http://host/ with space", "http://h/\x1b[0m", "http://"} {
		t.Run(bad, func(t *testing.T) {
			r := newRig(t)
			r.opener("fake", "")
			r.env["BROWSER"] = "fake"
			r.link = bad
			if code := r.run(); code != 0 {
				t.Fatal(code)
			}
			if _, ran := r.argv("fake"); ran {
				t.Fatal("handed an unsafe link to a program")
			}
			if !strings.Contains(r.stderr.String(), "Could not open a browser") {
				t.Fatal(r.stderr.String())
			}
		})
	}
}

func TestUISudoAdvice(t *testing.T) {
	const advice = "don't need sudo"
	r := newRig(t)
	r.env["SUDO_USER"] = "ann"
	r.run()
	if !strings.Contains(r.stderr.String(), advice) || !strings.Contains(r.stderr.String(), "incus-admin") {
		t.Fatalf("%q", r.stderr.String())
	}
	if n := strings.Count(r.stderr.String(), "sudo"); n != 2 {
		t.Fatalf("expected one advice line, got %q", r.stderr.String())
	}

	for name, setup := range map[string]func(*uiRig) []string{
		"BROWSER survived": func(r *uiRig) []string { r.env["BROWSER"] = "nothere"; return nil },
		"not under sudo":   func(r *uiRig) []string { delete(r.env, "SUDO_USER"); return nil },
		"--no-open":        func(r *uiRig) []string { return []string{"--no-open"} },
	} {
		r := newRig(t)
		r.env["SUDO_USER"] = "ann"
		args := setup(r)
		r.run(args...)
		if strings.Contains(r.stderr.String(), advice) {
			t.Fatalf("%s: unwanted advice %q", name, r.stderr.String())
		}
	}
}

func TestUIHelp(t *testing.T) {
	r := newRig(t)
	if code := r.run("-h"); code != 0 {
		t.Fatal(code)
	}
	for _, want := range []string{"-open", "no-open", "--open", "/proc", "every local user", "$BROWSER", "%s", "xdg-open"} {
		if !strings.Contains(r.stderr.String(), want) {
			t.Fatalf("help lacks %q:\n%s", want, r.stderr.String())
		}
	}
	if len(r.events) != 0 {
		t.Fatal("-h contacted the daemon")
	}
}

func TestParseOpenersAndArgv(t *testing.T) {
	found := func(s string) (string, error) {
		if s == "gone" {
			return "", errors.New("x")
		}
		return "/bin/" + s, nil
	}
	cs := parseOpeners("a x:gone:%s:  :b %s y", found)
	if len(cs) != 4 {
		t.Fatalf("%+v", cs)
	}
	if cs[0].err != nil || cs[0].path != "/bin/a" {
		t.Fatalf("%+v", cs[0])
	}
	if cs[1].err == nil || cs[2].err == nil {
		t.Fatalf("%+v", cs)
	}
	if got := strings.Join(cs[3].argv("L"), " "); got != "y L" && got != "L y" {
		// %s is the first argument here
		t.Fatalf("%q", got)
	}
	if got := strings.Join(cs[0].argv("L"), " "); got != "x L" {
		t.Fatalf("%q", got)
	}
	if !parseOpeners("lynx", found)[0].text || !parseOpeners("/usr/bin/w3m %s", found)[0].text || parseOpeners("xdg-open", found)[0].text {
		t.Fatal("text browser detection")
	}
}

// /dev/null is a character device, but not a terminal: the old check took it
// for one and so opened a browser for output that nobody sees.
func TestIsTerminalIsNotJustACharacterDevice(t *testing.T) {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Skip(err)
	}
	defer null.Close()
	if isTerminal(null) {
		t.Fatal("/dev/null was taken for a terminal")
	}
	if isTerminal(&bytes.Buffer{}) {
		t.Fatal("a buffer was taken for a terminal")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if isTerminal(w) {
		t.Fatal("a pipe was taken for a terminal")
	}
}

func TestUIUsesTheProgramName(t *testing.T) {
	r := newRig(t)
	r.env["BROWSER"] = "fake"
	r.opener("fake", "")
	var out, errb bytes.Buffer
	env := uiEnv{Prog: "vagrant", Getenv: func(k string) string { return r.env[k] }, LookPath: exec.LookPath,
		IsTerminal: func(io.Writer) bool { return true }, Grace: 2 * time.Second,
		CreateLink: func(context.Context, string, string) (api.LoginLink, error) {
			return api.LoginLink{URL: testLink, ExpiresAt: testExpiry}, nil
		}}
	if code := Run(context.Background(), []string{"-h"}, &out, &errb, env); code != 0 || !strings.Contains(errb.String(), "Usage: vagrant ui") {
		t.Fatalf("%d %q", code, errb.String())
	}
	errb.Reset()
	if code := Run(context.Background(), nil, &out, &errb, env); code != 0 || !strings.Contains(errb.String(), "run vagrant ui again") {
		t.Fatalf("%d %q", code, errb.String())
	}
}
