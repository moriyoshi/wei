package compositor

import (
	"fmt"
	"time"

	"github.com/moriyoshi/wei/internal/screen/compositor/wl"
)

// TextInput is a zwp_text_input_v3 object.
type TextInput struct {
	wl.ZwpTextInputV3Base
	c                          *Compositor
	res                        *wl.Resource
	cl                         *wl.Client
	enabled                    bool
	pend                       bool
	entered                    *Surface
	commits                    uint32
	surrounding                string
	cursor, anchor             int32
	rectX, rectY, rectW, rectH int
	hint, purpose              uint32

	// The steps of the input method wait for the client, see imeOp.
	inflight bool    // an op was sent and the client has not answered it yet
	waitFor  uint32  // the commit count that the answer must exceed
	timer    *ctimer // the answer's time limit, or the quiet time after it
	answered bool    // the client has answered an op, ever
	silent   bool    // it did not answer in time and never has: do not wait for it
}

type tiMgrImpl struct {
	wl.ZwpTextInputManagerV3Base
	c *Compositor
}

func (m *tiMgrImpl) GetTextInput(self *wl.Resource, id *wl.Resource, seat *wl.Resource) {
	st := cs(self.Client)
	ti := &TextInput{c: m.c, res: id, cl: self.Client}
	st.textInputs = append(st.textInputs, ti)
	id.Impl = ti
	id.OnDestroy = func() {
		ti.gone()
		for i, q := range st.textInputs {
			if q == ti {
				st.textInputs = append(st.textInputs[:i], st.textInputs[i+1:]...)
				break
			}
		}
	}
	if f := m.c.seat.kfocus; f != nil && f.cl == self.Client {
		ti.entered = f
		wl.ZwpTextInputV3Enter(id, f.res)
	}
}

func (t *TextInput) Enable(self *wl.Resource)  { t.pend = true; t.c.tiTracef("enable") }
func (t *TextInput) Disable(self *wl.Resource) { t.pend = false; t.c.tiTracef("disable") }
func (t *TextInput) SetSurroundingText(self *wl.Resource, text string, cursor, anchor int32) {
	t.surrounding, t.cursor, t.anchor = text, cursor, anchor
	t.c.tiTracef("surrounding %q cursor %d", text, cursor)
}
func (t *TextInput) SetContentType(self *wl.Resource, hint, purpose uint32) {
	t.hint, t.purpose = hint, purpose
}
func (t *TextInput) SetCursorRectangle(self *wl.Resource, x, y, w, h int32) {
	t.rectX, t.rectY, t.rectW, t.rectH = int(x), int(y), int(w), int(h)
}
func (t *TextInput) Commit(self *wl.Resource) {
	t.commits++
	t.c.tiTracef("commit #%d", t.commits)
	was := t.enabled
	t.enabled = t.pend
	t.silent = false
	t.gotCommit()
	if was && !t.enabled {
		t.gone()
	}
	t.c.fireTextInput()
}

func (s *Seat) textInputEnter(f *Surface) {
	for _, ti := range cs(f.cl).textInputs {
		ti.entered = f
		wl.ZwpTextInputV3Enter(ti.res, f.res)
	}
	s.c.fireTextInput()
}

func (s *Seat) textInputLeave(f *Surface) {
	for _, ti := range cs(f.cl).textInputs {
		if ti.entered == f {
			ti.entered = nil
			ti.enabled = false
			ti.gone()
			wl.ZwpTextInputV3Leave(ti.res, f.res)
		}
	}
	s.c.fireTextInput()
}

// activeTextInputs are the enabled ones of the focused client.
func (s *Seat) activeTextInputs() []*TextInput {
	if s.kfocus == nil {
		return nil
	}
	var out []*TextInput
	for _, ti := range cs(s.kfocus.cl).textInputs {
		if ti.enabled && ti.entered != nil {
			out = append(out, ti)
		}
	}
	return out
}

// IMEActive reports whether a focused client has enabled text input, i.e.
// the viewer should route composed text through IMEPreedit/IMECommit.
func (c *Compositor) IMEActive() bool {
	var a bool
	c.Do(func() { a = len(c.seat.activeTextInputs()) > 0 })
	return a
}

