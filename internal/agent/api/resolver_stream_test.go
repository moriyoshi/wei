package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
)

func TestTheQuestionAndTheAnswerHaveOneLineEach(t *testing.T) {
	q, err := ParseResolverQuestion([]byte(`{"name":"example.org","type":1,"dropped":3}`))
	if err != nil || q.Name != "example.org" || q.Type != 1 || q.Dropped != 3 || q.Check() != nil {
		t.Fatalf("%+v %v", q, err)
	}
	// The line must be one value of the right shape (the host answers REFUSED); what the values say is Check's (a name that is not looked up is NXDOMAIN).
	for _, bad := range []string{`{"name":"example.org","type":1,"x":1}`, `{"name":"example.org","type":1}{}`, ``, `[]`, `{"name":1,"type":1}`, `{"name":"example.org","type":"A"}`} {
		if _, err := ParseResolverQuestion([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	// a refusal names the field
	for line, field := range map[string]string{`{"name":"example.org"}`: "type", `{"name":"EXAMPLE.org","type":1}`: "name", `{"name":"example.org","type":65536}`: "type",
		`{"name":"example.org","type":1,"dropped":-1}`: "dropped", `null`: "name", `{"name":"example.org.","type":1}`: "name"} {
		q, err := ParseResolverQuestion([]byte(line))
		if err != nil {
			t.Errorf("%s: %v", line, err)
			continue
		}
		fe, ok := q.Check().(*FieldError)
		if !ok || fe.Field != field {
			t.Errorf("%s: %v", line, q.Check())
		}
	}
	a, err := ParseResolverAnswer([]byte(`{"rcode":0,"addrs":["1.2.3.4","2001:db8::1"]}`))
	if err != nil || len(a.Addrs) != 2 {
		t.Fatalf("%+v %v", a, err)
	}
	for _, bad := range []string{`{"rcode":9}`, `{"rcode":3,"addrs":["1.2.3.4"]}`, `{"rcode":0,"addrs":["0.0.0.0"]}`, `{"rcode":0,"addrs":["224.0.0.1"]}`,
		`{"rcode":3,"ede":7}`, `{"rcode":3,"why":"a\nb"}`, `{"rcode":3,"why":"` + strings.Repeat("x", MaxResolverEDEText+1) + `"}`, `{"rcode":0,"surprise":true}`, `{}{}`} {
		if _, err := ParseResolverAnswer([]byte(bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	// ReadLine: a line ends at a newline, is never longer than the limit, and the rest stays unread
	r := bufio.NewReader(strings.NewReader("abc\ndef\n"))
	if l, err := ReadLine(r, 10); err != nil || string(l) != "abc" {
		t.Errorf("%q %v", l, err)
	}
	if _, err := ReadLine(bufio.NewReader(strings.NewReader(strings.Repeat("a", 50)+"\n")), 10); err == nil {
		t.Error("a long line")
	}
	if _, err := ReadLine(bufio.NewReader(strings.NewReader("no end")), 10); err == nil {
		t.Error("a line with no end")
	}
}

func FuzzResolverQuestion(f *testing.F) {
	for _, s := range []string{`{"name":"example.org","type":1}`, `{"name":"a.b","type":65535,"dropped":1048576}`, `{}`, `null`, `{"name":"\u0000","type":1}`, `{"name":"xn--a.b","type":28}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		q, err := ParseResolverQuestion(line)
		if err != nil {
			return
		}
		// What Check accepts is what the daemon is willing to look up, and it round-trips.
		if err := q.Check(); err != nil {
			if fe, ok := err.(*FieldError); !ok || fe.Field == "" {
				t.Fatalf("a refusal that names no field: %v", err)
			}
			return
		}
		if q.Type < 1 || q.Type > 65535 || q.Dropped < 0 || q.Dropped > MaxResolverDropped || len(q.Name) > 253 || q.Name != strings.ToLower(q.Name) {
			t.Fatalf("%+v", q)
		}
		b, _ := json.Marshal(q)
		if len(b) > MaxResolverQuestionLine {
			t.Fatalf("a question of %d bytes", len(b))
		}
		if q2, err := ParseResolverQuestion(b); err != nil || q2 != q {
			t.Fatalf("round trip: %+v %v", q2, err)
		}
	})
}

func FuzzResolverAnswerLine(f *testing.F) {
	for _, s := range []string{`{"rcode":0,"addrs":["1.2.3.4"]}`, `{"rcode":3,"ede":15,"why":"wei: x"}`, `{"rcode":5,"drop":true}`, `{}`, `null`, `{"rcode":0,"addrs":["::ffff:1.2.3.4"]}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		a, err := ParseResolverAnswer(line)
		if err != nil {
			return
		}
		if len(a.Addrs) > 8 || len(a.Why) > MaxResolverEDEText || (len(a.Addrs) > 0 && a.RCode != ResolverRCodeOK) {
			t.Fatalf("%+v", a)
		}
		for _, s := range a.Addrs {
			ad, err := netip.ParseAddr(s)
			if err != nil || ad.IsUnspecified() || ad.IsMulticast() {
				t.Fatalf("an address that is no address of a host: %q", s)
			}
		}
		for _, c := range []byte(a.Why) {
			if c < 0x20 || c > 0x7e {
				t.Fatalf("a control or non-ASCII byte in the words: %q", a.Why)
			}
		}
		_ = bytes.MinRead
	})
}
