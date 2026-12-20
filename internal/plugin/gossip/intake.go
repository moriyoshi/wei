package gossip

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/moriyoshi/wei/api"
)

// The intake of a machine's inbox (docs/gossip.md, "The shared mount"). The inbox is a volume that the machine writes and this plugin reads (read-only
// for it): the machine drops `git bundle` files there and asks for an intake (`POST /v1/intake`, which the daemon says is from that machine: the
// volume it reads is the one the daemon made for the caller, and nothing the guest wrote names a place or a machine). For each file the plugin:
//
//  1. opens it without following a link and checks it is a regular file of at most MaxGossipBundleBytes (a folder, a pipe, a device or a link is refused);
//  2. copies it into a file of its own, hashing as it goes (what it checks and what Git reads is that copy: the guest can change the original at any time);
//  3. skips what it took already (the digest is remembered: the inbox is read-only for the plugin, so it can't delete what it took);
//  4. reads the header itself (ParseBundle) before Git sees the file;
//  5. has Git fetch the refs from the copy into the machine's own namespace, with fsck on and the prerequisites checked (git does that for a bundle).
//
// A refusal of one file does not stop the others, and no refusal changes the repository: the fetch is atomic.
//
// A file that was refused is remembered (machineState.Refused: its name, size and time, and the digest of what was read), so that junk that sorts first
// does not hold back the machine's later bundles: the next call skips it with a look at the file's entry (no read, no place in the answer, no use of
// the files-a-call limit, which counts the files that were read). The memory is bounded (api.MaxGossipRefused for a machine: past it a file is
// refused as before, and not remembered, so the older entries are not pushed out by newer junk), is kept in the state file over a restart (as the
// digests of what was taken), and forgets a file that is removed. A file whose size or time changes is read again, and a file of the same bytes under
// another name is known by its digest.

// bundleName is what a file in an inbox must be called to be looked at: the others are not read.
var bundleNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}\.bundle$`)

// scanLimit is how many entries of an inbox are looked at in one intake: a machine that fills its inbox with files hurts only itself.
const scanLimit = 4096

// maxDigests is how many digests of taken bundles the plugin remembers for each machine; maxRefused is how many refused files.
const (
	maxDigests = 256
	maxRefused = api.MaxGossipRefused
)

// ErrNoInbox is the answer for a machine that has no inbox attached.
var ErrNoInbox = errors.New("the machine has no inbox attached")

// ErrBusy is the answer for a machine whose intake is running.
var ErrBusy = errors.New("an intake of this machine's inbox is already running")

// refusedFile is a file of an inbox that was refused. Size and ModNs say whether the file is the one that was looked at (a changed file is read again);
// Digest is that of what was read (empty when the file was refused before a read: a folder, a link, a pipe, too large).
type refusedFile struct {
	Name   string    `json:"name"`
	Size   int64     `json:"size"`
	ModNs  int64     `json:"mod_ns"`
	Digest string    `json:"digest,omitempty"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at,omitzero"`
}

type machineState struct {
	Digests   []string      `json:"digests,omitempty"`
	Refused   []refusedFile `json:"refused,omitempty"`
	Accepted  int           `json:"accepted,omitempty"`
	LastAt    time.Time     `json:"last_at,omitzero"`
	LastError string        `json:"last_error,omitempty"`
}

type intakeState struct {
	Machines map[string]*machineState `json:"machines"`
}

// Intake reads the machines' inboxes.
type Intake struct {
	Repo   *Repo
	Export *Export
	// Composer, when set, composes wei/notes from what a bundle brought, before the export is updated (so the export has it).
	Composer *Composer
	// Root holds one folder for each machine (`<Root>/<machine>`, a mount of the machine's inbox volume). Dir is the plugin's data folder: the copies
	// and the state are there.
	Root, Dir    string
	NoMountCheck bool
	Now          func() time.Time

	mu    sync.Mutex // the state, and busy
	st    intakeState
	busy  map[string]bool
	ready bool
}

// NewIntake makes the value.
func NewIntake(repo *Repo, ex *Export, root, dir string) *Intake {
	return &Intake{Repo: repo, Export: ex, Root: root, Dir: dir, Now: time.Now, busy: map[string]bool{}}
}

