package api

import (
	"strings"
	"testing"
)

func TestFunnelURLAndTheTypedAddress(t *testing.T) {
	for _, tc := range []struct {
		public int
		want   string
	}{{443, "https://web-shop.tail1234.ts.net/"}, {8443, "https://web-shop.tail1234.ts.net:8443/"}, {10000, "https://web-shop.tail1234.ts.net:10000/"}} {
		if got := FunnelURL("web-shop", "tail1234.ts.net", tc.public); got != tc.want {
			t.Errorf("%d: %q, want %q", tc.public, got, tc.want)
		}
	}
	want := FunnelURL("web-shop", "tail1234.ts.net", 8443)
	for typed, ok := range map[string]bool{
		want: true, strings.TrimSuffix(want, "/"): true, "  " + strings.ToUpper(want) + " ": true,
		"": false, "yes": false, "https://web-shop.tail1234.ts.net/": false, "https://web-shop.tail1234.ts.net:8443//": false,
		"http://web-shop.tail1234.ts.net:8443/": false, "https://web-shop.tail1234.ts.net:8443/x": false, "web-shop.tail1234.ts.net:8443": false,
	} {
		if SameFunnelURL(typed, want) != ok {
			t.Errorf("%q: %v, want %v", typed, !ok, ok)
		}
	}
	if SameFunnelURL("", "") {
		t.Error("nothing typed matched an address that is not known")
	}
}

func TestFunnelPublicPorts(t *testing.T) {
	for _, p := range []int{443, 8443, 10000} {
		if !ValidFunnelPublicPort(p) {
			t.Errorf("%d", p)
		}
	}
	for _, p := range []int{0, 80, 8080, 65535, -443} {
		if ValidFunnelPublicPort(p) {
			t.Errorf("%d", p)
		}
	}
	if p, ok := ParseFunnelPublicPort("8443"); !ok || p != 8443 {
		t.Error("8443")
	}
	for _, s := range []string{"", "80", "0443", "+443", "443 ", "x"} {
		if _, ok := ParseFunnelPublicPort(s); ok {
			t.Errorf("%q", s)
		}
	}
}
