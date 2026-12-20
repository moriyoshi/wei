package gossip

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/moriyoshi/wei/api"
)

// What a push says before its pack: Git's receive-pack request begins with one pkt-line for each ref the pusher wants to change
// (`<old> <new> <ref>`, the first with a NUL and the pusher's capabilities after the ref), then a flush-pkt, then the pack. The front reads those lines
// before Git sees a byte of it, and refuses what it does not take: more refs than the limit, a ref outside the places a machine may write, a name Git
// would accept and a person would not mean, a line that is not a command (a push certificate, a shallow line). The pack itself is Git's to check
// (receive.fsckObjects, receive.maxInputSize): the front never reads it.
//
// The places a machine may write are `refs/heads/`, `refs/tags/` and `refs/wip/` of its own namespace. Which namespace is not in the request: it is the
// machine the daemon said the stream is from, set in the environment of the Git process; a ref whose name says `namespaces` is refused, so there is no
// way to write the name of another machine's namespace into one's own.

// ErrPush is a refusal of a push's commands; its text names what is wrong, and the front answers it with 403.
type ErrPush struct{ Why string }

func (e *ErrPush) Error() string { return e.Why }

func refuse(format string, a ...any) error { return &ErrPush{Why: fmt.Sprintf(format, a...)} }

const (
	// maxCommandBytes bounds the commands' text of a push; maxPktData is a pkt-line's data at most.
	maxCommandBytes = 128 << 10
	maxPktData      = 65516
)

// Command is one ref update of a push.
type Command struct {
	Old, New, Ref string
}

var (
	hexRe       = regexp.MustCompile(`^[0-9a-f]{40}$`)
	refCharsRe  = regexp.MustCompile(`^[A-Za-z0-9._/@+=,-]+$`)
	refPrefixes = []string{"refs/heads/", "refs/tags/", "refs/wip/"}
	zeroID      = strings.Repeat("0", 40)
)

// CheckRefName says why a machine may not write the ref (or why it is not a ref name this plugin lists): a place of its own namespace, a name Git
// accepts and nothing odd in it.
func CheckRefName(ref string) error {
	if len(ref) > api.MaxGossipRefName {
		return refuse("the ref name is longer than %d bytes", api.MaxGossipRefName)
	}
	ok := false
	for _, p := range refPrefixes {
		if strings.HasPrefix(ref, p) && len(ref) > len(p) {
			ok = true
		}
	}
	if !ok {
		return refuse("%q is not a place a machine writes: refs/heads/, refs/tags/ and refs/wip/", clip(ref))
	}
	if !refCharsRe.MatchString(ref) {
		return refuse("%q has a character a ref name of this repository does not have (letters, digits and . _ / @ + = , -)", clip(ref))
	}
	if strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".") {
		return refuse("%q is not a ref name Git accepts", clip(ref))
	}
	parts := strings.Split(ref, "/")
	if len(parts) > 12 {
		return refuse("%q has more than 12 parts", clip(ref))
	}
	for _, c := range parts {
		switch {
		case c == "", strings.HasPrefix(c, "."), strings.HasSuffix(c, ".lock"):
			return refuse("%q has a part that Git does not accept (%q)", clip(ref), clip(c))
		case c == "namespaces":
			return refuse("%q has a part called namespaces: a machine's refs are in its own namespace, and no name of a namespace is written in one", clip(ref))
		}
	}
	return nil
}

func clip(s string) string {
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r > 0x7e {
			return '?'
		}
		return r
	}, s)
}

// ReadCommands reads the commands of a receive-pack request from r, up to the flush-pkt, and returns them with the bytes it read (to be given to Git
// before the rest of the body). It refuses what is not a plain command list.
func ReadCommands(r io.Reader) ([]Command, []byte, error) {
	var raw bytes.Buffer
	var cmds []Command
	for {
		var hdr [4]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return nil, nil, refuse("the request ends before the list of refs does")
		}
		raw.Write(hdr[:])
		n, ok := hex4(hdr[:])
		if !ok {
			return nil, nil, refuse("the request is not Git's: a line's length is not four hexadecimal digits")
		}
		if n == 0 { // flush-pkt: the commands end
			if len(cmds) == 0 {
				return nil, nil, refuse("the push changes no ref")
			}
			return cmds, raw.Bytes(), nil
		}
		if n < 4 || n-4 > maxPktData {
			return nil, nil, refuse("a line of the request has a length that is not a pkt-line's")
		}
		if raw.Len()+n > maxCommandBytes {
			return nil, nil, refuse("the list of refs is longer than %d bytes", maxCommandBytes)
		}
		data := make([]byte, n-4)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, nil, refuse("the request ends in the middle of a line")
		}
		raw.Write(data)
		c, err := parseCommand(data, len(cmds) == 0)
		if err != nil {
			return nil, nil, err
		}
		if len(cmds) >= api.MaxGossipPushRefs {
			return nil, nil, refuse("the push changes more than %d refs", api.MaxGossipPushRefs)
		}
		cmds = append(cmds, c)
	}
}

func hex4(b []byte) (int, bool) {
	n := 0
	for _, c := range b {
		switch {
		case c >= '0' && c <= '9':
			n = n<<4 | int(c-'0')
		case c >= 'a' && c <= 'f':
			n = n<<4 | int(c-'a'+10)
		case c >= 'A' && c <= 'F':
			n = n<<4 | int(c-'A'+10)
		default:
			return 0, false
		}
	}
	return n, true
}

// parseCommand reads `<old> <new> <ref>` (the first line has `\0capabilities` after it, and no other has).
func parseCommand(data []byte, first bool) (Command, error) {
	line := data
	if i := bytes.IndexByte(data, 0); i >= 0 {
		if !first {
			return Command{}, refuse("only the first line of the request has capabilities")
		}
		caps := data[i+1:]
		if len(caps) > 1024 {
			return Command{}, refuse("the capabilities of the request are longer than 1024 bytes")
		}
		for _, c := range caps {
			if c < 0x20 || c > 0x7e {
				return Command{}, refuse("the capabilities of the request have a character that is not printable ASCII")
			}
		}
		line = data[:i]
	}
	line = bytes.TrimSuffix(line, []byte("\n"))
	f := strings.Split(string(line), " ")
	if len(f) != 3 {
		// A shallow line, a push certificate, anything else.
		return Command{}, refuse("a line of the request is not a ref update (<old> <new> <ref>): shallow lines and push certificates are not taken")
	}
	c := Command{Old: f[0], New: f[1], Ref: f[2]}
	if !hexRe.MatchString(c.Old) || !hexRe.MatchString(c.New) {
		return Command{}, refuse("an object name of the request is not 40 hexadecimal digits (SHA-1 repositories only)")
	}
	if err := CheckRefName(c.Ref); err != nil {
		return Command{}, err
	}
	return c, nil
}

// IsDelete says whether the command removes its ref.
func (c Command) IsDelete() bool { return c.New == zeroID }
