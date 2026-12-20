package vagrantcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/isoinspect/isoinspecttest"
)

func isoFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "SERVER_EVAL.iso")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBoxCreateEvaluation(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	u := r.project(nil)
	iso := isoFile(t, isoinspecttest.Magic+strings.Repeat("x", 3000))
	res := u.must("box", "create", "--iso", iso, "--edition", "1", "--name", "win-eval", "--accept-licence")
	contains(t, "output", res.out, "Windows Server 2025 (fake)", "FAKE LICENCE TERMS", "SHA-256 of this text", "https://aka.ms/useterms",
		"Successfully created the box 'win-eval'", "Stage: install", "100%")
	list := u.must("box", "list", "--box-info")
	contains(t, "list", list.out, "win-eval (incus, virtual machine, evaluation, until ", "Windows Server 2025 Standard Evaluation")
	mr := u.must("--machine-readable", "box", "list")
	contains(t, "machine readable", mr.out, "box-evaluation-until")
}

func TestBoxCreateLicensedKeyFromAFileNeverShown(t *testing.T) {
	t.Parallel()
	const key = "ABCDE-FGHIJ-KLMNO-PQRST-UVWXY"
	r := startRig(t)
	u := r.project(nil)
	iso := isoFile(t, isoinspecttest.Magic)
	kf := filepath.Join(t.TempDir(), "key.txt")
	_ = os.WriteFile(kf, []byte(key+"\n"), 0o600)
	res := u.must("box", "create", "--iso", iso, "--edition", "2", "--key-file", kf, "--accept-licence", "--disk", "80")
	for _, out := range []string{res.out, res.errOut} {
		if strings.Contains(out, key) {
			t.Fatalf("the key is in the output:\n%s", out)
		}
	}
	list := u.must("box", "list")
	if strings.Contains(list.out, "evaluation") || !strings.Contains(list.out, "windows-server-2025-standard") {
		t.Fatalf("%s", list.out)
	}
	// A licensed edition without a key, and an evaluation with one.
	if res := u.do("box", "create", "--iso", iso, "--edition", "2", "--name", "x", "--accept-licence"); res.code == 0 || !strings.Contains(res.errOut, "needs a product key") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	if res := u.do("box", "create", "--iso", iso, "--edition", "1", "--name", "y", "--key-file", kf, "--accept-licence"); res.code == 0 || !strings.Contains(res.errOut, "takes no product key") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
}

func TestBoxCreateAsksForTermsAndKey(t *testing.T) {
	t.Parallel()
	const key = "ZZZZZ-YYYYY-XXXXX-WWWWW-VVVVV"
	r := startRig(t)
	iso := isoFile(t, isoinspecttest.Magic)
	mk := func(stdin string) *run {
		u := r.project(nil)
		u.tty, u.stdin = true, stdin
		u.tweak = func(a *App) { a.ReadSecret = func(any) (string, error) { return key + "\n", nil } }
		return u
	}
	// Declined: nothing is made.
	res := mk("n\n").do("box", "create", "--iso", iso, "--edition", "2", "--name", "declined")
	if res.code == 0 || !strings.Contains(res.errOut, "not accepted") || !strings.Contains(res.out, "Do you accept these terms") {
		t.Fatalf("%d\n%s\n%s", res.code, res.out, res.errOut)
	}
	if got := mk("").must("box", "list").out; strings.Contains(got, "declined") {
		t.Fatal("a box was made")
	}
	// Accepted.
	res = mk("y\n").must("box", "create", "--iso", iso, "--edition", "2", "--name", "asked")
	if strings.Contains(res.out+res.errOut, key) {
		t.Fatal("the key is in the output")
	}
	contains(t, "output", res.out, "Product key (not shown)", "Successfully created the box 'asked'")
	// No terminal and no --accept-licence.
	u := r.project(nil)
	if res := u.do("box", "create", "--iso", iso, "--edition", "1", "--name", "quiet"); res.code == 0 || !strings.Contains(res.errOut, "--accept-licence") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	// Several editions, no --edition, no terminal.
	if res := u.do("box", "create", "--iso", iso, "--accept-licence"); res.code == 0 || !strings.Contains(res.errOut, "choose one with --edition") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
}

func TestBoxCreateRefusals(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	u := r.project(nil)
	res := u.do("box", "create", "--iso", isoFile(t, "just text"), "--accept-licence")
	if res.code == 0 || !strings.Contains(res.errOut, "can't be used: not a Windows installation disc") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	if res := u.do("box", "create"); res.code == 0 || !strings.Contains(res.errOut, "--iso") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	if res := u.do("box", "create", "--iso", "/nonexistent.iso"); res.code == 0 || !strings.Contains(res.errOut, "can't read the ISO") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	if res := u.do("box", "create", "--iso", isoFile(t, "x"), "--disk", "5"); res.code == 0 || !strings.Contains(res.errOut, "--disk") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	// The key is never an argument.
	if res := u.do("box", "create", "--iso", isoFile(t, "x"), "--key", "ABC"); res.code == 0 {
		t.Fatal("--key was accepted")
	}
}
