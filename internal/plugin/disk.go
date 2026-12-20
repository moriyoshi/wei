package plugin

import (
	"context"
	"fmt"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/plugin/diskwatch"
)

// The soft disk limit of a third-party plugin on a pool that can't enforce one (.agents/docs/design/third-party-plugins.md, "As built: the
// soft-limit watchdog"). While such a plugin runs, a diskwatch.Watcher counts its folders on the host: the exact count says what it holds, and only
// an exact count over a folder's limit acts: the plugin goes to the state error, "over its disk limit", is stopped, and its data is kept.

// diskRT is the watch of one plugin.
type diskRT struct {
	w      *diskwatch.Watcher
	cancel context.CancelFunc
	done   chan struct{}
}

// diskRetry is how long the daemon waits before it looks again for folders that it could not find.
const diskRetry = time.Minute

// byteWords says a number of bytes to a person.
func byteWords(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// ensureDiskWatch starts the watch of a running third-party plugin on a pool that does not enforce its disk limits. It is called each time the plugin
// is seen answering, and does nothing when the watch is running, when the plugin is parked over its limit, or while it waits to look again.
func (s *Service) ensureDiskWatch(ctx context.Context, r *rt) {
	if r.p.Package == nil {
		return
	}
	s.mu.Lock()
	skip := r.dw != nil || r.over != nil || s.closed || s.now().Before(r.diskTry)
	base := s.base
	s.mu.Unlock()
	if skip || s.diskEnforced(ctx) {
		return
	}
	var disks []engine.PluginDisk
	var vols []Volume // the volumes that exist, in the order of disks
	for _, v := range r.m.Volumes {
		if pool, src, ok := s.o.Volumes.PluginVolume(r.env, r.m.VolumeName(v), r.m.Name); ok {
			disks = append(disks, engine.PluginDisk{Pool: pool, Source: src})
			vols = append(vols, v)
		}
	}
	folders, err := s.o.Engine.PluginFolders(ctx, r.env, r.m.Name, disks)
	if err != nil {
		s.diskUnavailable(r, err)
		return
	}
	cfg := diskwatch.Config{Folders: []diskwatch.Folder{{Name: "root", Path: folders.Root, Limit: int64(RootDiskMiB) << 20}}, GuessEvery: s.o.DiskGuessEvery}
	for i, d := range disks {
		if p, ok := folders.Volumes[d.Source]; ok {
			cfg.Folders = append(cfg.Folders, diskwatch.Folder{Name: vols[i].Name, Path: p, Limit: vols[i].QuotaBytes})
		}
	}
	pol := s.policy()
	cfg.MaxWatches, cfg.Budget = pol.MaxWatches, time.Duration(pol.DiskWalkSeconds)*time.Second
	if cfg.MaxWatches < 0 {
		cfg.MaxWatches = 0
	}
	root := folders.Root
	cfg.Used = func() (uint64, error) { return diskwatch.StatfsUsed(root) }
	cfg.OnStatus = func(st diskwatch.Status) { s.diskStatus(r, st) }
	cfg.OnOver = func(o diskwatch.Over, st diskwatch.Status) { s.diskOver(r, o, st) }
	w, err := diskwatch.New(cfg)
	if err != nil {
		s.diskUnavailable(r, err)
		return
	}
	if base == nil {
		base = context.Background()
	}
	wctx, cancel := context.WithCancel(base)
	d := &diskRT{w: w, cancel: cancel, done: make(chan struct{})}
	s.mu.Lock()
	if r.dw != nil || s.closed {
		s.mu.Unlock()
		cancel()
		w.Close()
		return
	}
	r.dw, r.diskNote, r.diskNoted = d, "", false
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		defer close(d.done)
		w.Run(wctx)
	}()
}

// diskUnavailable records that the daemon can't see the plugin's folders: the plugin runs, with no soft limit kept, and says so (once in the log and
// the change log; the status shows it as long as it is so). It looks again in a minute.
func (s *Service) diskUnavailable(r *rt, err error) {
	why := oneLine(err.Error(), 240)
	s.mu.Lock()
	first := !r.diskNoted
	r.diskNoted, r.diskNote = true, why
	r.diskTry = s.now().Add(diskRetry)
	s.mu.Unlock()
	if first {
		s.log.Warn("plugins: the daemon can't see the folders of a third-party plugin on a pool that does not enforce disk limits, so its disk limit is not kept", "environment", r.env, "plugin", r.m.Name, "error", err)
		s.note(r.env, "disk-limit", r.m.Name, "daemon", api.OutcomeFailed, "the soft disk limit is not kept: "+why)
	}
	s.notify()
}

