package vagrantcli

import (
	"strings"
	"testing"

	"github.com/moriyoshi/wei/internal/vagrantfile"
)

func TestBoxCatalogCommands(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	p := r.project(nil)

	list := p.must("box", "catalog", "list").out
	contains(t, "catalog list", list, "wei/base", "13*", "container, vm", "not built", "Debian with an SSH server")
	show := p.must("box", "catalog", "show", "base").out
	contains(t, "catalog show", show, "wei/base: Debian with an SSH server", "deb.debian.org:80,443", "Version 13 (default)", "not built", "Licence:")
	contains(t, "catalog show with the prefix", p.must("box", "catalog", "show", "wei/base").out, "Version 13")
	if res := p.do("box", "catalog", "show", "nosuch"); res.code != 1 || !strings.Contains(res.errOut, "wei/base") {
		t.Errorf("an unknown entry lists the known ones: %d %s", res.code, res.errOut)
	}

	// mistakes name what is wrong
	if res := p.do("box", "catalog", "build", "base", "--type", "lxc"); res.code != 1 || !strings.Contains(res.errOut, "container or vm") {
		t.Errorf("%d %s", res.code, res.errOut)
	}
	if res := p.do("box", "catalog", "build", "nosuch"); res.code != 1 || !strings.Contains(res.errOut, "wei/base") {
		t.Errorf("an unknown name lists the known ones: %d %s", res.code, res.errOut)
	}
	if res := p.do("box", "catalog", "build", "base@99"); res.code != 1 || !strings.Contains(res.errOut, "13") {
		t.Errorf("an unknown version lists the known ones: %d %s", res.code, res.errOut)
	}

	b := p.must("box", "catalog", "build", "base").out
	contains(t, "build", b, "Stage: resolve", "Stage: build", "Stage: publish", "Stage: cleanup", "'wei/base' is ready")
	contains(t, "box list", p.must("box", "list").out, "wei/base (incus, catalog, 13)")
	contains(t, "catalog list", p.must("box", "catalog", "list").out, "1 of 2 built")
	contains(t, "outdated", p.must("box", "outdated").out, "'wei/base' for 'incus' (13, container) is up to date")

	// the second build is a no-op that says so
	again := p.must("box", "catalog", "build", "wei/base@13").out
	contains(t, "second build", again, "nothing to do")
	lacks(t, "second build", again, "Stage: launch")
	// force builds again
	contains(t, "forced build", p.must("box", "catalog", "build", "base", "--force").out, "Stage: launch")
	// as a vm too
	p.must("box", "catalog", "build", "base", "--type", "vm")
	contains(t, "both built", p.must("box", "catalog", "list").out, "built")

	// update builds only what is outdated: nothing is
	up := p.must("box", "update", "--box", "wei/base").out
	contains(t, "update", up, "Updating 'wei/base' from the catalog", "nothing to do")
	// prune keeps the versions the catalog built
	if out := p.must("box", "prune", "--dry-run").out; strings.Contains(out, "wei/base") {
		t.Errorf("prune wants to remove a box of the catalog: %s", out)
	}

	// the reserved space
	if res := p.do("box", "add", "wei/mine", "https://example.org/x.box"); res.code != 1 || !strings.Contains(res.errOut, "catalog's") {
		t.Errorf("box add of a name of the catalog: %d %s", res.code, res.errOut)
	}
	p.must("box", "remove", "wei/base", "--all")
	contains(t, "removed", p.must("box", "catalog", "list").out, "not built")
}

func TestUpBuildsTheBoxOfTheCatalogAndTheNextUpDoesNot(t *testing.T) {
	t.Parallel()
	r := startRig(t)
	m := machine("web")
	m.Box = "wei/base"
	p := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{m}})
	first := p.must("up").out
	contains(t, "first up", first, "not built yet", "Stage: build")
	p.must("destroy", "-f")
	second := p.must("up").out
	lacks(t, "second up", second, "Stage: build", "not built yet")

	// an unknown name is refused before anything is made, and says what there is
	bad := machine("web")
	bad.Box = "wei/nosuch"
	q := r.project(&vagrantfile.Config{Machines: []vagrantfile.Machine{bad}})
	if res := q.do("up"); res.code != 1 || !strings.Contains(res.errOut, "wei/base") {
		t.Errorf("%d %s", res.code, res.errOut)
	}
}
