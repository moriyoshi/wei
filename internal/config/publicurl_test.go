package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestParsePublicURL(t *testing.T) {
	good := []struct{ in, want string }{
		{"http://localhost:9000", "http://localhost:9000"},
		{"HTTPS://DevBox.Example.TS.net", "https://devbox.example.ts.net"},
		{"https://devbox.example.ts.net:443/", "https://devbox.example.ts.net"},
		{"http://proxy.example:80", "http://proxy.example"},
		{"https://proxy.example:8443", "https://proxy.example:8443"},
		{"https://proxy.example:80", "https://proxy.example:80"},
		{"http://127.0.0.1:9000", "http://127.0.0.1:9000"},
		{"http://[::1]:9000", "http://[::1]:9000"},
		{"https://[2001:DB8::1]", "https://[2001:db8::1]"},
		{"http://my_host:0080", "http://my_host"},
	}
	for _, tt := range good {
		p, err := ParsePublicURL(tt.in)
		if err != nil {
			t.Errorf("%q: %v", tt.in, err)
			continue
		}
		if p.String() != tt.want {
			t.Errorf("%q = %q, want %q", tt.in, p, tt.want)
		}
	}
	bad := []struct{ in, want string }{
		{"", "empty"},
		{"devbox:9000", "scheme"}, // "devbox" parses as the scheme
		{"//devbox", "scheme"},
		{"ftp://devbox", "scheme"},
		{"ws://devbox", "scheme"},
		{"http://", "host"},
		{"http://user@devbox", "user"},
		{"http://user:pw@devbox", "user"},
		{"http://devbox/ui", "path"},
		{"http://devbox//", "path"},
		{"http://devbox?x=1", "query"},
		{"http://devbox/?", "query"},
		{"http://devbox#x", "fragment"},
		{"http://*.example.com", "wildcard"},
		{"http://devbox:0", "port"},
		{"http://devbox:65536", "port"},
		{"http://devbox:http", "port"},
		{"http://devbox:", "port"},
		{"http://::1", "invalid"},
		{"http://[::1", "not a URL"},
		{"http://[::1%25eth0]:80", "zone"},
		{"http://[1.2.3.4]", "not a URL"},
		{"http://dev box", "spaces"},
		{"http://devbox.", "valid host name"},
		{"http://a..b", "valid host name"},
		{"http://-a.b", "valid host name"},
		{"http://bücher.example", "punycode"},
		{"http://1.2.3", "looks like an address"},
		{"http://0x7f.1", "looks like an address"},
	}
	for _, tt := range bad {
		_, err := ParsePublicURL(tt.in)
		if err == nil {
			t.Errorf("%q was accepted", tt.in)
			continue
		}
		if !strings.Contains(err.Error(), tt.want) && tt.want != "invalid" {
			t.Errorf("%q: error %q does not mention %q", tt.in, err, tt.want)
		}
	}
}

func TestPublicURLsConfig(t *testing.T) {
	c, err := Parse([]byte("ui:\n  public_urls:\n    - http://localhost:9000\n    - https://Devbox.example.ts.net:443\n"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.PublicURLs()
	if err != nil {
		t.Fatal(err)
	}
	want := []PublicURL{{"http", "localhost", "9000"}, {"https", "devbox.example.ts.net", ""}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if d := Default(); len(d.UI.PublicURLs) != 0 {
		t.Fatalf("default has public urls: %v", d.UI.PublicURLs)
	}

	for _, tt := range []struct{ name, in, want string }{
		{"names the entry", "ui:\n  public_urls: [\"http://a\", \"ftp://b\"]\n", "ui.public_urls[1]"},
		{"duplicate after normalising", "ui:\n  public_urls: [\"https://a.example\", \"HTTPS://a.example:443/\"]\n", "ui.public_urls[1]"},
		{"path", "ui:\n  public_urls: [\"https://a.example/ui\"]\n", "path"},
		{"UI off", "ui:\n  listen: \"\"\n  public_urls: [\"https://a.example\"]\n", "ui.public_urls"},
		{"not a list", "ui:\n  public_urls: https://a.example\n", "invalid config"},
	} {
		_, err := Parse([]byte(tt.in))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want containing %q", tt.name, err, tt.want)
		}
	}
}
