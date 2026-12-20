package vagrantcli

import (
	"strings"
	"testing"
)

// `box add --suggest-plugin` and `box plugins`: a box suggests plugins, nothing is turned on by it, and each refusal names its flag.
func TestBoxSuggestedPluginsCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)

	p.must("box", "add", "images:debian/13/cloud", "--suggest-plugin", "certs")
	contains(t, "box list -i", p.must("box", "list", "--box-info").out, "suggests plugins: certs")
	contains(t, "machine readable", p.must("--machine-readable", "box", "list").out, "box-suggested-plugins")
	contains(t, "show", p.must("box", "plugins", "images:debian/13/cloud").out, "suggests: certs", "turns nothing on")

	// The list is replaced, not added to; clear says none.
	res := p.must("box", "plugins", "images:debian/13/cloud", "--suggest", "gossip", "--suggest", "certs")
	contains(t, "set", res.out, "suggests: gossip, certs")
	contains(t, "cleared", p.must("box", "plugins", "images:debian/13/cloud", "--clear").out, "suggests no plugins")
	if strings.Contains(p.must("box", "list", "--box-info").out, "suggests plugins") {
		t.Error("a box that suggests nothing says nothing")
	}

	// Refusals name the flag, or the daemon's field.
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"box", "add", "images:debian/13/cloud", "--force", "--suggest-plugin", "Bad Name"}, "--suggest-plugin"},
		{[]string{"box", "add", "images:debian/13/cloud", "--force", "--suggest-plugin", "certs", "--suggest-plugin", "certs"}, "--suggest-plugin certs: listed twice"},
		{[]string{"box", "add", "images:debian/13/cloud", "--force", "--suggest-plugin", "nothing"}, "/suggested_plugins/0"},
		{[]string{"box", "plugins", "images:debian/13/cloud", "--suggest", "nothing"}, "/suggested_plugins/0"},
		{[]string{"box", "plugins", "images:debian/13/cloud", "--suggest", "certs", "--clear"}, "--clear and --suggest"},
		{[]string{"box", "plugins", "no/such-box"}, "No box named"},
		{[]string{"box", "plugins"}, "takes the name of a box"},
	} {
		res := p.do(c.args...)
		if res.code == 0 || !strings.Contains(res.errOut+res.out, c.want) {
			t.Errorf("%v: %d %s%s (want %q)", c.args, res.code, res.out, res.errOut, c.want)
		}
	}
	// A refused add made nothing: the suggestions are as they were (none).
	contains(t, "still none", p.must("box", "plugins", "images:debian/13/cloud").out, "suggests no plugins")
}
