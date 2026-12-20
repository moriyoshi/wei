package provision_test

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/engine/enginetest"
	"github.com/moriyoshi/wei/internal/rest/provision"
	"github.com/moriyoshi/wei/internal/tailnet"
)

// envKeyEnv is a daemon with the feature on and a stand-in for the host program, which takes pending keys as the narrow socket
// gives them and says that it kept them (or says why not, when problem is set).
func envKeyEnv(t *testing.T, origin string, away bool, problem string) (*env, *tailnet.Service, *bytes.Buffer) {
	t.Helper()
	logs := &bytes.Buffer{}
	var svc *tailnet.Service
	e := newEnvAt(t, provision.Web, origin, func(d *provision.Deps) {
		var err error
		lg := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		svc, err = tailnet.Open(tailnet.Options{Path: filepath.Join(t.TempDir(), "tailnet.json"), Engine: withIDs{d.Engine.(*enginetest.Fake)},
			AuthKeyFile: filepath.Join(t.TempDir(), "k"), Log: lg})
		if err != nil {
			t.Fatal(err)
		}
		d.Tailnet = svc
		d.Log = lg
	})
	e.put("shop")
	if !away {
		stop := make(chan struct{})
		t.Cleanup(func() { close(stop) })
		svc.Seen()
		go func() {
			tk := time.NewTicker(5 * time.Millisecond)
			defer tk.Stop()
			for {
				select {
				case <-stop:
					return
				case <-tk.C:
					svc.Seen()
					for _, p := range svc.PendingKeys() {
						svc.KeyStored(p.Env, p.ID, problem)
					}
				}
			}
		}()
	}
	return e, svc, logs
}

func TestAnEnvironmentKeyIsWriteOnlyOverTheAPI(t *testing.T) {
	e, _, logs := envKeyEnv(t, "", false, "")
	if r := e.do("GET", "/environments/shop/tailnet/auth-key", nil); r.status != 200 || r.meta()["auth_key_set"] != false {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	r := e.do("PUT", "/environments/shop/tailnet/auth-key", map[string]any{"auth_key": sentinelKey, "ephemeral": true})
	if r.status != 200 || r.meta()["auth_key_set"] != true || r.meta()["ephemeral"] != true || r.meta()["environment"] != "shop" {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	seen := []string{string(r.raw)}
	for _, p := range []string{"/environments/shop/tailnet/auth-key", "/tailnet", "/"} {
		seen = append(seen, string(e.do("GET", p, nil).raw))
	}
	for _, body := range []string{`{"auth_key":"` + sentinelKey + `x y"}`, `{"auth_key":["` + sentinelKey + `"]}`, `{"auth_key":"` + sentinelKey + `","other":1}`, `{"auth_key":"not-a-key-` + sentinelKey + `"}`} {
		rr := e.do("PUT", "/environments/shop/tailnet/auth-key", body)
		if rr.status < 400 {
			t.Fatalf("%s: %d %s", body, rr.status, rr.raw)
		}
		seen = append(seen, string(rr.raw))
	}
	seen = append(seen, logs.String())
	for i, s := range seen {
		if strings.Contains(s, "SENTINEL") {
			t.Fatalf("the key is in output %d: %s", i, s)
		}
	}
	r = e.do("GET", "/tailnet", nil)
	ks, _ := r.meta()["environment_keys"].([]any)
	if len(ks) != 1 || ks[0].(map[string]any)["environment"] != "shop" {
		t.Fatalf("the overview: %s", r.raw)
	}
	if r = e.do("DELETE", "/environments/shop/tailnet/auth-key", nil); r.status != 200 || r.meta()["auth_key_set"] == true {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop/tailnet/auth-key", nil); r.meta()["auth_key_set"] != false {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestAnEnvironmentKeyNeedsTheProgramAndAnExistingEnvironment(t *testing.T) {
	e, _, _ := envKeyEnv(t, "", true, "")
	r := e.do("PUT", "/environments/shop/tailnet/auth-key", map[string]any{"auth_key": sentinelKey})
	if r.status != 503 || r.meta()["code"] != api.CodeProgramAway || strings.Contains(string(r.raw), "SENTINEL") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/nope/tailnet/auth-key", nil); r.status != 404 {
		t.Fatalf("an environment that does not exist: %d %s", r.status, r.raw)
	}
	e2, _, _ := envKeyEnv(t, "", false, "")
	if r = e2.do("PUT", "/environments/nope/tailnet/auth-key", map[string]any{"auth_key": sentinelKey}); r.status != 404 {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}

func TestAnEnvironmentKeyThatTheProgramCouldNotKeepIsAnErrorWithoutTheKey(t *testing.T) {
	e, _, _ := envKeyEnv(t, "", false, "the key could not be written")
	r := e.do("PUT", "/environments/shop/tailnet/auth-key", map[string]any{"auth_key": sentinelKey})
	if r.status < 400 || !strings.Contains(string(r.raw), "could not be written") || strings.Contains(string(r.raw), "SENTINEL") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	if r = e.do("GET", "/environments/shop/tailnet/auth-key", nil); r.meta()["auth_key_set"] != false {
		t.Fatalf("a key that was not kept is recorded: %s", r.raw)
	}
}

func TestAnEnvironmentKeyIsNotTakenOverPlainHTTPOutsideLoopbackAndAttemptsAreLimited(t *testing.T) {
	e, _, _ := envKeyEnv(t, "http://devbox.example:8460", false, "")
	r := e.do("PUT", "/environments/shop/tailnet/auth-key", map[string]any{"auth_key": sentinelKey})
	if r.status != 403 || r.meta()["code"] != api.CodeInsecureOrigin || strings.Contains(string(r.raw), "SENTINEL") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
	e, _, _ = envKeyEnv(t, "", false, "")
	var last reply
	for i := 0; i < 8; i++ {
		last = e.do("PUT", "/environments/shop/tailnet/auth-key", `{"auth_key":"no"}`)
	}
	if last.status != 429 || last.meta()["code"] != api.CodeTooManyAttempts {
		t.Fatalf("%d %s", last.status, last.raw)
	}
}

func TestAnEnvironmentKeyWhenTheFeatureIsOffIsRefused(t *testing.T) {
	e := newEnv(t, provision.Socket)
	e.put("shop")
	for _, m := range []string{"GET", "DELETE"} {
		if r := e.do(m, "/environments/shop/tailnet/auth-key", nil); r.status != 409 || r.meta()["code"] != api.CodeTailnetOff {
			t.Fatalf("%s: %d %s", m, r.status, r.raw)
		}
	}
	if r := e.do("PUT", "/environments/shop/tailnet/auth-key", map[string]any{"auth_key": sentinelKey}); r.status != 409 || strings.Contains(string(r.raw), "SENTINEL") {
		t.Fatalf("%d %s", r.status, r.raw)
	}
}
