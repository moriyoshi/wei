package provisioner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/moriyoshi/wei/api"
	agentapi "github.com/moriyoshi/wei/internal/agent/api"
	"github.com/moriyoshi/wei/internal/agent/host"
)

// Agent is the part of the guest agent the provisioners use.
type Agent interface {
	StartJob(ctx context.Context, id string, spec agentapi.JobSpec) (*agentapi.Job, error)
	Jobs(ctx context.Context) ([]agentapi.Job, error)
	CancelJob(ctx context.Context, id string, grace, wait time.Duration) (*agentapi.Job, error)
	RemoveJob(ctx context.Context, id string) error
	FollowJob(ctx context.Context, id string, opts host.FollowOptions, fn func(agentapi.JobEvent) error) (*agentapi.Job, error)
	PutFiles(ctx context.Context, q agentapi.FilesQuery, tarStream io.Reader) (*agentapi.FilesResult, error)
}

// Uploads opens stored uploads. The reader must support Seek: an upload is
// read once to classify it and once to send it.
type Uploads interface {
	Open(id string) (io.ReadSeekCloser, error)
}

// Output receives what a provisioner prints and says.
type Output interface {
	Step(message string)
	Write(provisioner string, stream api.OutputStream, data []byte)
}

// Runner runs provisioners on one machine.
type Runner struct {
	Agent   Agent
	Uploads Uploads
	// Shutdown reports that the daemon is stopping. A job is then left running
	// for the next daemon to reattach to; a cancelled operation stops it.
	Shutdown func() bool
}

// Task is one provisioner run.
type Task struct {
	Spec      api.ProvisionerSpec
	Machine   string
	Operation string
	// User is the SSH user, who runs non-privileged scripts and receives files.
	User string
	// Skip is how many masked bytes of each stream an earlier run of this
	// operation already delivered, so a resumed run doesn't repeat them.
	Skip map[api.OutputStream]int64
}

// Result is what a provisioner did.
type Result struct {
	Status   api.ProvStatus
	ExitCode *int
	// Reboot asks the engine to restart the machine now.
	Reboot bool
	Err    error
	// Jobs are the agent jobs the run used. Remove them with Cleanup once the
	// result is recorded: removing a finished job earlier would let a restarted
	// daemon, which no longer finds it, run the provisioner again.
	Jobs []string
}

// JobID derives the agent job ID of a provisioner (and a step of it, such as
// "install") from the operation, machine and provisioner. It is the same every
// time, which is what makes resuming and "never twice" possible. The part
// before the dash depends on the machine, provisioner and step alone, so a
// later operation can recognise a job an earlier one left running (see
// Runner.leftover).
func JobID(operation, machine, provisioner, step string) string {
	return jobKey(machine, provisioner, step) + hash(operation, machine, provisioner, step)
}

func jobKey(machine, provisioner, step string) string {
	return "p" + hash(machine, provisioner, step) + "-"
}

func hash(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(h[:12])
}

// cancelGrace and cancelWait bound how long a cancelled job gets to stop.
const (
	cancelGrace = 5 * time.Second
	cancelWait  = 15 * time.Second
)

// Run runs one provisioner and returns its result. The error is also set in
// the result; a failed script is a result, not a Go error from the agent.
func (r *Runner) Run(ctx context.Context, t Task, out Output) Result {
	name := string(t.Spec.Name())
	rs := &run{Runner: r, Task: t, name: name, out: out, skip: map[api.OutputStream]*int64{}}
	for _, s := range []api.OutputStream{api.StreamStdout, api.StreamStderr} {
		n := t.Skip[s]
		rs.skip[s] = &n
	}
	var res Result
	switch {
	case t.Spec.Shell != nil:
		res = rs.shell(ctx, t.Spec.Shell)
	case t.Spec.File != nil:
		res = rs.file(ctx, t.Spec.File)
	case t.Spec.Ansible != nil:
		res = rs.ansible(ctx, t.Spec.Ansible)
	default:
		res = Result{Status: api.ProvFailed, Err: errors.New("empty provisioner")}
	}
	res.Jobs = rs.jobs
	return res
}

