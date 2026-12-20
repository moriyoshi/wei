package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/volumes"
)

// shopHost is the environment "shop" with a running container, as far as the volumes service asks.
type shopHost struct{}

func (shopHost) Machines(_ context.Context, env string) ([]volumes.MachineInfo, error) {
	if env != "shop" {
		return nil, volumes.ErrNoEnvironment
	}
	return []volumes.MachineInfo{{Name: "web", Type: api.MachineContainer, Running: true}}, nil
}
func (shopHost) Apply(context.Context, string, string) ([]engine.VolumeAttach, error) {
	return nil, nil
}
func (shopHost) Support(context.Context, string, string) string { return "" }

// exportFixture is a web listener with the volumes feature, a session, and the volumes "app" (config) and "other" (config).
func exportFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixtureWith(t, testUI, func(d *provision.Deps) {
		svc, err := volumes.New(volumes.Options{Storage: volumes.NewMemStorage(), Host: shopHost{}})
		if err != nil {
			t.Fatal(err)
		}
		d.Volumes = svc
	})
	tok := f.login()
	spec := `{"project_path":"/p","owner":{"uid":1,"gid":1},"machines":[{"name":"web","box":"b"}]}`
	if resp, body := f.req("PUT", "/wei/1.0/environments/shop", spec, bearer(tok)); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	for _, name := range []string{"app", "other"} {
		resp, body := f.req("POST", "/wei/1.0/environments/shop/volumes", `{"name":"`+name+`","kind":"config","files":[{"key":"k","content":"v"}]}`, bearer(tok))
		if resp.StatusCode != 200 {
			t.Fatalf("%d %s", resp.StatusCode, body)
		}
	}
	return f, tok
}

func (f *fixture) exportToken(tok, volume string) string {
	f.t.Helper()
	resp, body := f.req("POST", "/wei/1.0/environments/shop/volumes/"+volume+"/:export-token", "", bearer(tok))
	if resp.StatusCode != 200 || resp.Header.Get("Cache-Control") != "no-store" {
		f.t.Fatalf("export token: %d %s", resp.StatusCode, body)
	}
	var out struct{ Metadata api.Secret }
	if err := json.Unmarshal(body, &out); err != nil {
		f.t.Fatal(err)
	}
	if !out.Metadata.ExpiresAt.Equal(f.clk.now().Add(ExportTokenTTL)) || ExportTokenTTL != time.Minute {
		f.t.Errorf("the token should last a minute: %v", out.Metadata.ExpiresAt)
	}
	if len(out.Metadata.Token) < 43 { // 256 bits, base64url
		f.t.Errorf("a short token: %d characters", len(out.Metadata.Token))
	}
	return out.Metadata.Token
}

