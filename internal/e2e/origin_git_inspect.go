package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"go.starlark.net/starlark"

	"github.com/moriyoshi/wei/internal/gossipcommit"
)

// What a git origin received, for the scenarios of Gossip's pushes: the refs the repository has, and its commits as the push left them (who made them, who
// committed them, and whether they are signed, checked by OpenSSH's own `ssh-keygen -Y check-novalidate`, which has nothing to do with the code that signed).

func (o *origin) bareRepo() string {
	return filepath.Join(o.gitRoot, strings.TrimPrefix(gitRepoPath, "/"))
}

func (o *origin) gitRaw(args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", o.bareRepo()}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %v: %v: %s", args, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func (o *origin) refs() (map[string]any, error) {
	out, err := o.gitRaw("for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return nil, err
	}
	m := map[string]any{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			m[f[0]] = f[1]
		}
	}
	return m, nil
}

var identRe = regexp.MustCompile(`^(.*) <(.*)> ([0-9]+) ([+-][0-9]{4})$`)
var goodSigRe = regexp.MustCompile(`^Good "git" signature with ([A-Z0-9-]+) key (SHA256:[A-Za-z0-9+/]+)`)

func identOf(line string) (name, email string) {
	if m := identRe.FindStringSubmatch(line); m != nil {
		return m[1], m[2]
	}
	return "", ""
}

// commitInfo describes one commit of the repository.
func (o *origin) commitInfo(sha string) (map[string]any, error) {
	raw, err := o.gitRaw("cat-file", "commit", sha)
	if err != nil {
		return nil, err
	}
	c, err := gossipcommit.Parse(raw)
	if err != nil {
		return nil, err
	}
	an, ae := identOf(c.Get("author"))
	cn, ce := identOf(c.Get("committer"))
	subject := strings.SplitN(string(c.Message), "\n", 2)[0]
	parents := []any{}
	for _, p := range c.Parents() {
		parents = append(parents, p)
	}
	info := map[string]any{"commit": sha, "tree": c.Tree(), "parents": parents, "author": an, "author_email": ae, "committer": cn, "committer_email": ce,
		"subject": subject, "message": string(c.Message), "signed": false, "signer": "", "signature": "none"}
	armored := c.Get("gpgsig")
	if armored == "" {
		return info, nil
	}
	info["signed"] = true
	// What was signed is the commit as it is without its signature.
	var plain gossipcommit.Commit
	plain.Message = c.Message
	for _, h := range c.Headers {
		if !gossipcommit.IsSignatureHeader(h.Key) {
			plain.Headers = append(plain.Headers, h)
		}
	}
	signer, ok, why := checkSSHSig(armored, plain.Bytes())
	info["signer"] = signer
	switch {
	case ok:
		info["signature"] = "valid"
	case why != "":
		info["signature"] = "unchecked: " + why
	default:
		info["signature"] = "invalid"
	}
	return info, nil
}

// checkSSHSig has OpenSSH check an SSH signature of the namespace git over msg; it says the fingerprint of the key that signed.
func checkSSHSig(armored string, msg []byte) (signer string, ok bool, why string) {
	bin, err := exec.LookPath("ssh-keygen")
	if err != nil {
		return "", false, "ssh-keygen is not installed"
	}
	dir, err := os.MkdirTemp("", "wei-e2e-sig-")
	if err != nil {
		return "", false, err.Error()
	}
	defer os.RemoveAll(dir)
	sigFile := filepath.Join(dir, "sig")
	if err := os.WriteFile(sigFile, []byte(armored+"\n"), 0o600); err != nil {
		return "", false, err.Error()
	}
	cmd := exec.Command(bin, "-Y", "check-novalidate", "-n", "git", "-s", sigFile)
	cmd.Stdin = bytes.NewReader(msg)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", false, ""
	}
	if m := goodSigRe.FindStringSubmatch(strings.TrimSpace(string(out))); m != nil {
		return m[2], true, ""
	}
	return "", false, ""
}

func gitInspectBuiltins() []builtinDef {
	return []builtinDef{
		{Name: "origin_git_refs", Usage: "origin_git_refs(origin)", Needs: CapEgress, CanFail: true,
			Doc: "The refs of a git origin's repository as {ref: commit}: what it holds now, after the pushes it received (a scenario of a push looks here to see that a refused push sent nothing).",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var d *starlark.Dict
				if err := starlark.UnpackArgs("origin_git_refs", args, kwargs, "origin", &d); err != nil {
					return nil, err
				}
				o, err := s.gitOrigin(d)
				if err != nil {
					return nil, err
				}
				m, err := o.refs()
				if err != nil {
					return nil, err
				}
				return goToStarlark(m)
			}},
		{Name: "origin_git_log", Usage: "origin_git_log(origin, ref)", Needs: CapEgress, CanFail: true,
			Doc: "The commits of a ref of a git origin's repository, oldest first, each {commit, tree, parents, author, author_email, committer, committer_email, subject, message, signed, signer, signature}. `signature` is `none` (not signed), `valid` (OpenSSH's `ssh-keygen -Y check-novalidate -n git` accepts it over the commit as it is without its signature) or `invalid`; `signer` is the fingerprint of the key it names (`SHA256:...`). It is how a scenario sees that a pushed commit keeps its author, has the person as committer, and is signed by the key of the test agent.",
			Fn: func(s *Session, th *starlark.Thread, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
				var d *starlark.Dict
				var ref string
				if err := starlark.UnpackArgs("origin_git_log", args, kwargs, "origin", &d, "ref", &ref); err != nil {
					return nil, err
				}
				o, err := s.gitOrigin(d)
				if err != nil {
					return nil, err
				}
				if strings.HasPrefix(ref, "-") {
					return nil, errors.New("ref is a ref's name")
				}
				out, err := o.gitRaw("rev-list", "--reverse", "--topo-order", ref, "--")
				if err != nil {
					return nil, err
				}
				var list []any
				for _, sha := range strings.Fields(string(out)) {
					info, err := o.commitInfo(sha)
					if err != nil {
						return nil, err
					}
					list = append(list, info)
				}
				if list == nil {
					list = []any{}
				}
				return goToStarlark(list)
			}},
	}
}
