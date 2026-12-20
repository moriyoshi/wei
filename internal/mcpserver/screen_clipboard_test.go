package mcpserver_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/screen/compositor/wltest"
)

func readReq() agentapi.ClipboardRequest { return agentapi.ClipboardRequest{Action: agentapi.ClipRead} }

const textMime = "text/plain;charset=utf-8"

// clipRig opens the desktop of shop/web with a program window (so that a
// program has the keyboard to copy with) and returns the handle.
func clipRig(t *testing.T) (*rig, *mcp.ClientSession, string) {
	t.Helper()
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	h := openDesktop(t, r, cs)
	if _, err := r.eng.Fake.OpenDesktopWindow("shop", "web", "Editor", "org.example.Editor", 300, 200, 0x3366cc); err != nil {
		t.Fatal(err)
	}
	return r, cs, h
}

func TestTheClipboardIsReadSetAndClearedThroughTheTool(t *testing.T) {
	r, cs, h := clipRig(t)
	disp, err := r.eng.Fake.DesktopDisplay("shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	const secret = "the-secret-clipboard-text-4711"
	if _, err := disp.GuestCopies(false, []string{textMime}, wltest.ServeText("héllo "+secret)); err != nil {
		t.Fatal(err)
	}
	text, isErr := call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
	if isErr || !strings.Contains(text, "The text is 37 bytes.") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	if body := fenced(t, text, "guest clipboard text"); strings.TrimSpace(body) != "héllo "+secret {
		t.Fatalf("%q", body)
	}
	// cut, and how to get more
	text, _ = call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read", "max_bytes": 3})
	if !strings.Contains(text, "(cut)") || fenced(t, text, "guest clipboard text") != "hé\n" || !strings.Contains(text, "max_bytes") {
		t.Fatalf("%s", text)
	}
	// set replaces what the program had copied, and says so
	text, isErr = call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "set", "text": "from the client"})
	if isErr || !strings.Contains(text, "in place of what was there") || !strings.Contains(text, "ctrl-v") || !strings.Contains(text, "ctrl-shift-v") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	text, _ = call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
	if fenced(t, text, "guest clipboard text") != "from the client\n" {
		t.Fatalf("%s", text)
	}
	// the primary selection is its own
	call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "set", "text": "primary text", "selection": "primary"})
	text, _ = call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read", "selection": "primary"})
	if fenced(t, text, "guest clipboard text") != "primary text\n" {
		t.Fatalf("%s", text)
	}
	text, _ = call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
	if fenced(t, text, "guest clipboard text") != "from the client\n" {
		t.Fatalf("the primary selection replaced the clipboard: %s", text)
	}
	text, isErr = call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "clear"})
	if isErr || !strings.Contains(text, "empty") {
		t.Fatalf("%s", text)
	}
	if text, _ = call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"}); !strings.Contains(text, "is empty") {
		t.Fatalf("%s", text)
	}

	// The audit line says what was done, the selection and how much, and never the text.
	log := r.log.String()
	for _, want := range []string{"tool=screen_clipboard", `detail="clipboard read selection=clipboard`, `detail="clipboard set selection=clipboard bytes=15"`, `detail="clipboard clear selection=clipboard"`, `selection=primary`} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q:\n%s", want, log)
		}
	}
	for _, never := range []string{secret, "from the client", "primary text", "héllo"} {
		if strings.Contains(log, never) {
			t.Errorf("the log has the text %q:\n%s", never, log)
		}
	}
}

func TestWhatTheClipboardHoldsThatIsNotPlainTextIsSaidAndNotRead(t *testing.T) {
	r, cs, h := clipRig(t)
	disp, _ := r.eng.Fake.DesktopDisplay("shop", "web")
	for _, tc := range []struct {
		mimes []string
		serve wltest.ClipServe
		want  string
	}{
		{[]string{"image/png"}, wltest.ServeText("PNGDATA"), "holds a picture"},
		{[]string{"text/uri-list"}, wltest.ServeText("file:///etc/passwd"), "holds files"},
		{[]string{"application/x-thing"}, wltest.ServeText("x"), "not text"},
		{[]string{textMime, "x-kde-passwordManagerHint"}, wltest.ServeText("hunter2"), "marked it as private"},
		{[]string{textMime}, wltest.ServeText("ab\xff\xfecd"), "not valid UTF-8"},
	} {
		if _, err := disp.GuestCopies(false, tc.mimes, tc.serve); err != nil {
			t.Fatal(err)
		}
		text, isErr := call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
		if isErr || !strings.Contains(text, tc.want) || strings.Contains(text, "PNGDATA") || strings.Contains(text, "hunter2") || strings.Contains(text, "passwd") {
			t.Errorf("%v: %v\n%s", tc.mimes, isErr, text)
		}
	}
}

