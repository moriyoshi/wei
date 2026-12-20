// Package isoinspect says what an uploaded file is, if it is a Windows
// installation ISO: product, editions, languages and the licence text of each
// edition.
//
// The file is untrusted, so it is never read in the daemon's process. The
// daemon starts itself again with the hidden command "inspect-iso" (see
// Command), hands it the open file as descriptor 3 and reads one JSON document
// from its output. The child limits itself (address space, descriptors, no
// core files, no new privileges) before it reads a byte of the file, and the
// parent adds a time limit, an unprivileged user when it is root, and its own
// session. An allocation that fails in a library ends only the child, which is
// reported as "could not be read".
//
// The answer is cached per upload: an upload is named by the hash of its
// content, so it can't change.
package isoinspect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/winiso"
)

// Env marks the child, so that the command can't be run by mistake from a shell.
const Env = "WEI_ISO_INSPECTOR"

// Limits of the child.
const (
	// MemoryLimit is its address space.
	MemoryLimit = 2 << 30
	// DefaultTimeout is how long it may take.
	DefaultTimeout = 2 * time.Minute
	maxOutput      = 8 << 20
)

// Refused says why a file can't be used. Message is for people.
type Refused struct{ Message string }

func (r *Refused) Error() string { return r.Message }

// Inspector inspects files and keeps the answers.
type Inspector struct {
	// Run does the inspection of an open file of the given size; nil starts
	// the child process. Tests and the fake engine replace it.
	Run     func(ctx context.Context, f *os.File, size int64) (*api.WindowsISO, error)
	Timeout time.Duration

	mu    sync.Mutex
	cache map[string]cached
	order []string
}

type cached struct {
	disc *api.WindowsISO
	err  *Refused
}

const cacheSize = 16

// Inspect returns what the file with this upload ID is. A *Refused error is a
// verdict about the file (and is cached); any other error is a failure to
// find out.
func (i *Inspector) Inspect(ctx context.Context, id string, open func() (*os.File, int64, error)) (*api.WindowsISO, error) {
	i.mu.Lock()
	c, ok := i.cache[id]
	i.mu.Unlock()
	if ok {
		if c.err != nil {
			return nil, c.err
		}
		return c.disc, nil
	}
	f, size, err := open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	run := i.Run
	if run == nil {
		run = i.runChild
	}
	disc, err := run(ctx, f, size)
	var ref *Refused
	if err != nil && !errors.As(err, &ref) {
		return nil, err
	}
	i.mu.Lock()
	if i.cache == nil {
		i.cache = map[string]cached{}
	}
	if len(i.order) >= cacheSize {
		delete(i.cache, i.order[0])
		i.order = i.order[1:]
	}
	i.cache[id] = cached{disc: disc, err: ref}
	i.order = append(i.order, id)
	i.mu.Unlock()
	if ref != nil {
		return nil, ref
	}
	return disc, nil
}

// childAnswer is the one JSON document the child writes.
type childAnswer struct {
	Disc    *api.WindowsISO `json:"disc,omitempty"`
	Refused string          `json:"refused,omitempty"`
}

// ---- The child's side ----------------------------------------------------

// Main is what the command "inspect-iso" runs: the file is descriptor 3, its
// size the argument, and the answer goes to out. It returns the exit status.
func Main(args []string, out, errOut io.Writer) int {
	if os.Getenv(Env) != "1" {
		fmt.Fprintln(errOut, "inspect-iso is started by the daemon")
		return 2
	}
	if len(args) != 1 {
		fmt.Fprintln(errOut, "usage: inspect-iso SIZE (the file is descriptor 3)")
		return 2
	}
	size, err := strconv.ParseInt(args[0], 10, 64)
	if err != nil || size < 0 {
		fmt.Fprintln(errOut, "bad size")
		return 2
	}
	if err := confineSelf(); err != nil {
		fmt.Fprintln(errOut, "could not limit this process:", err)
		return 3
	}
	f := os.NewFile(3, "iso")
	if f == nil {
		fmt.Fprintln(errOut, "no file")
		return 2
	}
	return answer(f, size, out, errOut)
}

func answer(f io.ReaderAt, size int64, out, errOut io.Writer) int {
	disc, err := winiso.Inspect(f, size)
	var a childAnswer
	switch {
	case err == nil:
		d, derr := build(disc)
		if derr != nil {
			a.Refused = derr.Error()
		} else {
			a.Disc = d
		}
	case isVerdict(err):
		a.Refused = err.Error()
	default:
		a.Refused = "the ISO could not be read: " + err.Error()
	}
	if err := json.NewEncoder(out).Encode(a); err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	return 0
}