// A link carries no session header: the token stands in for it, for one volume, once, and for a minute.
func TestAnExportTokenOpensOneVolumesExportOnce(t *testing.T) {
	f, tok := exportFixture(t)
	get := func(volume, token string, hdr map[string]string) (*http.Response, string) {
		resp, body := f.req("GET", "/wei/1.0/environments/shop/volumes/"+volume+"/export?token="+url.QueryEscape(token), "", hdr)
		return resp, string(body)
	}
	code := func(body string) string {
		var out struct{ Metadata struct{ Code string } }
		_ = json.Unmarshal([]byte(body), &out)
		return out.Metadata.Code
	}

	// Happy path: an ordinary download, with no session header, that is not kept and tells nobody where it came from.
	tk := f.exportToken(tok, "app")
	resp, body := get("app", tk, nil)
	if resp.StatusCode != 200 || len(body) < 20 || body[0] != 0x1f {
		t.Fatalf("export: %d %q", resp.StatusCode, body)
	}
	for k, v := range map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "no-referrer", "Content-Type": "application/gzip"} {
		if got := resp.Header.Get(k); got != v {
			t.Errorf("%s: %q, want %q", k, got, v)
		}
	}
	if cd := resp.Header.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment;") || !strings.Contains(cd, "wei-volume-shop-app.tar.gz") {
		t.Errorf("Content-Disposition: %q", cd)
	}
	// Single use.
	if resp, body := get("app", tk, nil); resp.StatusCode != 401 || code(body) != api.CodeExportTokenInvalid {
		t.Errorf("second use: %d %s", resp.StatusCode, body)
	}

	// Bound to its volume (and environment): presented for another it fails, and is spent.
	tk = f.exportToken(tok, "app")
	if resp, body := get("other", tk, nil); resp.StatusCode != 401 || code(body) != api.CodeExportTokenInvalid {
		t.Errorf("another volume: %d %s", resp.StatusCode, body)
	}
	if resp, _ := get("app", tk, nil); resp.StatusCode != 401 {
		t.Errorf("a misused token must not work afterwards: %d", resp.StatusCode)
	}
	tk = f.exportToken(tok, "app")
	if resp, body := f.req("GET", "/wei/1.0/environments/blog/volumes/app/export?token="+tk, "", nil); resp.StatusCode != 401 {
		t.Errorf("another environment: %d %s", resp.StatusCode, body)
	}

	// Expiry, by the fake clock: still good at 59 s, gone at 60.
	tk = f.exportToken(tok, "app")
	f.clk.advance(59 * time.Second)
	if resp, _ := get("app", tk, nil); resp.StatusCode != 200 {
		t.Errorf("at 59 s: %d", resp.StatusCode)
	}
	tk = f.exportToken(tok, "app")
	f.clk.advance(ExportTokenTTL)
	if resp, body := get("app", tk, nil); resp.StatusCode != 401 || code(body) != api.CodeExportTokenInvalid {
		t.Errorf("expired: %d %s", resp.StatusCode, body)
	}

	// Missing, empty, garbage, and other credentials are not tokens.
	for name, token := range map[string]string{"empty": "", "garbage": "nope", "the session": tok} {
		if resp, body := get("app", token, nil); resp.StatusCode != 401 || code(body) != api.CodeExportTokenInvalid {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	if resp, _ := f.req("GET", "/wei/1.0/environments/shop/volumes/app/export", "", nil); resp.StatusCode != 401 {
		t.Errorf("no token and no session: %d", resp.StatusCode)
	}
	// A token opens the export and nothing else: not a session, not another route, not another method.
	tk = f.exportToken(tok, "app")
	for _, p := range []struct{ method, path string }{
		{"GET", "/environments"}, {"GET", "/environments/shop/volumes"}, {"GET", "/environments/shop/volumes/app"},
		{"GET", "/environments/shop/volumes/app/files"}, {"DELETE", "/environments/shop/volumes/app"},
		{"POST", "/environments/shop/volumes/app/export"}, {"POST", "/environments/shop/volumes/app/:export-token"},
		{"POST", "/environments/shop/volume-import"},
	} {
		sep := "?"
		if strings.Contains(p.path, "?") {
			sep = "&"
		}
		if resp, body := f.req(p.method, "/wei/1.0"+p.path+sep+"token="+tk, "", nil); resp.StatusCode != 401 {
			t.Errorf("%s %s with a token: %d %s", p.method, p.path, resp.StatusCode, body)
		}
	}
	if resp, _ := get("app", tk, nil); resp.StatusCode != 200 {
		t.Errorf("those refusals must not have spent it: %d", resp.StatusCode)
	}

	// A volume that can't be exported gets no token, and a token for one that was removed since gives the usual answer.
	if resp, _ := f.req("POST", "/wei/1.0/environments/shop/volumes/nosuch/:export-token", "", bearer(tok)); resp.StatusCode != 404 {
		t.Errorf("a token for a volume that is not there: %d", resp.StatusCode)
	}
	tk = f.exportToken(tok, "other")
	if resp, _ := f.req("DELETE", "/wei/1.0/environments/shop/volumes/other", "", bearer(tok)); resp.StatusCode != 200 {
		t.Fatal(resp.StatusCode)
	}
	if resp, _ := get("other", tk, nil); resp.StatusCode != 404 {
		t.Errorf("a volume removed after the token was made: %d", resp.StatusCode)
	}

	// The token path is not a way round the request rules: Host, Origin, and a page of another site.
	tk = f.exportToken(tok, "app")
	if resp, _ := get("app", tk, map[string]string{"Host": "evil.example"}); resp.StatusCode != 403 {
		t.Errorf("another Host: %d", resp.StatusCode)
	}
	if resp, _ := get("app", tk, map[string]string{"Origin": "http://evil.example"}); resp.StatusCode != 403 {
		t.Errorf("another Origin: %d", resp.StatusCode)
	}
	if resp, body := get("app", tk, map[string]string{"Sec-Fetch-Site": "cross-site"}); resp.StatusCode != 403 || code(body) != provision.CodeOriginNotAllowed {
		t.Errorf("a page of another site: %d %s", resp.StatusCode, body)
	}
	if resp, _ := get("app", tk, map[string]string{"Origin": "http://" + f.host, "Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "navigate"}); resp.StatusCode != 200 {
		t.Errorf("what a browser sends when the page's link is followed: %d", resp.StatusCode)
	}
}

// At most 64 are outstanding, and the oldest goes: asking again always works.
func TestExportTokensAreBounded(t *testing.T) {
	f, tok := exportFixture(t)
	first := f.exportToken(tok, "app")
	for range maxExportTokens {
		f.exportToken(tok, "other")
	}
	if f.auth.ConsumeExportToken(first, "shop", "app") {
		t.Error("the oldest token should have been dropped")
	}
	f.auth.mu.Lock()
	n := len(f.auth.exports)
	f.auth.mu.Unlock()
	if n != maxExportTokens {
		t.Errorf("%d tokens held, want %d", n, maxExportTokens)
	}
	if last := f.exportToken(tok, "app"); !f.auth.ConsumeExportToken(last, "shop", "app") {
		t.Error("the newest token should work")
	}
}

// Tokens are kept as hashes, and the daemon never writes one down: not the one that worked, nor the one that did not, nor the session.
func TestAnExportTokenIsNotLoggedOrPassedOn(t *testing.T) {
	f, tok := exportFixture(t)
	tk := f.exportToken(tok, "app")
	f.auth.mu.Lock()
	for _, e := range f.auth.exports {
		if strings.Contains(string(e.hash[:]), tk) {
			t.Error("the token is held in the clear")
		}
	}
	f.auth.mu.Unlock()

	// Good, spent, wrong volume, another site's page, a refused Host: every way a request with a token can end.
	bad := f.exportToken(tok, "other")
	for _, c := range []struct {
		token string
		hdr   map[string]string
	}{
		{tk, nil}, {tk, nil}, {bad, nil}, {f.exportToken(tok, "app"), map[string]string{"Sec-Fetch-Site": "cross-site"}},
		{f.exportToken(tok, "app"), map[string]string{"Host": "evil.example"}}, {"made-up-" + strings.Repeat("x", 30), nil},
	} {
		f.req("GET", "/wei/1.0/environments/shop/volumes/app/export?token="+c.token, "", c.hdr)
		if strings.Contains(f.log.String(), c.token) {
			t.Fatalf("the token %q is in the log:\n%s", c.token, f.log.String())
		}
	}
	if strings.Contains(f.log.String(), "token=") {
		t.Errorf("a query string is in the log:\n%s", f.log.String())
	}
}

// What the handler sees of a request that the token let in: no token. Whatever logs the URL later can't write it.
func TestTheSpentTokenIsTakenOutOfTheQueryBeforeTheHandler(t *testing.T) {
	f, tok := exportFixture(t)
	var seen string
	tk := f.exportToken(tok, "app")
	f.srv.opts.API = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.RawQuery
		w.WriteHeader(200)
	})
	resp, _ := f.req("GET", "/wei/1.0/environments/shop/volumes/app/export?token="+tk+"&x=1", "", nil)
	if resp.StatusCode != 200 || seen != "x=1" {
		t.Errorf("%d, the handler saw the query %q", resp.StatusCode, seen)
	}
}

// A token made at an address that stops being accepted ends with it.
func TestExportTokensEndWithTheirOrigin(t *testing.T) {
	f, tok := exportFixture(t)
	tk := f.exportToken(tok, "app")
	f.auth.EndOrigin(LoopbackOrigin)
	if resp, _ := f.req("GET", "/wei/1.0/environments/shop/volumes/app/export?token="+tk, "", nil); resp.StatusCode != 401 {
		t.Errorf("%d", resp.StatusCode)
	}
}
