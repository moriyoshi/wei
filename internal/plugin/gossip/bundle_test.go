package gossip

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

func packHeader(version, objects uint32) []byte {
	var b bytes.Buffer
	b.WriteString("PACK")
	_ = binary.Write(&b, binary.BigEndian, version)
	_ = binary.Write(&b, binary.BigEndian, objects)
	return b.Bytes()
}

func bundleOf(header string, pack []byte) []byte { return append([]byte(header), pack...) }

var id40 = strings.Repeat("a", 40)

func TestParseBundle(t *testing.T) {
	ok := fmt.Sprintf("# v2 git bundle\n-%s a subject\n%s refs/wei-push/refs/heads/main\n%s refs/tags/v1\n\n", id40, id40, id40)
	h, err := ParseBundle(bytes.NewReader(bundleOf(ok, packHeader(2, 7))))
	if err != nil {
		t.Fatal(err)
	}
	if h.Version != 2 || len(h.Prereqs) != 1 || len(h.Refs) != 2 || h.Objects != 7 || h.Refs[0].Dest != "refs/heads/main" || h.Refs[1].Dest != "refs/tags/v1" {
		t.Errorf("header: %+v", h)
	}
	v3 := fmt.Sprintf("# v3 git bundle\n@object-format=sha1\n%s refs/heads/x\n\n", id40)
	if _, err := ParseBundle(bytes.NewReader(bundleOf(v3, packHeader(3, 0)))); err != nil {
		t.Errorf("v3 with sha1: %v", err)
	}
	long := strings.Repeat("x", 300)
	for name, c := range map[string]struct {
		in   []byte
		want string
	}{
		"empty":           {nil, "ends inside"},
		"not a bundle":    {[]byte("hello\n\n"), "not a git bundle"},
		"v4":              {bundleOf("# v4 git bundle\n\n", nil), "not a git bundle"},
		"sha256":          {bundleOf("# v3 git bundle\n@object-format=sha256\n"+id40+" refs/heads/x\n\n", packHeader(2, 0)), "SHA-1"},
		"filter":          {bundleOf("# v3 git bundle\n@filter=blob:none\n"+id40+" refs/heads/x\n\n", packHeader(2, 0)), "filter"},
		"capability v2":   {bundleOf("# v2 git bundle\n@object-format=sha1\n"+id40+" refs/heads/x\n\n", packHeader(2, 0)), "capability"},
		"no refs":         {bundleOf("# v2 git bundle\n\n", packHeader(2, 0)), "no ref"},
		"short id":        {bundleOf("# v2 git bundle\nabc refs/heads/x\n\n", packHeader(2, 0)), "not a ref"},
		"upper id":        {bundleOf("# v2 git bundle\n"+strings.ToUpper(id40)+" refs/heads/x\n\n", packHeader(2, 0)), "not a ref"},
		"head":            {bundleOf("# v2 git bundle\n"+id40+" HEAD\n\n", packHeader(2, 0)), "not a place"},
		"namespaces":      {bundleOf("# v2 git bundle\n"+id40+" refs/namespaces/m-x/refs/heads/y\n\n", packHeader(2, 0)), "not a place"},
		"namespace part":  {bundleOf("# v2 git bundle\n"+id40+" refs/heads/namespaces/y\n\n", packHeader(2, 0)), "namespace"},
		"dotdot":          {bundleOf("# v2 git bundle\n"+id40+" refs/heads/a..b\n\n", packHeader(2, 0)), ".."},
		"duplicate":       {bundleOf("# v2 git bundle\n"+id40+" refs/heads/x\n"+id40+" refs/wei-push/refs/heads/x\n\n", packHeader(2, 0)), "twice"},
		"prereq after":    {bundleOf("# v2 git bundle\n"+id40+" refs/heads/x\n-"+id40+"\n\n", packHeader(2, 0)), "after a ref"},
		"bad prereq":      {bundleOf("# v2 git bundle\n-zz\n"+id40+" refs/heads/x\n\n", packHeader(2, 0)), "prerequisite"},
		"prereq control":  {bundleOf("# v2 git bundle\n-"+id40+" a\x01b\n"+id40+" refs/heads/x\n\n", packHeader(2, 0)), "comment"},
		"long line":       {bundleOf("# v2 git bundle\n"+id40+" refs/heads/"+strings.Repeat("y", 5000)+"\n\n", packHeader(2, 0)), "longer"},
		"long ref":        {bundleOf("# v2 git bundle\n"+id40+" refs/heads/"+long+"\n\n", packHeader(2, 0)), "longer"},
		"no pack":         {bundleOf("# v2 git bundle\n"+id40+" refs/heads/x\n\n", nil), "no pack"},
		"not a pack":      {bundleOf("# v2 git bundle\n"+id40+" refs/heads/x\n\n", []byte("PLAINTEXTXXXXXXX")), "not a pack"},
		"pack v9":         {bundleOf("# v2 git bundle\n"+id40+" refs/heads/x\n\n", packHeader(9, 0)), "version 9"},
		"too many objs":   {bundleOf("# v2 git bundle\n"+id40+" refs/heads/x\n\n", packHeader(2, api.MaxGossipBundleObjects+1)), "objects"},
		"header no blank": {[]byte("# v2 git bundle\n" + id40 + " refs/heads/x\n"), "ends inside"},
	} {
		if _, err := ParseBundle(bytes.NewReader(c.in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error that says %q", name, err, c.want)
		}
	}
	// Too many refs, too many prerequisites, a header past 64 KiB.
	var b strings.Builder
	b.WriteString("# v2 git bundle\n")
	for i := 0; i <= api.MaxGossipBundleRefs; i++ {
		fmt.Fprintf(&b, "%s refs/heads/b%d\n", id40, i)
	}
	b.WriteString("\n")
	if _, err := ParseBundle(strings.NewReader(b.String())); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("many refs: %v", err)
	}
	b.Reset()
	b.WriteString("# v2 git bundle\n")
	for i := 0; i <= api.MaxGossipBundlePrereqs; i++ {
		fmt.Fprintf(&b, "-%s\n", id40)
	}
	if _, err := ParseBundle(strings.NewReader(b.String())); err == nil {
		t.Error("many prerequisites")
	}
}

