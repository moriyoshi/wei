package client_test

import (
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/screen/client"
	"github.com/moriyoshi/wei/internal/screen/scriptspice"
	"github.com/moriyoshi/wei/internal/screen/spice"
)

func (r *rig) clipboard() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.clip...)
}

// capsBit finds the latest announcement of the client's agent capabilities.
func (r *rig) clientHasCap(bit int) bool {
	ev := r.srv.Events()
	for i := len(ev) - 1; i >= 0; i-- {
		var words []uint32
		if n, _ := scanCaps(ev[i], &words); n {
			return spice.HasCap(words, bit)
		}
	}
	return false
}

func TestClipboardIsOffUntilTurnedOn(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "agent", func() bool { c, _ := r.cl.AgentInfo(); return c })
	r.event("agent caps", 0)
	waitFor(t, "caps", func() bool { return len(r.srv.Events()) > 0 && r.clientHasCap(spice.AgentCapMonitorsConfig) })
	if r.clientHasCap(spice.AgentCapClipboardByDemand) {
		t.Fatal("the clipboard capability was announced before the user turned the clipboard on")
	}
	if err := r.cl.ClipboardSend("secret"); err == nil || !strings.Contains(err.Error(), "off") {
		t.Fatalf("sending with the clipboard off: %v", err)
	}
	// the guest copies: nothing is requested and nothing arrives
	n := len(r.srv.Events())
	if err := r.srv.GuestCopy("from the guest"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	for _, e := range r.srv.Events()[n:] {
		if strings.HasPrefix(e, "agent clipboard request") {
			t.Fatalf("the client asked for the guest's clipboard while sharing was off: %s", e)
		}
	}
	if len(r.clipboard()) != 0 {
		t.Fatalf("clipboard %q", r.clipboard())
	}
	// and a paste in the guest finds nothing offered
	n = len(r.srv.Events())
	if err := r.srv.GuestPaste(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	for _, e := range r.srv.Events()[n:] {
		if strings.Contains(e, "text=\"secret\"") {
			t.Fatal("text leaked")
		}
	}
}

func TestClipboardBothWays(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "clipboard support", func() bool { return false || func() bool { c, _ := r.cl.AgentInfo(); return c }() })
	if err := r.cl.SetClipboard(true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "capability announced", func() bool {
		return r.clientHasCap(spice.AgentCapClipboardByDemand) && r.clientHasCap(spice.AgentCapClipboard)
	})
	waitFor(t, "guest knows", func() bool { return r.cl.ClipboardSupported() })
	// browser to guest: the client offers, the guest's paste asks, the text arrives
	text := "héllo wörld\n日本語"
	if err := r.cl.ClipboardSend(text); err != nil {
		t.Fatal(err)
	}
	r.event("agent clipboard grab [1]", 0)
	n := len(r.srv.Events())
	if err := r.srv.GuestPaste(); err != nil {
		t.Fatal(err)
	}
	e := r.event("agent clipboard data type=1", n)
	if !strings.Contains(e, `text="héllo wörld\n日本語"`) {
		t.Fatalf("data event %q", e)
	}
	// guest to browser
	if err := r.srv.GuestCopy("copied in the guest"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "guest text", func() bool { c := r.clipboard(); return len(c) == 1 && c[0] == "copied in the guest" })
	// the guest took the clipboard, so a paste there no longer gets our old text
	n = len(r.srv.Events())
	_ = r.srv.GuestPaste()
	e = r.event("agent clipboard data", n)
	if strings.Contains(e, "héllo") {
		t.Fatalf("stale text offered after the guest took the clipboard: %s", e)
	}
	// turning it off forgets the text and tells the guest
	n = len(r.srv.Events())
	if err := r.cl.SetClipboard(false); err != nil {
		t.Fatal(err)
	}
	r.event("agent clipboard release", n)
	if r.clientHasCap(spice.AgentCapClipboardByDemand) {
		t.Fatal("the capability is still announced after turning the clipboard off")
	}
}

