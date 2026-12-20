describe("An administrator's catalog entries (/etc/wei/catalogs): the daemon reads one entry per file or folder at its start, in the same strict format as the built-in ones, as catalog/NAME next to wei/NAME. `box catalog list` shows each entry's source and lists the ones that were refused with their file and field, without stopping the others. A person can't name a box of their own catalog/....")
targets("fake")
requires("daemon-control")

nowhere = temp_dir("nowhere")

ENTRY = """
name: NAME
title: Shop box
description: The shop's own base.
licence: MIT
upstream: https://example.org/
versions:
  - version: "2"
    default: true
  - version: "1"
type: container
base: images:debian/13/cloud
arch: [amd64, arm64]
egress:
  - deb.debian.org:80,443
build:
  - name: install
    run: |
      #!/bin/sh
      echo hi
"""

dir = catalog_team_put({
    "shop.yaml": ENTRY.replace("NAME", "shop"),
    # A folder entry, with its script next to it.
    "tools/entry.yaml": ENTRY.replace("NAME", "tools").replace("    run: |\n      #!/bin/sh\n      echo hi\n", "    script: build.sh\n"),
    "tools/build.sh": "#!/bin/sh\necho tools\n",
    # Three broken ones: a typo in a key, a grant that does not exist, and a file that is not an entry.
    "typo.yaml": ENTRY.replace("NAME", "typo") + "\negres: []\n",
    "grant.yaml": ENTRY.replace("NAME", "grant") + "\ngrants: [privileged]\n",
    "notes.txt": "not an entry",
    # The image of a plugin is for the entries that ship: an administrator's entry may not be one.
    "plug.yaml": ENTRY.replace("NAME", "plug") + "\nplugin_image: certs\n",
})

# The folder is read once, at the daemon's start: the entries are not there before it.
assert_true("catalog/shop" not in [e["box"] for e in catalog_list()])
daemon_restart()

entries = {e["box"]: e for e in catalog_list()}
assert_true("catalog/shop" in entries, str(entries.keys()))
assert_true("catalog/tools" in entries)
assert_true("wei/postgres" in entries and "wei/base" in entries, "the built-in entries are not affected")
assert_eq(entries["catalog/shop"]["name"], "catalog/shop")
assert_eq(entries["catalog/shop"]["origin"], dir)
assert_eq(entries["wei/postgres"]["origin"], "built-in")
assert_true("catalog/typo" not in entries and "catalog/grant" not in entries)

listing = cli("box", "catalog", "list", cwd = nowhere)["output"]
assert_contains(listing, "catalog/shop")
assert_contains(listing, "SOURCE")
assert_contains(listing, dir)
assert_contains(listing, "built-in")
assert_contains(listing, "left out")
assert_contains(listing, dir + "/typo.yaml")
assert_contains(listing, "egres")
assert_contains(listing, dir + "/grant.yaml /grants/0")
assert_contains(listing, dir + "/notes.txt")
assert_contains(listing, dir + "/plug.yaml /plugin_image")
assert_not_contains(listing, "catalog/typo")
assert_true("catalog/plug" not in {e["box"]: 1 for e in catalog_list()}, "an administrator's plugin image is left out")

# The machine-readable form says the same.
mr = cli("--machine-readable", "box", "catalog", "list", cwd = nowhere)["output"]
assert_contains(mr, "catalog-source")
assert_contains(mr, "catalog-refused")

# An entry of the directory is built and used like a built-in one.
shown = cli("box", "catalog", "show", "catalog/shop", cwd = nowhere)["output"]
assert_contains(shown, "Shop box")
built = cli("box", "catalog", "build", "catalog/shop", cwd = nowhere)["output"]
assert_contains(built, "'catalog/shop' is ready")
assert_contains(cli("box", "list", cwd = nowhere)["output"], "catalog/shop")

# The catalog's names are not for a person's own boxes.
mine = cli("box", "add", "catalog/mine", "https://example.org/x.box", cwd = nowhere, check = False)
assert_eq(mine["code"], 1)
assert_contains(mine["output"], "catalog's")

# An entry may not name itself into the built-in space, and the API says what was refused.
catalog_team_put({"sneaky.yaml": ENTRY.replace("NAME", "wei/sneaky")})
daemon_restart()
assert_true("wei/sneaky" not in {e["box"]: 1 for e in catalog_list()})
assert_contains(cli("box", "catalog", "list", cwd = nowhere)["output"], dir + "/sneaky.yaml /name")
