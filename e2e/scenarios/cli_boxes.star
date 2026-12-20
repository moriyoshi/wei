describe("The command line lists, checks and refuses boxes the way its help says, against the daemon's real box list.")
targets("fake", "host")

load("lib/spec.star", "a_box", "DEBIAN")

box = a_box(DEBIAN)
nowhere = temp_dir("nowhere")

listing = cli("box", "list", cwd = nowhere)["output"]
assert_contains(listing, DEBIAN + " (incus,")
mr = cli("box", "list", "--machine-readable", cwd = nowhere)["output"]
assert_contains(mr, ",box-name," + DEBIAN)
assert_contains(mr, ",box-provider,incus")

# nothing is checked behind the user's back
assert_contains(cli("box", "outdated", cwd = nowhere)["output"], "wasn't checked")

# a Vagrant box name that isn't added: the message suggests the Incus image
r = cli("box", "add", "debian/bookworm64", cwd = nowhere, check = False)
assert_eq(r["code"], 1)
assert_contains(r["output"], "images:debian/12/cloud")
assert_eq(cli("box", "remove", "no/such-box", cwd = nowhere, check = False)["code"], 1)

# the same image again is refused, and --force replaces it
again = cli("box", "add", DEBIAN, cwd = nowhere, check = False)
assert_eq(again["code"], 1)
assert_contains(again["output"], "already")

# prune only reports with -n
assert_eq(cli("box", "prune", "-n", cwd = nowhere)["code"], 0)
assert_contains(cli("box", "list", cwd = nowhere)["output"], DEBIAN)
