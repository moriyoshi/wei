package gossip

import (
	"crypto/sha1" //nolint:gosec // Git's object names are SHA-1 hashes of the object (this repository is a SHA-1 one); nothing here is a security use
	"encoding/hex"
	"fmt"
	"strings"

	"github.com/moriyoshi/wei/internal/gossipcommit"
)

// The rewrite of what goes to a remote (.agents/docs/design/gossip.md, "The push policy": `sign`): commits made by guests become commits signed by the person,
// either one for one (`resign`: the committer and the signature are the person's, the authors, the messages, the trees and the order are the machine's) or
// as one (`squash`: the whole change in a commit whose message lists the machine's). The functions here are pure: they read commit objects and write commit
// objects, ask a function to sign, and touch no repository; the Publisher stores what they make.

// Rewritten is a commit made by a rewrite: the id it will have and its text.
type Rewritten struct {
	Old, New string
	Raw      []byte
}

// SignText signs the text of a commit (the callback `sign.sshsig` of the daemon) and returns the armored signature.
type SignText func(unsigned []byte) ([]byte, error)

// InCommit is a commit to rewrite, with its id in the repository.
type InCommit struct {
	ID string
	C  *gossipcommit.Commit
}

// ObjectID is the id Git gives a commit object of this text.
func ObjectID(raw []byte) string {
	h := sha1.New() //nolint:gosec // see the import
	fmt.Fprintf(h, "commit %d\x00", len(raw))
	h.Write(raw)
	return hex.EncodeToString(h.Sum(nil))
}

// sign adds a signature of the commit (made over its text without one) when sign is set.
func finish(c *gossipcommit.Commit, sign SignText) ([]byte, error) {
	if sign == nil {
		return c.Bytes(), nil
	}
	sig, err := sign(c.Bytes())
	if err != nil {
		return nil, err
	}
	s, err := c.WithSignature(sig)
	if err != nil {
		return nil, err
	}
	return s.Bytes(), nil
}

// Resign rewrites commits, which are in the order of their history (parents before children), one for one: each gets the person as its committer (at the time
// unix) and the person's signature, and keeps its tree, its author, its message and its other headers; a signature it had is dropped. A parent that is one of the
// commits becomes the rewritten one; a parent that the remote has already becomes what outside says it is there (the commit that an earlier push made of it),
// or, when outside has nothing of it, stays. The rewritten commits are returned in the same order.
func Resign(commits []InCommit, outside map[string]string, id gossipcommit.Identity, unix int64, sign SignText) ([]Rewritten, error) {
	newOf := make(map[string]string, len(commits)+len(outside))
	for k, v := range outside {
		newOf[k] = v
	}
	out := make([]Rewritten, 0, len(commits))
	for _, in := range commits {
		parents := in.C.Parents()
		for i, p := range parents {
			if n, ok := newOf[p]; ok {
				parents[i] = n
			}
		}
		raw, err := finish(in.C.Rewritten(parents, id, unix), sign)
		if err != nil {
			return nil, fmt.Errorf("commit %s: %w", short(in.ID), err)
		}
		n := ObjectID(raw)
		newOf[in.ID] = n
		out = append(out, Rewritten{Old: in.ID, New: n, Raw: raw})
	}
	return out, nil
}

// SquashLines is how many of the machine's commits a squash's message lists.
const SquashLines = 100

// SquashSummary is a commit of the machine as the squash's message lists it (guest text, cleaned).
type SquashSummary struct {
	Subject, Author string
}

// SquashMessage is the message of a squash: what it is and where from, then one line for each of the machine's commits (the subject and the author's name,
// so that nobody's work goes out under the person's name alone), at most SquashLines of them.
func SquashMessage(machine, ref string, commits []SquashSummary) []byte {
	what := "commits"
	if len(commits) == 1 {
		what = "commit"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Squash %d %s from %s/%s\n\n", len(commits), what, machine, strings.TrimPrefix(strings.TrimPrefix(ref, "refs/"), "heads/"))
	for i, c := range commits {
		if i == SquashLines {
			fmt.Fprintf(&b, "... and %d more\n", len(commits)-SquashLines)
			break
		}
		subject := c.Subject
		if subject == "" {
			subject = "(no subject)"
		}
		if c.Author != "" {
			fmt.Fprintf(&b, "- %s (%s)\n", subject, c.Author)
		} else {
			fmt.Fprintf(&b, "- %s\n", subject)
		}
	}
	return []byte(b.String())
}

// Squash makes the one commit that holds a change: the tree of the tip, on top of parent ("" for a commit with none), by and as the person, with the message.
func Squash(tree, parent string, id gossipcommit.Identity, unix int64, message []byte, sign SignText) (Rewritten, error) {
	c := &gossipcommit.Commit{Message: message}
	c.Headers = append(c.Headers, gossipcommit.Header{Key: "tree", Value: tree})
	if parent != "" {
		c.Headers = append(c.Headers, gossipcommit.Header{Key: "parent", Value: parent})
	}
	line := id.Line(unix)
	c.Headers = append(c.Headers, gossipcommit.Header{Key: "author", Value: line}, gossipcommit.Header{Key: "committer", Value: line})
	raw, err := finish(c, sign)
	if err != nil {
		return Rewritten{}, err
	}
	return Rewritten{New: ObjectID(raw), Raw: raw}, nil
}

func short(id string) string {
	if len(id) > 10 {
		return id[:10]
	}
	return id
}
