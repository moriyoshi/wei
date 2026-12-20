package devicelabel

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"
)

var labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func TestDeviceLabel(t *testing.T) {
	for _, c := range []struct{ env, machine, want string }{
		{"shop", "web", "web-shop"},
		{"My_Shop", "Web_1", "web-1-my-shop"},
		{"shop", "db.2", "db-2-shop"},
		{"shop", "web__x..y--z", "web-x-y-z-shop"},
		{"shop", "web.", "web-shop"},
		{"shop", "1web", "1web-shop"},
		{"_shop_", "web", "web-shop"},
		{"__", "web", "web-env"}, // an environment of underscores only
		{"A", "B", "b-a"},
		{"shop", "web-", "web-shop"},
		{"shop", "a_b_", "a-b-shop"},
	} {
		got := DeviceLabel(c.env, c.machine)
		if got != c.want {
			t.Errorf("DeviceLabel(%q, %q) = %q, want %q", c.env, c.machine, got, c.want)
		}
		if !labelRE.MatchString(got) {
			t.Errorf("%q is not a DNS label", got)
		}
	}
}

// The label is a DNS label whatever the names are; a long one ends in a hash, keeps something of both parts and stays
// the same for the same names.
func TestDeviceLabelLengths(t *testing.T) {
	for _, c := range []struct {
		env, machine string
		hashed       bool
	}{
		{strings.Repeat("e", 30), strings.Repeat("m", 32), false}, // 32+1+30 = 63
		{strings.Repeat("e", 31), strings.Repeat("m", 32), true},  // 64
		{strings.Repeat("e", 300), "web", true},
		{"shop", strings.Repeat("m", 63), true},
		{strings.Repeat("e", 256), strings.Repeat("m", 63), true},
		{"a", strings.Repeat("m", 63), true},
		{strings.Repeat("e_", 150), strings.Repeat("M.", 31) + "x", true},
	} {
		l := DeviceLabel(c.env, c.machine)
		if !labelRE.MatchString(l) || len(l) > 63 {
			t.Errorf("%d/%d chars: %q is not a label", len(c.env), len(c.machine), l)
		}
		sum := regexp.MustCompile(`-[0-9a-f]{6}$`).MatchString(l)
		if c.hashed && !sum {
			t.Errorf("%q should end in a hash", l)
		}
		if !c.hashed && l != strings.ToLower(c.machine)+"-"+strings.ToLower(c.env) {
			t.Errorf("%q should be the plain label", l)
		}
		if l != DeviceLabel(c.env, c.machine) {
			t.Errorf("not stable")
		}
		if c.hashed {
			m, e := part(c.machine, "machine"), part(c.env, "env")
			body := strings.TrimSuffix(l[:len(l)-7], "")
			if !strings.HasPrefix(body, m[:1]) || !strings.Contains(body, "-"+e[:1]) {
				t.Errorf("%q lost one of the parts (%q, %q)", l, m, e)
			}
		}
	}
	// In proportion: the long part keeps more.
	l := DeviceLabel(strings.Repeat("e", 300), "web")
	if l2 := DeviceLabel("shop", strings.Repeat("m", 63)); !strings.HasSuffix(l2[:len(l2)-7], "-shop") || len(l2) != 63 {
		t.Errorf("a short environment is kept whole: %q", l2)
	}
	if l3 := DeviceLabel(strings.Repeat("e", 100), strings.Repeat("m", 50)); len(l3) != 63 || strings.Count(l3, "m") < 15 || strings.Count(l3, "e") < 25 {
		t.Errorf("both long parts keep a share: %q", l3)
	}
	if !strings.HasPrefix(l, "web-eee") || len(l) != 63 {
		t.Errorf("%q", l)
	}
}

// Names that make the same text are told apart by the hash, which depends on the original names (case and the
// separators included), and the hashed label is never the plain one.
func TestDeviceLabelHashedTellsApart(t *testing.T) {
	seen := map[string]string{}
	for _, m := range []string{"web_1", "web.1", "Web_1", "WEB_1", "web-1", "web__1"} {
		plain := DeviceLabel("shop", m)
		if plain != "web-1-shop" {
			t.Errorf("%q: %q", m, plain)
		}
		h := DeviceLabelHashed("shop", m)
		if h == plain || !labelRE.MatchString(h) || !strings.HasPrefix(h, "web-1-shop-") {
			t.Errorf("%q: hashed %q", m, h)
		}
		if other, ok := seen[h]; ok {
			t.Errorf("%q and %q have the same hashed label %q", m, other, h)
		}
		seen[h] = m
	}
	if DeviceLabelHashed("shop", "web_1", 10) == DeviceLabelHashed("shop", "web_1") || len(DeviceLabelHashed("shop", "web_1", 10)) != len("web-1-shop-")+10 {
		t.Error("a longer hash was not made")
	}
	// The hash is of the machine, a NUL and the environment, as the design says.
	if got := DeviceLabelHashed("shop", "web_1"); got != "web-1-shop-"+sha6("web_1\x00shop") {
		t.Errorf("%q", got)
	}
}

func sha6(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:6]
}
