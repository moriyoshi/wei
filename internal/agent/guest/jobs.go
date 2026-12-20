package guest

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

type jobManager struct {
	dir    string // <state>/jobs
	runner func(jobDir string) *exec.Cmd
	log    logger

	retain      time.Duration
	maxFinished int

	mu    sync.Mutex
	locks map[string]*sync.Mutex // per job ID, serialises creation
}

type logger interface {
	Printf(format string, args ...any)
}

func newJobManager(dir string, runner func(string) *exec.Cmd, log logger, retain time.Duration, maxFinished int) (*jobManager, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &jobManager{dir: dir, runner: runner, log: log, retain: retain, maxFinished: maxFinished, locks: map[string]*sync.Mutex{}}, nil
}

func (m *jobManager) jobDir(id string) string { return filepath.Join(m.dir, id) }

func (m *jobManager) lock(id string) func() {
	m.mu.Lock()
	l := m.locks[id]
	if l == nil {
		l = &sync.Mutex{}
		m.locks[id] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

var (
	errNotFound = errors.New("job not found")
	errConflict = errors.New("job exists with a different spec")
	errRunning  = errors.New("job is still running")
)

// start creates the job unless one with this ID already exists. A repeated
// start with the same spec returns the existing job, which is what makes the
// supervisor's retries after a lost connection safe.
func (m *jobManager) start(id string, spec *api.JobSpec) (job *api.Job, created bool, err error) {
	if !api.ValidJobID(id) {
		return nil, false, badf("invalid job id")
	}
	if err := spec.Validate(); err != nil {
		return nil, false, badf("%v", err)
	}
	if err := checkJobSpecHere(spec); err != nil {
		return nil, false, err
	}
	unlock := m.lock(id)
	defer unlock()

	dir := m.jobDir(id)
	hash := specHash(spec)
	var meta jobMeta
	if err := readJSONFile(filepath.Join(dir, fileJobMeta), &meta); err == nil {
		if meta.SpecSHA != hash {
			return nil, false, errConflict
		}
		j, err := m.get(id)
		return j, false, err
	}
	// A directory without job.json is the debris of an interrupted start.
	os.RemoveAll(dir)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, false, err
	}
	meta = jobMeta{Format: jobFormat, ID: id, SpecSHA: hash, Created: time.Now().UTC(), User: spec.User}
	if err := writeJSONFile(filepath.Join(dir, fileSpec), spec, 0o600); err != nil {
		return nil, false, err
	}
	// job.json goes last: its presence marks a complete creation.
	if err := writeJSONFile(filepath.Join(dir, fileJobMeta), &meta, 0o600); err != nil {
		return nil, false, err
	}

	logf, err := os.OpenFile(filepath.Join(dir, fileRunner), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, false, err
	}
	defer logf.Close()
	cmd, err := startRunner(m.runner, dir, logf)
	if err != nil {
		m.markFailed(dir, &meta, fmt.Sprintf("start runner: %v", err))
		j, _ := m.get(id)
		return j, true, nil
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()

	// Wait for the runner to announce itself so the reply is a real status.
	deadline := time.Now().Add(10 * time.Second)
announce:
	for time.Now().Before(deadline) {
		if _, err := readStatus(dir); err == nil {
			break
		}
		select {
		case <-exited:
			if _, err := readStatus(dir); err != nil {
				msg, _ := os.ReadFile(filepath.Join(dir, fileRunner))
				m.markFailed(dir, &meta, "runner exited before starting: "+strings.TrimSpace(string(msg)))
			}
			break announce
		case <-time.After(10 * time.Millisecond):
		}
	}
	j, err := m.get(id)
	return j, true, err
}

func (m *jobManager) markFailed(dir string, meta *jobMeta, msg string) {
	st := jobStatus{Format: jobFormat}
	st.ID = meta.ID
	st.User = meta.User
	st.Created = meta.Created
	st.State = api.JobFailed
	st.Error = msg
	st.Finished = time.Now().UTC()
	_ = writeJSONFile(filepath.Join(dir, fileStatus), &st, 0o600)
	os.Remove(filepath.Join(dir, fileSpec))
}

// status loads a job's current status, converting a dead runner into `lost`.
func (m *jobManager) status(id string) (*jobStatus, error) {
	if !api.ValidJobID(id) {
		return nil, errNotFound
	}
	dir := m.jobDir(id)
	var meta jobMeta
	if err := readJSONFile(filepath.Join(dir, fileJobMeta), &meta); err != nil {
		return nil, errNotFound
	}
	st, err := readStatus(dir)
	if err != nil {
		// No status: the runner has not started yet, or never will.
		if time.Since(meta.Created) < 15*time.Second {
			s := &jobStatus{Format: jobFormat}
			s.ID, s.State, s.Created, s.User = id, api.JobRunning, meta.Created, meta.User
			return s, nil
		}
		m.markLost(dir, &meta, nil, "the agent was interrupted before the job started")
		return readStatus(dir)
	}
	if st.State.Final() {
		return st, nil
	}
	if runnerAlive(st) {
		return st, nil
	}
	// Re-read: the runner may have finished between the read and the check.
	if st2, err := readStatus(dir); err == nil && st2.State.Final() {
		return st2, nil
	}
	reason := "the job's runner exited unexpectedly"
	if rebooted(st) {
		reason = "the machine rebooted while the job was running"
	}
	m.markLost(dir, &meta, st, reason)
	return readStatus(dir)
}

func (m *jobManager) markLost(dir string, meta *jobMeta, st *jobStatus, reason string) {
	n := jobStatus{Format: jobFormat}
	if st != nil {
		n = *st
	}
	n.ID, n.User, n.Created = meta.ID, meta.User, meta.Created
	n.State = api.JobLost
	n.Error = reason
	n.Finished = time.Now().UTC()
	// The log may hold more than the last status knew about.
	n.LastEventID, n.OutputBytes = scanLog(filepath.Join(dir, fileEvents))
	_ = writeJSONFile(filepath.Join(dir, fileStatus), &n, 0o600)
	os.Remove(filepath.Join(dir, fileSpec))
	if n.ScriptDir != "" {
		os.RemoveAll(n.ScriptDir)
	}
}

// scanLog finds the last event ID and the data size in an event log.
func scanLog(path string) (last uint64, bytes int64) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	br := bufio.NewReaderSize(f, 256<<10)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return
		}
		var ev api.JobEvent
		if json.Unmarshal(line, &ev) == nil {
			last = ev.ID
			bytes += int64(len(ev.Data))
		}
	}
}

