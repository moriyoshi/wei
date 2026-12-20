describe("The command line lists, shows and builds the boxes of the catalog, says when a build has nothing to do, reports them in box outdated, refuses to add a name of the catalog, and an up of a Vagrantfile whose box is wei/base builds it as a stage once.")
targets("fake")

nowhere = temp_dir("nowhere")
listing = cli("box", "catalog", "list", cwd = nowhere)["output"]
assert_contains(listing, "wei/base")
assert_contains(listing, "not built")
shown = cli("box", "catalog", "show", "base", cwd = nowhere)["output"]
assert_contains(shown, "deb.debian.org:80,443")
bad = cli("box", "catalog", "show", "nosuch", cwd = nowhere, check = False)
assert_eq(bad["code"], 1)
assert_contains(bad["output"], "wei/base")

built = cli("box", "catalog", "build", "base", cwd = nowhere)["output"]
assert_contains(built, "Stage: build")
assert_contains(built, "'wei/base' is ready")
assert_contains(cli("box", "list", cwd = nowhere)["output"], "wei/base (incus, catalog")
assert_contains(cli("box", "outdated", cwd = nowhere)["output"], "is up to date")
again = cli("box", "catalog", "build", "wei/base", cwd = nowhere)["output"]
assert_contains(again, "nothing to do")
assert_not_contains(again, "Stage: launch")

mine = cli("box", "add", "wei/mine", "https://example.org/x.box", cwd = nowhere, check = False)
assert_eq(mine["code"], 1)
assert_contains(mine["output"], "catalog's")

# A box that is not built yet is built as a stage of up, once.
for b in boxes():
    if b["name"] == "wei/base":
        box_remove(b["id"])
dir = temp_dir("project")
write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "wei/base"
  config.vm.define "web"
end
""")
first = cli("up", cwd = dir)["output"]
assert_contains(first, "Stage: build")
cli("destroy", "-f", cwd = dir)
second = cli("up", cwd = dir)["output"]
assert_not_contains(second, "Stage: build")
cli("destroy", "-f", cwd = dir)

write_file(dir + "/Vagrantfile", """
Vagrant.configure("2") do |config|
  config.vm.box = "wei/nosuch"
end
""")
r = cli("up", cwd = dir, check = False)
assert_eq(r["code"], 1)
assert_contains(r["output"], "wei/base")
