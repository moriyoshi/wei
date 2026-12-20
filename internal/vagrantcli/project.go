package vagrantcli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/product"
)

// project is the folder of a Vagrantfile.
type project struct {
	Dir   string // real path of the folder that holds the Vagrantfile
	File  string // the Vagrantfile
	State string // Dir/.wei
}

// errNoVagrantfile means that no Vagrantfile was found.
var errNoVagrantfile = errors.New("no Vagrantfile found")

// findProject looks for the Vagrantfile in the working folder (or
// VAGRANT_CWD) and the folders above it. VAGRANT_VAGRANTFILE changes the name
// it looks for.
func (s *session) findProject() (*project, error) {
	start := s.a.Getenv("VAGRANT_CWD")
	if start == "" {
		wd, err := s.a.Getwd()
		if err != nil {
			return nil, err
		}
		start = wd
	}
	start, err := filepath.Abs(start)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(start); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("VAGRANT_CWD %q is not a folder", start)
	}
	names := []string{"Vagrantfile", "vagrantfile"}
	if n := s.a.Getenv("VAGRANT_VAGRANTFILE"); n != "" {
		names = []string{n}
		if filepath.IsAbs(n) {
			if st, err := os.Stat(n); err == nil && !st.IsDir() {
				return s.projectAt(filepath.Dir(n), n)
			}
			return nil, errNoVagrantfile
		}
	}
	for dir := start; ; {
		for _, n := range names {
			f := filepath.Join(dir, n)
			if st, err := os.Stat(f); err == nil && !st.IsDir() {
				return s.projectAt(dir, f)
			}
		}
		up := filepath.Dir(dir)
		if up == dir {
			return nil, errNoVagrantfile
		}
		dir = up
	}
}

func (s *session) projectAt(dir, file string) (*project, error) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		real = dir
	}
	return &project{Dir: real, File: filepath.Join(real, filepath.Base(file)), State: filepath.Join(real, product.ProjectDir)}, nil
}

// envRecord is what .wei/environment.json holds.
type envRecord struct {
	Name        string `json:"environment"`
	ProjectPath string `json:"project_path"`
}

func (p *project) recordPath() string { return filepath.Join(p.State, "environment.json") }

func readRecord(dir string) (envRecord, bool, error) {
	data, err := os.ReadFile(filepath.Join(dir, product.ProjectDir, "environment.json"))
	if err != nil {
		if os.IsNotExist(err) {
			return envRecord{}, false, nil
		}
		return envRecord{}, false, err
	}
	var r envRecord
	if json.Unmarshal(data, &r) != nil || !api.ValidName(r.Name) {
		return envRecord{}, false, nil // damaged: as if absent
	}
	return r, true, nil
}

// stateDir creates the project's state folder, with the .gitignore that keeps
// it (and the keys in it) out of version control.
func (p *project) stateDir() error {
	if err := os.MkdirAll(p.State, 0o700); err != nil {
		return fmt.Errorf("can't create %s: %w", p.State, err)
	}
	gi := filepath.Join(p.State, ".gitignore")
	if _, err := os.Stat(gi); err != nil {
		if err := os.WriteFile(gi, []byte("# State of wei for this project: keys and the environment's name.\n*\n"), 0o644); err != nil {
			return fmt.Errorf("can't write %s: %w", gi, err)
		}
	}
	return nil
}

func (p *project) writeRecord(name string) error {
	if err := p.stateDir(); err != nil {
		return err
	}
	data, _ := json.MarshalIndent(envRecord{Name: name, ProjectPath: p.Dir}, "", "  ")
	return writeFileAtomic(p.recordPath(), append(data, '\n'), 0o600)
}

// writeFileAtomic replaces a file without ever showing half of it, with the
// given mode from the start (never wider, even for a moment).
func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

func samePath(a, b string) bool {
	// An empty path is "none" (an environment launched from a box), never a folder.
	if a == "" || b == "" {
		return false
	}
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ra, ea := filepath.EvalSymlinks(a)
	rb, eb := filepath.EvalSymlinks(b)
	return ea == nil && eb == nil && ra == rb
}

// originalClaims says whether the folder at path still names the environment
// as its own. If it does, a folder with the same record is a copy. A folder
// that can't be read counts as claiming: taking over someone's environment is
// the worse mistake.
func originalClaims(path, name string) bool {
	if _, err := os.Stat(path); err != nil {
		return !os.IsNotExist(err) && !errors.Is(err, syscall.ENOTDIR)
	}
	rec, ok, err := readRecord(path)
	if err != nil {
		return true
	}
	return ok && rec.Name == name
}

// envChoice is how a project maps to an environment.
type envChoice struct {
	Name   string
	Exists bool   // the daemon knows it
	Note   string // for a copied or moved folder
}

