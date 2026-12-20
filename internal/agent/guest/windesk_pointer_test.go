package guest

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"github.com/moriyoshi/wei/internal/agent/vdagent"
)

func TestPointerMovesAndClicks(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1280, h: 800}}
	var pad pointerPad
	steps := func(x, y int, b uint32) []pointerStep {
		f.pointerSteps = nil
		if err := pad.move(f, x, y, b); err != nil {
			t.Fatal(err)
		}
		return f.pointerSteps
	}
	if s := steps(10, 20, 0); len(s) != 0 || f.pointerAt != [2]int{10, 20} {
		t.Fatalf("%v %v", s, f.pointerAt)
	}
	if s := steps(10, 20, vdagent.ButtonLeft); !reflect.DeepEqual(s, []pointerStep{{Button: 1, Down: true}}) {
		t.Fatalf("%v", s)
	}
	if s := steps(11, 20, vdagent.ButtonLeft); len(s) != 0 { // held: a drag is moves only
		t.Fatalf("%v", s)
	}
	if s := steps(11, 20, 0); !reflect.DeepEqual(s, []pointerStep{{Button: 1}}) {
		t.Fatalf("%v", s)
	}
	if s := steps(11, 20, vdagent.ButtonRight|vdagent.ButtonMiddle); len(s) != 2 {
		t.Fatalf("%v", s)
	}
	steps(11, 20, 0)
	if s := steps(11, 20, vdagent.ButtonUp); !reflect.DeepEqual(s, []pointerStep{{Wheel: 1}}) {
		t.Fatalf("%v", s)
	}
	if s := steps(11, 20, vdagent.ButtonDown); !reflect.DeepEqual(s, []pointerStep{{Wheel: -1}}) {
		t.Fatalf("%v", s)
	}
	if s := steps(11, 20, 0); len(s) != 0 { // the wheel bit is not a held button
		t.Fatalf("%v", s)
	}
}

func TestPointerPastTheScreenIsItsEdge(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1280, h: 800}}
	var pad pointerPad
	if err := pad.move(f, 99999, 0, 0); err != nil {
		t.Fatal(err)
	}
	if f.pointerAt != [2]int{1279, 0} {
		t.Fatalf("%v", f.pointerAt)
	}
}

func TestPointerMessageRoundTripAndBounds(t *testing.T) {
	m := pointerMsg{X: 1279, Y: 719, Buttons: vdagent.ButtonLeft | vdagent.ButtonUp}
	b := encodePointer(m)
	if len(b) != pointerReqSize {
		t.Fatalf("%d bytes", len(b))
	}
	if got, err := decodePointer(b); err != nil || got != m {
		t.Fatalf("%v %v", got, err)
	}
	bad := map[string]pointerMsg{
		"x negative": {X: -1}, "y negative": {Y: -1}, "x too far": {X: maxPointerXY + 1}, "y too far": {Y: 1 << 30},
		"unknown button bit": {Buttons: 1 << 8}, "bit 0": {Buttons: 1}, "high bit": {Buttons: 1 << 31},
	}
	for name, m := range bad {
		if _, err := decodePointer(encodePointer(m)); !errors.Is(err, errBadPointerMsg) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := decodePointer(b[:15]); err == nil {
		t.Error("a short message")
	}
	b[0] ^= 1
	if _, err := decodePointer(b); err == nil {
		t.Error("a wrong magic")
	}
	if st, err := decodeAck(encodeAck(7)); err != nil || st != 7 {
		t.Fatalf("%d %v", st, err)
	}
	if _, err := decodeAck(make([]byte, pointerAckSize)); err == nil {
		t.Error("an answer without the magic")
	}
}

type statusError uint32

func (e statusError) Error() string  { return "denied" }
func (e statusError) Status() uint32 { return uint32(e) }

func TestPointerServeAnswersAndEndsOnABadMessage(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1280, h: 800}}
	var in, out bytes.Buffer
	in.Write(encodePointer(pointerMsg{X: 5, Y: 6, Buttons: vdagent.ButtonLeft}))
	f.pointerErr = nil
	in.Write(encodePointer(pointerMsg{X: 7, Y: 8}))
	in.Write(make([]byte, pointerReqSize)) // not a message
	in.Write(encodePointer(pointerMsg{X: 9, Y: 9}))
	err := pointerServe(&in, &out, f)
	if !errors.Is(err, errBadPointerMsg) {
		t.Fatalf("%v", err)
	}
	if out.Len() != 2*pointerAckSize {
		t.Fatalf("%d bytes answered: the bad message must be the last", out.Len())
	}
	if f.pointerAt != [2]int{7, 8} {
		t.Fatalf("%v: nothing after the bad message is done", f.pointerAt)
	}
	// A short message at the end of the input is not a message either.
	in.Reset()
	in.Write(encodePointer(pointerMsg{})[:5])
	if err := pointerServe(&in, io.Discard, f); err == nil {
		t.Fatal("half a message")
	}
}