// Cleanup removes finished jobs from the guest.
func (r *Runner) Cleanup(ctx context.Context, jobs []string) {
	for _, id := range jobs {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		_ = r.Agent.RemoveJob(c, id)
		cancel()
	}
}

// run is the state of one provisioner run. The skip counters are shared by its
// jobs: replaying a resumed run replays them in order, so the bytes to skip
// run across all of them.
type run struct {
	*Runner
	Task
	name string
	out  Output
	skip map[api.OutputStream]*int64
	jobs []string
}

func (r *run) shell(ctx context.Context, sh *api.ShellProvisioner) Result {
	spec := agentapi.JobSpec{Script: sh.Script, Args: sh.Args, Env: sh.Env, Interpreter: sh.Interpreter}
	if !sh.Privileged {
		spec.User = r.User
	}
	var secrets []string
	for _, k := range sh.SensitiveEnv {
		secrets = append(secrets, sh.Env[k])
	}
	res := r.job(ctx, "", spec, secrets)
	if res.Status == api.ProvSucceeded && sh.Reboot {
		res.Reboot = true
	}
	return res
}

// runJob starts (or reattaches to) a job, delivers its output and returns the
// outcome.
func (r *run) job(ctx context.Context, step string, spec agentapi.JobSpec, secrets []string) Result {
	name, out := r.name, r.out
	id := r.leftover(ctx, JobID(r.Operation, r.Machine, name, step))
	r.jobs = append(r.jobs, id)
	// Whatever the agent or the guest says may repeat a secret: an error
	// message that quotes a command line, say. Nothing from them reaches a
	// result or an event unmasked.
	maskErr := func(err error) error {
		m := NewMasker(secrets)
		return errors.New(string(append(m.Write([]byte(err.Error())), m.Flush()...)))
	}
	maskStr := func(s string) string { return maskErr(errors.New(s)).Error() }
	if _, err := r.Agent.StartJob(ctx, id, spec); err != nil {
		return r.interrupted(ctx, id, maskErr(fmt.Errorf("start %s: %w", name, err)))
	}
	sinks := map[string]*streamSink{}
	for _, s := range []api.OutputStream{api.StreamStdout, api.StreamStderr} {
		sinks[string(s)] = &streamSink{stream: s, masker: NewMasker(secrets), skip: r.skip[s], name: name, out: out}
	}
	job, err := r.Agent.FollowJob(ctx, id, host.FollowOptions{}, func(ev agentapi.JobEvent) error {
		switch ev.Stream {
		case agentapi.StreamStdout, agentapi.StreamStderr:
			sinks[ev.Stream].write(ev.Data)
		case agentapi.StreamTruncated:
			out.Step("Output of " + name + " is too long; the rest is dropped")
		}
		return nil
	})
	for _, k := range []string{agentapi.StreamStdout, agentapi.StreamStderr} {
		sinks[k].flush()
	}
	if err != nil {
		return r.interrupted(ctx, id, maskErr(fmt.Errorf("follow %s: %w", name, err)))
	}
	res := Result{ExitCode: job.ExitCode}
	switch job.State {
	case agentapi.JobSucceeded:
		res.Status = api.ProvSucceeded
	case agentapi.JobCanceled:
		res.Status, res.Err = api.ProvCancelled, errors.New("cancelled")
	case agentapi.JobLost:
		res.Status, res.Err = api.ProvFailed, fmt.Errorf("%s was interrupted because the machine restarted", name)
	default:
		res.Status = api.ProvFailed
		switch {
		case job.ExitCode != nil:
			res.Err = fmt.Errorf("provisioner %q failed with exit status %d", name, *job.ExitCode)
		case job.Signal != "":
			res.Err = fmt.Errorf("provisioner %q was killed by %s", name, job.Signal)
		default:
			res.Err = fmt.Errorf("provisioner %q failed: %s", name, maskStr(job.Error))
		}
	}
	return res
}

