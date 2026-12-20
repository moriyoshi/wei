package host

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

func lifecycleLines(t *testing.T, lines ...string) *lifecycleConn {
	t.Helper()
	a, b := net.Pipe()
	go func() {
		for _, l := range lines {
			if _, err := b.Write([]byte(l + "\n")); err != nil {
				return
			}
		}
		b.Close()
	}()
	return &lifecycleConn{st: a, br: bufio.NewReader(a), c: &Client{}}
}

func TestValidLifecycleReportChecksWhatTheGuestSays(t *testing.T) {
	out, err := ValidLifecycleReport(api.LifecycleReport{State: "ready", Detail: "fine\x1b[31m\nreally"})
	if err != nil || out.State != "ready" || strings.ContainsRune(out.Detail, 0x1b) || strings.Contains(out.Detail, "\n") {
		t.Fatalf("%+v %v", out, err)
	}
	if out, _ := ValidLifecycleReport(api.LifecycleReport{State: "starting", Detail: strings.Repeat("x", 5000)}); len(out.Detail) > 300 {
		t.Errorf("a detail of %d bytes got through", len(out.Detail))
	}
	for _, st := range []string{"", "unknown", "READY", "ready\n", "failed; rm -rf /"} {
		if _, err := ValidLifecycleReport(api.LifecycleReport{State: st}); err == nil {
			t.Errorf("%q was taken as a state", st)
		}
	}
}

func TestTheLifecycleStreamReadsStatesAndRefusesWhatIsNotOne(t *testing.T) {
	w := lifecycleLines(t, `{"state":{"state":"starting","detail":"d"}}`, `{"state":{"state":"ready"}}`, `{"out":"not a state"}`)
	if r, err := w.Next(); err != nil || r.State != "starting" || r.Detail != "d" {
		t.Fatalf("%+v %v", r, err)
	}
	if r, err := w.Next(); err != nil || r.State != "ready" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := w.Next(); err == nil || !strings.Contains(err.Error(), "not a state") {
		t.Fatalf("%v", err)
	}
	w = lifecycleLines(t, `{"state":{"state":"bogus"}}`)
	if _, err := w.Next(); err == nil {
		t.Fatal("a bogus state was taken")
	}
	w = lifecycleLines(t, `{"unsupported":"too many lifecycle streams"}`)
	if _, err := w.Next(); !errors.Is(err, ErrLifecycleUnsupported) {
		t.Fatalf("%v", err)
	}
	w = lifecycleLines(t, `{"state":{"state":"ready","detail":"`+strings.Repeat("x", api.MaxLifecycleLine)+`"}}`)
	if _, err := w.Next(); err == nil || !strings.Contains(err.Error(), "over the limit") {
		t.Fatalf("a line over the limit: %v", err)
	}
}

func TestAHookStreamsItsOutputAndEnds(t *testing.T) {
	w := lifecycleLines(t, `{"out":"one"}`, `{"out":"two\u001b[0m"}`, `{"done":{"ok":true}}`)
	var mu sync.Mutex
	var got []string
	d, err := w.runHook(context.Background(), func(l string) { mu.Lock(); got = append(got, l); mu.Unlock() }, nil)
	if err != nil || !d.OK {
		t.Fatalf("%+v %v", d, err)
	}
	if len(got) != 2 || got[0] != "one" || strings.ContainsRune(got[1], 0x1b) {
		t.Fatalf("%q", got)
	}
	w = lifecycleLines(t, `{"out":"x"}`, `{"done":{"error":"the hook first_start failed (exit status 1)\n"}}`)
	d, err = w.runHook(context.Background(), func(string) {}, nil)
	if err != nil || d.OK || d.Error != "the hook first_start failed (exit status 1)" {
		t.Fatalf("%+v %v", d, err)
	}
	// A guest that ends the stream with no "done" is an error, not a success.
	w = lifecycleLines(t, `{"out":"x"}`)
	if _, err := w.runHook(context.Background(), func(string) {}, nil); err == nil {
		t.Fatal("a stream that ended with no done was taken as a success")
	}
}

func TestAHookThatTheCallerCancelsReturnsTheCause(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	w := &lifecycleConn{st: a, br: bufio.NewReader(a), c: &Client{}}
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel(errors.New("cancelled by the person")) }()
	_, err := w.runHook(ctx, func(string) {}, nil)
	if err == nil || !strings.Contains(err.Error(), "cancelled by the person") {
		t.Fatalf("%v", err)
	}
}

