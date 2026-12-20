package gossip

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
)

// The export repository (docs/gossip.md, "The shared mount"): a second bare repository, on the volume that the machines in mount mode have read-only,
// that holds the same refs as `/all.git` (`refs/gossip/<namespace>/...`) and the objects they need. The plugin alone writes it; the machines read it with
// their own Git (`git fetch /mnt/gossip/repo.git '+refs/gossip/*:refs/gossip/*'`), which is no more than they do with any remote, and can't write it
// (a read-only disk). Its `config` and `hooks` are the plugin's: `git init --template=` makes none of the second, and a machine can't change either.
//
// It is made from the authoritative repository with `git fetch` into the export's own object store: objects first (a pack is written under a name
// and moved into place whole), then the refs, each by a rename of a whole file, so a reader sees a ref whose objects are there, and never half of
// one. A fetch of several refs is not one instant for a reader (a reader may see one ref new and the next old), as it is not with any remote.

// Export keeps the export repository up to date.
type Export struct {
	// Repo is the authoritative repository; Dir is the export's folder (the mount), "" when the plugin has none.
	Repo *Repo
	Dir  string
	// NoMountCheck says that Dir is used when it exists, whether or not a volume is mounted there (the fake engine and tests: a container has the mount).
	NoMountCheck bool
	Log          *log.Logger
	// Debounce is how long an update waits for more of them to be asked for (500 ms when zero); Poll how often the loop looks at the mount and at
	// whether it is due (10 s); Every how long it goes without an update (5 minutes).
	Debounce, Poll, Every time.Duration

	kick chan struct{}

	mu       sync.Mutex // the state below
	updating sync.Mutex // one update at a time
	state    string
	refs     int
	at       time.Time
	lastErr  string
	updates  int
	wasReady bool
}

// NewExport makes the value for the folder dir ("" for a plugin that has no export).
func NewExport(repo *Repo, dir string) *Export {
	return &Export{Repo: repo, Dir: dir, kick: make(chan struct{}, 1)}
}

// Path is the export repository.
func (x *Export) Path() string { return filepath.Join(x.Dir, api.GossipExportRepo) }

// Ready says whether there is a place to export to: a folder that is a mount (the volume the machines have), or any folder when NoMountCheck says so.
func (x *Export) Ready() bool {
	if x == nil || x.Dir == "" {
		return false
	}
	if st, err := os.Stat(x.Dir); err != nil || !st.IsDir() {
		return false
	}
	return x.NoMountCheck || IsMount(x.Dir)
}

func (x *Export) logf(format string, a ...any) {
	if x.Log != nil {
		x.Log.Printf(format, a...)
	}
}

// Kick asks for an update soon (what changed is a push, an intake, a sync).
func (x *Export) Kick() {
	if x == nil {
		return
	}
	select {
	case x.kick <- struct{}{}:
	default:
	}
}

