package e2e

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"go.starlark.net/starlark"
)

// The git origin: an https origin that serves one repository (`/org/repo.git`) with git's own smart-HTTP backend, for the scenarios of Gossip's remotes. extra is the
// token it asks for: a request that does not carry it (a bearer, or a basic password) is answered 401 and the request is recorded with what it carried, so that a scenario
// can see that the header was added by the host and not by the plugin. The repository is made with the host's `git`, which the harness needs for this kind only.

const gitRepoPath = "/org/repo.git"

// initGit makes the repository and the CGI that serves it.
func (o *origin) initGit() error {
	if o.extra == "" {
		return errors.New("kind git needs extra=\"<token>\": the token the server asks for")
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return errors.New("kind git needs git on the host that runs the harness")
	}
	out, err := exec.Command(gitBin, "--exec-path").Output()
	if err != nil {
		return err
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		return errors.New("kind git needs git-http-backend (the git package's)")
	}
	o.gitRoot, err = os.MkdirTemp("", "wei-e2e-git-")
	if err != nil {
		return err
	}
	o.gitWork = filepath.Join(o.gitRoot, "work")
	bare := filepath.Join(o.gitRoot, strings.TrimPrefix(gitRepoPath, "/"))
	if err := os.MkdirAll(bare, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(o.gitWork, 0o755); err != nil {
		return err
	}
	for _, c := range [][]string{{"-C", bare, "init", "-q", "--bare", "-b", "main"}, {"-C", o.gitWork, "init", "-q", "-b", "main"}, {"-C", o.gitWork, "remote", "add", "o", bare}} {
		if out, err := o.git(c...); err != nil {
			return fmt.Errorf("git %v: %v: %s", c, err, out)
		}
	}
	// The repository takes pushes (git's backend refuses them for a request with no REMOTE_USER unless the repository says so): the token is what the
	// server asks for, as for a fetch, and the scenarios of a push look at what it received (origin_git_refs, origin_git_log).
	if out, err := o.git("-C", bare, "config", "http.receivepack", "true"); err != nil {
		return fmt.Errorf("git config: %v: %s", err, out)
	}
	o.cgi = &cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + o.gitRoot, "GIT_HTTP_EXPORT_ALL=1"}}
	return nil
}

func (o *origin) git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=origin", "GIT_AUTHOR_EMAIL=origin@example.invalid", "GIT_COMMITTER_NAME=origin", "GIT_COMMITTER_EMAIL=origin@example.invalid")
	b, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(b)), err
}

// serveGit checks the token and hands the request to git's backend.
func (o *origin) serveGit(w http.ResponseWriter, r *http.Request) {
	o.note(o.seen(r, 0))
	if !o.tokenOK(r) {
		w.Header().Set("WWW-Authenticate", `Basic realm="e2e git"`)
		http.Error(w, "the token is not the one this repository wants", http.StatusUnauthorized)
		return
	}
	o.cgi.ServeHTTP(w, r)
}

func (o *origin) tokenOK(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	switch {
	case h == "Bearer "+o.extra:
		return true
	case strings.HasPrefix(h, "Basic "):
		b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(h, "Basic "))
		if err != nil {
			return false
		}
		_, pw, ok := strings.Cut(string(b), ":")
		return ok && pw == o.extra
	}
	return false
}

// gitCommit adds a commit to a branch of the origin's repository and returns its id.
func (o *origin) gitCommit(branch, file, content, message string) (string, error) {
	if err := os.WriteFile(filepath.Join(o.gitWork, file), []byte(content), 0o644); err != nil {
		return "", err
	}
	if message == "" {
		message = "add " + file
	}
	for _, c := range [][]string{{"-C", o.gitWork, "add", file}, {"-C", o.gitWork, "commit", "-q", "-m", message}, {"-C", o.gitWork, "push", "-q", "-f", "o", "HEAD:refs/heads/" + branch}} {
		if out, err := o.git(c...); err != nil {
			return "", fmt.Errorf("git %v: %v: %s", c, err, out)
		}
	}
	return o.git("-C", o.gitWork, "rev-parse", "HEAD")
}

func (s *Session) gitOrigin(d *starlark.Dict) (*origin, error) {
	id := 0
	if v, ok, _ := d.Get(starlark.String("id")); ok {
		id, _ = starlark.AsInt32(v)
	}
	st := s.egressSt()
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, o := range st.origins {
		if o.id == id {
			if o.kind != "git" {
				return nil, errors.New("the origin is not of kind git")
			}
			return o, nil
		}
	}
	return nil, errors.New("no such origin")
}

func gitOriginBuiltins() []builtinDef {
	return append(gitInspectBuiltins(), []builtinDef{
		{Name: "origin_git_commit", Usage: `origin_git_commit(origin, branch="main", file="README", content="", message="")`, Needs: CapEgress, CanFail: true,
			Doc: "Adds a commit to a branch of a git origin's repository (a file with content; the branch is made when it is not there) and returns the commit's id. The repository is `https://<name>/org/repo.git`; the origin asks for the token it was started with (extra) as a bearer or a basic password.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var d *starlark.Dict
				branch, file, content, message := "main", "README", "", ""
				if err := starlark.UnpackArgs("origin_git_commit", args, kwargs, "origin", &d, "branch?", &branch, "file?", &file, "content?", &content, "message?", &message); err != nil {
					return nil, err
				}
				o, err := s.gitOrigin(d)
				if err != nil {
					return nil, err
				}
				if content == "" {
					content = file + "\n"
				}
				sha, err := o.gitCommit(branch, file, content, message)
				if err != nil {
					return nil, err
				}
				return starlark.String(sha), nil
			}},
		{Name: "origin_git_delete", Usage: `origin_git_delete(origin, branch)`, Needs: CapEgress, CanFail: true,
			Doc: "Deletes a branch of a git origin's repository.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var d *starlark.Dict
				var branch string
				if err := starlark.UnpackArgs("origin_git_delete", args, kwargs, "origin", &d, "branch", &branch); err != nil {
					return nil, err
				}
				o, err := s.gitOrigin(d)
				if err != nil {
					return nil, err
				}
				if out, err := o.git("-C", o.gitWork, "push", "-q", "o", ":refs/heads/"+branch); err != nil {
					return nil, fmt.Errorf("%v: %s", err, out)
				}
				return starlark.None, nil
			}},
	}...)
}
