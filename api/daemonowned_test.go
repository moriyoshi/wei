package api

import "testing"

func TestDaemonOwnedNamesAreNotNamesAPersonCanGive(t *testing.T) {
	for _, kind := range []string{"catalog-build", "cert-manager", "a", "A_b.c"} {
		env := DaemonOwned(kind)
		if !IsDaemonOwned(env) {
			t.Errorf("%q is not daemon-owned", env)
		}
		if ValidName(env) {
			t.Errorf("%q passes ValidName: a person could name an environment so", env)
		}
	}
	for _, env := range []string{"catalog-build", "daemon", "daemon-x", "web", ""} {
		if IsDaemonOwned(env) {
			t.Errorf("%q is taken for daemon-owned", env)
		}
	}
}
