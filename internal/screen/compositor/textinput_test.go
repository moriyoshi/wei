package compositor

import (
	"encoding/binary"
	"sync"
	"testing"
	"time"
)

func TestTextInputStateAndIME(t *testing.T) {
	c, path, stop := startCompositor(t)
	defer stop()
	a := newDDClient(t, c, path, idFirst, 200, 120)
	defer a.tc.close()
	const idMgr, idTi = 40, 41
	var m wire
	m.msg(idReg, 0, c.globalName("zwp_text_input_manager_v3"), "zwp_text_input_manager_v3", uint32(1), uint32(idMgr))
	m.msg(idMgr, 1, uint32(idTi), uint32(idSeat))
	a.tc.write(m.b)
	a.tc.roundtrip()

	var mu sync.Mutex
	var states []TextInputState
	c.OnTextInput(func(s TextInputState) { mu.Lock(); states = append(states, s); mu.Unlock() })
	last := func() TextInputState {
		c.Do(func() {})
		mu.Lock()
		defer mu.Unlock()
		return states[len(states)-1]
	}
	if s := last(); s.Enabled {
		t.Fatalf("enabled before any text field asked: %+v", s)
	}
	if a.events(idTi, 0) != 1 {
		t.Fatalf("the focused window did not get text_input.enter (%d)", a.events(idTi, 0))
	}
	count := func() int {
		c.Do(func() {})
		mu.Lock()
		defer mu.Unlock()
		return len(states)
	}
	var ox, oy int
	c.Do(func() { ox, oy, _ = c.windows[0].s.screenOrigin() })

	var en wire
	en.msg(idTi, 1)             // enable
	en.msg(idTi, 6, 5, 6, 7, 8) // set_cursor_rectangle
	en.msg(idTi, 7)             // commit
	a.tc.write(en.b)
	a.tc.roundtrip()
	want := TextInputState{Enabled: true, X: ox + 5, Y: oy + 6, W: 7, H: 8}
	if got := last(); got != want {
		t.Fatalf("state %+v, want %+v", got, want)
	}
	// the cursor moves: a new state is reported, an unchanged one is not
	n := count()
	var mv wire
	mv.msg(idTi, 1)
	mv.msg(idTi, 6, 9, 10, 7, 8)
	mv.msg(idTi, 7)
	mv.msg(idTi, 7)
	a.tc.write(mv.b)
	a.tc.roundtrip()
	if got := last(); got.X != ox+9 || got.Y != oy+10 {
		t.Fatalf("state %+v", got)
	}
	if got := count(); got != n+1 {
		t.Fatalf("%d notifications for one move", got-n)
	}

	// composition and commit reach the client
	c.IMEPreedit("にほん", 0, 9)
	c.IMECommit("日本語")
	time.Sleep(3 * imeAnswerWait) // this client never answers a step: the commit comes after the time limit
	a.tc.roundtrip()
	var pre, com string
	for _, e := range a.tc.evs {
		if e.obj != idTi || len(e.body) < 4 {
			continue
		}
		n := int(binary.LittleEndian.Uint32(e.body))
		if n == 0 || len(e.body) < 4+n {
			continue
		}
		s := string(e.body[4 : 4+n-1])
		switch e.op {
		case 2:
			if s != "" {
				pre = s
			}
		case 3:
			com = s
		}
	}
	if pre != "にほん" || com != "日本語" {
		t.Fatalf("preedit %q, commit %q", pre, com)
	}
	if a.events(idTi, 5) < 2 {
		t.Errorf("done events: %d", a.events(idTi, 5))
	}

	// disabling the field says so
	var dis wire
	dis.msg(idTi, 2)
	dis.msg(idTi, 7)
	a.tc.write(dis.b)
	a.tc.roundtrip()
	if got := last(); got.Enabled {
		t.Fatalf("still enabled: %+v", got)
	}
	// with no text field enabled, IME input goes nowhere and does not fail
	c.IMECommit("x")
	a.tc.roundtrip()
	if len(a.tc.errs) > 0 {
		t.Fatalf("%v", a.tc.errs)
	}
}