func TestAHookThatPublishesFilesIsCheckedAgainstTheList(t *testing.T) {
	// The guest's files come back in the end of the stream; only the entry's own names, as UTF-8 text with no control characters.
	w := lifecycleLines(t, `{"out":"x"}`, `{"done":{"ok":true,"files":{"kubeconfig":"apiVersion: v1\n"}}}`)
	d, err := w.runHook(context.Background(), func(string) {}, []string{"kubeconfig"})
	if err != nil || !d.OK || d.Files["kubeconfig"] != "apiVersion: v1\n" {
		t.Fatalf("%+v %v", d, err)
	}
	// A hook that lists a file and doesn't make it is a failed hook.
	w = lifecycleLines(t, `{"done":{"ok":true}}`)
	if d, err = w.runHook(context.Background(), func(string) {}, []string{"kubeconfig"}); err == nil && d.OK {
		t.Fatalf("a missing published file was taken: %+v", d)
	}
	w = lifecycleLines(t, `{"done":{"ok":true,"files":{"other":"x"}}}`)
	if d, err = w.runHook(context.Background(), func(string) {}, []string{"kubeconfig"}); err == nil && d.OK {
		t.Fatalf("a file that was not listed was taken: %+v", d)
	}
}

// What the guest says of an exit status is checked: a refusal is exit 3 and nothing else, and a status out of range is not taken.
func TestAHooksExitStatusIsCheckedAgainstWhatItClaims(t *testing.T) {
	w := lifecycleLines(t, `{"done":{"refused":true,"exit":3,"error":"no group vagrant\n"}}`)
	d, err := w.runHook(context.Background(), func(string) {}, nil)
	if err != nil || d.OK || !d.Refused || d.Exit == nil || *d.Exit != api.HookRefused || d.Error != "no group vagrant" {
		t.Fatalf("%+v %v", d, err)
	}
	for _, line := range []string{
		`{"done":{"refused":true,"error":"x"}}`,          // a refusal with no status
		`{"done":{"refused":true,"exit":7,"error":"x"}}`, // a refusal that is not 3
		`{"done":{"ok":true,"refused":true,"exit":3}}`,   // refused and done
	} {
		if d, err := lifecycleLines(t, line).runHook(context.Background(), func(string) {}, nil); err == nil {
			t.Errorf("%s was taken: %+v", line, d)
		}
	}
	d, err = lifecycleLines(t, `{"done":{"exit":9999,"error":"x"}}`).runHook(context.Background(), func(string) {}, nil)
	if err != nil || d.Exit != nil {
		t.Errorf("a status out of range is dropped: %+v %v", d, err)
	}
	d, err = lifecycleLines(t, `{"done":{"exit":7,"error":"the hook first_start failed (exit status 7)"}}`).runHook(context.Background(), func(string) {}, nil)
	if err != nil || d.Exit == nil || *d.Exit != 7 || d.OK {
		t.Errorf("%+v %v", d, err)
	}
}

// The request names a hook and a script, never a path: the host refuses to send anything else.
func TestTheHostSendsOnlyHookNamesAndScriptNames(t *testing.T) {
	for _, h := range []api.LifecycleHook{
		{Name: "reboot", Script: "a.sh"}, {Name: "", Script: "a.sh"}, {Name: api.HookFirstStart, Script: ""}, {Name: api.HookFirstStart, Script: "../a.sh"},
		{Name: api.HookFirstStart, Script: "/etc/passwd"}, {Name: api.HookFirstStart, Script: "d/a.sh"}, {Name: api.HookFirstStart, Script: ".a"},
		{Name: api.HookFirstStart, Script: strings.Repeat("a", 65)}, {Name: api.HookFirstStart, Script: "a b"}, {Name: api.HookFirstStart, Script: "a\x00"},
	} {
		if _, err := (&Client{}).RunHook(context.Background(), h, func(string) {}); err == nil || !strings.Contains(err.Error(), "not a name the daemon sends") {
			t.Errorf("%+v: %v", h, err)
		}
	}
	for _, ok := range []string{"first-start.sh", "a", "A.b_c-d", strings.Repeat("a", 64)} {
		if !ValidHookScriptName(ok) {
			t.Errorf("%q is a script name", ok)
		}
	}
}

func TestValidPublishedRefusesWhatTheGuestMayNotSend(t *testing.T) {
	want := []string{"a", "b"}
	if got, err := ValidPublished(want, map[string]string{"a": "x\ty\n", "b": "é"}); err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	big := strings.Repeat("x", api.MaxPublishedFile+1)
	for name, in := range map[string]map[string]string{
		"not listed":     {"c": "x"},
		"empty":          {"a": ""},
		"too big":        {"a": big},
		"not utf-8":      {"a": "\xff\xfe"},
		"escape":         {"a": "x\x1b[0m"},
		"nul":            {"a": "x\x00"},
		"carriage ret":   {"a": "x\r\n"},
		"delete":         {"a": "x\x7f"},
		"too many":       {"a": "x", "b": "x", "c": "x", "d": "x", "e": "x"},
		"over the total": {"a": strings.Repeat("x", api.MaxPublishedFile), "b": strings.Repeat("y", api.MaxPublishedFile), "c": strings.Repeat("z", api.MaxPublishedFile), "d": "w"},
	} {
		w := want
		if name == "over the total" || name == "too many" {
			w = []string{"a", "b", "c", "d", "e"}
		}
		if got, err := ValidPublished(w, in); err == nil {
			t.Errorf("%s was taken: %v", name, got)
		}
	}
}