// What an input method sends is sent to a client one step at a time, in the
// order it came, and the keys of the keyboard are in the same order. A text
// input client answers each step with a commit request of its own (it reports
// the new surrounding text and cursor), and the serial of a done event must be
// the number of those commits that the compositor has seen. A done event sent
// while an answer is on its way carries an old serial, and a client may then
// ignore what it says (the protocol only tells it not to change the state of
// the text input). So the next step waits until the client has answered and
// been quiet for a moment, or until a time limit passes, for a client that does
// not answer every step. Enter right after a commit must not overtake the text,
// so keys wait in the same queue.
//
// A composition that has not been sent when a newer one or a commit comes is
// replaced by it: the client would only see it for a moment. A commit is never
// merged with another, and nothing is reordered.
type imeOp struct {
	commit     bool
	text       string
	begin, end int32 // the cursor of a composition
}

// inStep is a step in the queue: one of the input method's, or a keyboard step.
type inStep struct {
	op  *imeOp
	key func()
}

// How long a client has to answer a step, and how long it must be quiet after
// its answer (variables, so that tests can shorten them).
var (
	imeAnswerWait = 80 * time.Millisecond
	imeQuiet      = 4 * time.Millisecond
)

// SetTextInputPacing sets how long the compositor waits for a text input
// client to answer a step of the input method, and how long it must be quiet
// after its answer. An answer wait of zero or less turns the waiting off: every
// step is sent at once, as before the queue (for tests that show what the
// queue is for). It applies to all compositors of the process.
func SetTextInputPacing(answerWait, quiet time.Duration) {
	imeAnswerWait, imeQuiet = answerWait, quiet
}

// IMEPreedit shows composition text in the focused client (cursorBegin and
// cursorEnd are byte offsets, -1 for no cursor). Empty text clears it.
func (c *Compositor) IMEPreedit(text string, cursorBegin, cursorEnd int32) {
	c.Post(func() { c.seat.imeEnqueue(imeOp{text: text, begin: cursorBegin, end: cursorEnd}) })
}

// IMECommit inserts finished text in the focused client.
func (c *Compositor) IMECommit(text string) {
	c.Post(func() { c.seat.imeEnqueue(imeOp{commit: true, text: text}) })
}

func (s *Seat) imeEnqueue(op imeOp) {
	if len(s.activeTextInputs()) == 0 && len(s.inq) == 0 {
		return // no text field: the text goes nowhere
	}
	if n := len(s.inq); n > 0 && s.inq[n-1].op != nil && !s.inq[n-1].op.commit {
		s.inq = s.inq[:n-1] // the composition behind it is not sent: this one replaces it
	}
	s.inq = append(s.inq, inStep{op: &op})
	s.pump()
}

// kbDefer runs a keyboard step after the steps of the input method that wait.
func (s *Seat) kbDefer(f func()) {
	if len(s.inq) > 0 || s.imeWaiting() {
		s.inq = append(s.inq, inStep{key: f})
		return
	}
	f()
}

// imeWaiting reports whether a client has not answered the last step yet.
func (s *Seat) imeWaiting() bool {
	if s.kfocus == nil {
		return false
	}
	for _, ti := range cs(s.kfocus.cl).textInputs {
		if ti.inflight {
			return true
		}
	}
	return false
}

// pump runs the steps in the queue until one has to wait for its answer.
func (s *Seat) pump() {
	c := s.c
	for len(s.inq) > 0 && !s.imeWaiting() {
		st := s.inq[0]
		s.inq = s.inq[1:]
		if st.key != nil {
			st.key()
			continue
		}
		tis := s.activeTextInputs()
		if len(tis) == 0 {
			c.cfg.Logf("text input: a step of the input method dropped: no text field is enabled")
			s.dropOps()
			continue
		}
		for _, ti := range tis {
			ti.send(*st.op)
			if ti.silent || imeAnswerWait <= 0 {
				continue
			}
			ti.inflight = true
			ti.waitFor = ti.commits
			c.cancelTimer(ti.timer)
			ti.timer = c.after(imeAnswerWait, ti.timedOut)
		}
	}
}

