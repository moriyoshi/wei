//go:build !windows

package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// What is pending a restart (docs/guest-agent.md; .agents/docs/design/box-lifecycle.md, "What pending restart is").
//
// A parameter whose `apply` is "restart" is pending when the file the machine holds for it is not what the running application was launched
// with. The agent decides that from files it already holds, so that nothing secret leaves the machine: it says NAMES, never a value or a
// hash. Two records in the lifecycle state directory (root only):
//
//   - configured.json: the SHA-256 of each restart parameter's file when the last hook that may put parameters into the application ended
//     (first_start, configure), or when the host said the files are in place (mode state). It is what the next launch will read.
//   - launch.json: the launcher's start (the boot and the unit's ActiveEnterTimestampMonotonic) and what the application that started then
//     was launched with, which is what `configured.json` said at that start.
//
// The launcher's start is observed by whoever looks first: the watch, a hook before it runs, a restart. A start that is not the recorded
// one is a launch, whoever made it (`systemctl restart`, a crash and the unit's own Restart=, a reboot, our restart), and the application
// now runs with what was configured. So a restart by anyone clears the pending state by itself. The application is pending when the files
// now differ from launch.json. A machine with no record (it was set up before this) is adopted as not pending.
//
// The hooks may run while the application runs, and may be killed or fail: configured.json is written only when a hook ends well. A launch
// that happens while a hook runs is taken as launched with the new values (it may be pending in fact; the cost is a restart that a
// person asks for, never a hidden one).

var (
	configuredFile = "configured.json"
	launchFile     = "launch.json"

	// The systemd questions, which the tests replace.
	unitStartKey = systemdUnitStartKey
	unitIsActive = systemdUnitActive
	unitRestart  = systemdUnitRestart
	// bootIDFile is where the kernel says which boot this is (a start key of a unit is meaningful within one boot).
	bootIDFile = "/proc/sys/kernel/random/boot_id"
)

// pendingTold is what the daemon was last told is pending, by a report of the watch or by the end of a hook, a restart or a state recording. The
// watch reports again when what it sees is not what the daemon was told: a hook that said "pending" and a restart that cleared it before the
// watch looked again would otherwise leave the daemon with a pending state that the watch, seeing nothing change, never takes back.
var (
	toldMu      sync.Mutex
	pendingTold []string
)

func noteTold(names []string) {
	toldMu.Lock()
	pendingTold = append([]string(nil), names...)
	toldMu.Unlock()
}

func toldPending() []string {
	toldMu.Lock()
	defer toldMu.Unlock()
	return append([]string(nil), pendingTold...)
}

// stateMu keeps the two records and the launcher's observation one at a time (the watch, a hook and a restart each look).
var stateMu sync.Mutex

type configuredRecord struct {
	At     time.Time         `json:"at"`
	Hashes map[string]string `json:"hashes"`
}

type launchRecord struct {
	Key    string            `json:"key"`
	Hashes map[string]string `json:"hashes"`
}

// pendingSpec is what the agent needs to decide: the launcher's unit, the names of the box's restart parameters and the volume with their files.
type pendingSpec struct {
	Unit   string
	Names  []string
	Params string
}

var unitNameRe = regexp.MustCompile(`^[A-Za-z0-9@:._-]{1,128}\.service$`)

// valid says whether the request names a unit and parameters the agent will look at, and says why not.
func (s pendingSpec) valid() error {
	if !unitNameRe.MatchString(s.Unit) {
		return fmt.Errorf("%q is not the name of a service unit", svcClip(s.Unit, 64))
	}
	if len(s.Names) > api.MaxPending {
		return fmt.Errorf("a box has at most %d parameters that need a restart", api.MaxPending)
	}
	for _, n := range s.Names {
		if !changedNameRe.MatchString(n) {
			return fmt.Errorf("%q is not a parameter name", svcClip(n, 40))
		}
	}
	if len(s.Names) > 0 {
		d := filepath.Clean(s.Params)
		if !filepath.IsAbs(d) || d == "/" {
			return errors.New("the parameters directory is not an absolute path")
		}
	}
	return nil
}

func (s pendingSpec) enabled() bool { return s.Unit != "" && len(s.Names) > 0 && s.Params != "" }