// chooseEnv decides which environment belongs to the project, without
// changing anything.
//
//  1. The record in .wei names it. If the daemon has that
//     environment for this folder, that's it.
//  2. If it has it for another folder, this folder was copied (the original
//     still names it) or moved (it doesn't). A copy gets a new environment of
//     its own; a moved folder keeps its environment, and the next spec the CLI
//     sends updates its project_path.
//  3. Without a usable record, an environment the daemon holds for this very
//     folder is taken (the record was deleted). Otherwise there is none yet.
func chooseEnv(p *project, envs []api.Environment) envChoice {
	find := func(name string) *api.Environment {
		for i := range envs {
			if string(envs[i].Name) == name {
				return &envs[i]
			}
		}
		return nil
	}
	copied := ""
	if rec, ok, _ := readRecord(p.Dir); ok {
		e := find(rec.Name)
		switch {
		case e == nil:
			// Not known to the daemon (never sent, or forgotten): the name stays ours.
			if byPath := byProjectPath(p, envs); byPath != nil {
				return envChoice{Name: string(byPath.Name), Exists: true}
			}
			return envChoice{Name: rec.Name}
		case samePath(string(e.ProjectPath), p.Dir):
			return envChoice{Name: rec.Name, Exists: true}
		case e.ProjectPath == "":
			// Launched from a box, not from a project: it isn't ours to take.
			copied = ""
		case originalClaims(string(e.ProjectPath), rec.Name):
			copied = string(e.ProjectPath)
		default:
			return envChoice{Name: rec.Name, Exists: true, Note: fmt.Sprintf("This folder was moved from %s; it keeps its environment.", e.ProjectPath)}
		}
	}
	if byPath := byProjectPath(p, envs); byPath != nil {
		return envChoice{Name: string(byPath.Name), Exists: true}
	}
	c := envChoice{}
	if copied != "" {
		c.Note = fmt.Sprintf("This folder looks like a copy of %s, whose environment it must not take over; it gets a new one.", copied)
	}
	return c
}

func byProjectPath(p *project, envs []api.Environment) *api.Environment {
	for i := range envs {
		if samePath(string(envs[i].ProjectPath), p.Dir) {
			return &envs[i]
		}
	}
	return nil
}

// slug turns a folder name into the start of an environment name.
func slug(s string) string {
	var b strings.Builder
	prev := byte('-')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteByte(c)
			prev = c
		case c == '_' || c == '.' || c == '-':
			if prev != '-' && prev != '_' && prev != '.' {
				b.WriteByte(c)
				prev = c
			}
		default:
			if prev != '-' {
				b.WriteByte('-')
				prev = '-'
			}
		}
	}
	out := strings.TrimRight(b.String(), "-_.")
	if len(out) > 40 {
		out = strings.TrimRight(out[:40], "-_.")
	}
	if out == "" {
		out = "project"
	}
	return out
}

// newEnvName makes a name that no environment of the daemon has: the folder's
// name and six random hex digits.
func newEnvName(p *project, envs []api.Environment) string {
	taken := map[string]bool{}
	for _, e := range envs {
		taken[string(e.Name)] = true
	}
	for {
		var b [3]byte
		_, _ = rand.Read(b[:])
		name := slug(filepath.Base(p.Dir)) + "-" + hex.EncodeToString(b[:])
		if !taken[name] {
			return name
		}
	}
}

// ensureEnv returns the project's environment name, making one (and the
// project's state folder) if there is none.
func (s *session) ensureEnv(ctx context.Context, p *project) (name string, exists bool, err error) {
	envs, err := s.cl.ListEnvironments(ctx)
	if err != nil {
		return "", false, err
	}
	c := chooseEnv(p, envs)
	if c.Name == "" {
		c.Name = newEnvName(p, envs)
	}
	if c.Note != "" {
		s.ui.Warn("", c.Note)
	}
	if rec, ok, _ := readRecord(p.Dir); !ok || rec.Name != c.Name || rec.ProjectPath != p.Dir {
		if err := p.writeRecord(c.Name); err != nil {
			return "", false, err
		}
	}
	return c.Name, c.Exists, nil
}

// lookupEnv returns the project's environment name if it has one, for the
// commands that never create one.
func (s *session) lookupEnv(ctx context.Context, p *project) (string, bool, error) {
	envs, err := s.cl.ListEnvironments(ctx)
	if err != nil {
		return "", false, err
	}
	c := chooseEnv(p, envs)
	if c.Note != "" {
		s.ui.WarnOnce("env-note", "", c.Note)
	}
	if c.Name == "" || !c.Exists {
		return c.Name, false, nil
	}
	return c.Name, true, nil
}
