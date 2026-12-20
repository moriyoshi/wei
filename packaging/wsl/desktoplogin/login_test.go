package desktoplogin

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestDiscovery(t *testing.T) {
	for _, tc := range []struct{ list, running, override, want string }{
		{"Ubuntu\r\nincus-provision-dev\r\n", "", "", "incus-provision-dev"},
		{"wei", "", "", "wei"},
		{"wei\nincus-provision-dev", "incus-provision-dev", "", "incus-provision-dev"},
		{"wei\nincus-provision-dev", "", "", ""},
		{"Ubuntu", "", "", ""},
		{"", "", "my-project", "my-project"},
	} {
		const local = "http://127.0.0.1:9100/#login=credential"
		selected := ""
		link, err := connect(t.Context(), func(_ context.Context, args ...string) (string, string, error) {
			if args[0] == "--list" {
				if tc.override != "" {
					t.Fatal("manual override should skip discovery")
				}
				if args[1] == "--running" {
					return tc.running, "", nil
				}
				return tc.list, "", nil
			}
			selected = args[1]
			return "https://example.org/#login=external", "From this computer: " + local + "\r\nThis link works once.", nil
		}, tc.override)
		if selected != tc.want || (tc.want == "") != (err != nil) || (err == nil && link != local) {
			t.Fatalf("%+v: selected %q err %v", tc, selected, err)
		}
	}
}

func TestOutput(t *testing.T) {
	var b = []byte{255, 254}
	for _, c := range []byte("incus-provision-dev\r\n") {
		b = append(b, c, 0)
	}
	if names := known(decode(b)); len(names) != 1 || names[0] != "incus-provision-dev" {
		t.Fatal("UTF16 list")
	}
	const link = "http://127.0.0.1:9444/#login=token"
	got, err := connect(t.Context(), func(context.Context, ...string) (string, string, error) {
		return "warning\r\n" + link + "\r\n", "", nil
	}, "dev")
	if err != nil || got != link {
		t.Fatal("custom port")
	}
	_, err = connect(t.Context(), func(context.Context, ...string) (string, string, error) {
		return link, "permission denied " + link, errors.New(link)
	}, "dev")
	if err == nil || strings.Contains(err.Error(), "token") || !strings.Contains(err.Error(), "incus-admin") {
		t.Fatal("diagnostic")
	}
}

func TestServiceTimeout(t *testing.T) {
	var raw []byte
	for _, c := range "接続 タイムアウト Wsl/Service/0x8007274c\r\n#login=secret" {
		raw = append(raw, byte(c), byte(c>>8))
	}
	for _, recover := range []bool{true, false} {
		calls := 0
		link, err := connect(t.Context(), func(context.Context, ...string) (string, string, error) {
			calls++
			if recover && calls == 2 {
				return "http://127.0.0.1:8460/#login=fresh", "", nil
			}
			return decode(raw), "", errors.New("secret")
		}, "incus-provision-dev")
		if calls != 2 {
			t.Fatalf("attempts %d", calls)
		}
		if recover {
			if err != nil || !strings.HasSuffix(link, "=fresh") {
				t.Fatal("did not recover")
			}
		} else if err == nil || !strings.Contains(err.Error(), "0x8007274c") || strings.Contains(err.Error(), "secret") {
			t.Fatal("missing safe service diagnostic")
		}
	}
}
