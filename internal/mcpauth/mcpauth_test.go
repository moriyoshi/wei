package mcpauth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
)

func newStore(t *testing.T) (*Store, string, *time.Time) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state", "mcp-tokens.json")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return now })
	return s, path, &now
}

func req(envs ...string) api.MCPTokenRequest {
	return api.MCPTokenRequest{Name: "claude", Environments: envs, Allow: []api.MCPAllow{api.AllowTerminal}}
}

func TestCreateAuthenticateAndNothingSecretIsStored(t *testing.T) {
	s, path, _ := newStore(t)
	if s.Any() {
		t.Fatal("a new store has tokens")
	}
	tok, err := s.Create(req("shop"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok.Token, "ipm_"+tok.ID) || len(tok.Token) != 63 {
		t.Fatalf("%q", tok.Token)
	}
	if tok.ExpiresAt.Sub(tok.CreatedAt) != api.MCPTokenDefaultTTL {
		t.Fatalf("expires in %v, not 30 days", tok.ExpiresAt.Sub(tok.CreatedAt))
	}
	c, err := s.Authenticate(tok.Token)
	if err != nil || c.Owner != "token:"+tok.ID || c.Name != "claude" || c.AllEnvironments || !c.MayUseEnvironment("shop") || c.MayUseEnvironment("other") {
		t.Fatalf("%+v %v", c, err)
	}
	if err := c.Check(api.AllowTerminal, "shop"); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(api.AllowTerminal, "other"); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), `"other"`) {
		t.Fatal(err)
	}
	if err := c.Check(api.AllowScreen, "shop"); !errors.Is(err, ErrNotAllowed) || !strings.Contains(err.Error(), "terminal") {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(path)
	secret := tok.Token[len("ipm_")+idLen:]
	if strings.Contains(string(data), secret) || strings.Contains(string(data), tok.Token) {
		t.Fatalf("the secret is in the file:\n%s", data)
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if l := s.List(); len(l) != 1 || l[0].LastUsedAt == nil {
		t.Fatalf("%+v", l)
	}

	// A restart finds the token.
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Authenticate(tok.Token); err != nil {
		t.Fatal(err)
	}
}

func TestWrongTokensAreRefused(t *testing.T) {
	s, _, _ := newStore(t)
	tok, _ := s.Create(req("shop"))
	other, _ := s.Create(req("shop"))
	bad := []string{
		"", "ipm_", tok.Token + "x", tok.Token[:len(tok.Token)-1], strings.ToUpper(tok.Token),
		"xxx_" + tok.Token[4:],
		tok.Token[:len(tok.Token)-3] + "AAA",
		"ipm_" + tok.ID + other.Token[4+idLen:], // the right id with another token's secret
		"ipm_" + strings.Repeat("0", idLen) + tok.Token[4+idLen:],
	}
	for _, b := range bad {
		if _, err := s.Authenticate(b); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("%q: %v", b, err)
		}
	}
}

func TestExpiryAndRevoke(t *testing.T) {
	s, path, now := newStore(t)
	var revoked atomic.Value
	s.OnRevoke(func(owner string) { revoked.Store(owner) })
	short := req("shop")
	short.ExpiresIn = 60
	a, _ := s.Create(short)
	b, _ := s.Create(req("*"))
	if c, err := s.Authenticate(b.Token); err != nil || !c.AllEnvironments {
		t.Fatalf("%+v %v", c, err)
	}
	*now = now.Add(61 * time.Second)
	if _, err := s.Authenticate(a.Token); !errors.Is(err, ErrExpired) {
		t.Fatalf("%v", err)
	}
	if l := s.List(); len(l) != 1 || l[0].ID != b.ID {
		t.Fatalf("an expired token is listed: %+v", l)
	}
	ok, err := s.Revoke(b.ID)
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	if revoked.Load() != "token:"+b.ID {
		t.Fatalf("%v", revoked.Load())
	}
	if _, err := s.Authenticate(b.Token); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("a revoked token works: %v", err)
	}
	if ok, _ := s.Revoke(b.ID); ok {
		t.Fatal("revoked twice")
	}
	if s.Any() {
		t.Fatal("no live token is left")
	}
	// Revocation is on disk too.
	s2, _ := Open(path)
	if s2.Any() {
		t.Fatal("the token came back after a restart")
	}
}

func TestStoreLimitsAndDamage(t *testing.T) {
	s, path, _ := newStore(t)
	for i := 0; i < MaxTokens; i++ {
		if _, err := s.Create(req("shop")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Create(req("shop")); err == nil {
		t.Fatal("no limit")
	}
	os.WriteFile(path, []byte("{not json"), 0o600)
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("%v", err)
	}
}

func TestSocketCaller(t *testing.T) {
	c := Socket(1000)
	if c.Owner != "uid:1000" || !c.AllEnvironments || c.Check(api.AllowTerminal, "anything") != nil {
		t.Fatalf("%+v", c)
	}
}

func TestOwnerValidFollowsTheToken(t *testing.T) {
	s, _, now := newStore(t)
	tok, err := s.Create(req("shop"))
	if err != nil {
		t.Fatal(err)
	}
	owner := OwnerOf(tok.ID)
	if !s.OwnerValid(owner) || !s.OwnerValid("uid:1000") || s.OwnerValid(OwnerOf("0123456789abcdef")) {
		t.Fatal("wrong answers for a live token, a person and an unknown token")
	}
	*now = now.Add(api.MCPTokenDefaultTTL + time.Second)
	if s.OwnerValid(owner) {
		t.Fatal("an expired token is valid")
	}
	tok2, _ := s.Create(req("shop"))
	if _, err := s.Revoke(tok2.ID); err != nil || s.OwnerValid(OwnerOf(tok2.ID)) {
		t.Fatalf("a revoked token is valid: %v", err)
	}
}

func TestADamagedFileGivesAStoreThatIsSafeToUse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp-tokens.json")
	const damaged = `{"tokens": [`
	if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("%v", err)
	}
	if s == nil {
		t.Fatal("no store to carry on with")
	}
	if s.Any() || len(s.List()) != 0 {
		t.Fatal("tokens from a damaged file")
	}
	if _, err := s.Create(req("shop")); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("create: %v", err)
	}
	if _, err := s.Authenticate("ipm_" + strings.Repeat("a", 16+43)); err == nil {
		t.Fatal("authenticated")
	}
	if b, _ := os.ReadFile(path); string(b) != damaged {
		t.Fatalf("the file was changed: %q", b)
	}
}
