package egress_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	provapi "github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/changelog"
	"github.com/moriyoshi/wei/internal/egress"
	"github.com/moriyoshi/wei/internal/egress/egresstest"
)

type changesRig struct {
	t   *testing.T
	svc *egress.Service
	cl  *changelog.Log
	dir string
}

func newChangesRig(t *testing.T) *changesRig {
	t.Helper()
	dir := t.TempDir()
	cl, err := changelog.Open(changelog.Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cl.Close)
	svc, err := egress.New(egress.Options{Config: egress.Config{Enabled: true, Ask: true}, Host: egresstest.NewHost(t), Dir: dir, Changes: cl, ReconcileEvery: time.Hour, Authority: egresstest.NewAuthority(t, nil)})
	if err != nil {
		t.Fatal(err)
	}
	svc.Start(context.Background())
	t.Cleanup(svc.Close)
	return &changesRig{t: t, svc: svc, cl: cl, dir: dir}
}

// log is the entries of the kind egress-rule of an environment, as "action by subject", the oldest first.
func (r *changesRig) log(env string) []string {
	r.t.Helper()
	l, err := r.cl.List(changelog.Query{Environment: env, Kinds: []string{provapi.ChangeEgressRule}, Limit: 500})
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for i := len(l.Entries) - 1; i >= 0; i-- {
		e := l.Entries[i]
		out = append(out, e.Action+" "+e.By+" "+e.Subject)
	}
	return out
}

func (r *changesRig) want(env string, want ...string) {
	r.t.Helper()
	got := r.log(env)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		r.t.Fatalf("the change log of %s is\n%s\nwant\n%s", env, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestEveryChangeOfARuleByAPersonIsInTheChangeLog(t *testing.T) {
	r := newChangesRig(t)
	const secret = "s3cr3t-token-value-0123"
	rule, err := r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{443}, Inspect: true,
		Credentials: []provapi.EgressCredentialRequest{{Header: "Authorization", Value: secret}}}, "web")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.UpdateRule("e", rule.ID, provapi.EgressRuleRequest{Host: "api.example.org", Ports: []int{443, 8443}, Inspect: true}, "socket"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.DeleteRule("e", rule.ID, "web"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.DeleteRule("e", rule.ID, "web"); err != nil { // already gone: nothing happened
		t.Fatal(err)
	}
	r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "b.example.org"}, "web")
	r.svc.ForgetPersonal("e", "web")
	r.want("e",
		"add web api.example.org",
		"change socket api.example.org",
		"delete web api.example.org",
		"add web b.example.org",
		"forget web ")
	l, _ := r.cl.List(changelog.Query{Environment: "e"})
	for _, e := range l.Entries {
		if e.ByClass != provapi.ByPerson || e.Kind != provapi.ChangeEgressRule || e.Outcome != provapi.OutcomeOK {
			t.Errorf("%+v", e)
		}
	}
	// The name of the header is there; the value is nowhere on disk.
	files, _ := filepath.Glob(filepath.Join(r.dir, "changes.jsonl*"))
	if len(files) == 0 {
		t.Fatal("no change log file")
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if bytes.Contains(b, []byte(secret)) {
			t.Fatalf("a credential's value is in %s", f)
		}
		if !bytes.Contains(b, []byte("Authorization")) {
			t.Errorf("the header's name is not in %s", f)
		}
	}
}

func TestAVagrantfileThatDoesNotChangeSaysNothingAndOneThatDoesSaysTheDifference(t *testing.T) {
	r := newChangesRig(t)
	spec := func(hosts ...string) map[string][]provapi.EgressRuleSpec {
		var rs []provapi.EgressRuleSpec
		for _, h := range hosts {
			rs = append(rs, provapi.EgressRuleSpec{Host: h})
		}
		return map[string][]provapi.EgressRuleSpec{"web": rs}
	}
	r.svc.SyncSpec("e", spec("a.example.org", "b.example.org"), nil)
	r.want("e", "sync_add vagrantfile a.example.org", "sync_add vagrantfile b.example.org")
	r.svc.SyncSpec("e", spec("a.example.org", "b.example.org"), nil) // the next `up`
	r.want("e", "sync_add vagrantfile a.example.org", "sync_add vagrantfile b.example.org")
	r.svc.SyncSpec("e", spec("a.example.org", "c.example.org"), nil)
	r.want("e", "sync_add vagrantfile a.example.org", "sync_add vagrantfile b.example.org",
		"sync_add vagrantfile c.example.org", "sync_remove vagrantfile b.example.org")
	// The machine left the Vagrantfile.
	r.svc.SyncSpec("e", map[string][]provapi.EgressRuleSpec{}, nil)
	l, _ := r.cl.List(changelog.Query{Environment: "e", Limit: 1})
	if e := l.Entries[0]; !(e.Action == "sync_remove" && e.ByClass == provapi.ByVagrantfile) {
		t.Fatalf("%+v", e)
	}
}

func TestTheAskSettingOfAVagrantfileIsLoggedWhenItChanges(t *testing.T) {
	r := newChangesRig(t)
	r.svc.SyncSpec("e", nil, map[string]bool{"web": false})
	r.svc.SyncSpec("e", nil, map[string]bool{"web": false})
	r.svc.SyncSpec("e", nil, map[string]bool{"web": true})
	r.want("e", "ask vagrantfile web", "ask vagrantfile web")
	l, _ := r.cl.List(changelog.Query{Environment: "e"})
	if !strings.Contains(l.Entries[1].Detail, "ask: false") || !strings.Contains(l.Entries[0].Detail, "again") {
		t.Fatalf("%+v", l.Entries)
	}
}

func TestForgettingAnEnvironmentIsLoggedAndTheEntriesStay(t *testing.T) {
	r := newChangesRig(t)
	r.svc.AddRule("e", provapi.EgressRuleRequest{Host: "a.example.org"}, "web")
	r.svc.ForgetEnvironment("e")
	r.svc.ForgetEnvironment("e") // nothing left to forget
	r.want("e", "add web a.example.org", "forget_environment daemon ")
	if r.svc.Rules("e") != nil && len(r.svc.Rules("e")) != 0 {
		t.Fatal("the rules are still there")
	}
}