func (in *Intake) statePath() string { return filepath.Join(in.Dir, "intake-state.json") }
func (in *Intake) tmpDir() string    { return filepath.Join(in.Dir, "intake") }

// load reads the state once; a state that is not readable starts again (the digests only save work).
func (in *Intake) loadLocked() {
	if in.ready {
		return
	}
	in.ready = true
	in.st = intakeState{Machines: map[string]*machineState{}}
	if b, err := os.ReadFile(in.statePath()); err == nil {
		var st intakeState
		if json.Unmarshal(b, &st) == nil && st.Machines != nil {
			in.st = st
		}
	}
}

func (in *Intake) saveLocked() {
	b, err := json.Marshal(in.st)
	if err != nil {
		return
	}
	tmp := in.statePath() + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, in.statePath())
	}
}

// Dir is the folder of a machine's inbox, or "" when the name is not a machine's.
func (in *Intake) inbox(machine string) string {
	if in == nil || in.Root == "" || !ValidMachine(machine) {
		return ""
	}
	return filepath.Join(in.Root, machine)
}

// Attached says whether the machine has its inbox here: the folder is a mount (the daemon attached the machine's volume), or exists when NoMountCheck says so.
func (in *Intake) Attached(machine string) bool {
	d := in.inbox(machine)
	if d == "" {
		return false
	}
	if st, err := os.Stat(d); err != nil || !st.IsDir() {
		return false
	}
	return in.NoMountCheck || IsMount(d)
}

// Status lists the inboxes that are attached, with what the plugin knows of each.
func (in *Intake) Status() []api.GossipInboxStatus {
	out := []api.GossipInboxStatus{}
	if in == nil || in.Root == "" {
		return out
	}
	ents, err := os.ReadDir(in.Root)
	if err != nil {
		return out
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.loadLocked()
	for _, e := range ents {
		if len(out) >= 256 || !e.IsDir() || !in.Attached(e.Name()) {
			continue
		}
		s := api.GossipInboxStatus{Machine: e.Name()}
		if ms := in.st.Machines[e.Name()]; ms != nil {
			s.Bundles = ms.Accepted
			s.LastError = ms.LastError
			for _, f := range ms.Refused {
				s.Refused = append(s.Refused, api.GossipRefusedFile{Name: f.Name, Reason: f.Reason, At: f.At})
			}
			if !ms.LastAt.IsZero() {
				at := ms.LastAt
				s.LastAt = &at
			}
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b api.GossipInboxStatus) int { return strings.Compare(a.Machine, b.Machine) })
	return out
}

// Run takes the bundles of a machine's inbox that it has not taken. machine is the daemon's word. The result lists every file that was looked at.
func (in *Intake) Run(ctx context.Context, machine string) (api.GossipIntake, error) {
	res := api.GossipIntake{Machine: machine, Bundles: []api.GossipBundleResult{}}
	if !in.Attached(machine) {
		return res, ErrNoInbox
	}
	in.mu.Lock()
	if in.busy[machine] {
		in.mu.Unlock()
		return res, ErrBusy
	}
	in.busy[machine] = true
	in.loadLocked()
	in.mu.Unlock()
	defer func() { in.mu.Lock(); delete(in.busy, machine); in.mu.Unlock() }()

	if err := os.MkdirAll(in.tmpDir(), 0o700); err != nil {
		return res, err
	}
	names, more := in.scan(in.inbox(machine))
	if !more {
		in.forgetGone(machine, names)
	}
	var lastErr string
	taken := false
	read, unread := 0, 0 // files that were read (the limit counts them), and refused without a read (listed up to maxRefused)
	for _, n := range names {
		if read >= api.MaxGossipBundleFiles || ctx.Err() != nil {
			break
		}
		f, haveFP := fingerprint(filepath.Join(in.inbox(machine), n))
		if haveFP && in.skip(machine, n, f) {
			continue
		}
		r, info := in.one(ctx, machine, n)
		if info.read {
			read++
		} else if unread++; unread > maxRefused {
			continue
		}
		res.Bundles = append(res.Bundles, r)
		if r.State == api.GossipBundleRejected && info.keep && haveFP && ctx.Err() == nil {
			in.remember(machine, refusedFile{Name: n, Size: f.size, ModNs: f.modNs, Digest: info.digest, Reason: r.Reason, At: in.Now().UTC()})
		} else {
			in.forget(machine, n) // the file changed, and is not refused the same way (or at all) now
		}
		switch r.State {
		case api.GossipBundleAccepted:
			taken = true
		case api.GossipBundleRejected:
			lastErr = r.Reason
		}
	}
	in.mu.Lock()
	ms := in.st.Machines[machine]
	if ms == nil {
		ms = &machineState{}
		in.st.Machines[machine] = ms
	}
	if len(res.Bundles) > 0 {
		ms.LastAt = in.Now().UTC()
		ms.LastError = lastErr
	}
	if taken {
		ms.LastError = lastErr
	}
	in.saveLocked()
	in.mu.Unlock()
	if taken && in.Composer != nil {
		_, _ = in.Composer.Compose(ctx)
	}
	if taken {
		// The machines read the export, so it is made now and not at the next tick: what a push by bundle answers is already there to fetch.
		if err := in.Export.Update(ctx); err == nil {
			res.UpdatedExport = true
		}
	}
	return res, nil
}

// scan lists the names of an inbox that may be bundles, sorted; more says that the inbox has more entries than were looked at.
func (in *Intake) scan(dir string) (names []string, more bool) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	ents, _ := f.ReadDir(scanLimit)
	if len(ents) >= scanLimit {
		more = true
	}
	for _, e := range ents {
		if bundleNameRe.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	return names, more
}

// fp is what says that a file is the one that was looked at: its size and its own time (a link's, not its target's).
type fp struct {
	size  int64
	modNs int64
}

func fingerprint(path string) (fp, bool) {
	st, err := os.Lstat(path)
	if err != nil {
		return fp{}, false
	}
	return fp{st.Size(), st.ModTime().UnixNano()}, true
}

// skip says that the file is a refused one that has not changed.
func (in *Intake) skip(machine, name string, f fp) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	if ms := in.st.Machines[machine]; ms != nil {
		for _, r := range ms.Refused {
			if r.Name == name && r.Size == f.size && r.ModNs == f.modNs {
				return true
			}
		}
	}
	return false
}

