package vagrantcli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// A service machine of the catalog from a Vagrantfile: `parameter` sets the entry's parameters, the app machine joins the credentials
// volume by naming it, `status` says the service, and a fixed password is never printed.
func param(name, value string) vagrantfile.Parameter {
	return vagrantfile.Parameter{Name: name, Value: &value, Line: 5}
}

func TestAServiceMachineAndItsCredentialsFromTheVagrantfile(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	const fixed = "dev-password-12345"
	db := machine("db")
	db.Box = "wei/postgres"
	db.Parameters = []vagrantfile.Parameter{param("database", "shop"), param("user", "web"), param("password", fixed)}
	app := machine("app")
	app.Volumes = []vagrantfile.Volume{{Name: "db-credentials", Kind: "secret", Path: "/srv/secrets/db", Line: 7}}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{db, app}})
	up := p.must("up")
	all := up.out + up.errOut
	contains(t, "up", all, "Hook first_start (first-start.sh)")
	lacks(t, "up", all, fixed)

	st := p.must("status").out
	contains(t, "status", st, "service: postgres 17 is ", "postgres://web@", ":5432/shop", "the password is in the volume db-credentials")
	lacks(t, "status", st, fixed)
	mr := p.must("status", "--machine-readable").out
	contains(t, "machine readable status", mr, "service")

	env := envNameOf(t, p)
	vs, err := r.cl.Volumes(t.Context(), env)
	if err != nil {
		t.Fatal(err)
	}
	// The credentials volume (shared with the app machine) and the machine's own parameters volume (only the machine is a member, one file for each
	// parameter of the box: the answers and the defaults).
	if len(vs) != 2 || vs[0].Name != "db-credentials" || string(vs[0].Kind) != "secret" || len(vs[0].Members) != 2 {
		t.Fatalf("%+v", vs)
	}
	if pv := vs[1]; pv.Name != "db-parameters" || string(pv.Kind) != "secret" || len(pv.Members) != 1 || pv.Members[0].Machine != "db" || len(pv.Files) != 2 || pv.Files[0].Key != "database" || pv.Files[1].Key != "user" {
		t.Fatalf("%+v", pv)
	}
	spec, err := r.cl.GetEnvironmentSpec(t.Context(), env)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(spec)
	if strings.Contains(string(b), fixed) || !strings.Contains(string(b), "***") {
		t.Fatalf("the spec the daemon returns: %s", b)
	}
	// What the daemon refuses is said with the parameter named, and the password is not repeated.
	db.Parameters = []vagrantfile.Parameter{param("colour", "red"), param("password", "short")}
	bad := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{db}}).do("up")
	if bad.code == 0 {
		t.Fatalf("bad options were taken:\n%s", bad.out)
	}
	contains(t, "the refusal", bad.out+bad.errOut, `i.parameter "colour"`, `i.parameter "password"`)
	lacks(t, "the refusal", bad.out+bad.errOut, "\"short\"")
	// The catalog says what the parameters are.
	show := p.must("box", "catalog", "show", "postgres").out
	contains(t, "catalog show", show, "A service: postgres on port 5432", "MACHINE-credentials", "i.parameter", "database", "user", "never has the password")
}

// k3s's kubeconfig parameters from the Vagrantfile: taken at the machine's first start; a mode that lets others write is refused naming the parameter
// (as a field of the machine, before anything is made), and a changed value on a machine that exists is applied by the configure step (apply: configure).
func TestAK3sMachineTakesTheKubeconfigOptionsAtItsFirstStartAndChangesThemByTheConfigureStep(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	kube := machine("kube")
	kube.Box = "wei/k3s"
	kube.Parameters = []vagrantfile.Parameter{param("kubeconfig_mode", "0640"), param("kubeconfig_group", "vagrant")}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{kube}})
	up := p.must("up")
	contains(t, "up", up.out+up.errOut, "Hook first_start (first-start.sh)")
	// Another value, with the machine made: the configure step runs for it, and the application is not restarted (a person is not asked on a pipe).
	kube.Parameters = []vagrantfile.Parameter{param("kubeconfig_mode", "0644"), param("kubeconfig_group", "vagrant")}
	p.cfg = &vagrantfile.Config{Machines: []vagrantfile.Machine{kube}}
	again := p.must("up")
	contains(t, "the second up", again.out+again.errOut, "Hook configure (configure.sh) for: kubeconfig_mode")
	// A mode that others may write is refused before the machine exists.
	kube.Parameters = []vagrantfile.Parameter{param("kubeconfig_mode", "0666")}
	bad := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{kube}}).do("up")
	if bad.code == 0 {
		t.Fatalf("a world-writable kubeconfig was taken:\n%s", bad.out)
	}
	contains(t, "the refusal", bad.out+bad.errOut, `i.parameter "kubeconfig_mode"`)
	// ... and a machine that is destroyed takes its parameters volume with it.
	p.must("destroy", "-f")
	vs, err := r.cl.Volumes(t.Context(), envNameOf(t, p))
	if err == nil {
		for _, v := range vs {
			if strings.HasSuffix(string(v.Name), "-parameters") {
				t.Errorf("the parameters volume %s is left after its machine", v.Name)
			}
		}
	}
}