// What the parser accepts is always inside the limits and names only places a machine writes: whatever bytes it is given.
func FuzzParseBundle(f *testing.F) {
	good := fmt.Sprintf("# v2 git bundle\n-%s s\n%s refs/wei-push/refs/heads/main\n\n", id40, id40)
	f.Add(bundleOf(good, packHeader(2, 3)))
	f.Add(bundleOf("# v3 git bundle\n@object-format=sha1\n"+id40+" refs/tags/t\n\n", packHeader(3, 0)))
	f.Add([]byte("# v2 git bundle\n\n"))
	f.Add([]byte(strings.Repeat("# v2 git bundle\n", 50)))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, in []byte) {
		h, err := ParseBundle(bytes.NewReader(in))
		if err != nil {
			if _, ok := err.(*ErrBundle); !ok {
				t.Fatalf("an error that is not a refusal: %T %v", err, err)
			}
			return
		}
		if len(h.Refs) == 0 || len(h.Refs) > api.MaxGossipBundleRefs || len(h.Prereqs) > api.MaxGossipBundlePrereqs || h.Objects > api.MaxGossipBundleObjects {
			t.Fatalf("accepted past the limits: %d refs, %d prerequisites, %d objects", len(h.Refs), len(h.Prereqs), h.Objects)
		}
		seen := map[string]bool{}
		for _, r := range h.Refs {
			if CheckRefName(r.Dest) != nil || !hexRe.MatchString(r.ID) || seen[r.Dest] || strings.Contains(r.Dest, "namespaces") {
				t.Fatalf("accepted a ref that is not a place of a machine: %+v", r)
			}
			seen[r.Dest] = true
			if r.Name != r.Dest && r.Name != api.GossipPushRefPrefix+r.Dest {
				t.Fatalf("a ref's name and place disagree: %+v", r)
			}
		}
		for _, p := range h.Prereqs {
			if !hexRe.MatchString(p) {
				t.Fatalf("prerequisite %q", p)
			}
		}
	})
}
