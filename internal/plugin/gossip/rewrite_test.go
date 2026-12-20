package gossip

import (
	"errors"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/gossipcommit"
)

const (
	tA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	tC = "cccccccccccccccccccccccccccccccccccccccc"
	tD = "dddddddddddddddddddddddddddddddddddddddd"
	// the remote's tip, which the first commit is on
	base = "9999999999999999999999999999999999999999"
)

var me = gossipcommit.Identity{Name: "The Person", Email: "person@example.org"}

func mk(tree string, parents []string, author, msg string, extra ...string) *gossipcommit.Commit {
	s := "tree " + tree + "\n"
	for _, p := range parents {
		s += "parent " + p + "\n"
	}
	s += "author " + author + "\ncommitter Machine <m@guest.invalid> 1600000000 +0000\n" + strings.Join(extra, "") + "\n" + msg
	c, err := gossipcommit.Parse([]byte(s))
	if err != nil {
		panic(err)
	}
	return c
}

func fakeSign(unsigned []byte) ([]byte, error) {
	return []byte("-----BEGIN SSH SIGNATURE-----\nSIG" + ObjectID(unsigned)[:8] + "\n-----END SSH SIGNATURE-----\n"), nil
}

func TestResignKeepsAuthorsMessagesTreesAndOrderAndMakesThePersonTheCommitter(t *testing.T) {
	c1 := mk(tA, []string{base}, "Ada <ada@example.org> 1700000000 +0100", "one\n\nbody one\n", "gpgsig -----BEGIN PGP SIGNATURE-----\n x\n -----END PGP SIGNATURE-----\n")
	ids := []string{"1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222", "3333333333333333333333333333333333333333"}
	c2 := mk(tB, []string{ids[0]}, "Bob <bob@example.org> 1700000500 -0500", "two\n")
	c3 := mk(tC, []string{ids[1]}, "Ada <ada@example.org> 1700001000 +0100", "three\n")
	in := []InCommit{{ids[0], c1}, {ids[1], c2}, {ids[2], c3}}
	out, err := Resign(in, nil, me, 1800000000, fakeSign)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 {
		t.Fatalf("%d commits", len(out))
	}
	prev := base
	for i, o := range out {
		c, err := gossipcommit.Parse(o.Raw)
		if err != nil {
			t.Fatalf("commit %d: %v", i, err)
		}
		if o.Old != ids[i] || o.New != ObjectID(o.Raw) {
			t.Errorf("commit %d: ids %s -> %s", i, o.Old, o.New)
		}
		if c.Tree() != []string{tA, tB, tC}[i] {
			t.Errorf("commit %d: tree %s", i, c.Tree())
		}
		if got, want := c.Get("author"), in[i].C.Get("author"); got != want {
			t.Errorf("commit %d: author %q, was %q", i, got, want)
		}
		if got := c.Get("committer"); got != "The Person <person@example.org> 1800000000 +0000" {
			t.Errorf("commit %d: committer %q", i, got)
		}
		if string(c.Message) != string(in[i].C.Message) {
			t.Errorf("commit %d: message %q", i, c.Message)
		}
		if ps := c.Parents(); len(ps) != 1 || ps[0] != prev {
			t.Errorf("commit %d: parents %v, want %s (the order and the shape of the history are the machine's)", i, ps, prev)
		}
		prev = o.New
		if !c.Has("gpgsig") || !strings.Contains(c.Get("gpgsig"), "BEGIN SSH SIGNATURE") {
			t.Errorf("commit %d: not signed by the person: %q", i, c.Get("gpgsig"))
		}
		// the signature is over the commit without it
		unsigned := c.Rewritten(c.Parents(), me, 1800000000)
		sig, _ := fakeSign(unsigned.Bytes())
		want := strings.TrimRight(string(sig), "\n")
		if c.Get("gpgsig") != want {
			t.Errorf("commit %d: the signature is not over the commit's text", i)
		}
	}
	// the machine's own signature went; the first commit's parent is the remote's tip, untouched
	first, _ := gossipcommit.Parse(out[0].Raw)
	if first.Parents()[0] != base || strings.Contains(first.Get("gpgsig"), "PGP") {
		t.Errorf("%v / %q", first.Parents(), first.Get("gpgsig"))
	}
}

