package gossip

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// A bundle is what a machine in `mount` mode puts in its inbox instead of pushing: a text header (the refs it carries and the commits it needs
// already) and a pack. The plugin reads the header itself, strictly, before Git sees a byte: Git's own reader takes more than this plugin wants to
// (v3 capabilities such as filters, object formats, refs of any name), and what is not plainly a list of the places a machine writes is not worth
// handing to a process that will parse a pack from the same bytes.
//
//	# v2 git bundle\n
//	-<40 hex> <comment>\n      (prerequisites: none to 1000)
//	<40 hex> <refname>\n       (refs: 1 to 100)
//	\n
//	PACK <version 2 or 3> <objects, 4 bytes>...

// BundleRef is one ref a bundle carries: the commit, the name as the bundle writes it, and the ref of the machine's namespace it becomes.
type BundleRef struct {
	ID   string
	Name string
	Dest string
}

// BundleHeader is what a bundle says before its pack.
type BundleHeader struct {
	Version int
	Prereqs []string
	Refs    []BundleRef
	Objects uint32
}

const (
	maxBundleHeader = 64 << 10
	maxBundleLine   = 4096
)

// ErrBundle is a refusal of a bundle; its text names what is wrong in words that are safe to show (no byte of the guest's goes in it uncleaned).
type ErrBundle struct{ Why string }

func (e *ErrBundle) Error() string { return e.Why }

func bad(format string, a ...any) error { return &ErrBundle{Why: fmt.Sprintf(format, a...)} }

// BundleDest says which place of a machine's namespace a ref of a bundle is for, or why it is not one: the agent writes `refs/wei-push/<ref>`, and a
// bundle that names `refs/heads/x` itself (made by hand with git) is taken as that ref. A name that is not a branch, a tag or a wip ref of the usual
// kind (CheckRefName) is refused.
func BundleDest(name string) (string, error) {
	dest := strings.TrimPrefix(name, api.GossipPushRefPrefix)
	if len(name) > len(api.GossipPushRefPrefix)+api.MaxGossipRefName+1 {
		return "", bad("a ref's name is longer than %d bytes", api.MaxGossipRefName)
	}
	if err := CheckRefName(dest); err != nil {
		return "", bad("the ref %s: %s", clip(name), err.Error())
	}
	return dest, nil
}

// ParseBundle reads a bundle's header from r and the first twelve bytes of its pack, and checks both against the limits: nothing past the pack's header is
// read (Git reads the pack, with its own limits and fsck). A refusal is an *ErrBundle.
func ParseBundle(r io.Reader) (*BundleHeader, error) {
	br := bufio.NewReaderSize(r, maxBundleLine)
	total := 0
	line := func() (string, error) {
		b, err := br.ReadSlice('\n')
		total += len(b)
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			return "", bad("a line of the bundle's header is longer than %d bytes", maxBundleLine)
		case err != nil:
			return "", bad("the bundle ends inside its header")
		case total > maxBundleHeader:
			return "", bad("the bundle's header is longer than %d bytes", maxBundleHeader)
		}
		return string(b[:len(b)-1]), nil
	}
	first, err := line()
	if err != nil {
		return nil, err
	}
	h := &BundleHeader{}
	switch first {
	case "# v2 git bundle":
		h.Version = 2
	case "# v3 git bundle":
		h.Version = 3
	default:
		return nil, bad("this is not a git bundle (its first line is not %q)", "# v2 git bundle")
	}
	seen := map[string]bool{}
	for {
		l, err := line()
		if err != nil {
			return nil, err
		}
		switch {
		case l == "":
			goto pack
		case l[0] == '@':
			if h.Version != 3 || len(h.Prereqs) > 0 || len(h.Refs) > 0 {
				return nil, bad("a capability line is where a v3 bundle does not have one")
			}
			if l != "@object-format=sha1" {
				return nil, bad("the bundle asks for %s: only SHA-1 bundles with no filter are taken", clip(l))
			}
		case l[0] == '-':
			if len(h.Refs) > 0 {
				return nil, bad("a prerequisite comes after a ref")
			}
			if len(h.Prereqs) >= api.MaxGossipBundlePrereqs {
				return nil, bad("the bundle needs more than %d commits", api.MaxGossipBundlePrereqs)
			}
			id, comment, _ := strings.Cut(l[1:], " ")
			if !hexRe.MatchString(id) {
				return nil, bad("a prerequisite is not a 40-digit object name")
			}
			if len(comment) > 200 || strings.ContainsFunc(comment, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
				return nil, bad("a prerequisite has a comment that is long or has control characters")
			}
			h.Prereqs = append(h.Prereqs, id)
		default:
			if len(h.Refs) >= api.MaxGossipBundleRefs {
				return nil, bad("the bundle has more than %d refs", api.MaxGossipBundleRefs)
			}
			id, name, ok := strings.Cut(l, " ")
			if !ok || !hexRe.MatchString(id) || name == "" {
				return nil, bad("a line of the bundle's header is not a ref (<40 hex digits> <name>)")
			}
			dest, err := BundleDest(name)
			if err != nil {
				return nil, err
			}
			if seen[dest] {
				return nil, bad("the bundle has the ref %s twice", clip(dest))
			}
			seen[dest] = true
			h.Refs = append(h.Refs, BundleRef{ID: id, Name: name, Dest: dest})
		}
	}
pack:
	if len(h.Refs) == 0 {
		return nil, bad("the bundle has no ref")
	}
	var ph [12]byte
	if _, err := io.ReadFull(br, ph[:]); err != nil {
		return nil, bad("the bundle has no pack after its header")
	}
	if string(ph[:4]) != "PACK" {
		return nil, bad("the bundle's data is not a pack")
	}
	if v := binary.BigEndian.Uint32(ph[4:8]); v != 2 && v != 3 {
		return nil, bad("the bundle's pack is of version %d: 2 and 3 are taken", v)
	}
	h.Objects = binary.BigEndian.Uint32(ph[8:12])
	if h.Objects > api.MaxGossipBundleObjects {
		return nil, bad("the bundle's pack has %d objects, more than the %d that are taken", h.Objects, api.MaxGossipBundleObjects)
	}
	return h, nil
}
