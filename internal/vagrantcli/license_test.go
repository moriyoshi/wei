package vagrantcli

import (
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

type licenseFake interface {
	SetWindowsLicense(env, machine string, l api.WindowsLicense)
}

func TestStatusSaysAnEvaluationAndItsDaysLeft(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{machine("web")}})
	p.must("up")
	env := envNameOf(t, p)
	lacks(t, "no licence", p.must("status").out, "evaluation")
	days := 12
	r.d.Fake().(licenseFake).SetWindowsLicense(env, "web", api.WindowsLicense{Edition: "ServerStandardEval", Evaluation: true, Server: true, DaysLeft: &days})
	contains(t, "evaluation", p.must("status").out, "Windows: evaluation, 12 days left")
	contains(t, "machine readable", p.must("status", "--machine-readable").out, "windows-license,evaluation%!(VAGRANT_COMMA) 12 days left")
	r.d.Fake().(licenseFake).SetWindowsLicense(env, "web", api.WindowsLicense{Edition: "ServerStandard", Server: true})
	lacks(t, "licensed", p.must("status").out, "evaluation")
}

func TestLicenseWords(t *testing.T) {
	t.Parallel()
	one, zero := 1, 0
	for _, c := range []struct {
		l    *api.WindowsLicense
		want string
	}{
		{nil, ""},
		{&api.WindowsLicense{Edition: "ServerStandard"}, ""},
		{&api.WindowsLicense{Evaluation: true}, "evaluation"},
		{&api.WindowsLicense{Evaluation: true, DaysLeft: &one}, "evaluation, 1 day left"},
		{&api.WindowsLicense{Evaluation: true, DaysLeft: &zero}, "evaluation, less than a day left"},
		{&api.WindowsLicense{Evaluation: true, DaysLeft: &zero, Expired: true}, "evaluation, expired"},
	} {
		if got := licenseWords(c.l); got != c.want {
			t.Errorf("%+v: %q, want %q", c.l, got, c.want)
		}
	}
}
