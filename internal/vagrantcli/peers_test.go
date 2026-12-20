package vagrantcli

import (
	"reflect"
	"strings"
	"testing"

	"github.com/moriyoshi/wei/api"
	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func TestParsePeerRule(t *testing.T) {
	t.Parallel()
	port := func(from int, to ...int) api.PeerPortRange {
		r := api.PeerPortRange{From: from}
		if len(to) > 0 {
			r.To = to[0]
		}
		return r
	}
	for name, tc := range map[string]struct {
		words []string
		want  []api.PeerRuleRequest
	}{
		"the string form":         {[]string{"web -> db:5432"}, []api.PeerRuleRequest{{Action: "allow", From: "web", To: "db", Ports: []api.PeerPortRange{port(5432)}}}},
		"split by the shell":      {[]string{"web", "->", "db:5432"}, []api.PeerRuleRequest{{Action: "allow", From: "web", To: "db", Ports: []api.PeerPortRange{port(5432)}}}},
		"three words":             {[]string{"web", "db", "5432"}, []api.PeerRuleRequest{{Action: "allow", From: "web", To: "db", Ports: []api.PeerPortRange{port(5432)}}}},
		"two words: every port":   {[]string{"web", "db"}, []api.PeerRuleRequest{{Action: "allow", From: "web", To: "db"}}},
		"a protocol and a list":   {[]string{"web->udp://db:5433,6000-6010"}, []api.PeerRuleRequest{{Action: "allow", From: "web", To: "db", Proto: "udp", Ports: []api.PeerPortRange{port(5433), port(6000, 6010)}}}},
		"icmp to every machine":   {[]string{"* -> icmp://*"}, []api.PeerRuleRequest{{Action: "allow", From: "*", To: "*", Proto: "icmp"}}},
		"two sources":             {[]string{"web,api -> db:5432"}, []api.PeerRuleRequest{{Action: "allow", From: "web", To: "db", Ports: []api.PeerPortRange{port(5432)}}, {Action: "allow", From: "api", To: "db", Ports: []api.PeerPortRange{port(5432)}}}},
		"the protocol in 3 words": {[]string{"web", "udp://db", "53"}, []api.PeerRuleRequest{{Action: "allow", From: "web", To: "db", Proto: "udp", Ports: []api.PeerPortRange{port(53)}}}},
	} {
		got, err := ParsePeerRule(tc.words, "allow")
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %+v %v\nwanted %+v", name, got, err, tc.want)
		}
	}
	for name, words := range map[string][]string{
		"nothing":             nil,
		"one name":            {"web"},
		"no destination":      {"web ->"},
		"no source":           {"-> db"},
		"a port out of range": {"web -> db:70000"},
		"a backwards range":   {"web -> db:20-10"},
		"a port that is not":  {"web -> db:http"},
		"an empty port":       {"web -> db:5432,"},
		"two destinations":    {"web -> db,cache"},
		"four words":          {"a", "b", "c", "d"},
		"an empty source":     {"web, -> db"},
	} {
		if got, err := ParsePeerRule(words, "allow"); err == nil {
			t.Errorf("%s: accepted: %+v", name, got)
		}
	}
	if got, _ := ParsePeerRule([]string{"web", "db"}, "deny"); got[0].Action != "deny" {
		t.Errorf("%+v", got)
	}
}