func TestAnEndlessOwnerOfTheClipboardIsMoreThanAMebibyte(t *testing.T) {
	r, cs, h := clipRig(t)
	disp, _ := r.eng.Fake.DesktopDisplay("shop", "web")
	if _, err := disp.GuestCopies(false, []string{textMime}, wltest.ServeEndless()); err != nil {
		t.Fatal(err)
	}
	text, isErr := call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
	if isErr || !strings.Contains(text, "more than 1 MiB") || !strings.Contains(text, "(cut)") || len(fenced(t, text, "guest clipboard text")) > 16<<10+2 {
		t.Fatalf("%v\n%.300s", isErr, text)
	}
}

func TestAClipboardOwnerThatNeverAnswersEndsTheReadWithAnAnswer(t *testing.T) {
	r, cs, h := clipRig(t)
	disp, _ := r.eng.Fake.DesktopDisplay("shop", "web")
	if _, err := disp.GuestCopies(false, []string{textMime}, wltest.ServeNothing()); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	text, isErr := call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
	if isErr || !strings.Contains(text, "did not answer in time") || time.Since(start) > 15*time.Second {
		t.Fatalf("%v after %v\n%s", isErr, time.Since(start), text)
	}
}

func TestSettingTooMuchOrBadlyIsRefusedNamingTheField(t *testing.T) {
	_, cs, h := clipRig(t)
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"action": "set"}, "text: set needs"},
		{map[string]any{"action": "set", "text": strings.Repeat("a", 128<<10+1)}, "131073 bytes is more than the 131072"},
		{map[string]any{"action": "paste"}, "action:"},
		{map[string]any{"action": "read", "max_bytes": 1 << 20}, "max_bytes"},
		{map[string]any{"action": "read", "selection": "secondary"}, "selection"},
		{map[string]any{"action": "read", "text": "x"}, "text"},
	} {
		tc.args["handle"] = h
		text, isErr := call(t, cs, "screen_clipboard", tc.args)
		if !isErr || !strings.Contains(text, tc.want) || !strings.Contains(text, "Nothing was done") {
			t.Errorf("%v: %v %q", tc.args, isErr, text)
		}
	}
}

