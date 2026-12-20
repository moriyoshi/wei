describe("With the real store (the plugin imbh) and a tiny search budget a search that matches little is answered in short pages that carry a next and say how far the search got; reading them to the end finds every match once, in both orders, and the command line does the same.")
targets("podman", "host")
requires("incus", "daemon-config")

load("lib/spec.star", "machine")
load("lib/logs.star", "logs_all", "logs_base", "logs_set", "machine_ids", "messages", "wait_records", "wait_state")
load("lib/logs_plugin.star", "store_container", "store_off", "store_on")

# The store looks at a window of records, then checks the time it has: with 1 ms it stops after the first window. The plugin
# reads the budget from the file search-budget of its volume (a test hook; the daemon passes no flags), then starts again.
env = env_put([machine("web")])
e = env["name"]
up(e)
store_on(e)
incus("exec", store_container(e), "--", "sh", "-c", "echo 1ms > /var/lib/wei-plugin/data/search-budget")
store_off(e)
store_on(e)
logs_set(e, "web", True)
wait_state(e, "web", "following")

BATCHES = 40
for b in range(BATCHES):
    first = "the needle first\n" if b == 0 else ""
    last = "the needle last\n" if b == BATCHES - 1 else ""
    guest_exec(e, "web", "{ printf '%%s' '%s%s'; seq 1 400 | sed 's/^/bulk %d /'; } | systemd-cat -t bulk" % (first, last, b), timeout = 60)
    sleep(1)
retry(lambda: assert_true(len(logs_all(e, "web")) >= BATCHES * 400, "the lines are not all kept yet"), timeout = 120, every = 2)

r = api_request("GET", logs_base(e, "web") + "?q=needle&order=desc&limit=100")
assert_eq(r["status"], 200, r["body"])
pg = r["json"]["metadata"]
assert_true(len(pg["records"]) < 100 and pg.get("next", "") != "", "the first page is not short: %d records, next %r" % (len(pg["records"]), pg.get("next")))
assert_true(pg.get("searched_to", "") != "", "a page with a next doesn't say how far it got: %s" % pg)

for order in ["desc", "asc"]:
    found, pages, seen, page = [], 0, [], ""
    for _ in range(2000):
        r = api_request("GET", logs_base(e, "web") + "?q=needle&limit=100&order=" + order + page)
        assert_eq(r["status"], 200, r["body"])
        pg = r["json"]["metadata"]
        pages += 1
        found += [x["message"] for x in pg["records"]]
        if not pg.get("next"):
            break
        assert_true(pg.get("searched_to", "") != "", "a page with a next doesn't say how far it got: %s" % pg)
        page = "&page=" + pg["next"]
    assert_eq(sorted(found), ["the needle first", "the needle last"], "order %s: %s" % (order, found))
    assert_true(pages >= 3, "%d pages in order %s: the search was not cut" % (pages, order))
    log("order %s: %d pages for %d records" % (order, pages, BATCHES * 400))

nowhere = temp_dir("nowhere")
id = machine_ids(env)["web"]
out = cli("observe", "logs", "-g", "needle", id, cwd = nowhere)["output"]
assert_contains(out, "the needle first")
assert_contains(out, "the needle last")
