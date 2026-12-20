package vagrantcli

import (
	"fmt"
	"strings"
	"sync"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/client"
)

// renderer shows an operation's events the way Vagrant shows its progress:
// "==> web: step" lines, and "    web: output" lines for what provisioners
// print, each only when complete.
type renderer struct {
	ui *ui
	// keepColor lists provisioners ("machine/name") whose colours are kept.
	keepColor map[string]bool
	// onOutput, if set, sees every output line (for tests and for waiting).
	mu       sync.Mutex
	partial  map[string]string
	progress map[string]int
}

func newRenderer(u *ui, keepColor map[string]bool) *renderer {
	return &renderer{ui: u, keepColor: keepColor, partial: map[string]string{}, progress: map[string]int{}}
}

// Event shows one event.
func (r *renderer) Event(ev api.OperationEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	machine := string(ev.Machine)
	switch ev.Kind {
	case api.EventStep:
		r.flushMachine(machine)
		r.ui.Info(machine, cleanText(ev.Message, false))
	case api.EventProgress:
		key := machine + "|" + ev.Message
		pct := -1
		if ev.Percent != nil {
			pct = *ev.Percent
		}
		last, seen := r.progress[key]
		// the first report, then at most every quarter, and the end
		if !seen || (pct >= 0 && (pct/25 > last/25 || pct == 100 && last != 100)) || (pct < 0 && !seen) {
			r.progress[key] = max(pct, 0)
			if pct >= 0 {
				r.ui.Detail(machine, fmt.Sprintf("%s: %d%%", cleanText(ev.Message, false), pct), false)
			} else {
				r.ui.Detail(machine, cleanText(ev.Message, false), false)
			}
		}
	case api.EventOutput:
		key := machine + "|" + string(ev.Provisioner) + "|" + string(ev.Stream)
		r.addOutput(key, machine, string(ev.Provisioner), ev.Stream, ev.Data)
	}
	return nil
}

func (r *renderer) addOutput(key, machine, prov string, stream api.OutputStream, data []byte) {
	text := strings.ReplaceAll(r.partial[key]+string(data), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	keep := r.keepColor[machine+"/"+prov]
	for {
		i := strings.IndexByte(text, '\n')
		if i < 0 {
			break
		}
		r.ui.Detail(machine, cleanText(text[:i], keep), stream == api.StreamStderr)
		text = text[i+1:]
	}
	r.partial[key] = text
}

// flushMachine shows the unfinished lines of a machine, so that a new step
// doesn't appear in the middle of one.
func (r *renderer) flushMachine(machine string) {
	for key, text := range r.partial {
		if text == "" || !strings.HasPrefix(key, machine+"|") {
			continue
		}
		parts := strings.Split(key, "|")
		keep := r.keepColor[machine+"/"+parts[1]]
		r.ui.Detail(machine, cleanText(text, keep), parts[2] == string(api.StreamStderr))
		r.partial[key] = ""
	}
}

// Flush shows everything that is left.
func (r *renderer) Flush() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, text := range r.partial {
		if text == "" {
			continue
		}
		parts := strings.Split(key, "|")
		keep := r.keepColor[parts[0]+"/"+parts[1]]
		r.ui.Detail(parts[0], cleanText(text, keep), parts[2] == string(api.StreamStderr))
		r.partial[key] = ""
	}
}

// wait follows an operation to its end, showing its events. It returns the
// failure if the operation didn't succeed.
func (s *session) wait(op *client.Operation, rend *renderer) (api.Operation, error) {
	if rend == nil {
		rend = newRenderer(s.ui, nil)
	}
	s.sig.track(op.ID)
	defer s.sig.untrack(op.ID)
	final, err := op.Follow(s.ctx, rend.Event)
	rend.Flush()
	if err != nil {
		return final, err
	}
	switch final.Status {
	case api.OpSucceeded:
		return final, nil
	case api.OpCancelled:
		return final, &exitError{Code: 1, Msg: "The operation was cancelled."}
	}
	return final, &client.FailedError{Operation: final}
}

// run starts an operation with start, then waits for it.
func (s *session) runOp(start func() (*client.Operation, error), rend *renderer) (api.Operation, error) {
	s.sig.begin()
	op, err := start()
	if err != nil {
		s.sig.ended("")
		return api.Operation{}, err
	}
	s.sig.ended(op.ID)
	return s.wait(op, rend)
}
