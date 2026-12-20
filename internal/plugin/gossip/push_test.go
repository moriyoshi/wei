package gossip

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func TestCheckRefName(t *testing.T) {
	for _, c := range []struct {
		ref string
		ok  bool
	}{
		{"refs/heads/main", true},
		{"refs/heads/feature/x-1_2.3", true},
		{"refs/tags/v1.0.0", true},
		{"refs/wip/box-1/1700000000", true},
		{"refs/heads/a@b", true},
		{"refs/heads/", false},
		{"refs/heads", false},
		{"HEAD", false},
		{"refs/remotes/o/main", false},
		{"refs/wei/x", false},
		{"refs/notes/x", false},
		{"refs/namespaces/m-db/refs/heads/x", false},
		{"refs/heads/namespaces/x", false},
		{"refs/heads/a/namespaces", false},
		{"refs/heads/../x", false},
		{"refs/heads/a..b", false},
		{"refs/heads/a//b", false},
		{"refs/heads/a/", false},
		{"refs/heads/a.", false},
		{"refs/heads/.hidden", false},
		{"refs/heads/a/.b", false},
		{"refs/heads/x.lock", false},
		{"refs/heads/x.lock/y", false},
		{"refs/heads/a b", false},
		{"refs/heads/a\tb", false},
		{"refs/heads/a\nb", false},
		{"refs/heads/a\x00b", false},
		{"refs/heads/a~1", false},
		{"refs/heads/a^", false},
		{"refs/heads/a:b", false},
		{"refs/heads/a?b", false},
		{"refs/heads/a*b", false},
		{"refs/heads/a[b", false},
		{"refs/heads/a\\b", false},
		{"refs/heads/a@{1}", false},
		{"refs/heads/\u202eevil", false},
		{"refs/heads/é", false},
		{"refs/heads/" + strings.Repeat("a", api.MaxGossipRefName), false},
		{"refs/heads/" + strings.Repeat("a/", 12) + "x", false},
	} {
		if err := CheckRefName(c.ref); (err == nil) != c.ok {
			t.Errorf("%q: %v, want ok=%v", c.ref, err, c.ok)
		}
	}
}

func cmdLine(old, new, ref string, caps bool) string {
	s := old + " " + new + " " + ref
	if caps {
		s += "\x00 report-status side-band-64k agent=git/2"
	}
	return pkt(s)
}

