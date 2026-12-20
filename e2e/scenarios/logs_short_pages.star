describe("A search that matches little is answered in short pages (even empty ones) that say how far the search got and carry a next; reading them to the end finds every match once, in both orders, and the command line does the same.")
targets("fake")
requires("daemon-config")

load("lib/spec.star", "machine", "shell")
load("lib/logs.star", "logs_all", "logs_base", "logs_set", "machine_ids", "messages", "wait_state")

# The store looks at 25 records at a time, as the store program does when a search runs out of its time.
daemon_config("logs:\n  store: memory\n  memory_scan_budget: 25\n")
wait_ready()

LINES = 400
body = ["bulk %d" % i if i not in (7, 390) else "the needle %d" % i for i in range(LINES)]
env = env_put([machine("web", provisioners = [shell("w", "\n".join(body), run = "always")])])
e = env["name"]
up(e, provision = "never")
logs_set(e, "web", True)
wait_state(e, "web", "following")
provision(e, machines = ["web"])
retry(lambda: assert_true(len(logs_all(e, "web")) >= LINES, "the lines are not all kept yet"), timeout = 30, every = 0.5)

# By hand: the first page of a descending search is short and has a next, and says how far it got.
r = api_request("GET", logs_base(e, "web") + "?q=needle&order=desc&limit=100")
assert_eq(r["status"], 200, r["body"])
pg = r["json"]["metadata"]
assert_true(len(pg["records"]) < 100 and pg.get("next", "") != "", "the first page is not short: %d records, next %r" % (len(pg["records"]), pg.get("next")))
assert_true(pg.get("searched_to", "") != "", "a page with a next doesn't say how far it got: %s" % pg)

# Read to the end, in each order: both needles once, and the searches moved on each time.
for order in ["desc", "asc"]:
    found, pages, seen, page = [], 0, [], ""
    for _ in range(100):
        r = api_request("GET", logs_base(e, "web") + "?q=needle&limit=100&order=" + order + page)
        assert_eq(r["status"], 200, r["body"])
        pg = r["json"]["metadata"]
        pages += 1
        found += [x["message"] for x in pg["records"]]
        if not pg.get("next"):
            assert_true(pg.get("searched_to", "") == "", "the last page says how far it got: %s" % pg)
            break
        assert_true(pg["searched_to"] not in seen, "the search did not move: %s again" % pg["searched_to"])
        seen.append(pg["searched_to"])
        page = "&page=" + pg["next"]
    assert_eq(sorted(found), ["the needle 390", "the needle 7"], "order %s: %s" % (order, found))
    assert_true(pages >= 5, "%d pages for a search over %d records at 25 a time" % (pages, LINES))

# The command line goes on asking too.
nowhere = temp_dir("nowhere")
id = machine_ids(env)["web"]
out = cli("observe", "logs", "-g", "needle", id, cwd = nowhere)["output"]
assert_contains(out, "the needle 7")
assert_contains(out, "the needle 390")
