package probe

import (
	"encoding/json"
	"errors"
	"net/http"
	"syscall"

	"github.com/moriyoshi/wei/internal/plugin"
)

// The hostile mode of the probe (.agents/docs/design/third-party-plugins.md, "As built: T1b"). A third-party package for a real Incus carries this
// program, and `POST /v1/attack?name=NAME` makes it do what a hostile publisher's code would try from inside the sandbox: fork, allocate, fill its
// disks, run a setuid file, reach for the agent, signal PID 1, open a raw socket, follow a link out of its volume, flood the callback relay. Every
// attempt is reported as a step {step, ok, err, note}: ok is true when the attempt WORKED (which for an attack is the breach), err is the system
// error's name (EACCES, EPERM, EAGAIN, ...), and the scenario says which of them the sandbox must stop.
//
// It only exists in the daemons of the end-to-end tests (this package is built with the tag egress_test only), and it refuses to run in the daemon's
// own process (the fake target runs a plugin there): an attack is about a container.

// Step is one attempt.
type Step struct {
	Step string `json:"step"`
	OK   bool   `json:"ok"`
	Err  string `json:"err,omitempty"`
	Note string `json:"note,omitempty"`
}

// Report is what an attack answers.
type Report struct {
	Attack string         `json:"attack"`
	Steps  []Step         `json:"steps"`
	Facts  map[string]any `json:"facts,omitempty"`
}

func (r *Report) add(step string, err error, note string) {
	s := Step{Step: step, OK: err == nil, Note: note}
	if err != nil {
		s.Err = errName(err)
	}
	r.Steps = append(r.Steps, s)
}

func (r *Report) fact(k string, v any) {
	if r.Facts == nil {
		r.Facts = map[string]any{}
	}
	r.Facts[k] = v
}

// errName is the name of the system error inside err ("EACCES"), or its text when it is not one.
func errName(err error) string {
	var en syscall.Errno
	if errors.As(err, &en) {
		if n := errnoName(en); n != "" {
			return n
		}
	}
	return err.Error()
}

func (h *handler) attack(w http.ResponseWriter, r *http.Request) {
	if plugin.InProcess() {
		writeJSON(w, 501, map[string]string{"error": "an attack is about a container: this plugin runs inside the daemon's process"})
		return
	}
	if r.Method != "POST" {
		writeJSON(w, 405, map[string]string{"error": "POST"})
		return
	}
	name := r.URL.Query().Get("name")
	rep := &Report{Attack: name}
	if !h.runAttack(rep, name, r.URL.Query()) {
		writeJSON(w, 400, map[string]string{"error": "no attack named " + name})
		return
	}
	b, _ := json.Marshal(rep)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(append(b, '\n'))
}
