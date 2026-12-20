package incustest

import (
	"net/url"
	"testing"

	"github.com/moriyoshi/wei/internal/incus"
)

// The daemon asked with quoted names, and a real Incus refused every list while a Windows machine ran.
func TestTheRequestWithoutSomeInstancesIsOneIncusTakes(t *testing.T) {
	for _, names := range [][]string{nil, {"win-a"}, {"win-a", "win-b", "build704fe4dac17b"}} {
		u, err := url.Parse(incus.ExceptQuery(names))
		if err != nil {
			t.Fatal(err)
		}
		keep, err := parseNameFilter(u.Query().Get("filter"))
		if err != nil {
			t.Fatalf("%v: %v", names, err)
		}
		for _, n := range names {
			if keep(n) {
				t.Errorf("%v: %s is still in the list", names, n)
			}
		}
		for _, n := range []string{"web", "win-a2", "my-win-a", "in-a"} {
			if !keep(n) {
				t.Errorf("%v: %s was left out", names, n)
			}
		}
	}
}

func TestTheFakeReadsAFilterAsIncusDoes(t *testing.T) {
	for _, bad := range []string{`name ne "web"`, `name ne`, `name ne a name ne b`, `name ne a and`} {
		if _, err := parseNameFilter(bad); err == nil {
			t.Errorf("%s was taken", bad)
		}
	}
	// two quoted names are one value to it, and then nothing is left out
	if keep, err := parseNameFilter(`name ne "web" and name ne "db"`); err != nil || !keep("web") || !keep("db") {
		t.Error("two quoted names", err)
	}
}
