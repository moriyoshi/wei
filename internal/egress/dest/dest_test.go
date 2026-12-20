package dest

import (
	"net/netip"
	"strings"
	"testing"
)

func TestParseTarget(t *testing.T) {
	good := map[string]Target{
		"pypi.org":              {Name: "pypi.org", Port: 443},
		"PyPI.Org":              {Name: "pypi.org", Port: 443},
		"pypi.org.":             {Name: "pypi.org", Port: 443},
		"8.8.8.8":               {Addr: netip.MustParseAddr("8.8.8.8"), Port: 443},
		"[2606:4700::1]":        {Addr: netip.MustParseAddr("2606:4700::1"), Port: 443},
		"xn--bcher-kva.example": {Name: "xn--bcher-kva.example", Port: 443},
	}
	for in, want := range good {
		got, err := ParseTarget(in, 443)
		if err != nil || got != want {
			t.Errorf("%q: %+v, %v (want %+v)", in, got, err, want)
		}
	}
	for _, in := range []string{
		"", "a b", "a@b.example", "user@host", "host/path", "host?x", "host#x", "a\x00b", "a\r\nb", "::1", "[::1%eth0]", "[fe80::1%eth0]",
		"1.2.3", "1.2.3.4.5", "1.2.3.256", "0x7f.1", "017700000001", "2130706433", "127.1", "a..b", "-a.example", "a-.example", ".a.example",
		strings.Repeat("a", 64) + ".example", strings.Repeat("a.", 130) + "example", "exa mple.org", "ex_ample.org", "1.example.123", "[1.2.3.4]", "[bad",
		"bücher.example",
	} {
		if got, err := ParseTarget(in, 443); err == nil {
			t.Errorf("%q was accepted: %+v", in, got)
		}
	}
	for _, p := range []int{0, -1, 65536, 1 << 20} {
		if _, err := ParseTarget("a.example", p); err == nil {
			t.Errorf("port %d was accepted", p)
		}
	}
	// IPv4-mapped IPv6 means the IPv4 address (and must not hide a private one).
	if got, err := ParseTarget("[::ffff:10.0.0.1]", 80); err != nil || got.Addr != netip.MustParseAddr("10.0.0.1") {
		t.Errorf("mapped: %+v %v", got, err)
	}
}

