package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"

	"github.com/moriyoshi/wei/internal/egress/dest"
)

// The lines of a stream of the resolver's control session (phase 2, .agents/docs/design/agent-resolver.md, "The protocol on the channel"). The agent
// opens one stream for each question about a name outside the zone, sends one ResolverQuestion line, and reads one ResolverAnswer line. The host
// never parses a DNS message of the guest: what it parses is this one line of known fields, at most MaxResolverQuestionLine bytes, and it
// judges the name as it judges every other (the question carries no machine: the host knows which session it came from).

// ResolverQuestion is what the agent asks the host. Everything in it is the guest's text and is checked again.
type ResolverQuestion struct {
	// Name is the name asked about: lower case ASCII without a final dot, as dest.CheckName takes it (the host repeats the check).
	Name string `json:"name"`
	// Type is the DNS type number. Any number may come: the host's table decides, so that a tunnel through TXT is seen, counted and audited by the
	// host and not only refused in the agent.
	Type int `json:"type"`
	// Dropped is how many questions the agent's own bucket dropped since the last stream, so that a flood it absorbed is still seen.
	Dropped int `json:"dropped,omitempty"`
}

// MaxResolverDropped is the most a Dropped is believed to be.
const MaxResolverDropped = 1 << 20

// FieldError is a refusal that names the field.
type FieldError struct{ Field, Msg string }

func (e *FieldError) Error() string { return e.Field + ": " + e.Msg }

func fieldErr(field, format string, a ...any) error {
	return &FieldError{Field: field, Msg: fmt.Sprintf(format, a...)}
}

// Check says what is wrong with a question, naming the field.
func (q ResolverQuestion) Check() error {
	if q.Name != strings.ToLower(q.Name) || strings.HasSuffix(q.Name, ".") {
		return fieldErr("name", "%q is not lower case without a final dot", clip(q.Name))
	}
	if _, err := dest.CheckName(q.Name); err != nil {
		return fieldErr("name", "%q is not a name that is looked up: %v", clip(q.Name), err)
	}
	if q.Type < 1 || q.Type > 65535 {
		return fieldErr("type", "%d is not a DNS type number", q.Type)
	}
	if q.Dropped < 0 || q.Dropped > MaxResolverDropped {
		return fieldErr("dropped", "%d is not between 0 and %d", q.Dropped, MaxResolverDropped)
	}
	return nil
}

// ReadLine reads one line of at most max bytes (without its newline) from r, a byte at a time of what the reader buffers: a line that is longer is
// an error, and so is the end of the input before the newline.
func ReadLine(r interface{ ReadByte() (byte, error) }, max int) ([]byte, error) {
	var line []byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			if errors.Is(err, io.EOF) && len(line) > 0 {
				return nil, io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if b == '\n' {
			return line, nil
		}
		if len(line) >= max {
			return nil, fmt.Errorf("the line is longer than %d bytes", max)
		}
		line = append(line, b)
	}
}

func strictDecode(line []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
			return fieldErr(strings.Trim(name, `"`), "is not a field of this line")
		}
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			return fieldErr(te.Field, "has the wrong kind of value")
		}
		return fmt.Errorf("the line is not understood: %v", err)
	}
	if dec.More() {
		return errors.New("the line has more than one value")
	}
	return nil
}

// ParseResolverQuestion reads the agent's line.
func ParseResolverQuestion(line []byte) (ResolverQuestion, error) {
	var q ResolverQuestion
	if len(line) > MaxResolverQuestionLine {
		return q, fmt.Errorf("the line is longer than %d bytes", MaxResolverQuestionLine)
	}
	if err := strictDecode(line, &q); err != nil {
		return ResolverQuestion{}, err
	}
	return q, nil
}

// DNS response codes of an answer line.
const (
	ResolverRCodeOK       = 0
	ResolverRCodeServFail = 2
	ResolverRCodeNXDomain = 3
	ResolverRCodeRefused  = 5
)

// Extended DNS error codes (RFC 8914) an answer may carry. The text is the host's own words and says why.
const (
	ResolverEDEOther      = 0
	ResolverEDEBlocked    = 15
	ResolverEDEProhibited = 18
	ResolverEDENetwork    = 23
)

// MaxResolverEDEText is the longest text of an extended error.
const MaxResolverEDEText = 160

// ResolverAnswer is the host's line.
type ResolverAnswer struct {
	// RCode is 0, 2 (SERVFAIL), 3 (NXDOMAIN) or 5 (REFUSED).
	RCode int `json:"rcode"`
	// Addrs are the addresses of an allowed A or AAAA, at most MaxResolverAnswer.
	Addrs []string `json:"addrs,omitempty"`
	// EDE and Why are the extended error: its code (0: none) and a short text.
	EDE int    `json:"ede,omitempty"`
	Why string `json:"why,omitempty"`
	// Drop says that the agent is to give no answer at all (a lookup over the host's limit): a UDP query is not answered, a TCP connection is closed.
	Drop bool `json:"drop,omitempty"`
}

// Check says what is wrong with an answer, naming the field.
func (a ResolverAnswer) Check() error {
	switch a.RCode {
	case ResolverRCodeOK, ResolverRCodeServFail, ResolverRCodeNXDomain, ResolverRCodeRefused:
	default:
		return fieldErr("rcode", "%d is not 0, 2, 3 or 5", a.RCode)
	}
	if len(a.Addrs) > MaxResolverAnswer {
		return fieldErr("addrs", "more than %d addresses", MaxResolverAnswer)
	}
	for i, s := range a.Addrs {
		p, err := netip.ParseAddr(s)
		if err != nil || p.Zone() != "" || p.Is4In6() || p.IsUnspecified() || p.IsMulticast() {
			return fieldErr(fmt.Sprintf("addrs/%d", i), "%q is not a unicast address", clip(s))
		}
	}
	if a.RCode != ResolverRCodeOK && len(a.Addrs) > 0 {
		return fieldErr("addrs", "an answer with rcode %d has addresses", a.RCode)
	}
	switch a.EDE {
	case ResolverEDEOther, ResolverEDEBlocked, ResolverEDEProhibited, ResolverEDENetwork:
	default:
		return fieldErr("ede", "%d is not a code the agent carries", a.EDE)
	}
	if len(a.Why) > MaxResolverEDEText {
		return fieldErr("why", "longer than %d bytes", MaxResolverEDEText)
	}
	for _, c := range []byte(a.Why) {
		if c < 0x20 || c > 0x7e {
			return fieldErr("why", "has a character that is not printable ASCII")
		}
	}
	return nil
}

// ParseResolverAnswer reads the host's line.
func ParseResolverAnswer(line []byte) (ResolverAnswer, error) {
	var a ResolverAnswer
	if len(line) > MaxResolverAnswerLine {
		return a, fmt.Errorf("the line is longer than %d bytes", MaxResolverAnswerLine)
	}
	if err := strictDecode(line, &a); err != nil {
		return ResolverAnswer{}, err
	}
	if err := a.Check(); err != nil {
		return ResolverAnswer{}, err
	}
	return a, nil
}
