package config

import (
	"strings"
	"testing"
)

func TestUSBSettings(t *testing.T) {
	c, err := Parse([]byte(""))
	if err != nil || !c.USB.On() || c.USB.SpecHonored() || c.USB.AllowIsolated {
		t.Fatalf("the defaults are on, a Vagrantfile refused, isolated machines refused: %+v %v", c.USB, err)
	}
	c, err = Parse([]byte("usb:\n  enabled: false\n  spec: honor\n  allow_isolated: true\n  allow: [\"0483:*\", \"10c4:ea60\"]\n  deny: [\"*:0001\"]\n"))
	if err != nil || c.USB.On() || !c.USB.SpecHonored() || !c.USB.AllowIsolated || len(c.USB.Allow) != 2 || len(c.USB.Deny) != 1 {
		t.Fatalf("%+v %v", c.USB, err)
	}
	for _, bad := range []struct{ in, field string }{
		{"spec: propose", "usb.spec"},
		{"allow: [\"nonsense\"]", "usb.allow"},
		{"deny: [\"0483\"]", "usb.deny"},
		{"deny: [\"0483:ZZZZ\"]", "usb.deny"},
		{"allow: [\"0483:DF11\"]", "usb.allow"}, // ids are lower case, as Incus wants them
		{"colour: red", "colour"},
	} {
		_, err := Parse([]byte("usb:\n  " + bad.in + "\n"))
		if err == nil || !strings.Contains(err.Error(), bad.field) {
			t.Errorf("%s: %v", bad.in, err)
		}
	}
}

func TestUSBPatterns(t *testing.T) {
	for _, c := range []struct {
		pattern, v, p string
		ok, match     bool
	}{
		{"0483:df11", "0483", "df11", true, true},
		{"0483:*", "0483", "df11", true, true},
		{"*:df11", "0483", "df11", true, true},
		{"*:*", "0483", "df11", true, true},
		{"0483:df11", "0483", "0001", true, false},
		{"0483", "", "", false, false},
		{"0483:df1", "", "", false, false},
		{"", "", "", false, false},
	} {
		if USBPatternOK(c.pattern) != c.ok || (c.ok && USBPatternMatches(c.pattern, c.v, c.p) != c.match) {
			t.Errorf("%q: ok %v match %v", c.pattern, USBPatternOK(c.pattern), USBPatternMatches(c.pattern, c.v, c.p))
		}
	}
}
