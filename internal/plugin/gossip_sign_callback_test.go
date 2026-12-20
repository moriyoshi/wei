package plugin

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
)

type stubSigner struct {
	calls []string
	err   error
}

func (s *stubSigner) SignCommit(_ context.Context, env, push, namespace string, data []byte) ([]byte, error) {
	s.calls = append(s.calls, env+"|"+push+"|"+namespace+"|"+string(data))
	if s.err != nil {
		return nil, s.err
	}
	return []byte("-----BEGIN SSH SIGNATURE-----\nAAAA\n-----END SSH SIGNATURE-----\n"), nil
}

// The callback `sign.sshsig` signs in the namespace `git` and in no other, whatever the plugin asks, and tells the signer which environment the plugin is of.
func TestTheSigningCallbackSignsOnlyInTheNamespaceGit(t *testing.T) {
	signer := &stubSigner{}
	s := &Service{o: Options{GossipSigner: func() GossipSigner { return signer }}}
	r := &rt{env: "shop", m: Manifest{Name: api.GossipPlugin}}
	ask := func(body string) (int, string) {
		req := httptest.NewRequest("POST", "/v1/sign/sshsig", strings.NewReader(body))
		a := s.signSSHSIG(context.Background(), r, req)
		return a.Status, string(a.Body)
	}
	data := base64.StdEncoding.EncodeToString([]byte("tree x"))
	if st, body := ask(`{"push":"p1","namespace":"git","data":"` + data + `"}`); st != 200 || !strings.Contains(body, "BEGIN SSH SIGNATURE") {
		t.Fatalf("%d %s", st, body)
	}
	if len(signer.calls) != 1 || signer.calls[0] != "shop|p1|git|tree x" {
		t.Errorf("the signer was asked %v", signer.calls)
	}
	for _, ns := range []string{"file", "wei-plugin", "", "git ", "GIT", "git\\u0000", "ssh-connection"} {
		before := len(signer.calls)
		st, body := ask(`{"push":"p1","namespace":"` + ns + `","data":"` + data + `"}`)
		if st == 200 || len(signer.calls) != before {
			t.Errorf("namespace %q: %d %s (signer called: %v)", ns, st, body, len(signer.calls) != before)
		}
		if ns != "" && st != http.StatusForbidden {
			t.Errorf("namespace %q was %d, want 403", ns, st)
		}
	}
	for name, body := range map[string]string{
		"an unknown field": `{"push":"p1","namespace":"git","data":"` + data + `","key":"SHA256:x"}`,
		"no push":          `{"namespace":"git","data":"` + data + `"}`,
		"bad base64":       `{"push":"p1","namespace":"git","data":"!!"}`,
		"no data":          `{"push":"p1","namespace":"git","data":""}`,
		"not json":         `x`,
		"too much":         `{"push":"p1","namespace":"git","data":"` + base64.StdEncoding.EncodeToString(make([]byte, MaxSignBytes+1)) + `"}`,
	} {
		before := len(signer.calls)
		if st, _ := ask(body); st < 400 || len(signer.calls) != before {
			t.Errorf("%s: answered %d, signer called: %v", name, st, len(signer.calls) != before)
		}
	}
}

func TestTheSigningCallbackPassesTheSignersRefusalOn(t *testing.T) {
	data := base64.StdEncoding.EncodeToString([]byte("c"))
	body := `{"push":"p1","namespace":"git","data":"` + data + `"}`
	for name, c := range map[string]struct {
		err  error
		want int
	}{
		"a refusal":      {&SignRefusal{Status: http.StatusForbidden, Msg: "no push is under way"}, http.StatusForbidden},
		"a failure":      {errors.New("the agent is down"), http.StatusServiceUnavailable},
		"a rate refusal": {&SignRefusal{Status: http.StatusTooManyRequests, Msg: "enough"}, http.StatusTooManyRequests},
	} {
		s := &Service{o: Options{GossipSigner: func() GossipSigner { return &stubSigner{err: c.err} }}}
		a := s.signSSHSIG(context.Background(), &rt{env: "e"}, httptest.NewRequest("POST", "/v1/sign/sshsig", strings.NewReader(body)))
		if a.Status != c.want {
			t.Errorf("%s: %d %s", name, a.Status, a.Body)
		}
	}
	// Nothing to sign with: the callback says so and signs nothing.
	for _, s := range []*Service{{}, {o: Options{GossipSigner: func() GossipSigner { return nil }}}} {
		a := s.signSSHSIG(context.Background(), &rt{env: "e"}, httptest.NewRequest("POST", "/v1/sign/sshsig", strings.NewReader(body)))
		if a.Status != http.StatusServiceUnavailable {
			t.Errorf("with no signer: %d", a.Status)
		}
	}
}
