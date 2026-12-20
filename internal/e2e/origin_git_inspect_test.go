package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The scenarios of a push take OpenSSH's word for a signature: a commit signed by Git with a key is `valid` with that key's fingerprint, one that was
// changed after it was signed is `invalid`, and an unsigned one is `none`.
func TestOriginGitLogChecksSignaturesWithOpenSSH(t *testing.T) {
	for _, p := range []string{"git", "ssh-keygen"} {
		if _, err := exec.LookPath(p); err != nil {
			t.Skip(p + " is not installed")
		}
	}
	root := t.TempDir()
	o := &origin{gitRoot: root}
	bare := o.bareRepo()
	run := func(dir string, env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), append([]string{"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=ada@example.invalid", "GIT_COMMITTER_NAME=The Person", "GIT_COMMITTER_EMAIL=person@example.invalid"}, env...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	run(bare, nil, "init", "-q", "--bare", "-b", "main")
	work := t.TempDir()
	run(work, nil, "init", "-q", "-b", "main", ".")
	key := filepath.Join(t.TempDir(), "k")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	fp := strings.Fields(func() string {
		b, _ := exec.Command("ssh-keygen", "-l", "-f", key+".pub").Output()
		return string(b)
	}())[1]
	if err := os.WriteFile(filepath.Join(work, "a"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(work, nil, "add", "a")
	run(work, nil, "commit", "-q", "-m", "unsigned one")
	if err := os.WriteFile(filepath.Join(work, "b"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(work, nil, "add", "b")
	run(work, nil, "-c", "gpg.format=ssh", "-c", "user.signingkey="+key, "commit", "-q", "-S", "-m", "signed one")
	run(work, nil, "push", "-q", bare, "HEAD:refs/heads/main")

	refs, err := o.refs()
	if err != nil || len(refs) != 1 {
		t.Fatalf("%v %v", refs, err)
	}
	first, err := o.commitInfo(strings.Fields(run(work, nil, "rev-list", "--reverse", "HEAD"))[0])
	if err != nil {
		t.Fatal(err)
	}
	if first["signed"] != false || first["signature"] != "none" || first["author"] != "Ada" || first["committer"] != "The Person" || first["committer_email"] != "person@example.invalid" || first["subject"] != "unsigned one" {
		t.Errorf("%+v", first)
	}
	second, err := o.commitInfo(run(work, nil, "rev-parse", "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	if second["signed"] != true || second["signature"] != "valid" || second["signer"] != fp {
		t.Errorf("a commit signed by Git with the key %s: %+v", fp, second)
	}
	// the signature holds over the commit as it was signed, and over nothing else
	raw := run(work, nil, "cat-file", "commit", "HEAD")
	plain := withoutSig(raw) + "\n"
	if _, ok, _ := checkSSHSig(sigOf(t, raw), []byte(plain)); !ok {
		t.Error("the signature does not hold over the commit it was made for")
	}
	if _, ok, _ := checkSSHSig(sigOf(t, raw), []byte(strings.Replace(plain, "signed one", "signed two", 1))); ok {
		t.Error("a signature held over text it was not made for")
	}
}

// withoutSig is a commit's text without its gpgsig header and the lines that go on from it.
func withoutSig(raw string) string {
	var out []string
	in := false
	for _, l := range strings.Split(raw, "\n") {
		switch {
		case strings.HasPrefix(l, "gpgsig "):
			in = true
		case in && strings.HasPrefix(l, " "):
		default:
			in = false
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// sigOf is the armored signature of a commit's text (its gpgsig header, the continuation lines' space dropped).
func sigOf(t *testing.T, raw string) string {
	t.Helper()
	var lines []string
	in := false
	for _, l := range strings.Split(raw, "\n") {
		switch {
		case strings.HasPrefix(l, "gpgsig "):
			in = true
			lines = append(lines, strings.TrimPrefix(l, "gpgsig "))
		case in && strings.HasPrefix(l, " "):
			lines = append(lines, strings.TrimPrefix(l, " "))
		default:
			in = false
		}
	}
	return strings.Join(lines, "\n")
}