// leftover returns the job to use for id. A job another operation started for
// the same machine, provisioner and step and that is still running (its
// operation failed or was lost without stopping it) is reattached to rather
// than started beside, which would run the provisioner twice at once. The job
// of this very operation always wins, so a resumed run finds its own.
func (r *run) leftover(ctx context.Context, id string) string {
	jobs, err := r.Agent.Jobs(ctx)
	if err != nil {
		return id // an agent that can't list jobs gets the plain behaviour
	}
	prefix := id[:strings.IndexByte(id, '-')+1]
	other := ""
	for _, j := range jobs {
		switch {
		case j.ID == id:
			return id
		case other == "" && strings.HasPrefix(j.ID, prefix) && j.State == agentapi.JobRunning:
			other = j.ID
		}
	}
	if other == "" {
		return id
	}
	r.out.Step(fmt.Sprintf("Provisioner %s is still running from an earlier operation; following it instead of starting it again", r.name))
	return other
}

// interrupted handles a job we could no longer follow. If our context ended
// because the operation was cancelled, the job is stopped. If the daemon is
// shutting down it is left running for the next daemon, which finds it by ID.
func (r *run) interrupted(ctx context.Context, id string, err error) Result {
	if ctx.Err() == nil {
		return Result{Status: api.ProvFailed, Err: err}
	}
	if r.Shutdown != nil && r.Shutdown() {
		return Result{Status: api.ProvRunning, Err: ctx.Err()}
	}
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), cancelGrace+cancelWait+5*time.Second)
	defer cancel()
	_, _ = r.Agent.CancelJob(bg, id, cancelGrace, cancelWait)
	return Result{Status: api.ProvCancelled, Err: context.Cause(ctx)}
}

// streamSink masks, skips and delivers one output stream.
type streamSink struct {
	stream api.OutputStream
	masker *Masker
	skip   *int64
	name   string
	out    Output
}

func (s *streamSink) write(p []byte) { s.deliver(s.masker.Write(p)) }
func (s *streamSink) flush()         { s.deliver(s.masker.Flush()) }

func (s *streamSink) deliver(p []byte) {
	if *s.skip > 0 {
		n := min(int64(len(p)), *s.skip)
		p, *s.skip = p[n:], *s.skip-n
	}
	if len(p) > 0 {
		s.out.Write(s.name, s.stream, p)
	}
}

// --- file ---------------------------------------------------------------------------------

func (r *run) file(ctx context.Context, f *api.FileProvisioner) Result {
	name, out := r.name, r.out
	out.Step(fmt.Sprintf("Copying upload to %s", f.Destination))
	if err := r.PutUpload(ctx, string(f.Upload), string(f.Destination), r.User, false); err != nil {
		if ctx.Err() != nil {
			return Result{Status: api.ProvCancelled, Err: context.Cause(ctx)}
		}
		return Result{Status: api.ProvFailed, Err: fmt.Errorf("provisioner %q: %w", name, err)}
	}
	return Result{Status: api.ProvSucceeded}
}