// dropOps ends the steps of the input method that wait: their text field is
// gone. The keys stay.
func (s *Seat) dropOps() {
	var keep []inStep
	n := 0
	for _, st := range s.inq {
		if st.key != nil {
			keep = append(keep, st)
		} else {
			n++
		}
	}
	if n > 0 {
		s.c.cfg.Logf("text input: %d steps of the input method dropped: the text field is gone", n)
	}
	s.inq = keep
	s.c.later(s.pump)
}

func (t *TextInput) send(op imeOp) {
	if op.commit {
		wl.ZwpTextInputV3PreeditString(t.res, "", 0, 0)
		wl.ZwpTextInputV3CommitString(t.res, op.text)
		wl.ZwpTextInputV3Done(t.res, t.commits)
		t.c.tiTracef("commit_string %q done(%d)", op.text, t.commits)
		return
	}
	wl.ZwpTextInputV3PreeditString(t.res, op.text, op.begin, op.end)
	wl.ZwpTextInputV3Done(t.res, t.commits)
	t.c.tiTracef("preedit %q done(%d)", op.text, t.commits)
}

// gotCommit runs when the client sends a commit request.
func (t *TextInput) gotCommit() {
	if !t.inflight || t.commits <= t.waitFor {
		return
	}
	t.answered = true
	// the answer may be several commits: wait until there are no more
	t.c.cancelTimer(t.timer)
	t.timer = t.c.after(imeQuiet, func() { t.inflight = false; t.c.seat.pump() })
}

// timedOut runs when the client did not answer in time.
func (t *TextInput) timedOut() {
	t.inflight = false
	if !t.answered {
		t.silent = true // a client that does not answer: do not wait for it again
	}
	t.c.tiTracef("no answer in %v", imeAnswerWait)
	t.c.seat.pump()
}

// gone ends the waiting for a text input that is disabled, left or destroyed.
func (t *TextInput) gone() {
	t.inflight = false
	t.c.cancelTimer(t.timer)
	t.timer = nil
	t.c.seat.dropOps()
}

// TextInputState is where the viewer should put its candidate window.
type TextInputState struct {
	Enabled    bool
	X, Y, W, H int // screen pixels; the cursor rectangle of the focused text field
}

// textInputState computes the current state on the compositor goroutine.
func (c *Compositor) textInputState() TextInputState {
	for _, ti := range c.seat.activeTextInputs() {
		ox, oy, ok := ti.entered.screenOrigin()
		if !ok {
			continue
		}
		r := TextInputState{Enabled: true, X: ox + ti.rectX, Y: oy + ti.rectY, W: ti.rectW, H: ti.rectH}
		return r
	}
	return TextInputState{}
}

func (c *Compositor) fireTextInput() {
	if c.tiHook == nil {
		return
	}
	st := c.textInputState()
	if st != c.tiLast {
		c.tiLast = st
		c.tiHook(st)
	}
}

// OnTextInput sets f to be called, on the compositor goroutine, when a text
// field gains or loses focus or moves its cursor rectangle. It is called once
// at once with the current state.
func (c *Compositor) OnTextInput(f func(TextInputState)) {
	c.Post(func() {
		c.tiHook = f
		c.tiLast = c.textInputState()
		if f != nil {
			f(c.tiLast)
		}
	})
}

// TextInputSurrounding is the text the focused client's active text field
// last reported around its cursor, and where the cursor is (a byte offset). It
// is for tests and diagnostics: it is the field's own account of what is in it.
func (c *Compositor) TextInputSurrounding() (text string, cursor int, ok bool) {
	c.Do(func() {
		if a := c.seat.activeTextInputs(); len(a) > 0 {
			text, cursor, ok = a[0].surrounding, int(a[0].cursor), true
		}
	})
	return
}

// TraceTextInput sets f to be called, on the compositor goroutine, with a line
// for each step of the text input protocol (for tests and diagnostics).
func (c *Compositor) TraceTextInput(f func(string)) { c.Post(func() { c.tiTrace = f }) }

func (c *Compositor) tiTracef(format string, a ...any) {
	if c.tiTrace != nil {
		c.tiTrace(fmt.Sprintf(format, a...))
	}
}