// hashesOf reads the files of the named parameters and hashes them. A parameter with no file (the volume is not there yet) has no entry.
func hashesOf(dir string, names []string) map[string]string {
	out := map[string]string{}
	for _, n := range names {
		f, err := os.Open(filepath.Join(dir, n))
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f, 64<<10))
		_ = f.Close()
		if err != nil {
			continue
		}
		sum := sha256.Sum256(b)
		out[n] = hex.EncodeToString(sum[:])
	}
	return out
}

func readState(name string, into any) bool {
	b, err := os.ReadFile(markPath(name))
	if err != nil {
		return false
	}
	return json.Unmarshal(b, into) == nil
}

func writeState(name string, v any) error {
	if err := os.MkdirAll(lifecycleStateDir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(lifecycleStateDir, "."+name+".*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), markPath(name))
}

// observeLocked notes a launch of the unit that nobody recorded: the application now runs with what was configured. The caller holds stateMu.
func observeLocked(ctx context.Context, s pendingSpec) {
	key, active := unitStartKey(ctx, s.Unit)
	if !active {
		return
	}
	var l launchRecord
	have := readState(launchFile, &l)
	if have && l.Key == key {
		return
	}
	var c configuredRecord
	var hashes map[string]string
	if readState(configuredFile, &c) {
		hashes = c.Hashes
	} else {
		hashes = hashesOf(s.Params, s.Names) // a machine with no record: adopted, nothing is pending
	}
	_ = writeState(launchFile, launchRecord{Key: key, Hashes: hashes})
}

// pendingLocked is the names (in the box's order) of the restart parameters whose files are not what the application was launched with.
func pendingLocked(s pendingSpec) []string {
	var l launchRecord
	if !readState(launchFile, &l) {
		return nil
	}
	cur := hashesOf(s.Params, s.Names)
	var out []string
	for _, n := range s.Names {
		c, ok := cur[n]
		if !ok {
			continue
		}
		if was, ok := l.Hashes[n]; ok && was != c {
			out = append(out, n)
		}
	}
	return out
}

// currentPending looks at the launcher and says what is pending. nil when the box says no restart parameters.
func currentPending(ctx context.Context, s pendingSpec) []string {
	if !s.enabled() {
		return nil
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	observeLocked(ctx, s)
	return pendingLocked(s)
}

// settleBefore is what a hook does before it runs: it takes in a launch that nobody noted, so that the configure that follows is not taken for
// what the application was launched with.
func settleBefore(ctx context.Context, s pendingSpec) {
	if !s.enabled() {
		return
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	observeLocked(ctx, s)
}

// recordConfigured says the parameter files in the machine are what the application's next launch reads (a hook that may put them into it ended
// well, or the host says so). With launched, the application is taken to run with them now: the first start launched it. It says what is pending.
func recordConfigured(ctx context.Context, s pendingSpec, launched bool) []string {
	if !s.enabled() {
		return nil
	}
	stateMu.Lock()
	defer stateMu.Unlock()
	cur := hashesOf(s.Params, s.Names)
	_ = writeState(configuredFile, configuredRecord{At: time.Now().UTC(), Hashes: cur})
	if launched {
		if key, active := unitStartKey(ctx, s.Unit); active {
			_ = writeState(launchFile, launchRecord{Key: key, Hashes: cur})
		} else {
			_ = os.Remove(markPath(launchFile)) // not running: the next start is a launch with what is configured now
		}
	}
	observeLocked(ctx, s)
	p := pendingLocked(s)
	noteTold(p)
	return p
}

// systemdUnitStartKey is a key that changes whenever the unit is started: the boot and the unit's ActiveEnterTimestampMonotonic. active is
// false when the unit is not active (stopped, failed, or no systemd).
func systemdUnitStartKey(ctx context.Context, unit string) (string, bool) {
	out, err := runCmd(ctx, 5*time.Second, "systemctl", "show", "-p", "ActiveState", "-p", "ActiveEnterTimestampMonotonic", unit)
	if err != nil {
		return "", false
	}
	var state, mono string
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		switch {
		case !ok:
		case k == "ActiveState":
			state = v
		case k == "ActiveEnterTimestampMonotonic":
			mono = v
		}
	}
	if state != "active" || mono == "" || mono == "0" {
		return "", false
	}
	boot, _ := os.ReadFile(bootIDFile)
	return strings.TrimSpace(string(boot)) + "/" + mono, true
}

func systemdUnitActive(ctx context.Context, unit string) bool {
	_, err := runCmd(ctx, 5*time.Second, "systemctl", "is-active", "--quiet", unit)
	return err == nil
}

func systemdUnitRestart(ctx context.Context, unit string) error {
	_, err := runCmd(ctx, 2*time.Minute, "systemctl", "restart", unit)
	return err
}

// --- The restart ------------------------------------------------------------------------------------------------------------------

// runRestart restarts the launcher and waits until the application answers again. The output is what a person watching `wei app restart`
// sees; the end says what is pending (nothing, after a restart that did its work).
func runRestart(ctx context.Context, r *api.LifecycleRestart, say func(api.LifecycleEvent) error, logf func(string, ...any)) {
	done := func(d api.LifecycleDone) { _ = say(api.LifecycleEvent{Done: &d}) }
	out := func(s string) { _ = say(api.LifecycleEvent{Out: svcClip(s, lifecycleMaxOutLine)}) }
	hookMu.Lock()
	defer hookMu.Unlock()
	spec := pendingSpec{Unit: r.Unit, Names: r.Restart, Params: r.ParametersDir}
	if err := spec.valid(); err != nil {
		done(api.LifecycleDone{Error: err.Error()})
		return
	}
	if !haveTool("systemctl") {
		done(api.LifecycleDone{Error: "restart is not available: the machine has no systemd (systemctl)"})
		return
	}
	timeout := time.Duration(min(max(r.TimeoutSeconds, 1), api.MaxRestartSeconds)) * time.Second
	ctx, cancel := context.WithTimeout(ctx, timeout+2*time.Minute)
	defer cancel()
	deadline := time.Now().Add(timeout)
	settleBefore(ctx, spec)
	out("Restarting " + r.Unit)
	if err := unitRestart(ctx, r.Unit); err != nil {
		done(api.LifecycleDone{Error: "the unit did not restart: " + svcClip(err.Error(), 300)})
		return
	}
	// The restart is a launch with what was configured: noted at once, so that a person who looks sees nothing pending.
	stateMu.Lock()
	if spec.enabled() {
		observeLocked(ctx, spec)
	}
	stateMu.Unlock()
	probe := newLifecycleProbe(&r.Ready)
	probe.booted = func() bool { return true }
	if r.Ready.Unit == "" {
		probe.ready.Unit = r.Unit
	}
	last := ""
	for {
		st := probe.state(ctx)
		if st.State == api.LifecycleStateReady {
			out("The application answers again")
			p := currentPending(ctx, spec)
			noteTold(p)
			done(api.LifecycleDone{OK: true, Pending: p})
			return
		}
		if line := st.State + ": " + st.Detail; line != last {
			out(line)
			last = line
		}
		if ctx.Err() != nil {
			done(api.LifecycleDone{Error: "the restart was stopped: " + svcClip(fmt.Sprint(context.Cause(ctx)), 100)})
			return
		}
		if !time.Now().Before(deadline) {
			done(api.LifecycleDone{Error: fmt.Sprintf("the application did not answer within %d seconds of the restart (%s)", int(timeout/time.Second), svcClip(st.Detail, 200))})
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(lifecycleRestartPoll):
		}
	}
}

// runState records the parameters of the machine as configured and says what is pending: the host's word that the files are in place for a
// box that has restart parameters and no configure hook.
func runState(ctx context.Context, r *api.LifecycleRestart, say func(api.LifecycleEvent) error) {
	done := func(d api.LifecycleDone) { _ = say(api.LifecycleEvent{Done: &d}) }
	hookMu.Lock()
	defer hookMu.Unlock()
	spec := pendingSpec{Unit: r.Unit, Names: r.Restart, Params: r.ParametersDir}
	if err := spec.valid(); err != nil {
		done(api.LifecycleDone{Error: err.Error()})
		return
	}
	settleBefore(ctx, spec)
	done(api.LifecycleDone{OK: true, Pending: recordConfigured(ctx, spec, false)})
}
