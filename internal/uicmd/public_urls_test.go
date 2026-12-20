package uicmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

type pubRig struct {
	t              *testing.T
	stdout, stderr bytes.Buffer
	asked          []string // url argument of each CreateLink
	added          []string
	ttls           []time.Duration
	removed        []string
	link           api.LoginLink
	createErr      error
	list           []api.PublicURL
}

func (r *pubRig) run(args ...string) int {
	exp := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	env := uiEnv{
		Getenv:     func(string) string { return "" },
		IsTerminal: func(io.Writer) bool { return false },
		CreateLink: func(_ context.Context, _ string, url string) (api.LoginLink, error) {
			r.asked = append(r.asked, url)
			if r.createErr != nil {
				return api.LoginLink{}, r.createErr
			}
			l := r.link
			l.ExpiresAt = exp
			return l, nil
		},
		AddPublicURL: func(_ context.Context, _ string, url string, ttl time.Duration) (api.PublicURL, error) {
			r.added = append(r.added, url)
			r.ttls = append(r.ttls, ttl)
			e := exp.Add(ttl)
			return api.PublicURL{URL: strings.ToLower(url), Source: api.PublicURLRuntime, ExpiresAt: &e}, nil
		},
		ListPublicURLs: func(context.Context, string) ([]api.PublicURL, error) { return r.list, nil },
		RemovePublicURL: func(_ context.Context, _ string, url string) error {
			r.removed = append(r.removed, url)
			return nil
		},
	}
	return ui(context.Background(), args, &r.stdout, &r.stderr, env)
}

func TestUIPublicURLAddsThenLinksForIt(t *testing.T) {
	r := &pubRig{t: t, link: api.LoginLink{URL: "http://localhost:9000/#login=T"}}
	if code := r.run("--public-url", "http://localhost:9000"); code != 0 {
		t.Fatalf("%d %s", code, r.stderr.String())
	}
	if len(r.added) != 1 || r.ttls[0] != time.Hour {
		t.Fatalf("added %v with ttl %v: the default is 3600s", r.added, r.ttls)
	}
	if len(r.asked) != 1 || r.asked[0] != "http://localhost:9000" {
		t.Fatalf("the link was asked for %v", r.asked)
	}
	if r.stdout.String() != "http://localhost:9000/#login=T\n" {
		t.Errorf("stdout %q", r.stdout.String())
	}
	if !strings.Contains(r.stderr.String(), "accepts http://localhost:9000 until") || strings.Contains(r.stderr.String(), "#login=") {
		t.Errorf("stderr %q", r.stderr.String())
	}
	if !strings.Contains(r.stderr.String(), "journalctl -u weid") {
		t.Errorf("stderr doesn't say where to look if the address fails: %q", r.stderr.String())
	}
	r = &pubRig{t: t, link: api.LoginLink{URL: "x"}}
	r.run("--public-url", "http://localhost:9000", "--ttl", "90m")
	if r.ttls[0] != 90*time.Minute {
		t.Errorf("ttl %v", r.ttls)
	}
}

func TestUITTLIsChecked(t *testing.T) {
	for _, ttl := range []string{"0", "0s", "-5m", "24h1s", "100h", "x"} {
		r := &pubRig{t: t}
		if code := r.run("--public-url", "http://localhost:9000", "--ttl", ttl); code != 2 {
			t.Errorf("--ttl %s: %d", ttl, code)
		}
		if len(r.added) != 0 || len(r.asked) != 0 {
			t.Errorf("--ttl %s reached the daemon", ttl)
		}
	}
	r := &pubRig{t: t, link: api.LoginLink{URL: "x"}}
	if code := r.run("--public-url", "http://localhost:9000", "--ttl", "24h"); code != 0 {
		t.Errorf("24h: %d %s", code, r.stderr.String())
	}
	r = &pubRig{t: t}
	if code := r.run("--ttl", "5m"); code != 2 || !strings.Contains(r.stderr.String(), "--public-url") {
		t.Errorf("--ttl alone: %d %s", code, r.stderr.String())
	}
}