func TestClipboardLimits(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{Clipboard: true})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "clipboard support", func() bool { return r.cl.ClipboardSupported() })
	if err := r.cl.ClipboardSend(strings.Repeat("x", spice.MaxClipboardText+1)); err == nil {
		t.Fatal("2 MiB of text was accepted")
	}
	if err := r.cl.ClipboardSend("bad \xff utf8"); err == nil {
		t.Fatal("invalid UTF-8 was accepted")
	}
	// exactly the limit goes through the agent's token flow
	big := strings.Repeat("0123456789abcdef", spice.MaxClipboardText/16)
	if err := r.cl.ClipboardSend(big); err != nil {
		t.Fatal(err)
	}
	n := len(r.srv.Events())
	_ = r.srv.GuestPaste()
	e := r.srv.Events()
	_ = e
	got, ok := r.srv.WaitEvent("agent clipboard data type=1", n, 10*time.Second)
	if !ok || len(got) < spice.MaxClipboardText {
		t.Fatalf("the 1 MiB text didn't arrive (%d bytes of event)", len(got))
	}
	// and the largest text the guest may send arrives (the message is a little over 1 MiB)
	_ = r.srv.SendAgent(spice.AgentMsgClipboard, spice.EncodeClipboardData(false, spice.ClipboardUTF8Text, []byte(big)))
	waitFor(t, "1 MiB from the guest", func() bool { c := r.clipboard(); return len(c) == 1 && c[0] == big })
	if r.cl.Err() != nil {
		t.Fatalf("the session ended: %v", r.cl.Err())
	}
	// text the guest sends that is not UTF-8, or too long, is dropped
	_ = r.srv.SendAgent(spice.AgentMsgClipboard, spice.EncodeClipboardData(false, spice.ClipboardUTF8Text, []byte("bad \xff utf8")))
	_ = r.srv.SendAgent(spice.AgentMsgClipboard, spice.EncodeClipboardData(false, spice.ClipboardUTF8Text, []byte("fine")))
	waitFor(t, "text", func() bool { c := r.clipboard(); return len(c) == 2 && c[1] == "fine" })
}

func TestClipboardNeedsTheAgentToSupportIt(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240, NoClipboard: true}, client.Options{Clipboard: true})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "agent", func() bool { c, _ := r.cl.AgentInfo(); return c })
	time.Sleep(100 * time.Millisecond)
	if err := r.cl.ClipboardSend("x"); err != client.ErrNoClipboard {
		t.Fatalf("got %v", err)
	}
	r2 := newRig(t, scriptspice.Options{Width: 320, Height: 240, NoAgent: true}, client.Options{Clipboard: true})
	r2.run()
	r2.waitSize(320, 240)
	if err := r2.cl.ClipboardSend("x"); err == nil {
		t.Fatal("no agent, no clipboard")
	}
}

func TestTextInput(t *testing.T) {
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240, TextInput: true}, client.Options{TextInput: true})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "text input", func() bool { return r.cl.TextInputSupported() })
	if err := r.cl.TextPreedit(6, 6, "にほん"); err != nil {
		t.Fatal(err)
	}
	r.event(`agent preedit 6,6 "にほん"`, 0)
	if err := r.cl.TextPreedit(-1, -1, ""); err != nil {
		t.Fatal(err)
	}
	r.event(`agent preedit -1,-1 ""`, 0)
	if err := r.cl.TextCommit("日本語"); err != nil {
		t.Fatal(err)
	}
	r.event(`agent commit "日本語"`, 0)
	if err := r.cl.TextCommit(strings.Repeat("あ", 2000)); err == nil { // 6000 bytes
		t.Fatal("6000 bytes of text were accepted")
	}
	if err := r.cl.TextCommit("bad \xff"); err == nil {
		t.Fatal("invalid UTF-8 was accepted")
	}
	// where the guest's text cursor is
	if err := r.srv.SetCursorRect(spice.CursorRect{Enabled: true, X: 10, Y: 20, W: 2, H: 16}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "cursor rect", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.rects) == 1 && r.rects[0] == spice.CursorRect{Enabled: true, X: 10, Y: 20, W: 2, H: 16}
	})
}

func TestTextInputNeedsBothSides(t *testing.T) {
	// the guest has it, the client wasn't asked to announce it
	r := newRig(t, scriptspice.Options{Width: 320, Height: 240, TextInput: true}, client.Options{})
	r.run()
	r.waitSize(320, 240)
	waitFor(t, "agent", func() bool { c, _ := r.cl.AgentInfo(); return c })
	time.Sleep(100 * time.Millisecond)
	if err := r.cl.TextCommit("x"); err == nil {
		t.Fatal("text was sent although the client never announced the capability")
	}
	if r.clientHasCap(spice.AgentCapTextInput) {
		t.Fatal("announced")
	}
	_ = r.srv.SetCursorRect(spice.CursorRect{Enabled: true, X: 1, Y: 1, W: 1, H: 1})
	time.Sleep(100 * time.Millisecond)
	r.mu.Lock()
	n := len(r.rects)
	r.mu.Unlock()
	if n != 0 {
		t.Fatal("a cursor rectangle was delivered although text input was off")
	}
	// the client has it, the guest does not
	r2 := newRig(t, scriptspice.Options{Width: 320, Height: 240}, client.Options{TextInput: true})
	r2.run()
	r2.waitSize(320, 240)
	waitFor(t, "agent", func() bool { c, _ := r2.cl.AgentInfo(); return c })
	time.Sleep(100 * time.Millisecond)
	if err := r2.cl.TextPreedit(0, 0, "x"); err == nil {
		t.Fatal("text was sent to a guest that doesn't announce the capability")
	}
}
