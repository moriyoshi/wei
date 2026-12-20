package api

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func TestRelayNames(t *testing.T) {
	for _, ok := range []string{"mcp", "certs", "a", "plugin-certs", "x1", strings.Repeat("a", MaxRelayNameLen)} {
		if err := CheckRelayName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", "MCP", "1abc", "-a", "a-", "a--b", "a_b", "a.b", "a/b", "../x", "a b", "a\x00", "a\n", "é", strings.Repeat("a", MaxRelayNameLen+1),
		"ssh", "volumes", "egress", "desktop", // the agent's own
	} {
		if err := CheckRelayName(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestRelayConfigNamesTheFieldThatIsWrong(t *testing.T) {
	for _, c := range []struct {
		cfg   RelayConfig
		field string
	}{
		{RelayConfig{User: "root"}, ""},
		{RelayConfig{User: "root", Protocol: "stdio", MaxConns: 8}, ""},
		{RelayConfig{}, "user"},
		{RelayConfig{User: "a/b"}, "user"},
		{RelayConfig{User: "a\nb"}, "user"},
		{RelayConfig{User: "root", Protocol: "has space"}, "protocol"},
		{RelayConfig{User: "root", Protocol: strings.Repeat("p", 33)}, "protocol"},
		{RelayConfig{User: "root", MaxConns: -1}, "max_conns"},
		{RelayConfig{User: "root", MaxConns: MaxRelayConns + 1}, "max_conns"},
		{RelayConfig{User: "root", Port: 5000}, ""},
		{RelayConfig{User: "root", Port: 80}, "port"},
		{RelayConfig{User: "root", Port: 70000}, "port"},
		{RelayConfig{User: "root", Port: -1}, "port"},
	} {
		err := c.cfg.Check("mcp")
		switch {
		case c.field == "" && err != nil:
			t.Errorf("%+v: %v", c.cfg, err)
		case c.field != "" && (err == nil || !strings.HasPrefix(err.Error(), c.field+":")):
			t.Errorf("%+v: %v, want the field %s", c.cfg, err, c.field)
		}
	}
	if err := (RelayConfig{User: "root"}).Check("ssh"); err == nil || !strings.HasPrefix(err.Error(), "name:") {
		t.Errorf("a reserved name: %v", err)
	}
	if (RelayConfig{}).Conns() != DefaultRelayConns || (RelayConfig{MaxConns: 3}).Conns() != 3 {
		t.Error("Conns")
	}
}

func TestRelayOpenMustNameTheStreamsTarget(t *testing.T) {
	if err := (RelayOpen{Relay: "mcp", Protocol: "stdio"}).Check("mcp"); err != nil {
		t.Fatal(err)
	}
	for _, o := range []RelayOpen{{Relay: "other"}, {Relay: ""}, {Relay: "MCP"}, {Relay: "mcp", Protocol: "a b"}, {Relay: "mcp", Protocol: "x\n"}} {
		if err := o.Check("mcp"); err == nil {
			t.Errorf("%+v was accepted", o)
		}
	}
}

func TestReadRelayLineTakesOneLineAndNothingAfter(t *testing.T) {
	r := bytes.NewReader([]byte("one\ntwo\n"))
	got, err := ReadRelayLine(r)
	if err != nil || string(got) != "one" {
		t.Fatalf("%q %v", got, err)
	}
	if rest := r.Len(); rest != 4 {
		t.Errorf("%d bytes left, want the 4 of the next line", rest)
	}
	if _, err := ReadRelayLine(bytes.NewReader(bytes.Repeat([]byte("x"), MaxRelayLine+1))); !errors.Is(err, ErrRelayLine) {
		t.Errorf("a long line: %v", err)
	}
	if _, err := ReadRelayLine(bytes.NewReader([]byte("no newline"))); err == nil {
		t.Error("an unfinished line")
	}
}

// Whatever a machine puts in an opening, the check accepts only what names the target and has a short label, and what it accepts has
// nothing in it that could be taken for a path or a line.
func FuzzRelayOpenCheck(f *testing.F) {
	f.Add("mcp", "mcp", "stdio")
	f.Add("../x", "mcp", "")
	f.Add("mcp", "mcp", "a\nb")
	f.Fuzz(func(t *testing.T, relay, target, protocol string) {
		o := RelayOpen{Relay: relay, Protocol: protocol}
		if err := o.Check(target); err == nil {
			if relay != target || CheckRelayName(relay) != nil || len(protocol) > 32 || strings.ContainsAny(relay+protocol, " \t\r\n\"\\\x00") {
				t.Fatalf("%+v accepted for %q", o, target)
			}
		}
	})
}

// A relay's name becomes part of a path in the machine (RelayDir): what is accepted can't leave its folder or end it early.
func FuzzRelayName(f *testing.F) {
	for _, s := range []string{"mcp", "..", "a/../b", "a\x00b", "-x", "volumes"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if CheckRelayName(name) != nil {
			return
		}
		p := RelaySocket(RelayDir(name), name)
		if strings.Count(p, "/") != 3 || strings.Contains(p, "..") || strings.ContainsAny(name, "/\x00. ") || !strings.HasPrefix(p, "/run/wei-agent-") {
			t.Fatalf("%q became %q", name, p)
		}
		for _, r := range ReservedRelayNames {
			if name == r {
				t.Fatalf("the reserved name %q was accepted", name)
			}
		}
	})
}

func FuzzReadRelayLine(f *testing.F) {
	f.Add([]byte("a\nb\n"))
	f.Add(bytes.Repeat([]byte("z"), 2000))
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		line, err := ReadRelayLine(r)
		if err != nil {
			return
		}
		if len(line) > MaxRelayLine || bytes.IndexByte(line, '\n') >= 0 {
			t.Fatalf("%d bytes, newline: %v", len(line), bytes.IndexByte(line, '\n') >= 0)
		}
		if consumed := len(data) - r.Len(); consumed != len(line)+1 {
			t.Fatalf("consumed %d for a line of %d", consumed, len(line))
		}
	})
}
