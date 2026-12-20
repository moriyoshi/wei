package urlpattern

import (
	"net/url"
	"testing"
)

func TestMatch(t *testing.T) {
	cases := []struct {
		pattern, url string
		want         bool
	}{
		{"https://plugins.example.com/**", "https://plugins.example.com/a/b.weiplugin", true},
		{"https://plugins.example.com/**", "https://plugins.example.com/a", true},
		{"https://plugins.example.com/**", "https://plugins.example.com/", false},
		{"https://plugins.example.com/**", "https://plugins.example.com", false},
		{"https://plugins.example.com/**", "https://other.example.com/a", false},
		{"https://plugins.example.com/**", "https://plugins.example.com.evil.test/a", false},
		{"https://plugins.example.com/**", "https://evilplugins.example.com/a", false},
		{"https://plugins.example.com/**", "http://plugins.example.com/a", false},
		{"https://plugins.example.com/**", "https://plugins.example.com:8443/a", false},
		{"https://plugins.example.com/**", "https://user:pw@plugins.example.com/a", false},
		{"https://plugins.example.com/**", "https://plugins.example.com/a#frag", false},
		{"https://plugins.example.com/**", "https://PLUGINS.EXAMPLE.COM./a", true},
		{"https://plugins.example.com:8443/**", "https://plugins.example.com:8443/a", true},
		{"https://plugins.example.com:8443/**", "https://plugins.example.com/a", false},
		{"https://*.example.com/pkgs/*.weiplugin", "https://a.example.com/pkgs/x-1.2.0.weiplugin", true},
		{"https://*.example.com/pkgs/*.weiplugin", "https://a.b.example.com/pkgs/x.weiplugin", false},
		{"https://*.example.com/pkgs/*.weiplugin", "https://a.example.com/pkgs/x.tar", false},
		{"https://*.example.com/pkgs/*.weiplugin", "https://a.example.com/pkgs/sub/x.weiplugin", false},
		{"https://**.example.com/**", "https://a.b.example.com/x", true},
		{"https://**.example.com/**", "https://example.com/x", false},
		{"https://example.com/pkgs/**", "https://example.com/pkgs/../secret", false},
		{"https://example.com/pkgs/**", "https://example.com/pkgs/%2e%2e/secret", false},
		{"https://example.com/pkgs/**", "https://example.com/pkgs/a%2Fb", false},
		{"https://example.com/pkgs/**", "https://example.com/pkgs/a\\b", false},
		{"https://example.com/pkgs/**", "https://example.com/pkgs//x", false},
		{"https://example.com/pkgs/**", "https://example.com/pkgs/a/b/c", true},
		{"https://example.com/pkgs/**", "https://example.com/pkgs/a//c", false},
		{"https://example.com/pkgs/**", "https://example.com/other/a", false},
		{"https://example.com/pkgs/**", "https://example.com/pkgs", false},
		{"https://example.com/a/b", "https://example.com/a/b", true},
		{"https://example.com/a/b", "https://example.com/a/b/c", false},
		{"https://example.com/a/b", "https://example.com/a", false},
		{"https://example.com/a*c", "https://example.com/abbbc", true},
		{"https://example.com/a*c", "https://example.com/abbb", false},
		{"https://example.com/*", "https://example.com/x", true},
		{"https://example.com/*", "https://example.com/", false},
		{"https://93.184.216.34/**", "https://93.184.216.34/x", true},
		{"https://93.184.216.34/**", "https://93.184.216.35/x", false},
		{"https://example.com/pkgs/x?download=1", "https://example.com/pkgs/x", false}, // not a pattern: see TestParseRefuses
	}
	for _, c := range cases {
		p, err := Parse(c.pattern)
		if err != nil {
			if c.want {
				t.Errorf("%s: %v", c.pattern, err)
			}
			continue
		}
		u, err := url.Parse(c.url)
		if err != nil {
			t.Fatal(err)
		}
		if got := p.Match(u); got != c.want {
			t.Errorf("%s matches %s: %v, want %v", c.pattern, c.url, got, c.want)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for _, s := range []string{"", "http://example.com/**", "ftp://example.com/x", "example.com/x", "https://example.com", "https://*/x",
		"https://user@example.com/x", "https://example.com/x?y=1", "https://example.com/x#f", "https://example.com/../x", "https://example.com/a/**/b", "https://example.com/%2e/x",
		"https://example.com:0/x", "https://example.com:99999/x", "https://exa mple.com/x", "https://exämple.com/x", "https://example.com/x\\y", "https://*.com.:/x"} {
		if _, err := Parse(s); err == nil {
			t.Errorf("%q parsed", s)
		}
	}
}

func FuzzMatch(f *testing.F) {
	f.Add("https://example.com/pkgs/**", "https://example.com/pkgs/a")
	f.Add("https://*.example.com/a*b*c", "https://x.example.com/aXbYc")
	f.Fuzz(func(t *testing.T, pat, raw string) {
		p, err := Parse(pat)
		if err != nil {
			return
		}
		u, err := url.Parse(raw)
		if err != nil {
			return
		}
		if p.Match(u) && (u.Scheme != "https" || u.User != nil) {
			t.Fatalf("%q matched %q", pat, raw)
		}
	})
}