func isVerdict(err error) bool {
	for _, e := range []error{winiso.ErrNotWindows, winiso.ErrESD, winiso.ErrSplit, winiso.ErrIncomplete,
		winiso.ErrDamaged, winiso.ErrUnsupported, winiso.ErrNoLicence} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// build turns what winiso found into the API's document. It reads the licence
// text of every edition; editions with the same text share one entry.
func build(d *winiso.Disc) (*api.WindowsISO, error) {
	if len(d.Editions) == 0 {
		return nil, winiso.ErrNotWindows
	}
	out := &api.WindowsISO{TermsURL: api.WindowsTermsURL, Languages: []string{}}
	seenLang := map[string]bool{}
	seenLic := map[string]bool{}
	for _, e := range d.Editions {
		text, err := d.LicenceText(e.Index)
		if err != nil {
			return nil, fmt.Errorf("edition %d (%s): %w", e.Index, e.DisplayName, err)
		}
		sum := TextSHA256(text)
		if !seenLic[sum] {
			seenLic[sum] = true
			out.Licences = append(out.Licences, api.WindowsLicence{SHA256: sum, Text: text})
		}
		if out.Product == "" {
			out.Product, out.Version, out.DefaultLanguage = productName(e), e.Version, e.DefaultLanguage
		}
		for _, l := range e.Languages {
			if !seenLang[l] {
				seenLang[l] = true
				out.Languages = append(out.Languages, l)
			}
		}
		out.Editions = append(out.Editions, api.WindowsEdition{
			ID: strconv.Itoa(e.Index), Name: firstNonEmpty(e.DisplayName, e.Name), EditionID: e.EditionID,
			Architecture: e.Architecture, Evaluation: e.Evaluation, LicenceSHA256: sum,
		})
	}
	return out, nil
}

// TextSHA256 is the hash a licence text is known by.
func TextSHA256(text string) string {
	s := sha256.Sum256([]byte(text))
	return hex.EncodeToString(s[:])
}

// productName is "Windows Server 2025" from "Windows Server 2025 SERVERSTANDARD".
func productName(e winiso.Edition) string {
	words := strings.Fields(e.Name)
	if n := len(words); n > 1 && words[n-1] == strings.ToUpper(words[n-1]) && !strings.ContainsAny(words[n-1], "0123456789") {
		words = words[:n-1]
	}
	if len(words) == 0 {
		return e.DisplayName
	}
	return strings.Join(words, " ")
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---- The parent's side ---------------------------------------------------

// runChild starts the daemon's own program as the inspector.
func (i *Inspector) runChild(ctx context.Context, f *os.File, size int64) (*api.WindowsISO, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("inspecting the ISO: %w", err)
	}
	timeout := i.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	return runCommand(ctx, exe, []string{"inspect-iso", strconv.FormatInt(size, 10)}, f, timeout)
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len()+len(p) > l.max {
		return 0, errors.New("too much output")
	}
	return l.buf.Write(p)
}

func runCommand(ctx context.Context, exe string, args []string, f *os.File, timeout time.Duration) (*api.WindowsISO, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out limitedBuffer
	out.max = maxOutput
	var stderr limitedBuffer
	stderr.max = 4096
	var cmd *exec.Cmd
	for level := 0; ; level++ {
		cmd = exec.CommandContext(ctx, exe, args...)
		cmd.Dir = "/"
		cmd.Env = []string{Env + "=1", "GOMAXPROCS=2", "GOGC=50"}
		cmd.ExtraFiles = []*os.File{f}
		cmd.Stdout, cmd.Stderr = &out, &stderr
		cmd.WaitDelay = 5 * time.Second
		more := confineCommand(cmd, level)
		err := cmd.Start()
		if err == nil {
			break
		}
		if !more {
			return nil, fmt.Errorf("could not start the ISO inspector: %w", err)
		}
	}
	_ = cmd.Wait() // what it left in out decides
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &Refused{Message: "the ISO could not be read: it took too long"}
		}
		return nil, ctx.Err()
	}
	var a childAnswer
	if jerr := json.Unmarshal(out.buf.Bytes(), &a); jerr != nil {
		// The child died without an answer: an allocation that failed, a
		// crash, a kill. That is a verdict about the file.
		return nil, &Refused{Message: "the ISO could not be read (it is damaged, or needs more memory than is allowed)"}
	}
	if a.Refused != "" {
		return nil, &Refused{Message: a.Refused}
	}
	if a.Disc == nil {
		return nil, &Refused{Message: "the ISO could not be read"}
	}
	return a.Disc, nil
}