// The command line over the daemon: rules are written, the mode changes, and a level that is not routed is refused naming the setting.
func TestPeersCommandLine(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web, db := machine("web"), machine("db")
	for _, m := range []*vagrantfile.Machine{&web, &db} {
		m.Isolation, m.PeerNetwork = "peers", "routed"
	}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}})
	p.must("up")
	res := p.must("peers")
	contains(t, "status", res.out, "open", "No rules between the machines")
	res = p.must("peers", "allow", "web", "db", "5432")
	contains(t, "allow", res.out, "allow web -> db:5432", "no effect yet", "peers mode restricted")
	res = p.must("peers", "mode", "restricted")
	contains(t, "mode", res.out, "restricted", "web -> db:5432")
	res = p.must("peers", "deny", "web -> db:5433")
	contains(t, "deny", res.out, "deny web -> db:5433")
	res = p.must("peers", "rules")
	contains(t, "rules", res.out, "web -> db:5432", "web -> db:5433", "deny")
	var id string
	for _, f := range strings.Fields(res.out) {
		if strings.HasPrefix(f, "pr_") {
			id = f
			break
		}
	}
	if id == "" {
		t.Fatalf("no id in\n%s", res.out)
	}
	p.must("peers", "rules", "rm", id)
	// the refusals say which side is wrong, in words
	bad := p.do("peers", "allow", "web", "nobody")
	if bad.code == 0 || !strings.Contains(bad.errOut+bad.out, "destination") && !strings.Contains(bad.errOut+bad.out, "to side") {
		t.Errorf("%d\n%s\n%s", bad.code, bad.out, bad.errOut)
	}
	bad = p.do("peers", "allow", "web -> web")
	if bad.code == 0 {
		t.Errorf("a machine to itself: %s", bad.out)
	}
	res = p.must("peers", "mode", "open")
	contains(t, "open", res.out, "open")
	// Filtered peers: nothing applies, and a rule is refused naming the setting.
	web.PeerNetwork, db.PeerNetwork = "filtered", "filtered"
	q := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}})
	q.must("up")
	res = q.must("peers")
	contains(t, "not routed", res.out, "not routed")
	bad = q.do("peers", "allow", "web", "db")
	if bad.code == 0 || !strings.Contains(bad.errOut+bad.out, "peer_network") {
		t.Errorf("%d\n%s\n%s", bad.code, bad.out, bad.errOut)
	}
}

// A Vagrantfile's rules between the machines: read from the strings and the hashes, sent with `up`, listed with their source, never removed through the
// daemon, and `egress adopt` makes the allow rules the person's own. The refusals name the setting.
func TestPeerRulesOfAVagrantfile(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	web, db := machine("web"), machine("db")
	for _, m := range []*vagrantfile.Machine{&web, &db} {
		m.Isolation, m.PeerNetwork, m.PeerDefault = "peers", "routed", "deny"
	}
	web.PeerRules = []vagrantfile.PeerRule{
		{Action: "allow", Rule: "web -> db:5432"},
		{Action: "deny", From: "db", To: "web", Ports: []string{"22"}},
	}
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}})
	p.must("up")
	res := p.must("peers")
	contains(t, "status", res.out, "restricted", "peer_default :deny", "web -> db:5432", "Vagrantfile, from web", "db -> web:22")
	var id string
	for _, f := range strings.Fields(res.out) {
		if strings.HasPrefix(f, "pr_") {
			id = f
			break
		}
	}
	bad := p.do("peers", "rules", "rm", id)
	if bad.code == 0 || !strings.Contains(bad.errOut+bad.out, "Vagrantfile") {
		t.Errorf("a rule of the Vagrantfile removed: %d\n%s\n%s", bad.code, bad.out, bad.errOut)
	}
	bad = p.do("peers", "mode", "open")
	if bad.code == 0 || !strings.Contains(bad.errOut+bad.out, "Vagrantfile") {
		t.Errorf("opened against the Vagrantfile: %d\n%s\n%s", bad.code, bad.out, bad.errOut)
	}
	res = p.must("peers", "denied")
	contains(t, "denied", res.out, "denied nothing")
	// A string that is no rule is a problem naming the setting and the rule, before anything is sent.
	web.PeerRules = []vagrantfile.PeerRule{{Action: "allow", Rule: "web -> db:http"}}
	q := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web, db}})
	if bad := q.do("up"); bad.code == 0 || !strings.Contains(bad.errOut+bad.out, "peer_rules") {
		t.Errorf("%d\n%s\n%s", bad.code, bad.out, bad.errOut)
	}
	// Allow rules without peer_default deny, and rules on peers that are not routed: refused naming the key.
	web2, db2 := web, db
	web2.PeerRules = []vagrantfile.PeerRule{{Action: "allow", Rule: "web -> db:5432"}}
	web2.PeerDefault, db2.PeerDefault = "", ""
	s := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{web2, db2}})
	if bad := s.do("up"); bad.code == 0 || !strings.Contains(bad.errOut+bad.out, "peer_default") {
		t.Errorf("%d\n%s\n%s", bad.code, bad.out, bad.errOut)
	}
}