func TestSplitHostPort(t *testing.T) {
	for in, want := range map[string]struct {
		h string
		p int
	}{"a.example:443": {"a.example", 443}, "[::1]:80": {"[::1]", 80}, "1.2.3.4:8080": {"1.2.3.4", 8080}} {
		h, p, err := SplitHostPort(in)
		if err != nil || h != want.h || p != want.p {
			t.Errorf("%q: %q %d %v", in, h, p, err)
		}
	}
	for _, in := range []string{"a.example", "a.example:", "a.example:x", ":80", "a.example:99999", "a:1:2", "[::1]", "[::1]x:80"} {
		if _, _, err := SplitHostPort(in); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
}

// The static table of what is never reachable, one address at a time.
func TestStaticRefusals(t *testing.T) {
	refused := []string{
		"0.0.0.0", "0.1.2.3", "10.0.0.1", "10.255.255.255", "100.64.0.1", "100.127.255.255", "127.0.0.1", "127.255.255.254", "169.254.169.254", "169.254.0.1",
		"172.16.0.1", "172.31.255.255", "192.0.0.1", "192.0.2.1", "192.88.99.1", "192.168.0.1", "192.168.255.255", "198.18.0.1", "198.19.255.255",
		"198.51.100.1", "203.0.113.1", "224.0.0.1", "239.255.255.250", "240.0.0.1", "255.255.255.255",
		"::", "::1", "fe80::1", "fc00::1", "fd12:3456::1", "ff02::1", "2001:db8::1", "2002::1", "2001::1", "3fff::1", "64:ff9b::1", "::ffff:10.0.0.1", "::ffff:127.0.0.1",
		"::ffff:169.254.169.254", "100::1", "5f00::1", "1::1", "4000::1", "8000::1",
	}
	for _, s := range refused {
		a := netip.MustParseAddr(s)
		if Static(a.Unmap()) == "" {
			t.Errorf("%s is not refused", s)
		}
	}
	allowed := []string{
		"1.1.1.1", "8.8.8.8", "9.9.9.9", "11.0.0.1", "100.63.255.255", "100.128.0.1", "126.255.255.255", "128.0.0.1", "169.253.255.255", "169.255.0.1", "172.15.255.255",
		"172.32.0.1", "192.0.1.1", "192.167.255.255", "192.169.0.1", "198.17.255.255", "198.20.0.1", "223.255.255.255",
		"2606:4700:4700::1111", "2a00:1450:4001::1", "2620:fe::fe", "2001:4860:4860::8888",
	}
	for _, s := range allowed {
		a := netip.MustParseAddr(s)
		if why := Static(a); why != "" {
			t.Errorf("%s is refused: %s", s, why)
		}
	}
}

func TestStaticPrefixRefusesAnyOverlap(t *testing.T) {
	for _, s := range []string{"10.0.0.0/8", "10.1.0.0/16", "127.0.0.1/32", "169.254.0.0/16", "192.168.1.0/24", "fe80::/10", "fc00::/7", "224.0.0.0/4"} {
		if StaticPrefix(netip.MustParsePrefix(s)) == "" {
			t.Errorf("%s is not refused", s)
		}
	}
	// A range that holds reachable addresses as well is not refused as a whole: the refusal at connect time takes the rest.
	for _, s := range []string{"8.8.8.0/24", "1.1.1.1/32", "2606:4700::/32", "172.32.0.0/16", "0.0.0.0/0", "::/0", "8.0.0.0/4"} {
		if why := StaticPrefix(netip.MustParsePrefix(s)); why != "" {
			t.Errorf("%s: %s", s, why)
		}
	}
}

func TestPatterns(t *testing.T) {
	for in, want := range map[string]string{
		"*": "*", "PyPI.org": "pypi.org", "*.Example.COM": "*.example.com", "**.Example.COM": "**.example.com", "pypi.org.": "pypi.org",
		"*.example.com.": "*.example.com", "**.example.com.": "**.example.com", "*.bücher.example": "*.xn--bcher-kva.example", "**.BÜCHER.example": "**.xn--bcher-kva.example",
		"*.xn--bcher-kva.example": "*.xn--bcher-kva.example", "8.8.8.8": "8.8.8.8",
		"8.8.8.9/24": "8.8.8.0/24", "2606:4700::1": "2606:4700::1", "bücher.example": "xn--bcher-kva.example",
	} {
		p, err := ParsePattern(in)
		if err != nil || p.String() != want {
			t.Errorf("%q: %v %v (want %q)", in, p, err, want)
		}
	}
	for _, in := range []string{"", "a b", "a@b", "*.*.example", "a.*.example", "*example.com", "**", "*.", "**.", "***.example", "***", "a*.example.com", "*x.com", "x.*.com", "**.*.example", "*.**.example", "**x.example", "**example.com", "*.example.*", "**.a.**.example", "*..example", "**..example", "* .example", "10.0.0.0/33", "::ffff:1.2.3.0/120", "a/b", "http://a.example"} {
		if _, err := ParsePattern(in); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
	w, _ := ParsePattern("*.example.org")
	for name, want := range map[string]bool{"a.example.org": true, "a.b.example.org": false, "example.org": false, "badexample.org": false, "example.org.evil.com": false, ".example.org": false, "xn--bcher-kva.example.org": true} {
		if w.MatchName(name) != want {
			t.Errorf("*.example.org vs %s: %v", name, !want)
		}
	}
	d, _ := ParsePattern("**.example.org")
	for name, want := range map[string]bool{"a.example.org": true, "a.b.example.org": true, "x.y.z.example.org": true, "example.org": false, "badexample.org": false, "example.org.evil.com": false, "a.example.org.evil.com": false, ".example.org": false} {
		if d.MatchName(name) != want {
			t.Errorf("**.example.org vs %s: %v", name, !want)
		}
	}
	if w.MatchAddr(netip.MustParseAddr("8.8.4.4")) || d.MatchAddr(netip.MustParseAddr("8.8.4.4")) {
		t.Error("a name pattern matched an address")
	}
	if !w.IsName() || !d.IsName() {
		t.Error("IsName")
	}
	n, _ := ParsePattern("example.org")
	if !n.MatchName("example.org") || n.MatchName("a.example.org") {
		t.Error("name pattern")
	}
	c, _ := ParsePattern("8.8.0.0/16")
	if !c.MatchAddr(netip.MustParseAddr("8.8.4.4")) || c.MatchAddr(netip.MustParseAddr("8.9.0.1")) {
		t.Error("cidr")
	}
	any, _ := ParsePattern("*")
	if !any.MatchAddr(netip.MustParseAddr("8.8.4.4")) || !any.MatchName("x.example") {
		t.Error("any")
	}
	n2, _ := ParsePattern("a.example.org")
	if !w.Covers(n2) || w.Covers(n) || n2.Covers(w) || !any.Covers(w) || !any.Covers(d) {
		t.Error("covers")
	}
}

func TestCovers(t *testing.T) {
	p := func(s string) Pattern {
		t.Helper()
		x, err := ParsePattern(s)
		if err != nil {
			t.Fatal(err)
		}
		return x
	}
	for _, c := range []struct {
		outer, inner string
		want         bool
	}{
		{"*.example.org", "a.example.org", true},
		{"*.example.org", "a.b.example.org", false},
		{"*.example.org", "example.org", false},
		{"*.example.org", "*.example.org", true},
		{"*.example.org", "*.a.example.org", false}, // two labels under example.org
		{"*.example.org", "**.example.org", false},
		{"**.example.org", "a.example.org", true},
		{"**.example.org", "a.b.example.org", true},
		{"**.example.org", "example.org", false},
		{"**.example.org", "*.example.org", true},
		{"**.example.org", "*.a.example.org", true},
		{"**.example.org", "**.example.org", true},
		{"**.example.org", "**.a.example.org", true},
		{"**.a.example.org", "**.example.org", false},
		{"**.a.example.org", "*.example.org", false},
		{"**.example.org", "**.example.com", false},
		{"**.example.org", "**.badexample.org", false},
		{"**.example.org", "8.8.8.8", false},
		{"example.org", "**.example.org", false},
		{"*", "**.example.org", true},
		{"**.example.org", "*", false},
	} {
		if got := p(c.outer).Covers(p(c.inner)); got != c.want {
			t.Errorf("%s covers %s: %v, want %v", c.outer, c.inner, got, c.want)
		}
	}
}

// The order of "the more specific rule wins": an address, a name, a range (longer prefix first), `*.name`, `**.name`, `*`; and within
// `*.name` and `**.name` the longer suffix first.
func TestSpecificity(t *testing.T) {
	order := []string{
		"8.8.8.8", "www.example.org", "8.8.8.0/30", "8.8.8.0/24", "8.0.0.0/8", "::/0",
		"*.a.b.example.org", "*.b.example.org", "*.example.org", "*.org",
		"**.a.b.example.org", "**.b.example.org", "**.example.org", "**.org", "*",
	}
	// ::/0 and 8.0.0.0/8 are both ranges: the order of the list is for 8.0.0.0/8 above ::/0 (8 bits against 0).
	var last = 1 << 30
	for _, s := range order {
		pt, err := ParsePattern(s)
		if err != nil {
			t.Fatal(err)
		}
		got := pt.Specificity()
		if got >= last {
			t.Errorf("%s has specificity %d, not below the one before (%d)", s, got, last)
		}
		last = got
	}
}

func TestRegistrable(t *testing.T) {
	for in, want := range map[string]string{"archive.ubuntu.com": "ubuntu.com", "a.b.ubuntu.com": "ubuntu.com", "ubuntu.com": "", "com": ""} {
		if got := Registrable(in); got != want {
			t.Errorf("Registrable(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPathPrefix(t *testing.T) {
	for _, p := range []string{"/", "/debian/", "/a/b", "/a%20b", "/~user/"} {
		if !ValidPathPrefix(p) {
			t.Errorf("%q refused", p)
		}
	}
	for _, p := range []string{"", "a", "/a/../b", "/..", "/a/./b", "/a%2fb", "/a%2Fb", "/a%5cb", "/%2e%2e/", "/a\\b", "/a\x00", "/a\nb", "/a b", "//a"} {
		if ValidPathPrefix(p) {
			t.Errorf("%q accepted", p)
		}
	}
}

func FuzzParseTarget(f *testing.F) {
	for _, s := range []string{"a.example", "[::1]", "1.2.3.4", "a@b", "xn--a", "[fe80::1%x]", "0x7f.1", "::ffff:1.2.3.4"} {
		f.Add(s, 80)
	}
	f.Fuzz(func(t *testing.T, host string, port int) {
		got, err := ParseTarget(host, port)
		if err != nil {
			return
		}
		// What is accepted is plain: a name of letters, digits, hyphens and dots, or an address.
		if got.IsAddr() {
			if got.Addr.Zone() != "" || got.Addr.Is4In6() {
				t.Fatalf("%q: %+v", host, got)
			}
		} else {
			for _, c := range got.Name {
				if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '.') {
					t.Fatalf("%q: name %q", host, got.Name)
				}
			}
		}
		// And it is stable: parsing what it prints gives the same.
		h, p, err := SplitHostPort(got.String())
		if err != nil {
			t.Fatalf("%q: %q: %v", host, got.String(), err)
		}
		again, err := ParseTarget(h, p)
		if err != nil || again != got {
			t.Fatalf("%q: %+v then %+v (%v)", host, got, again, err)
		}
	})
}

func FuzzParsePattern(f *testing.F) {
	for _, s := range []string{"*", "*.a.example", "**.a.example", "8.8.8.0/24", "a b", "xn--a.example", "::/0"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p, err := ParsePattern(s)
		if err != nil {
			return
		}
		q, err := ParsePattern(p.String())
		if err != nil || q.String() != p.String() {
			t.Fatalf("%q -> %q -> %q (%v)", s, p.String(), q.String(), err)
		}
	})
}