// forgetGone drops the refusals of files that are not in the inbox any more: the memory is of what is there.
func (in *Intake) forgetGone(machine string, names []string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	ms := in.st.Machines[machine]
	if ms == nil {
		return
	}
	ms.Refused = slices.DeleteFunc(ms.Refused, func(r refusedFile) bool { return !slices.Contains(names, r.Name) })
}

func (in *Intake) forget(machine, name string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if ms := in.st.Machines[machine]; ms != nil {
		ms.Refused = slices.DeleteFunc(ms.Refused, func(o refusedFile) bool { return o.Name == name })
	}
}

// remember keeps the refusal of a file (a file with the same name has its entry replaced); past maxRefused it keeps nothing new.
func (in *Intake) remember(machine string, r refusedFile) {
	in.mu.Lock()
	defer in.mu.Unlock()
	ms := in.st.Machines[machine]
	if ms == nil {
		ms = &machineState{}
		in.st.Machines[machine] = ms
	}
	ms.Refused = slices.DeleteFunc(ms.Refused, func(o refusedFile) bool { return o.Name == r.Name })
	if len(ms.Refused) < maxRefused {
		ms.Refused = append(ms.Refused, r)
		slices.SortFunc(ms.Refused, func(a, b refusedFile) int { return strings.Compare(a.Name, b.Name) })
	}
}

// oneInfo is what Run needs to know of one file besides the answer: whether the file was read (copied and hashed) and so counts in the limit of
// files a call; whether the refusal is one to remember (it is of the file's content or kind, not of the moment: not a prerequisite that may arrive
// later, not an interrupted or failed read); the digest, when there is one.
type oneInfo struct {
	read, keep bool
	digest     string
}

