// Package gossipcommit reads and writes Git commit objects as text, for the part of Gossip that publishes what machines made (.agents/docs/design/gossip.md,
// "G5"): the plugin rewrites commits (a new committer, a signature, or one commit made of many), and the daemon looks at what the plugin asks it to sign.
// Both read the same few facts of a commit, and a commit is a guest's data, so the parser takes one exact layout and refuses the rest.
//
// A commit object is a list of headers (`tree`, `parent`, `author`, `committer`, and others such as `encoding`, `mergetag` and `gpgsig`, whose value may
// go on in lines that begin with a space), an empty line, and the message.
package gossipcommit

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// MaxBytes bounds a commit object that is read or signed (a message of a few hundred kilobytes is already a mistake).
const MaxBytes = 256 << 10

// Header is one header of a commit: its name and its value, with the continuation lines joined by a newline (the leading space of each is dropped).
type Header struct {
	Key, Value string
}

// Commit is a commit object.
type Commit struct {
	Headers []Header
	// Message is everything after the empty line that ends the headers, as it is.
	Message []byte
}

var hexRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Parse reads a commit object. It refuses what Git would not write: a header with no name, a first header that is not `tree`, a `tree` or `parent` that is not
// a 40-digit id, no `author` or `committer`, a continuation line before any header, a NUL.
func Parse(raw []byte) (*Commit, error) {
	if len(raw) > MaxBytes {
		return nil, fmt.Errorf("a commit of at most %d bytes", MaxBytes)
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return nil, errors.New("a commit has no NUL byte")
	}
	head, msg := raw, []byte(nil)
	if i := bytes.Index(raw, []byte("\n\n")); i >= 0 {
		head, msg = raw[:i+1], raw[i+2:]
	}
	c := &Commit{Message: msg}
	for _, line := range strings.SplitAfter(string(head), "\n") {
		if line == "" {
			continue
		}
		if !strings.HasSuffix(line, "\n") {
			return nil, errors.New("a header line does not end with a newline")
		}
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, " ") {
			if len(c.Headers) == 0 {
				return nil, errors.New("a continuation line comes before any header")
			}
			c.Headers[len(c.Headers)-1].Value += "\n" + line[1:]
			continue
		}
		k, v, ok := strings.Cut(line, " ")
		if !ok || k == "" {
			// A header with no value is the only thing that has no space (`gpgsig` has one); Git writes none.
			return nil, errors.New("a header has no name or no value")
		}
		c.Headers = append(c.Headers, Header{Key: k, Value: v})
	}
	if len(c.Headers) == 0 || c.Headers[0].Key != "tree" || !hexRe.MatchString(c.Headers[0].Value) {
		return nil, errors.New("a commit begins with its tree")
	}
	seenAuthor, seenCommitter := false, false
	for _, h := range c.Headers[1:] {
		switch h.Key {
		case "tree":
			return nil, errors.New("a commit has one tree")
		case "parent":
			if seenAuthor || !hexRe.MatchString(h.Value) {
				return nil, errors.New("a parent is a 40-digit id that comes before the author")
			}
		case "author":
			seenAuthor = true
		case "committer":
			if !seenAuthor {
				return nil, errors.New("the committer comes after the author")
			}
			seenCommitter = true
		}
	}
	if !seenAuthor || !seenCommitter {
		return nil, errors.New("a commit has an author and a committer")
	}
	return c, nil
}

// Tree is the commit's tree.
func (c *Commit) Tree() string { return c.Headers[0].Value }

// Parents are the commit's parents, in order.
func (c *Commit) Parents() []string {
	var out []string
	for _, h := range c.Headers {
		if h.Key == "parent" {
			out = append(out, h.Value)
		}
	}
	return out
}

// Get is the first header of a name ("" when there is none).
func (c *Commit) Get(key string) string {
	for _, h := range c.Headers {
		if h.Key == key {
			return h.Value
		}
	}
	return ""
}

// Has says whether the commit has a header of the name.
func (c *Commit) Has(key string) bool {
	for _, h := range c.Headers {
		if h.Key == key {
			return true
		}
	}
	return false
}

// Bytes writes the commit as Git does: each header, a continuation line for each newline of a value, the empty line, the message.
func (c *Commit) Bytes() []byte {
	var b bytes.Buffer
	for _, h := range c.Headers {
		b.WriteString(h.Key)
		b.WriteByte(' ')
		b.WriteString(strings.ReplaceAll(h.Value, "\n", "\n "))
		b.WriteByte('\n')
	}
	b.WriteByte('\n')
	b.Write(c.Message)
	return b.Bytes()
}