func (m *jobManager) get(id string) (*api.Job, error) {
	st, err := m.status(id)
	if err != nil {
		return nil, err
	}
	j := st.Job
	return &j, nil
}

func (m *jobManager) list() []api.Job {
	ents, _ := os.ReadDir(m.dir)
	var out []api.Job
	for _, e := range ents {
		if j, err := m.get(e.Name()); err == nil {
			out = append(out, *j)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Created.Before(out[k].Created) })
	return out
}

func (m *jobManager) running() int {
	n := 0
	for _, j := range m.list() {
		if !j.State.Final() {
			n++
		}
	}
	return n
}

// cancel asks the runner to stop the job's process tree and, if wait is
// positive, waits that long for the job to end.
func (m *jobManager) cancel(ctx context.Context, id string, grace, wait time.Duration) (*api.Job, error) {
	st, err := m.status(id)
	if err != nil {
		return nil, err
	}
	if !st.State.Final() {
		dir := m.jobDir(id)
		g := strconv.FormatFloat(grace.Seconds(), 'f', 3, 64)
		if err := writeFileAtomic(filepath.Join(dir, fileCancel), []byte(g), 0o600); err != nil {
			return nil, err
		}
		if st.RunnerPID > 0 && runnerAlive(st) {
			signalCancel(st)
		}
	}
	deadline := time.Now().Add(wait)
	for {
		j, err := m.get(id)
		if err != nil || j.State.Final() || !time.Now().Before(deadline) {
			return j, err
		}
		select {
		case <-ctx.Done():
			return j, nil
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (m *jobManager) remove(id string) error {
	unlock := m.lock(id)
	defer unlock()
	st, err := m.status(id)
	if err != nil {
		return err
	}
	if !st.State.Final() {
		return errRunning
	}
	return os.RemoveAll(m.jobDir(id))
}

// prune deletes finished jobs past their retention and trims the total.
func (m *jobManager) prune() {
	ents, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	type fin struct {
		id string
		at time.Time
	}
	var finished []fin
	for _, e := range ents {
		dir := m.jobDir(e.Name())
		if _, err := os.Stat(filepath.Join(dir, fileJobMeta)); err != nil {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
				os.RemoveAll(dir)
			}
			continue
		}
		st, err := m.status(e.Name())
		if err != nil || !st.State.Final() {
			continue
		}
		finished = append(finished, fin{e.Name(), st.Finished})
	}
	sort.Slice(finished, func(i, k int) bool { return finished[i].at.Before(finished[k].at) })
	drop := 0
	if m.maxFinished > 0 && len(finished) > m.maxFinished {
		drop = len(finished) - m.maxFinished
	}
	for i, f := range finished {
		if i < drop || (m.retain > 0 && time.Since(f.at) > m.retain) {
			_ = m.remove(f.id)
		}
	}
}

// events streams recorded events with ID greater than from. With follow it
// keeps going until the job ends; the last line is then an "end" event.
// Without follow it stops at the current end of the log.
func (m *jobManager) events(ctx context.Context, id string, from uint64, follow bool, w http.ResponseWriter) error {
	if _, err := m.status(id); err != nil {
		return err
	}
	dir := m.jobDir(id)
	var f *os.File
	for f == nil {
		var err error
		f, err = os.Open(filepath.Join(dir, fileEvents))
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		// The runner creates the log a moment after the job; or it failed
		// before getting that far.
		if st, err := m.status(id); err == nil && st.State.Final() {
			break
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(50 * time.Millisecond):
		}
	}
	if f != nil {
		defer f.Close()
	}
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	flush()

	var br *bufio.Reader
	if f != nil {
		br = bufio.NewReaderSize(f, 128<<10)
	}
	var (
		partial  []byte
		last     uint64
		lastSend = time.Now()
		sentAny  bool
	)
	// readAll sends every complete line available now. It reports whether it
	// found any.
	readAll := func() (bool, error) {
		if br == nil {
			return false, nil
		}
		got := false
		for {
			line, err := br.ReadBytes('\n')
			if len(line) > 0 {
				partial = append(partial, line...)
			}
			if err != nil {
				return got, nil
			}
			full := partial
			partial = nil
			var ev struct {
				ID uint64 `json:"id"`
			}
			if json.Unmarshal(full, &ev) != nil {
				continue
			}
			got = true
			if ev.ID > last {
				last = ev.ID
			}
			if ev.ID <= from {
				continue
			}
			if _, err := w.Write(full); err != nil {
				return got, err
			}
			sentAny = true
			lastSend = time.Now()
			if bufferedHigh(br) {
				flush()
			}
		}
	}
	for {
		got, err := readAll()
		if sentAny {
			flush()
		}
		if err != nil {
			return err
		}
		if got {
			continue
		}
		// At the end of the log. Decide between finishing and waiting.
		st, serr := m.status(id)
		if serr != nil {
			return serr
		}
		if st.State.Final() {
			// Events written before the status flipped may have arrived since
			// the last read.
			if more, err := readAll(); err != nil {
				return err
			} else if more {
				continue
			}
			job := st.Job
			end := api.JobEvent{ID: last + 1, Stream: api.StreamEnd, Job: &job}
			if end.ID <= from {
				end.ID = from + 1
			}
			b, _ := json.Marshal(end)
			_, _ = w.Write(append(b, '\n'))
			flush()
			return nil
		}
		if !follow {
			return nil
		}
		if time.Since(lastSend) >= api.PingInterval {
			b, _ := json.Marshal(api.JobEvent{Stream: api.StreamPing})
			if _, err := w.Write(append(b, '\n')); err != nil {
				return err
			}
			flush()
			lastSend = time.Now()
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func bufferedHigh(br *bufio.Reader) bool { return br.Buffered() == 0 }
