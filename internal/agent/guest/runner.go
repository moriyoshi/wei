package guest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// drainGrace bounds how long the runner keeps collecting output after the
// job's main process exited. Output already in the pipe arrives at once; a
// longer wait only happens when a background process still holds the pipe,
// and that must not keep the job from finishing.
const drainGrace = 3 * time.Second

// terminateGrace is how long a job gets to exit after the system sent the
// runner SIGTERM. Shutdown sequences do not wait long.
const terminateGrace = 2 * time.Second

type runner struct {
	dir  string
	meta jobMeta
	spec api.JobSpec
	st   jobStatus
	rec  *recorder
}

func (r *runner) flush() error { return writeJSONFile(filepath.Join(r.dir, fileStatus), &r.st, 0o600) }

func (r *runner) fail(err error) error {
	r.st.State = api.JobFailed
	r.st.Error = err.Error()
	r.st.Finished = time.Now().UTC()
	if r.rec != nil {
		r.rec.close()
		r.fillCounters()
	}
	r.cleanup()
	return r.flush()
}

func (r *runner) fillCounters() {
	r.st.OutputBytes, r.st.Truncated, r.st.LastEventID = r.rec.counters()
}

func (r *runner) cleanup() {
	if r.st.ScriptDir != "" {
		os.RemoveAll(r.st.ScriptDir)
	}
	os.Remove(filepath.Join(r.dir, fileSpec))
}

// recorder appends output events to events.log. It is the only writer, so IDs
// are assigned in the order chunks are read from the two pipes.
type recorder struct {
	mu        sync.Mutex
	f         *os.File
	limit     int64
	next      uint64
	used      int64 // data plus per-event overhead, charged against limit
	data      int64
	truncated bool
	closed    bool
	err       error
}

// eventOverhead is charged per event so a program writing one byte at a time
// cannot turn a small data cap into a huge log.
const eventOverhead = 64

func (c *recorder) write(stream string, data []byte) {
	c.next++
	b, _ := json.Marshal(api.JobEvent{ID: c.next, Stream: stream, Data: data})
	b = append(b, '\n')
	if _, err := c.f.Write(b); err != nil && c.err == nil {
		c.err = err
	}
}

func (c *recorder) add(stream string, p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.truncated {
		return
	}
	room := c.limit - c.used - eventOverhead
	if room < int64(len(p)) {
		if room > 0 {
			c.write(stream, p[:room])
			c.data += room
		}
		c.truncated = true
		c.write(api.StreamTruncated, []byte(fmt.Sprintf("output limit of %d bytes reached; the rest is discarded", c.limit)))
		return
	}
	c.write(stream, p)
	c.used += int64(len(p)) + eventOverhead
	c.data += int64(len(p))
}

func (c *recorder) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	_ = c.f.Sync()
	_ = c.f.Close()
}

func (c *recorder) counters() (bytes int64, truncated bool, last uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data, c.truncated, c.next
}