func TestAPersonsTextIsRemovedWhenAClientOpensAndCannotGetOnWhileItHolds(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	h := openDesktop(t, r, cs)
	disp, err := r.eng.Fake.DesktopDisplay("shop", "web")
	if err != nil {
		t.Fatal(err)
	}
	call(t, cs, "screen_close", map[string]any{"handle": h})
	// the person's computer puts a password on the clipboard, and the person's viewer leaves
	disp.PersonOffers("my-bank-password")
	if l, _ := disp.Clipboard(readReq()); l.Text != "my-bank-password" {
		t.Fatalf("setup: %+v", l)
	}
	h = openDesktop(t, r, cs)
	if l, _ := disp.Clipboard(readReq()); l.Text != "" || l.Outcome != "empty" {
		t.Fatalf("the person's text was still there when the client got the screen: %+v", l)
	}
	if g := r.eng.Fake.ClipboardGuards("shop", "web"); len(g) == 0 || !g[len(g)-1].Bar {
		t.Fatalf("the guard was not asked for: %+v", g)
	}
	// while the client holds the screen, a viewer's offer does not get on
	disp.PersonOffers("another-password")
	text, _ := call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
	if strings.Contains(text, "another-password") || !strings.Contains(text, "is empty") {
		t.Fatalf("%s", text)
	}
	// what a program copied for itself is its own
	if _, err := r.eng.Fake.OpenDesktopWindow("shop", "web", "Editor", "org.example.Editor", 300, 200, 0x3366cc); err != nil {
		t.Fatal(err)
	}
	if _, err := disp.GuestCopies(false, []string{textMime}, wltest.ServeText("the program's own")); err != nil {
		t.Fatal(err)
	}
	text, _ = call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
	if !strings.Contains(text, "the program's own") {
		t.Fatalf("%s", text)
	}
	// after the client closed the screen, a person can paste again
	call(t, cs, "screen_close", map[string]any{"handle": h})
	deadline := time.Now().Add(5 * time.Second)
	for {
		disp.PersonOffers("my-text-again")
		if l, _ := disp.Clipboard(readReq()); l.Text == "my-text-again" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("a person's text is still kept off after the client closed the screen")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// If the text of a person cannot be cleared, the screen is not handed out.
func TestAScreenIsNotHandedOutWhenAPersonsTextCannotBeCleared(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	r.eng.Fake.GuardFails("shop", "web", errors.New("the agent did not answer"))
	text, isErr := call(t, cs, "screen_open", map[string]any{"environment": "shop", "machine": "web", "kind": "desktop"})
	if !isErr || !strings.Contains(text, "not handed out") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	if text, _ := call(t, cs, "screen_list", nil); strings.Contains(text, "scr_") {
		t.Fatalf("a screen is held: %s", text)
	}
	r.eng.Fake.GuardFails("shop", "web", nil)
	openDesktop(t, r, cs)
}

// An agent that can't do the clipboard is not an error at open: the tool is refused, with the reason.
func TestAnOlderAgentIsRefusedTheClipboardWithTheReason(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("shop"), "")
	r.eng.Fake.NoClipboard("shop", "web", true)
	// the desktop must run for the fake to answer: open once, then again with the old agent
	h := openDesktop(t, r, cs)
	text, isErr := call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
	if !isErr || !strings.Contains(text, "cannot read or set the clipboard yet") || !strings.Contains(text, "ctrl-c") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	if g := r.eng.Fake.ClipboardGuards("shop", "web"); len(g) == 0 {
		t.Fatal("the guard was not tried")
	}
}

func TestAVMConsoleHasNoClipboardAndSaysWhatToDoInstead(t *testing.T) {
	r := newRig(t)
	cs := r.connect(r.screenToken("*"), "")
	if _, err := r.eng.Fake.PutEnvironment(context.Background(), "vms", vmSpec()); err != nil {
		t.Fatal(err)
	}
	r.up(t, "vms", "vm")
	text, _ := call(t, cs, "screen_open", map[string]any{"environment": "vms", "machine": "vm", "kind": "console"})
	h := field(text, "handle")
	text, isErr := call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
	if !isErr || !strings.Contains(text, "ctrl-c") || !strings.Contains(text, "ctrl-v") || !strings.Contains(text, "pixels only") {
		t.Fatalf("%v\n%s", isErr, text)
	}
	if g := r.eng.Fake.ClipboardGuards("vms", "vm"); len(g) != 0 {
		t.Fatalf("a console's clipboard was guarded: %+v", g)
	}
}

// A read is visible to people: the screen says when its client last read the clipboard.
func TestTheScreenListSaysWhenTheClipboardWasLastRead(t *testing.T) {
	r, cs, h := clipRig(t)
	infoOf := func() *time.Time {
		for _, o := range r.scr.ListAll() {
			if o.ID == h {
				return o.ClipboardReadAt
			}
		}
		t.Fatal("no such screen")
		return nil
	}
	if infoOf() != nil {
		t.Fatal("read before anything was read")
	}
	call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "set", "text": "x"})
	call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "clear"})
	if infoOf() != nil {
		t.Fatal("a set or a clear counts as a read")
	}
	before := time.Now().Add(-time.Second)
	call(t, cs, "screen_clipboard", map[string]any{"handle": h, "action": "read"})
	got := infoOf()
	if got == nil || got.Before(before) || got.After(time.Now().Add(time.Second)) {
		t.Fatalf("%v", got)
	}
}