func TestUIURLChoosesAListedAddress(t *testing.T) {
	r := &pubRig{t: t, link: api.LoginLink{URL: "https://devbox.example/#login=T"}}
	if code := r.run("--url", "https://devbox.example"); code != 0 || len(r.asked) != 1 || r.asked[0] != "https://devbox.example" || len(r.added) != 0 {
		t.Fatalf("%d %v %v", code, r.asked, r.added)
	}
	// The daemon refuses one that is not listed; that is reported, with status 1.
	r = &pubRig{t: t, createErr: errors.New("invalid request: /url: https://evil.example is not a public URL of the web UI")}
	if code := r.run("--url", "https://evil.example"); code != 1 || !strings.Contains(r.stderr.String(), "not a public URL") || r.stdout.Len() != 0 {
		t.Fatalf("%d %q %q", code, r.stdout.String(), r.stderr.String())
	}
	r = &pubRig{t: t}
	if code := r.run("--url", "http://a", "--public-url", "http://b"); code != 2 {
		t.Errorf("--url with --public-url: %d", code)
	}
}

func TestUIPrintsTheLoopbackLinkToo(t *testing.T) {
	r := &pubRig{t: t, link: api.LoginLink{URL: "https://devbox.example/#login=A", LoopbackURL: "http://127.0.0.1:8460/#login=B"}}
	if code := r.run(); code != 0 {
		t.Fatal(code)
	}
	if r.stdout.String() != "https://devbox.example/#login=A\n" || !strings.Contains(r.stderr.String(), "From this computer: http://127.0.0.1:8460/#login=B") {
		t.Errorf("stdout %q stderr %q", r.stdout.String(), r.stderr.String())
	}
	if len(r.asked) != 1 || r.asked[0] != "" {
		t.Errorf("asked %v", r.asked)
	}
}

func TestUIListAndRemove(t *testing.T) {
	exp := time.Date(2026, 1, 1, 13, 0, 0, 0, time.UTC)
	r := &pubRig{t: t, list: []api.PublicURL{{URL: "https://a.example", Source: "config"}, {URL: "http://localhost:9000", Source: "runtime", ExpiresAt: &exp}}}
	if code := r.run("--list-public-urls"); code != 0 {
		t.Fatal(code)
	}
	out := r.stdout.String()
	if !strings.Contains(out, "https://a.example\tconfig\n") || !strings.Contains(out, "http://localhost:9000\truntime\texpires ") || len(r.asked) != 0 {
		t.Errorf("%q", out)
	}
	r = &pubRig{t: t}
	if code := r.run("--remove-public-url", "http://localhost:9000"); code != 0 || len(r.removed) != 1 || len(r.asked) != 0 {
		t.Errorf("%d %v %v", code, r.removed, r.asked)
	}
	for _, args := range [][]string{
		{"--list-public-urls", "--public-url", "http://a"},
		{"--list-public-urls", "--remove-public-url", "http://a"},
		{"--remove-public-url", "http://a", "--url", "http://a"},
		{"--list-public-urls", "--open"},
	} {
		r = &pubRig{t: t}
		if code := r.run(args...); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
	}
}

// The options are listed with two dashes, as the rest of the command line writes (and the text says) them.
func TestUIHelpListsOptionsWithTwoDashes(t *testing.T) {
	r := &pubRig{t: t}
	if code := r.run("-h"); code != 0 {
		t.Fatalf("%d", code)
	}
	out := r.stderr.String()
	for _, o := range []string{"--public-url string", "--ttl duration", "--list-public-urls", "--no-open"} {
		if !strings.Contains(out, "  "+o) {
			t.Errorf("help lacks %q:\n%s", o, out)
		}
	}
	if strings.Contains(out, "\n  -") && !strings.Contains(out, "\n  --") || strings.Contains(out, "\n  -p") {
		t.Errorf("single-dash options in the help:\n%s", out)
	}
}
