package vagrantcli

import (
	"context"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/narrow"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

// theProgramSays plays the host program: the machine's device is up as web-<n>.tail1234.ts.net.
func theProgramSays(t *testing.T, r *rig, env string) string {
	t.Helper()
	name := "web-" + env
	err := narrow.NewClient(r.socket+".narrow").PutStatus(context.Background(), narrow.StatusReport{Tailnet: "tail1234.ts.net", Machines: []narrow.MachineStatus{
		{Env: env, Machine: "web", ID: "id-" + env + "-web", State: "up", Assigned: name, Tailnet: "tail1234.ts.net", IP4: "100.64.0.7"}}})
	if err != nil {
		t.Fatal(err)
	}
	return "https://" + name + ".tail1234.ts.net/"
}

// Funnel is a person's act: not without the typed address, not with -f, not in a script that gives none; a Vagrantfile's ask waits; what is
// public is said in `status` and `tailnet status`; closing needs no address.
func TestTailnetFunnelNeedsTheTypedAddress(t *testing.T) {
	t.Parallel()
	r := tailnetRig(t)
	web := machine("web")
	web.TailnetFunnel = []vagrantfile.TailnetFunnelRequest{{PublicPort: 443, MachinePort: 8080}}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web}})
	p.must("up")
	env := envOf(t, r)
	hostProgram(t, r)
	p.must("tailnet", "enable", "-f", "--no-wait", "web")
	url := theProgramSays(t, r, env)
	public := func() int {
		m, err := r.cl.MachineTailnet(context.Background(), env, "web")
		if err != nil {
			t.Fatal(err)
		}
		return len(m.Funnel)
	}

	// The ask is listed and waits.
	out := p.must("tailnet", "funnel").out
	contains(t, "the ask", out, "asks", "public port 443 -> port 8080", "waiting for you", "tailnet funnel open web 443")
	if public() != 0 {
		t.Fatal("an ask opened a rule")
	}

	// A script gives no address: refused, naming the option. -f does not skip it. A port Funnel does not serve is refused by name.
	res := p.do("tailnet", "funnel", "open", "web", "443")
	if res.code == 0 || !strings.Contains(res.errOut, "--confirm-url") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	res = p.do("tailnet", "funnel", "open", "-f", "web", "443")
	if res.code == 0 || !strings.Contains(res.errOut, "-f does not skip") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	res = p.do("tailnet", "funnel", "open", "web", "80", "--confirm-url", url)
	if res.code == 0 || !strings.Contains(res.errOut, "443, 8443 and 10000") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	res = p.do("tailnet", "funnel", "open", "web", "443", "--confirm-url", "https://example.com/")
	if res.code == 0 || !strings.Contains(res.errOut, "confirm_url") {
		t.Fatalf("a wrong address in a script: %d %s%s", res.code, res.out, res.errOut)
	}
	// On a terminal: the question says the address and the sentence; a wrong answer opens nothing.
	p.tty, p.stdin = true, "yes\n"
	res = p.do("tailnet", "funnel", "open", "web", "443")
	if res.code != 1 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "the question", res.out, url, api.FunnelNotice, "Type the address above", "That is not the address")
	if public() != 0 {
		t.Fatal("a wrong answer opened a rule")
	}
	// The right address (the port from the Vagrantfile's ask is the default): public, and it is the Vagrantfile's, allowed by a person.
	p.stdin = strings.ToUpper(strings.TrimSuffix(url, "/")) + "\n"
	res = p.do("tailnet", "funnel", "open", "web", "443")
	if res.code != 0 {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	contains(t, "opened", res.out, "port 8080 is public at "+url, "tailnet funnel close web 443")
	p.tty, p.stdin = false, ""
	m, _ := r.cl.MachineTailnet(context.Background(), env, "web")
	if len(m.Funnel) != 1 || m.Funnel[0].Source != api.FunnelByVagrantfile || m.Funnel[0].MachinePort != 8080 || m.Funnel[0].OpenedBy != "socket" {
		t.Fatalf("%+v", m.Funnel)
	}

	// Public is said wherever the machine is shown.
	contains(t, "status", p.must("status").out, "PUBLIC on the internet: "+strings.TrimSuffix(url, "/"))
	contains(t, "tailnet status", p.must("tailnet", "status", "web").out, "PUBLIC")
	contains(t, "tailnet", p.must("tailnet").out, "PUBLIC")
	contains(t, "machine readable", p.must("status", "--machine-readable").out, "tailnet-public,true")
	contains(t, "funnel", p.must("tailnet", "funnel").out, "PUBLIC", strings.TrimSuffix(url, "/"))
	contains(t, "funnel mr", p.must("tailnet", "funnel", "--machine-readable").out, "funnel-443-state", "funnel-443-url,"+url)

	// A second port, by a script that gives the address; the machine's port is needed when no Vagrantfile asked.
	url2 := strings.Replace(url, ".net/", ".net:8443/", 1)
	res = p.do("tailnet", "funnel", "open", "web", "8443", "--confirm-url", url2)
	if res.code == 0 || !strings.Contains(res.errOut, "--machine-port") {
		t.Fatalf("%d %s%s", res.code, res.out, res.errOut)
	}
	p.must("tailnet", "funnel", "open", "web", "8443", "--machine-port", "3000", "--confirm-url", url2)
	if public() != 2 {
		t.Fatalf("%d rules", public())
	}

	// Closing needs no address, and is safe to repeat.
	contains(t, "close", p.must("tailnet", "funnel", "close", "web", "443").out, "public port 443 is closed")
	p.must("tailnet", "funnel", "close", "web", "443")
	p.must("tailnet", "funnel", "close", "web", "8443")
	if public() != 0 {
		t.Fatal("not closed")
	}
	contains(t, "nothing", p.must("tailnet", "funnel").out, "waiting for you")
	// The ask can be declined, and says so.
	p.must("tailnet", "funnel", "decline", "web", "443")
	contains(t, "declined", p.must("tailnet", "funnel").out, "declined")
}