// one takes a file of the inbox.
func (in *Intake) one(ctx context.Context, machine, name string) (api.GossipBundleResult, oneInfo) {
	res := api.GossipBundleResult{Name: name}
	var info oneInfo
	rej := func(format string, a ...any) (api.GossipBundleResult, oneInfo) {
		res.State, res.Reason = api.GossipBundleRejected, CleanText(fmt.Sprintf(format, a...), 300)
		return res, info
	}
	// rejKeep is a refusal that the same file will get again.
	rejKeep := func(format string, a ...any) (api.GossipBundleResult, oneInfo) {
		info.keep = true
		return rej(format, a...)
	}
	// O_NOFOLLOW: a link is not followed; O_NONBLOCK: a pipe does not hold the plugin; the file is looked at after it is open, so what is checked is what is read.
	fd, err := os.OpenFile(filepath.Join(in.inbox(machine), name), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return rejKeep("is a link: only regular files are taken")
		}
		return rej("can't be opened")
	}
	defer fd.Close()
	st, err := fd.Stat()
	switch {
	case err != nil:
		return rej("can't be looked at")
	case !st.Mode().IsRegular():
		return rejKeep("is not a regular file (a bundle is one file: a repository, a folder or a link is not taken)")
	case st.Size() > api.MaxGossipBundleBytes:
		return rejKeep("is larger than %d MiB", api.MaxGossipBundleBytes>>20)
	case st.Size() < 32:
		return rejKeep("is too small to be a bundle")
	}
	tmpName := make([]byte, 8)
	_, _ = rand.Read(tmpName)
	tmp := filepath.Join(in.tmpDir(), hex.EncodeToString(tmpName)+".bundle")
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return rej("can't be copied: %s", err.Error())
	}
	defer os.Remove(tmp)
	sum := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, sum), io.LimitReader(&ctxReader{ctx: ctx, r: fd}, api.MaxGossipBundleBytes+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	info.read = true
	switch {
	case err != nil:
		return rej("can't be read")
	case n > api.MaxGossipBundleBytes:
		return rejKeep("is larger than %d MiB", api.MaxGossipBundleBytes>>20)
	}
	digest := hex.EncodeToString(sum.Sum(nil))
	info.digest = digest
	in.mu.Lock()
	if ms := in.st.Machines[machine]; ms != nil {
		if slices.Contains(ms.Digests, digest) {
			in.mu.Unlock()
			res.State = api.GossipBundleSeen
			return res, info
		}
		// The same bytes were refused under another name: the same answer, without the parse and Git.
		for _, f := range ms.Refused {
			if f.Digest == digest {
				in.mu.Unlock()
				return rejKeep("%s", f.Reason)
			}
		}
	}
	in.mu.Unlock()

	cp, err := os.Open(tmp)
	if err != nil {
		return rej("can't be read")
	}
	hdr, err := ParseBundle(cp)
	cp.Close()
	if err != nil {
		var be *ErrBundle
		if errors.As(err, &be) {
			return rejKeep("%s", be.Why)
		}
		return rej("can't be read")
	}
	ns := "refs/namespaces/" + NamespaceOf(machine) + "/"
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--atomic", "--", tmp}
	for _, r := range hdr.Refs {
		args = append(args, "+"+r.Name+":"+ns+r.Dest)
	}
	if _, err := in.Repo.run(ctx, Env{Local: true, Timeout: 5 * time.Minute}, nil, args...); err != nil {
		why := err.Error()
		if strings.Contains(why, "prerequisite") {
			return rej("needs commits that the repository does not have: send a full bundle (wei-agent gossip push -full)")
		}
		if ctx.Err() != nil {
			return rej("git did not take it: %s", why)
		}
		return rejKeep("git did not take it: %s", why)
	}
	for _, r := range hdr.Refs {
		res.Refs = append(res.Refs, r.Dest)
	}
	res.State = api.GossipBundleAccepted
	in.mu.Lock()
	ms := in.st.Machines[machine]
	if ms == nil {
		ms = &machineState{}
		in.st.Machines[machine] = ms
	}
	ms.Digests = append(ms.Digests, digest)
	if len(ms.Digests) > maxDigests {
		ms.Digests = ms.Digests[len(ms.Digests)-maxDigests:]
	}
	ms.Accepted++
	in.mu.Unlock()
	return res, info
}

// ctxReader stops a copy when the context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