func TestResignKeepsAMergesShape(t *testing.T) {
	a := "1111111111111111111111111111111111111111"
	b := "2222222222222222222222222222222222222222"
	m := "3333333333333333333333333333333333333333"
	in := []InCommit{{a, mk(tA, []string{base}, "A <a@x> 1 +0000", "a\n")}, {b, mk(tB, []string{base}, "B <b@x> 2 +0000", "b\n")}, {m, mk(tC, []string{a, b}, "C <c@x> 3 +0000", "merge\n")}}
	out, err := Resign(in, nil, me, 5, fakeSign)
	if err != nil {
		t.Fatal(err)
	}
	merge, _ := gossipcommit.Parse(out[2].Raw)
	if ps := merge.Parents(); len(ps) != 2 || ps[0] != out[0].New || ps[1] != out[1].New {
		t.Errorf("a merge's parents are the rewritten ones, in order: %v", ps)
	}
}

func TestResignWithNoSignerWritesNoSignatureAndAFailureStopsIt(t *testing.T) {
	in := []InCommit{{"1111111111111111111111111111111111111111", mk(tA, []string{base}, "A <a@x> 1 +0000", "a\n")}}
	out, err := Resign(in, nil, me, 5, nil)
	if err != nil || strings.Contains(string(out[0].Raw), "gpgsig") {
		t.Errorf("%v %s", err, out[0].Raw)
	}
	boom := errors.New("the agent is down")
	if _, err := Resign(in, nil, me, 5, func([]byte) ([]byte, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Errorf("a signing failure was not passed on: %v", err)
	}
	if _, err := Resign(in, nil, me, 5, func([]byte) ([]byte, error) { return []byte("not a signature"), nil }); err == nil {
		t.Error("a signature that is none was put in a commit")
	}
}

func TestSquashMessageListsTheCommitsAndTheirAuthors(t *testing.T) {
	msg := string(SquashMessage("web", "refs/heads/feature/x", []SquashSummary{{"add a thing", "Ada"}, {"fix it", "Bob"}, {"", ""}}))
	for _, want := range []string{"Squash 3 commits from web/feature/x\n\n", "- add a thing (Ada)\n", "- fix it (Bob)\n", "- (no subject)\n"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q is not in\n%s", want, msg)
		}
	}
	if one := string(SquashMessage("db", "refs/wip/code/x/y", []SquashSummary{{"only", "Eve"}})); !strings.HasPrefix(one, "Squash 1 commit from db/wip/code/x/y\n") {
		t.Errorf("%q", one)
	}
	many := make([]SquashSummary, SquashLines+7)
	for i := range many {
		many[i] = SquashSummary{Subject: "s", Author: "a"}
	}
	got := string(SquashMessage("web", "refs/heads/x", many))
	if strings.Count(got, "\n- s (a)") != SquashLines || !strings.Contains(got, "... and 7 more\n") {
		t.Errorf("a long list is cut at %d: %d lines, %q", SquashLines, strings.Count(got, "\n- "), got[len(got)-30:])
	}
}

func TestSquashIsOneCommitOfTheTipsTreeOnTheParentBythePerson(t *testing.T) {
	r, err := Squash(tD, base, me, 1800000000, []byte("msg\n"), fakeSign)
	if err != nil {
		t.Fatal(err)
	}
	c, err := gossipcommit.Parse(r.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.Tree() != tD || len(c.Parents()) != 1 || c.Parents()[0] != base {
		t.Errorf("%s %v", c.Tree(), c.Parents())
	}
	want := "The Person <person@example.org> 1800000000 +0000"
	if c.Get("author") != want || c.Get("committer") != want || !strings.Contains(c.Get("gpgsig"), "SSH SIGNATURE") {
		t.Errorf("%q %q", c.Get("author"), c.Get("committer"))
	}
	if r.New != ObjectID(r.Raw) {
		t.Error("the id is not the object's")
	}
	root, err := Squash(tD, "", me, 1, []byte("m"), nil)
	if err != nil || len(mustParse(t, root.Raw).Parents()) != 0 {
		t.Errorf("a first commit has no parent: %v", err)
	}
}

func mustParse(t *testing.T, raw []byte) *gossipcommit.Commit {
	t.Helper()
	c, err := gossipcommit.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
