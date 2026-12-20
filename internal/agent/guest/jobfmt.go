package guest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/moriyoshi/wei/internal/agent/api"
)

// On-disk job format. The agent can be upgraded while a job runs, and the old
// runner keeps writing this format, so changes must stay readable by the new
// server (bump jobFormat and api.APIVersion together if they cannot).
//
// A job directory holds:
//
//	job.json     immutable: id, spec hash, creation time
//	spec.json    the spec; deleted when the job finishes so env values and
//	             script text do not linger on disk
//	status.json  rewritten atomically by the runner as the job changes state
//	events.log   NDJSON api.JobEvent lines, appended by the runner
//	cancel       present once cancellation was requested; holds the grace in seconds
//	runner.log   the runner's own stderr, for diagnosing startup failures
const jobFormat = 1

const (
	fileJobMeta = "job.json"
	fileSpec    = "spec.json"
	fileStatus  = "status.json"
	fileEvents  = "events.log"
	fileCancel  = "cancel"
	fileRunner  = "runner.log"
)

type jobMeta struct {
	Format  int       `json:"format"`
	ID      string    `json:"id"`
	SpecSHA string    `json:"spec_sha256"`
	Created time.Time `json:"created"`
	User    string    `json:"user,omitempty"`
}

// jobStatus is status.json: the public Job plus what the server needs to tell
// a live runner from a dead one.
type jobStatus struct {
	api.Job
	Format      int    `json:"format"`
	RunnerPID   int    `json:"runner_pid,omitempty"`
	RunnerStart uint64 `json:"runner_start,omitempty"` // /proc start time, defeats PID reuse
	BootID      string `json:"boot_id,omitempty"`
	ChildPID    int    `json:"child_pid,omitempty"`
	ScriptDir   string `json:"script_dir,omitempty"`
}

func specHash(s *api.JobSpec) string {
	b, _ := json.Marshal(s) // map keys are sorted, so this is canonical
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func writeJSONFile(path string, v any, mode os.FileMode) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, b, mode)
}

func readJSONFile(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func readStatus(dir string) (*jobStatus, error) {
	var st jobStatus
	if err := readJSONFile(filepath.Join(dir, fileStatus), &st); err != nil {
		return nil, err
	}
	return &st, nil
}
