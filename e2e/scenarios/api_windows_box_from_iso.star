describe("A Windows box from an installation ISO: upload in pieces and resume, the file is inspected, a file that isn't Windows is refused, the licence hash is checked, the key shows up nowhere.")
targets("fake")

# The fake engine's inspector takes a file that starts with this as a Windows ISO.
MAGIC = "FAKE-WINDOWS-ISO"
iso = MAGIC + "." * 9000
KEY = "KEY-" + RUN_ID + "-ABCDE-FGHIJ-KLMNO"

# --- In pieces, with a resume -----------------------------------------------
sess = upload_session(len(iso), name = "SERVER_EVAL.iso")
assert_eq(sess["received"], 0)
assert_eq(sess["piece_max"], 16 * 1024 * 1024)
sess = upload_piece(sess, 0, iso[:4000])
assert_eq(sess["received"], 4000)

# The same piece again is a no-op; a piece with a gap is refused with where to go on.
assert_eq(upload_piece(sess, 0, iso[:4000])["received"], 4000)
gap = upload_piece(sess, 6000, iso[6000:7000], expect_fail = 409)
assert_eq(gap["code"], "upload_offset")
assert_eq(gap["received"], 4000)
upload_piece(sess, 0, "X" * 4000, expect_fail = 409)

# A page that was reloaded asks where the upload is, and goes on.
where = upload_session_get(sess["id"])["received"]
assert_eq(where, 4000)
upload_finish(sess, expect_fail = 409)
sess = upload_piece(sess, where, iso[where:])
assert_eq(sess["received"], len(iso))
up_ = upload_finish(sess)
assert_eq(up_["size"], len(iso))
assert_eq(len(up_["id"]), 64)
upload_session_get(sess["id"], expect_fail = 404)

# A session can be given up.
gone = upload_session(10)
upload_session_delete(gone)
upload_session_get(gone, expect_fail = 404)
upload_session(0, expect_fail = 400)

# --- What the file is --------------------------------------------------------
disc = windows_iso(up_["id"])
assert_contains(disc["product"], "Windows Server")
assert_eq(disc["terms_url"], "https://aka.ms/useterms")
editions = {e["id"]: e for e in disc["editions"]}
assert_true(editions["1"]["evaluation"])
assert_true(not editions["2"]["evaluation"])
lic = [l for l in disc["licences"] if l["sha256"] == editions["1"]["licence_sha256"]][0]
assert_true(len(lic["text"]) > 0)

# A file that isn't a Windows ISO is refused, with the reason.
other = upload_session(21)
upload_piece(other, 0, "this is a text file\n")
upload_piece(other, 20, "\n")
text = upload_finish(other)
refused = windows_iso(text["id"], expect_fail = 422)
assert_eq(refused["code"], "iso_refused")
assert_contains(refused["message"], "not a Windows installation disc")
windows_box_create(text["id"], "1", "from-text", accept_licence = True, licence_sha256 = lic["sha256"], expect_fail = 422)
windows_iso("0" * 64, expect_fail = 404)

# --- The terms and the request ------------------------------------------------
windows_box_create(up_["id"], "1", "no-terms", expect_fail = 400)
windows_box_create(up_["id"], "1", "no-hash", accept_licence = True, expect_fail = 400)
bad = windows_box_create(up_["id"], "1", "wrong-hash", accept_licence = True, licence_sha256 = "0" * 64, expect_fail = 400)
assert_eq(bad["code"], "licence_not_accepted")
windows_box_create(up_["id"], "1", "eval-with-key", accept_licence = True, licence_sha256 = lic["sha256"], product_key = KEY, expect_fail = 400)
windows_box_create(up_["id"], "2", "licensed-no-key", accept_licence = True, licence_sha256 = lic["sha256"], expect_fail = 400)
windows_box_create(up_["id"], "9", "no-such-edition", accept_licence = True, licence_sha256 = lic["sha256"], expect_fail = 400)
# An unknown field is refused by name (the typed builtin would drop it, so this is a raw request).
raw = api_request("POST", "/boxes/:create", body = {"upload": up_["id"], "edition": "1", "name": "bogus-field", "accept_licence": True,
                                                       "licence_sha256": lic["sha256"], "bogus": 1})
assert_eq(raw["status"], 400)
assert_eq(raw["json"]["metadata"]["fields"][0]["pointer"], "/bogus")
assert_eq(len([b for b in boxes() if b["name"].startswith("no-") or b["name"].startswith("eval-")]), 0)

# --- The builds ------------------------------------------------------------------
ev = windows_box_create(up_["id"], "1", "win-eval-" + RUN_ID, accept_licence = True, licence_sha256 = lic["sha256"])
assert_eq(ev["status"], "succeeded")
assert_eq(ev["action"], "box_create")
evals = [b for b in boxes() if b["name"] == "win-eval-" + RUN_ID]
assert_eq(len(evals), 1)
assert_eq(evals[0]["type"], "vm")
assert_true("evaluation_until" in evals[0], "an evaluation box has its date")
windows_box_create(up_["id"], "1", "win-eval-" + RUN_ID, accept_licence = True, licence_sha256 = lic["sha256"], expect_fail = 409)

lc = windows_box_create(up_["id"], "2", "win-lic-" + RUN_ID, accept_licence = True, licence_sha256 = lic["sha256"], product_key = KEY)
assert_eq(lc["status"], "succeeded")
licensed = [b for b in boxes() if b["name"] == "win-lic-" + RUN_ID][0]
assert_true(not ("evaluation_until" in licensed))

# The stages were announced.
steps = [e["message"] for e in op_events(lc["id"])["events"] if e["kind"] == "step"]
for st in ["prepare", "install", "finish", "publish"]:
    assert_contains(steps, "Stage: " + st)

# --- The key is nowhere ---------------------------------------------------------------
assert_not_contains(json.encode(op_get(lc["id"])), KEY, "the operation")
assert_not_contains(json.encode(op_events(lc["id"])), KEY, "the operation's events")
assert_not_contains(json.encode(ops()), KEY, "the operation list")
assert_not_contains(json.encode(boxes()), KEY, "the box list")
assert_not_contains(daemon_log(), KEY, "the daemon's log")
assert_not_contains(json.encode(events(count = 1, timeout = 1)), KEY, "the state stream")