// IsSignatureHeader says whether a header carries a signature of the commit: they are dropped when a commit is rewritten, since they would not verify.
func IsSignatureHeader(key string) bool { return key == "gpgsig" || key == "gpgsig-sha256" }

// Identity is a name and an address, as a commit line has them.
type Identity struct {
	Name, Email string
}

// ValidIdentity says why an identity can't be written in a commit line ("" when it can): a name and an address, each of printable characters with no `<`, `>`
// or newline (they would end the field), and the name does not begin or end with a space.
func ValidIdentity(i Identity) string {
	for _, f := range []struct{ what, v string }{{"name", i.Name}, {"email", i.Email}} {
		if f.v == "" {
			return "the " + f.what + " is empty"
		}
		if len(f.v) > 100 {
			return "the " + f.what + " is longer than 100 bytes"
		}
		if strings.ContainsAny(f.v, "<>\n\r\x00") || strings.TrimSpace(f.v) != f.v {
			return "the " + f.what + " has a character that a commit line can't carry (< > or a newline), or a space at its ends"
		}
	}
	if !strings.Contains(i.Email, "@") {
		return "the email is an address with an @"
	}
	return ""
}

// Line is the identity as a header's value: `Name <email> 1700000000 +0000`.
func (i Identity) Line(unix int64) string {
	return i.Name + " <" + i.Email + "> " + strconv.FormatInt(unix, 10) + " +0000"
}

// NameOf is the name in an identity line ("" when it has none), for a message that lists authors.
func NameOf(line string) string {
	if i := strings.Index(line, " <"); i > 0 {
		return line[:i]
	}
	return ""
}

// Rewritten is the commit with another list of parents and another committer, and no signature: the rest of the headers and the message are as they were.
func (c *Commit) Rewritten(parents []string, committer Identity, unix int64) *Commit {
	out := &Commit{Message: c.Message}
	out.Headers = append(out.Headers, Header{"tree", c.Tree()})
	for _, p := range parents {
		out.Headers = append(out.Headers, Header{"parent", p})
	}
	out.Headers = append(out.Headers, Header{"author", c.Get("author")}, Header{"committer", committer.Line(unix)})
	for _, h := range c.Headers[1:] {
		switch {
		case h.Key == "parent" || h.Key == "author" || h.Key == "committer" || IsSignatureHeader(h.Key):
		default:
			out.Headers = append(out.Headers, h)
		}
	}
	return out
}

// WithSignature is the commit with the armored signature as its `gpgsig` header, as Git writes it (after the others, before the empty line). The commit must
// have none.
func (c *Commit) WithSignature(armored []byte) (*Commit, error) {
	for _, h := range c.Headers {
		if IsSignatureHeader(h.Key) {
			return nil, errors.New("the commit is signed already")
		}
	}
	sig := strings.TrimRight(strings.ReplaceAll(string(armored), "\r\n", "\n"), "\n")
	if !strings.HasPrefix(sig, "-----BEGIN SSH SIGNATURE-----\n") || !strings.HasSuffix(sig, "\n-----END SSH SIGNATURE-----") || strings.Contains(sig, "\n\n") || bytes.IndexByte([]byte(sig), 0) >= 0 {
		return nil, errors.New("not an armored SSH signature")
	}
	out := &Commit{Message: c.Message, Headers: append(append([]Header(nil), c.Headers...), Header{"gpgsig", sig})}
	return out, nil
}

// CheckForSigning says why a buffer that is asked to be signed is not one that may be: it must be a commit that is not signed, whose tree is one of trees (the
// trees of what a person was shown) and whose committer is the identity (with any date).
func CheckForSigning(data []byte, trees map[string]bool, committer Identity) error {
	c, err := Parse(data)
	if err != nil {
		return fmt.Errorf("not a commit: %w", err)
	}
	for _, h := range c.Headers {
		if IsSignatureHeader(h.Key) {
			return errors.New("the commit has a signature already")
		}
	}
	if !trees[c.Tree()] {
		return errors.New("the commit's tree is not one of those that were shown")
	}
	got := c.Get("committer")
	want := committer.Name + " <" + committer.Email + "> "
	if !strings.HasPrefix(got, want) || !regexp.MustCompile(`^[0-9]{1,12} [+-][0-9]{4}$`).MatchString(strings.TrimPrefix(got, want)) {
		return errors.New("the commit's committer is not the identity that was shown")
	}
	return nil
}