func TestReadCommands(t *testing.T) {
	id := strings.Repeat("a", 40)
	zero := strings.Repeat("0", 40)
	pack := "PACK\x00\x00\x00\x02rest"
	ok := cmdLine(zero, id, "refs/heads/main", true) + cmdLine(id, zero, "refs/heads/old", false) + "0000"
	cmds, raw, err := ReadCommands(strings.NewReader(ok + pack))
	if err != nil || len(cmds) != 2 || cmds[0].Ref != "refs/heads/main" || !cmds[1].IsDelete() || string(raw) != ok {
		t.Fatalf("%+v %q %v", cmds, raw, err)
	}
	// What was read plus what was not is the whole body, byte for byte.
	r := strings.NewReader(ok + pack)
	_, raw, _ = ReadCommands(r)
	rest := make([]byte, 100)
	n, _ := r.Read(rest)
	if string(raw)+string(rest[:n]) != ok+pack {
		t.Fatal("the bytes were changed")
	}
	for _, c := range []struct{ name, body string }{
		{"empty", ""},
		{"only a flush", "0000"},
		{"bad length", "zzzz"},
		{"a length of one", "0001"},
		{"a length of three", "0003"},
		{"a delimiter", "0001" + cmdLine(zero, id, "refs/heads/x", true) + "0000"},
		{"a huge length", "ffff" + strings.Repeat("a", 100)},
		{"truncated", "0100" + strings.Repeat("a", 20)},
		{"two caps", cmdLine(zero, id, "refs/heads/x", true) + cmdLine(zero, id, "refs/heads/y", true) + "0000"},
		{"a short id", pkt("abc "+id+" refs/heads/x") + "0000"},
		{"an upper case id", pkt(strings.ToUpper(id)+" "+id+" refs/heads/x") + "0000"},
		{"a sha256 id", pkt(strings.Repeat("a", 64)+" "+strings.Repeat("b", 64)+" refs/heads/x") + "0000"},
		{"four fields", pkt(zero+" "+id+" refs/heads/x y") + "0000"},
		{"two fields", pkt(zero+" "+id) + "0000"},
		{"a shallow line", pkt("shallow "+id) + "0000"},
		{"a push cert", pkt("push-cert\x00x") + "0000"},
		{"a bad ref", cmdLine(zero, id, "refs/namespaces/m-db/refs/heads/x", true) + "0000"},
		{"control caps", pkt(zero+" "+id+" refs/heads/x\x00a\x01b") + "0000"},
		{"long caps", pkt(zero+" "+id+" refs/heads/x\x00"+strings.Repeat("a", 2000)) + "0000"},
	} {
		if _, _, err := ReadCommands(strings.NewReader(c.body)); err == nil {
			t.Errorf("%s: taken", c.name)
		} else if _, isPush := err.(*ErrPush); !isPush {
			t.Errorf("%s: %T", c.name, err)
		}
	}
	// The limits: exactly the most is taken, one more is not.
	var b bytes.Buffer
	for i := 0; i < api.MaxGossipPushRefs; i++ {
		b.WriteString(cmdLine(zero, id, fmt.Sprintf("refs/heads/b%d", i), i == 0))
	}
	b.WriteString("0000")
	if cmds, _, err := ReadCommands(bytes.NewReader(b.Bytes())); err != nil || len(cmds) != api.MaxGossipPushRefs {
		t.Fatalf("the most: %d %v", len(cmds), err)
	}
	b.Reset()
	for i := 0; i <= api.MaxGossipPushRefs; i++ {
		b.WriteString(cmdLine(zero, id, fmt.Sprintf("refs/heads/b%d", i), i == 0))
	}
	b.WriteString("0000")
	if _, _, err := ReadCommands(bytes.NewReader(b.Bytes())); err == nil {
		t.Fatal("one more than the most was taken")
	}
	// A list that never ends is cut at the bytes limit.
	endless := strings.NewReader(strings.Repeat(cmdLine(zero, id, "refs/heads/x", false), 100000))
	if _, _, err := ReadCommands(endless); err == nil {
		t.Fatal("an endless list was taken")
	}
}

// Whatever bytes arrive, the command parser either refuses them or gives commands that are all safe to hand to Git: 40-hex ids and a ref that is
// in a place a machine may write, with no namespace in it.
func FuzzReadCommands(f *testing.F) {
	id := strings.Repeat("a", 40)
	zero := strings.Repeat("0", 40)
	f.Add([]byte(cmdLine(zero, id, "refs/heads/main", true) + "0000PACK"))
	f.Add([]byte("0000"))
	f.Add([]byte(pkt("shallow "+id) + "0000"))
	f.Add([]byte("0001" + "ffff"))
	f.Add([]byte(cmdLine(zero, id, "refs/namespaces/x/refs/heads/y", false) + "0000"))
	f.Fuzz(func(t *testing.T, data []byte) {
		cmds, raw, err := ReadCommands(bytes.NewReader(data))
		if err != nil {
			return
		}
		if !bytes.HasPrefix(data, raw) || len(cmds) == 0 || len(cmds) > api.MaxGossipPushRefs {
			t.Fatalf("raw or count: %d commands", len(cmds))
		}
		for _, c := range cmds {
			if !hexRe.MatchString(c.Old) || !hexRe.MatchString(c.New) || CheckRefName(c.Ref) != nil {
				t.Fatalf("a command that was accepted: %+v", c)
			}
			if strings.Contains(c.Ref, "namespaces") || strings.Contains(c.Ref, "..") {
				t.Fatalf("a ref that gets out: %q", c.Ref)
			}
		}
	})
}

func FuzzCheckRefName(f *testing.F) {
	for _, s := range []string{"refs/heads/main", "refs/heads/../x", "refs/namespaces/a/refs/heads/b", "refs/heads/a\x00b", "refs/tags/\u202e"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, ref string) {
		if CheckRefName(ref) != nil {
			return
		}
		// What is accepted is what `git check-ref-format` would accept, and is ASCII of the allowed set.
		for _, r := range ref {
			if r > 0x7e || r < 0x20 {
				t.Fatalf("a character outside ASCII: %q", ref)
			}
		}
		if strings.Contains(ref, "namespaces") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, ".lock") {
			t.Fatalf("accepted %q", ref)
		}
	})
}