// PutUpload sends a stored upload to the guest. contents unpacks a directory
// upload straight into dest instead of letting its top directory decide.
func (r *Runner) PutUpload(ctx context.Context, id, dest, user string, forceContents bool) error {
	f, err := r.Uploads.Open(id)
	if err != nil {
		return fmt.Errorf("open upload %s: %w", id, err)
	}
	defer f.Close()
	kind, contents, err := InspectTar(f)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if forceContents && kind == agentapi.KindFile {
		// The caller wants what is in the upload to go INTO dest, a directory
		// (ansible's provisioning path). A tar with one file is a file to the
		// agent, which writes it AS dest unless dest ends in a separator;
		// "contents" is ignored for a file. Older agents are as strict, so this
		// is said here: the agent then makes the directory and puts the file in.
		if !strings.HasSuffix(dest, "/") && !strings.HasSuffix(dest, `\`) {
			dest += "/"
		}
	}
	_, err = r.Agent.PutFiles(ctx, agentapi.FilesQuery{Dest: dest, User: user, Kind: kind, Contents: contents || forceContents}, f)
	return err
}

// --- ansible_local ---------------------------------------------------------------------------------

// installAnsible installs Ansible with the guest's package manager when it is
// missing. It is a fixed script: nothing from the spec is part of it.
const installAnsible = `set -e
command -v ansible-playbook >/dev/null 2>&1 && exit 0
if command -v apt-get >/dev/null 2>&1; then
  export DEBIAN_FRONTEND=noninteractive
  apt-get update
  apt-get install -y ansible
elif command -v dnf >/dev/null 2>&1; then
  dnf install -y ansible-core
elif command -v yum >/dev/null 2>&1; then
  yum install -y ansible
elif command -v apk >/dev/null 2>&1; then
  apk add --no-cache ansible
elif command -v zypper >/dev/null 2>&1; then
  zypper --non-interactive install ansible
elif command -v pacman >/dev/null 2>&1; then
  pacman -Sy --noconfirm ansible
else
  echo "no supported package manager found; install ansible in the image" >&2
  exit 1
fi
`

// DefaultProvisioningPath is where Vagrant's ansible_local looks for playbooks.
const DefaultProvisioningPath = "/vagrant"

func (r *run) ansible(ctx context.Context, a *api.AnsibleLocalProvisioner) Result {
	name, out := r.name, r.out
	dir := string(a.ProvisioningPath)
	if dir == "" {
		dir = DefaultProvisioningPath
	}
	if a.Upload != "" {
		out.Step("Copying playbook files to " + dir)
		if err := r.PutUpload(ctx, string(a.Upload), dir, "", true); err != nil {
			if ctx.Err() != nil {
				return Result{Status: api.ProvCancelled, Err: context.Cause(ctx)}
			}
			return Result{Status: api.ProvFailed, Err: fmt.Errorf("provisioner %q: %w", name, err)}
		}
	}
	if a.Install {
		out.Step("Making sure Ansible is installed")
		if res := r.job(ctx, "install", agentapi.JobSpec{Script: installAnsible}, nil); res.Status != api.ProvSucceeded {
			if res.Err != nil {
				res.Err = fmt.Errorf("installing ansible: %w", res.Err)
			}
			return res
		}
	}
	argv, err := AnsibleArgv(a)
	if err != nil {
		return Result{Status: api.ProvFailed, Err: fmt.Errorf("provisioner %q: %w", name, err)}
	}
	if a.GalaxyRoleFile != "" {
		out.Step("Installing Ansible roles")
		galaxy := agentapi.JobSpec{Argv: []string{"ansible-galaxy", "install", "-r", a.GalaxyRoleFile}, Dir: dir}
		if res := r.job(ctx, "galaxy", galaxy, nil); res.Status != api.ProvSucceeded {
			return res
		}
	}
	return r.job(ctx, "", agentapi.JobSpec{Argv: argv, Dir: dir, Env: map[string]string{"ANSIBLE_FORCE_COLOR": "0"}}, nil)
}

// AnsibleArgv builds the ansible-playbook command line as an argument list. It
// is never joined into a shell string.
func AnsibleArgv(a *api.AnsibleLocalProvisioner) ([]string, error) {
	if strings.HasPrefix(a.Playbook, "-") {
		return nil, errors.New("playbook must not start with a dash")
	}
	argv := []string{"ansible-playbook"}
	if a.InventoryPath != "" {
		argv = append(argv, "--inventory", a.InventoryPath)
	} else {
		argv = append(argv, "--inventory", "localhost,", "--connection", "local")
	}
	if a.Limit != "" {
		argv = append(argv, "--limit", a.Limit)
	}
	if len(a.Tags) > 0 {
		argv = append(argv, "--tags", strings.Join(a.Tags, ","))
	}
	if len(a.SkipTags) > 0 {
		argv = append(argv, "--skip-tags", strings.Join(a.SkipTags, ","))
	}
	if len(a.ExtraVars) > 0 {
		b, err := json.Marshal(a.ExtraVars)
		if err != nil {
			return nil, fmt.Errorf("extra_vars: %w", err)
		}
		argv = append(argv, "--extra-vars", string(b))
	}
	if a.Become {
		argv = append(argv, "--become")
	}
	argv = append(argv, a.RawArguments...)
	return append(argv, a.Playbook), nil
}