func TestPointerServeSaysWhatWindowsSaid(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1280, h: 800}, pointerErr: statusError(5)}
	var in, out bytes.Buffer
	in.Write(encodePointer(pointerMsg{X: 1, Y: 1}))
	f.pointerErr = statusError(5)
	if err := pointerServe(&in, &out, f); err != nil {
		t.Fatal(err)
	}
	if st, _ := decodeAck(out.Bytes()); st != 5 {
		t.Fatalf("status %d", st)
	}
	out.Reset()
	f.pointerErr = errors.New("boom")
	in.Write(encodePointer(pointerMsg{X: 1, Y: 1}))
	if err := pointerServe(&in, &out, f); err != nil {
		t.Fatal(err)
	}
	if st, _ := decodeAck(out.Bytes()); st != statusRefused {
		t.Fatalf("status %d", st)
	}
}

// What the person saw: the pointer went to the helper of the user's session, which can't move it over an elevated
// window or the lock screen. The pointer must go to the input process and not to that helper.
func TestPointerGoesToTheInputProcessNotTheUserHelper(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 1280, h: 800}}
	h := helperLoop{newDeskModel(f)}
	in := &recordingPointer{}
	b := &sessionBackend{d: h, c: h, p: in}
	if err := b.Pointer(5, 6, vdagent.ButtonLeft); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in.got, []pointerMsg{{X: 5, Y: 6, Buttons: vdagent.ButtonLeft}}) {
		t.Fatalf("%v", in.got)
	}
	if f.pointerAt != [2]int{} || len(f.pointerSteps) != 0 {
		t.Fatalf("the user's helper moved the pointer: %v", f.pointerAt)
	}
	// And the helper has no such operation any more.
	if _, err := helperDo(newDeskModel(f), helperReq{Op: "pointer"}); err == nil {
		t.Fatal("the user's helper takes the pointer")
	}
}

type recordingPointer struct{ got []pointerMsg }

func (r *recordingPointer) Pointer(x, y int, b uint32) error {
	r.got = append(r.got, pointerMsg{x, y, b})
	return nil
}

// ---- the manager ----

type fakeInput struct {
	sid     uint32
	got     []pointerMsg
	dead    bool
	sendErr error
	closed  bool
}

func (p *fakeInput) send(m pointerMsg) error {
	if p.sendErr != nil {
		return p.sendErr
	}
	p.got = append(p.got, m)
	return nil
}
func (p *fakeInput) alive() bool { return !p.dead }
func (p *fakeInput) close()      { p.closed = true }

type inputRig struct {
	sid      uint32
	started  []*fakeInput
	startErr error
	now      time.Time
	m        *inputManager
}

func newInputRig() *inputRig {
	r := &inputRig{sid: 1, now: time.Unix(1000, 0)}
	r.m = newInputManager(func() uint32 { return r.sid }, func(sid uint32) (inputProc, error) {
		if r.startErr != nil {
			return nil, r.startErr
		}
		p := &fakeInput{sid: sid}
		r.started = append(r.started, p)
		return p, nil
	})
	r.m.now = func() time.Time { return r.now }
	return r
}