func TestAScreenScriptReadsSetsAndClearsTheClipboard(t *testing.T) {
	needScripts(t)
	r, cs, h := clipRig(t)
	disp, _ := r.eng.Fake.DesktopDisplay("shop", "web")
	if _, err := disp.GuestCopies(false, []string{textMime}, wltest.ServeText("copied by a program")); err != nil {
		t.Fatal(err)
	}
	text, isErr, _ := screenScript(t, cs, h, `
puts "read: #{screen.clipboard.inspect}"
puts "cut: #{screen.clipboard(max: 6).inspect}"
puts "kind: #{screen.clipboard_kind}"
screen.clipboard = "from the script é"
puts "set: #{screen.clipboard}"
screen.set_clipboard("the primary one", selection: :primary)
puts "primary: #{screen.clipboard(selection: :primary)}"
puts "clipboard still: #{screen.clipboard}"
screen.clear_clipboard
puts "cleared: #{screen.clipboard.inspect} #{screen.clipboard_kind}"
begin
  screen.clipboard(selection: :secondary)
rescue ArgumentError => e
  puts "refused: #{e.message}"
end
big = "x" * (1 << 20)
screen.clipboard = big
puts "big: #{screen.clipboard.size}"
begin
  screen.clipboard = big + "y"
rescue Screen::Error => e
  puts "toobig: #{e.message[0, 30]}"
end
`)
	if isErr || field(text, "script") != "finished" {
		t.Fatalf("%v\n%s", isErr, text)
	}
	for _, want := range []string{
		`read: "copied by a program"`, `cut: "copied"`, "kind: text", "set: from the script é",
		"primary: the primary one", "clipboard still: from the script é", `cleared: nil empty`,
		"refused: selection must be", "big: 1048576", "toobig: the text is 1048577 bytes",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	// The log has the operations and sizes, and never the text.
	log := r.log.String()
	if !strings.Contains(log, "MCP clipboard") || !strings.Contains(log, "via=script") {
		t.Errorf("no log line for the script's clipboard use:\n%s", log)
	}
	for _, never := range []string{"copied by a program", "from the script", "the primary one"} {
		if strings.Contains(log, never) {
			t.Errorf("the log has the text %q", never)
		}
	}
}

func TestAScreenScriptSeesWhatIsNotTextAndWhatIsPrivateAndEndless(t *testing.T) {
	needScripts(t)
	r, cs, h := clipRig(t)
	disp, _ := r.eng.Fake.DesktopDisplay("shop", "web")
	run := func(mimes []string, serve wltest.ClipServe) string {
		t.Helper()
		if _, err := disp.GuestCopies(false, mimes, serve); err != nil {
			t.Fatal(err)
		}
		out, _, _ := screenScript(t, cs, h, `
begin
  puts "text: #{screen.clipboard.inspect}"
rescue Screen::Error => e
  puts "error: #{e.message}"
end
puts "kind: #{screen.clipboard_kind}"
`)
		return out
	}
	if out := run([]string{"image/png"}, wltest.ServeText("PNG")); !strings.Contains(out, "text: nil") || !strings.Contains(out, "kind: picture") {
		t.Errorf("%s", out)
	}
	if out := run([]string{textMime, "x-kde-passwordManagerHint"}, wltest.ServeText("hunter2")); !strings.Contains(out, "private") || strings.Contains(out, "hunter2") || !strings.Contains(out, "kind: private") {
		t.Errorf("%s", out)
	}
	if out := run([]string{textMime}, wltest.ServeEndless()); !strings.Contains(out, "more than 1 MiB") {
		t.Errorf("%s", out)
	}
	out, _, _ := screenScript(t, cs, h, `puts screen.clipboard(max: 10).size`)
	if !strings.Contains(out, "10") {
		t.Errorf("an endless owner with max: is cut at 10:\n%s", out)
	}
	if out := run([]string{textMime}, wltest.ServeText("ab\xff")); !strings.Contains(out, "not valid UTF-8") {
		t.Errorf("%s", out)
	}
	if out := run([]string{textMime}, wltest.ServeNothing()); !strings.Contains(out, "did not answer in time") {
		t.Errorf("%s", out)
	}
}