// Run is the loop that keeps the export up to date until ctx ends: an update soon after each Kick, one when the mount appears, one every few minutes.
func (x *Export) Run(ctx context.Context) {
	if x == nil {
		return
	}
	deb, poll, every := x.Debounce, x.Poll, x.Every
	if deb == 0 {
		deb = 500 * time.Millisecond
	}
	if poll == 0 {
		poll = 10 * time.Second
	}
	if every == 0 {
		every = 5 * time.Minute
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	var last time.Time
	for {
		due := false
		select {
		case <-ctx.Done():
			return
		case <-x.kick:
			due = true
			select { // let the burst that follows a push come in
			case <-time.After(deb):
			case <-ctx.Done():
				return
			}
		case <-t.C:
			ready := x.Ready()
			x.mu.Lock()
			fresh := ready && !x.wasReady
			x.mu.Unlock()
			due = ready && (fresh || time.Since(last) > every)
		}
		if !due || !x.Ready() {
			continue
		}
		last = time.Now()
		if err := x.Update(ctx); err != nil && ctx.Err() == nil {
			x.logf("the export repository was not updated: %s", CleanText(err.Error(), 300))
		}
	}
}

// Status says how the export stands.
func (x *Export) Status() api.GossipExport {
	if x == nil {
		return api.GossipExport{State: api.GossipExportOff}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.Ready() {
		return api.GossipExport{State: api.GossipExportOff}
	}
	st := api.GossipExport{State: api.GossipExportOK, Refs: x.refs, Error: x.lastErr}
	if x.lastErr != "" {
		st.State = api.GossipExportFailing
	}
	if !x.at.IsZero() {
		at := x.at
		st.UpdatedAt = &at
	}
	if x.state == "" && x.lastErr == "" {
		st.State = api.GossipExportOff
		st.Error = "not exported yet"
	}
	return st
}

// Updated says whether the export has been brought up to date at least once.
func (x *Export) Updated() bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	return !x.at.IsZero()
}

// Update brings the export repository to the authoritative one: made if there is none, then the refs and objects of every namespace, and the refs that
// are gone are removed.
func (x *Export) Update(ctx context.Context) (err error) {
	if !x.Ready() {
		return fmt.Errorf("there is no export volume mounted at %s", x.Dir)
	}
	x.updating.Lock()
	defer x.updating.Unlock()
	defer func() {
		x.mu.Lock()
		defer x.mu.Unlock()
		x.wasReady = true
		if err != nil {
			x.lastErr = CleanText(err.Error(), 300)
			return
		}
		x.lastErr, x.at, x.state = "", time.Now(), "ok"
	}()
	if kick, err := x.ensureRepo(ctx); err != nil {
		return err
	} else if kick {
		x.logf("the export repository was made at %s", x.Path())
	}
	e := Env{Dir: x.Path(), Local: true, Timeout: 5 * time.Minute}
	// A private notes source is not exported (the machines read the whole export): a negative refspec for each machine that has any, so that neither the
	// ref nor an object only it reaches is fetched. (Git's refspecs have one `*`, so the machine is in the pattern.) An update that can't tell is no update.
	hides, err := x.Repo.PrivateHides(ctx)
	if err != nil {
		return fmt.Errorf("listing the private notes: %w", err)
	}
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--prune", "--atomic", "--", x.Repo.Path(), "+refs/namespaces/*:refs/gossip/*"}
	for _, h := range hides {
		args = append(args, "^"+h+"*")
	}
	if _, err := x.Repo.run(ctx, e, nil, args...); err != nil {
		return fmt.Errorf("git fetch into the export: %w", err)
	}
	// A prune does not remove what a negative refspec leaves out: a source that became private after it was exported goes now.
	if stale, err := x.Repo.run(ctx, Env{Dir: x.Path()}, nil, "for-each-ref", "--format=%(refname)", "refs/gossip/*/refs/wip/private-notes/**"); err == nil {
		for _, ref := range strings.Split(string(stale), "\n") {
			if ref != "" {
				_, _ = x.Repo.run(ctx, Env{Dir: x.Path()}, nil, "update-ref", "-d", ref)
			}
		}
	}
	out, err := x.Repo.run(ctx, Env{Dir: x.Path()}, nil, "for-each-ref", "--format=%(refname)", "refs/gossip/")
	if err != nil {
		return fmt.Errorf("listing the export's refs: %w", err)
	}
	n := 0
	for _, l := range strings.Split(string(out), "\n") {
		if l != "" {
			n++
		}
	}
	x.mu.Lock()
	x.refs = n
	x.updates++
	due := x.updates%50 == 0
	x.mu.Unlock()
	if due {
		_ = x.Compact(ctx)
	}
	return nil
}

// ensureRepo makes the export repository and gives the volume's folder its reading permissions; made says that it did.
func (x *Export) ensureRepo(ctx context.Context) (made bool, err error) {
	if _, err := os.Stat(filepath.Join(x.Path(), "HEAD")); err == nil {
		return false, nil
	}
	// A leftover from a failed start (or a repository dropped here by something that is not this plugin) is removed: the folder is the plugin's.
	if _, err := os.Lstat(x.Path()); err == nil {
		if err := os.RemoveAll(x.Path()); err != nil {
			return false, err
		}
	}
	out, err := x.Repo.run(ctx, Env{Dir: x.Path()}, nil, "init", "--bare", "--quiet", "--template=", "--initial-branch=main", "--object-format=sha1")
	if err != nil {
		return false, fmt.Errorf("git init: %w: %s", err, firstLine(out))
	}
	return true, nil
}

// Compact packs the export and removes what nothing refers to any more (an hour after, so that a machine that is reading is not left without an object).
func (x *Export) Compact(ctx context.Context) error {
	if !x.Ready() || !x.Updated() {
		return nil
	}
	x.updating.Lock()
	defer x.updating.Unlock()
	_, err := x.Repo.run(ctx, Env{Dir: x.Path(), Timeout: 5 * time.Minute}, nil, "gc", "--quiet", "--prune=1.hour.ago")
	return err
}

// Size is the bytes the export takes.
func (x *Export) Size() int64 {
	if x == nil || x.Dir == "" {
		return 0
	}
	var n int64
	_ = filepath.WalkDir(x.Path(), func(_ string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// IsMount says whether path is a mount point of this process's mount namespace (/proc/self/mountinfo). Where there is no such file it says no.
func IsMount(path string) bool {
	path = filepath.Clean(path)
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) > 4 && unescapeMount(fs[4]) == path {
			return true
		}
	}
	return false
}

// unescapeMount undoes the octal escapes the kernel writes in mountinfo (\040 is a space).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var v int
			ok := true
			for _, c := range s[i+1 : i+4] {
				if c < '0' || c > '7' {
					ok = false
					break
				}
				v = v*8 + int(c-'0')
			}
			if ok {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