func TestInputProcessIsStartedInTheConsoleSessionAndReused(t *testing.T) {
	r := newInputRig()
	for i := 0; i < 3; i++ {
		if err := r.m.Pointer(i, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.started) != 1 || r.started[0].sid != 1 || len(r.started[0].got) != 3 {
		t.Fatalf("%d started", len(r.started))
	}
}

func TestInputProcessFollowsTheConsoleSession(t *testing.T) {
	r := newInputRig()
	r.m.Pointer(1, 1, 0)
	r.sid = 3 // somebody signed out and another session is on the console
	if err := r.m.Pointer(2, 2, 0); err != nil {
		t.Fatal(err)
	}
	if len(r.started) != 2 || !r.started[0].closed || r.started[1].sid != 3 || len(r.started[1].got) != 1 {
		t.Fatalf("%d started, first closed %v", len(r.started), r.started[0].closed)
	}
	r.sid = noSession
	if err := r.m.Pointer(3, 3, 0); !errors.Is(err, errNoConsoleSession) || !r.started[1].closed {
		t.Fatalf("%v", err)
	}
}

func TestInputProcessThatDiesIsStartedAgainAfterAWait(t *testing.T) {
	r := newInputRig()
	r.m.Pointer(1, 1, 0)
	r.started[0].dead = true
	if err := r.m.Pointer(2, 2, 0); !errors.Is(err, errInputBackoff) {
		t.Fatalf("%v: started again at once", err)
	}
	r.now = r.now.Add(inputBackoffMin + time.Millisecond)
	if err := r.m.Pointer(3, 3, 0); err != nil || len(r.started) != 2 {
		t.Fatalf("%v, %d started", err, len(r.started))
	}
	// A process that fails to answer is given up on, the same way.
	r.started[1].sendErr = io.ErrClosedPipe
	if err := r.m.Pointer(4, 4, 0); err == nil || !r.started[1].closed {
		t.Fatalf("%v", err)
	}
	if err := r.m.Pointer(4, 4, 0); !errors.Is(err, errInputBackoff) {
		t.Fatalf("%v", err)
	}
}

func TestInputStartFailuresBackOffUpToALimit(t *testing.T) {
	r := newInputRig()
	r.startErr = errors.New("no privilege")
	var waits []time.Duration
	for i := 0; i < 9; i++ {
		if err := r.m.Pointer(0, 0, 0); err == nil || errors.Is(err, errInputBackoff) {
			t.Fatalf("%d: %v", i, err)
		}
		waits = append(waits, r.m.notUntil.Sub(r.now))
		if err := r.m.Pointer(0, 0, 0); !errors.Is(err, errInputBackoff) {
			t.Fatalf("%v", err)
		}
		r.now = r.m.notUntil
	}
	if waits[0] != inputBackoffMin || waits[1] != 2*inputBackoffMin || waits[8] != inputBackoffMax {
		t.Fatalf("%v", waits)
	}
	r.startErr = nil
	if err := r.m.Pointer(0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if r.m.failures != 0 {
		t.Fatal("the count was not reset")
	}
}

func TestInputRefusalDoesNotRestartTheProcess(t *testing.T) {
	r := newInputRig()
	r.m.Pointer(1, 1, 0)
	r.started[0].sendErr = inputRefused{5}
	if err := r.m.Pointer(2, 2, 0); err == nil {
		t.Fatal("a refusal is an error")
	}
	if len(r.started) != 1 || r.started[0].closed {
		t.Fatal("the process was given up on")
	}
}

func TestInputManagerEndsWithTheAgent(t *testing.T) {
	r := newInputRig()
	r.m.Pointer(1, 1, 0)
	r.m.Close()
	if !r.started[0].closed {
		t.Fatal("the process was left running")
	}
	if err := r.m.Pointer(1, 1, 0); err == nil || len(r.started) != 1 {
		t.Fatal("started after Close")
	}
}

func TestPipeProcTalksToTheServer(t *testing.T) {
	f := &fakeSys{disp: &fakeDisplay{w: 640, h: 480}}
	inR, inW := io.Pipe()   // service to process
	outR, outW := io.Pipe() // process to service
	done := make(chan error, 1)
	go func() { done <- pointerServe(inR, outW, f) }()
	closed := false
	p := newPipeProc(outR, inW, time.Second, func() { closed = true; inW.Close() })
	if err := p.send(pointerMsg{X: 3, Y: 4, Buttons: vdagent.ButtonRight}); err != nil {
		t.Fatal(err)
	}
	if f.pointerAt != [2]int{3, 4} || len(f.pointerSteps) != 1 || f.pointerSteps[0].Button != 3 {
		t.Fatalf("%v %v", f.pointerAt, f.pointerSteps)
	}
	f.pointerErr = statusError(5)
	var refused inputRefused
	if err := p.send(pointerMsg{X: 1, Y: 1}); !errors.As(err, &refused) || refused.status != 5 || !p.alive() {
		t.Fatalf("%v", err)
	}
	p.close()
	if !closed || p.alive() {
		t.Fatal("not closed")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPipeProcGivesUpOnASilentProcess(t *testing.T) {
	inR, inW := io.Pipe()
	outR, _ := io.Pipe()
	go io.Copy(io.Discard, inR)
	p := newPipeProc(outR, inW, 50*time.Millisecond, nil)
	if err := p.send(pointerMsg{}); err == nil || p.alive() {
		t.Fatalf("%v", err)
	}
}