// diskStatus is told that a count was made or the way of watching changed.
func (s *Service) diskStatus(r *rt, st diskwatch.Status) {
	s.mu.Lock()
	cp := st
	r.diskLast = &cp
	s.mu.Unlock()
	s.notify()
}

// diskOver is told, once, that an exact count found a folder over its limit: the plugin is parked, and the step that looks at it stops it.
func (s *Service) diskOver(r *rt, o diskwatch.Over, st diskwatch.Status) {
	s.mu.Lock()
	cp := st
	r.diskLast, r.over = &cp, &o
	s.mu.Unlock()
	s.notify()
	s.reconcileSoon(context.Background())
}

// overReason is the sentence of the state: which folder, how much it holds against its limit, and what happened to the plugin.
func overReason(o diskwatch.Over) string {
	what := "its volume " + fmt.Sprintf("%q", o.Folder)
	if o.Folder == "root" {
		what = "its container's root disk"
	}
	return cleanText(fmt.Sprintf("over its disk limit: %s holds %s, %s more than its limit of %s. It was stopped and its data kept; enable it again once there is room.",
		what, byteWords(o.Used), byteWords(o.By()), byteWords(o.Limit)), api.MaxPluginReason)
}

// diskParked stops a plugin whose exact count was over its limit (once), and keeps it in the state error. It reports whether the plugin is parked.
func (s *Service) diskParked(ctx context.Context, r *rt) bool {
	s.mu.Lock()
	over, done := r.over, r.overDone
	s.mu.Unlock()
	if over == nil {
		return false
	}
	if done {
		return true
	}
	s.stopDisk(r)
	_ = s.stopContainer(ctx, r)
	s.mu.Lock()
	runs := r.takeRunnersLocked()
	r.ready, r.running, r.jobID, r.jobStart = false, false, "", time.Time{}
	r.overDone = true
	s.mu.Unlock()
	for _, ru := range runs {
		ru.cancel()
		<-ru.done
	}
	reason := overReason(*over)
	s.setState(r, api.PluginError, reason)
	s.note(r.env, "over-disk-limit", r.m.Name, "daemon", api.OutcomeFailed, reason)
	return true
}

// stopDisk ends the watch of a plugin (its container is stopped, or it is parked, or it is off). The last status stays to be seen.
func (s *Service) stopDisk(r *rt) {
	s.mu.Lock()
	d := r.dw
	if d != nil {
		if st := d.w.Status(); st.Counts > 0 || st.Err != "" {
			r.diskLast = &st
		}
		r.dw = nil
	}
	s.mu.Unlock()
	if d != nil {
		d.cancel()
		<-d.done
	}
}

// diskView is the plugin's disk as people see it (under Service.mu), or nil.
func (s *Service) diskView(r *rt) *api.PluginDisk {
	var st *diskwatch.Status
	switch {
	case r.dw != nil:
		cur := r.dw.w.Status()
		st = &cur
	case r.diskLast != nil:
		st = r.diskLast
	case r.diskNote != "":
		return &api.PluginDisk{Watch: api.PluginDiskUnavailable, Note: r.diskNote, Folders: []api.PluginDiskFolder{}}
	default:
		return nil
	}
	v := &api.PluginDisk{Watch: st.Watch, Note: st.WatchWhy, LimitBytes: st.Limit, Folders: []api.PluginDiskFolder{}, Watches: st.Watches}
	if st.Err != "" {
		v.Note = cleanText(st.Err, 240)
	}
	if st.Counts > 0 {
		at, next := st.Counted, st.Next
		v.UsedBytes, v.GuessBytes, v.CountedAt, v.CountMS, v.Counts = st.Used, max(st.Guess, st.Used), &at, st.Took.Milliseconds(), st.Counts
		v.Entries, v.Dirs, v.Full, v.Incomplete, v.IncompleteWhy = st.Entries, st.Dirs, st.Full, st.Incomplete, st.Why
		if !next.IsZero() && r.dw != nil {
			v.NextCountAt = &next
		}
	}
	for _, f := range st.Folders {
		v.Folders = append(v.Folders, api.PluginDiskFolder{Name: f.Name, UsedBytes: f.Used, LimitBytes: f.Limit, Incomplete: f.Incomplete})
	}
	if st.Over != nil {
		v.Over = &api.PluginDiskOver{Folder: st.Over.Folder, UsedBytes: st.Over.Used, LimitBytes: st.Over.Limit, OverBytes: st.Over.By()}
	}
	return v
}
