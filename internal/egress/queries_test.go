package egress

import (
	"net/http"
	"testing"
)

// A rule's `queries` hold a request that has a query to the ones it names, and leave a request that has none alone: Gossip's rule for a remote says
// `service=git-upload-pack`, because the discovery of a push (`info/refs?service=git-receive-pack`) shares its path with a fetch's.
func TestARuleWithQueriesRefusesAQueryItDoesNotName(t *testing.T) {
	r := Rule{Action: Allow, Host: "git.example.org", Proto: "tcp", Ports: []int{443}, Inspect: true, Methods: []string{"GET", "POST"},
		PathPrefixes: []string{"/org/repo.git/info/refs", "/org/repo.git/git-upload-pack"}, Queries: []string{"service=git-upload-pack"}}
	if err := r.Compile(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method, target string
		want           bool
	}{
		{"GET", "/org/repo.git/info/refs?service=git-upload-pack", true},
		{"GET", "/org/repo.git/info/refs?service=git-receive-pack", false},
		{"GET", "/org/repo.git/info/refs?service=git-upload-pack&x=1", false},
		{"GET", "/org/repo.git/info/refs?", false},
		{"GET", "/org/repo.git/info/refs", true},
		{"POST", "/org/repo.git/git-upload-pack", true},
		{"POST", "/org/repo.git/git-receive-pack", false},
		{"GET", "/org/repo.git/git-upload-pack?x=y", false},
	} {
		req := &http.Request{Method: c.method, RequestURI: c.target}
		ok, why := judgeRequest(req, "git.example.org", []Rule{r})
		if (len(ok) == 1) != c.want {
			t.Errorf("%s %s: allowed=%v (%s), want %v", c.method, c.target, len(ok) == 1, why, c.want)
		}
	}
}

func TestQueriesAreValidatedAndPartOfTheRulesIdentity(t *testing.T) {
	base := Rule{Action: Allow, Host: "git.example.org", Proto: "tcp", Ports: []int{443}, Inspect: true, Source: SourceDaemon, Queries: []string{"service=git-upload-pack"}}
	if err := base.Valid(); err != nil {
		t.Fatalf("a good rule: %v", err)
	}
	for name, mod := range map[string]func(r *Rule){
		"no inspection":  func(r *Rule) { r.Inspect = false },
		"empty":          func(r *Rule) { r.Queries = []string{""} },
		"a question":     func(r *Rule) { r.Queries = []string{"a?b"} },
		"a percent":      func(r *Rule) { r.Queries = []string{"a=%2e"} },
		"a space":        func(r *Rule) { r.Queries = []string{"a b"} },
		"a control char": func(r *Rule) { r.Queries = []string{"a\x01"} },
		"too many": func(r *Rule) {
			r.Queries = make([]string, 9)
			for i := range r.Queries {
				r.Queries[i] = "a"
			}
		},
	} {
		r := base
		mod(&r)
		if err := r.Valid(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	other := base
	other.Queries = []string{"service=git-receive-pack"}
	if base.Key() == other.Key() {
		t.Error("two rules that allow other queries are the same decision")
	}
}

func TestQueryAllowed(t *testing.T) {
	q := []string{"a=1", "b"}
	for target, want := range map[string]bool{"/p": true, "/p?a=1": true, "/p?b": true, "/p?a=2": false, "/p?": false, "/p?a=1&b": false} {
		if got := QueryAllowed(target, q); got != want {
			t.Errorf("%s: %v", target, got)
		}
	}
}
