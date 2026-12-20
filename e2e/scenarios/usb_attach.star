describe("A person gives a machine one of the host's USB devices and takes it off again (docs/usb.md): the host list says what each device is, whether it can be attached and who has it; an attached device shows in the machine's `usb` and `GET .../usb`; a device goes to one machine at a time (the refusal names the other); hubs and keyboards are refused with the reason; a device with twins is chosen by its bus address; a device unplugged is not present but stays attached; destroying the machine detaches it; the change log has the attach, the detach and the refusals, and never a serial number; a Vagrantfile's `usb` entry is refused naming the field unless the daemon's usb.spec is honor; the command line does the same.")
targets("fake")

load("lib/spec.star", "machine")

def dev(bus, addr, vid, pid, vendor, product, serial = "", classes = [(255, 0)], speed = 480):
    return {"bus_address": bus, "device_address": addr, "vendor_id": vid, "product_id": pid, "vendor": vendor, "product": product,
            "serial": serial, "speed": speed, "interfaces": [{"class_id": c, "subclass_id": s, "number": i} for i, (c, s) in enumerate(classes)]}

BOARD = dev(1, 3, "0483", "df11", "STMicroelectronics", "STM Device in DFU Mode", serial = "SECRET-SERIAL-1", classes = [(254, 1)])
HUB = dev(1, 1, "1d6b", "0002", "Linux Foundation", "2.0 root hub", classes = [(9, 0)])
KEYBOARD = dev(1, 4, "046d", "c31c", "Logitech", "Keyboard K120", classes = [(3, 1)])
TWIN_A = dev(2, 5, "10c4", "ea60", "Silicon Labs", "CP210x UART Bridge", classes = [(255, 0)])
TWIN_B = dev(2, 6, "10c4", "ea60", "Silicon Labs", "CP210x UART Bridge", classes = [(255, 0)])
usb_fake_host([HUB, BOARD, KEYBOARD, TWIN_A, TWIN_B])

def host():
    r = api_request("GET", "/usb")
    assert_eq(r["status"], 200, str(r))
    return r["json"]["metadata"]

def by_id(l, i):
    return [d for d in l["devices"] if d["id"] == i][0]

# ---- the host list ----
l = host()
assert_eq([d["id"] for d in l["devices"]], ["1-1", "1-3", "1-4", "2-5", "2-6"], "by bus and address: " + str([d["id"] for d in l["devices"]]))
assert_eq(l["settings"]["enabled"], True)
assert_eq(l["settings"]["spec"], "refuse", "a Vagrantfile's devices are refused unless the daemon says so")
assert_eq(l["settings"]["allow_isolated"], False)
b = by_id(l, "1-3")
assert_eq((b["vendor_id"], b["product_id"], b["attachable"], b["held_by"]), ("0483", "df11", True, []), str(b))
assert_eq(by_id(l, "1-1")["attachable"], False)
assert_contains(by_id(l, "1-1")["reason"], "hub")
assert_eq(by_id(l, "1-4")["attachable"], False)
assert_contains(by_id(l, "1-4")["reason"], "keyboard")

env = env_put([machine("web"), machine("db")])
e = env["name"]
base = "/environments/" + e + "/machines/"

# A machine that is not created has no instance to give a device to.
r = api_request("POST", base + "web/usb", body = {"device": "1-3"})
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "machine_not_created"), str(r))
up(e)

# ---- what is refused, and how ----
for dv, why in [("1-1", "hub"), ("1-4", "keyboard")]:
    r = api_request("POST", base + "web/usb", body = {"device": dv})
    assert_eq(r["status"], 409, str(r))
    assert_eq(r["json"]["metadata"]["code"], "usb_refused", str(r))
    assert_contains(r["json"]["error"], why)
r = api_request("POST", base + "web/usb", body = {"device": "9-9"})
assert_eq(r["status"], 404, "a device the host does not have: " + str(r))
r = api_request("POST", base + "web/usb", body = {"device": "nonsense"})
assert_eq(r["status"], 400, str(r))
assert_eq(r["json"]["metadata"]["fields"][0]["pointer"], "/device", str(r))
r = api_request("POST", base + "web/usb", body = {"device": "10c4:ea60"})
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "usb_ambiguous"), "two devices have these ids: " + str(r))
assert_contains(r["json"]["error"], "2-5")
r = api_request("POST", base + "web/usb", body = {"device": "1-3", "vendor_id": "dead", "product_id": "beef"})
assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "usb_device_changed"), str(r))
r = api_request("POST", base + "nosuch/usb", body = {"device": "1-3"})
assert_eq(r["status"], 404, str(r))

# ---- attach ----
r = api_request("POST", base + "web/usb", body = {"device": "0483:df11", "vendor_id": "0483", "product_id": "df11"})
assert_eq(r["status"], 201, str(r))
a = r["json"]["metadata"]
assert_eq((a["vendor_id"], a["product_id"], a["by"]), ("0483", "df11", "person"))
assert_eq(a["serial"], "SECRET-SERIAL-1", "a device with a serial number is matched by it")
assert_true("bus" not in a, "and not by its place: " + str(a))
assert_eq([x["id"] for x in status(e, "web")["usb"]], [a["id"]])
l = api_request("GET", base + "web/usb")["json"]["metadata"]
assert_eq([(x["id"], x["present"]) for x in l], [(a["id"], True)])
assert_eq(by_id(host(), "1-3")["held_by"], [{"environment": e, "machine": "web"}])
assert_true("usb" not in status(e, "db"), "the other machine has nothing")

# One device, one machine: the refusal names the machine that has it.
for m in ["web", "db"]:
    r = api_request("POST", base + m + "/usb", body = {"device": "1-3"})
    assert_eq((r["status"], r["json"]["metadata"]["code"]), (409, "usb_device_in_use"), str(r))
assert_contains(api_request("POST", base + "db/usb", body = {"device": "1-3"})["json"]["error"], "web")

# Twins are told apart by their place, and the attachment says so.
r = api_request("POST", base + "db/usb", body = {"device": "2-6"})
assert_eq(r["status"], 201, str(r))
t = r["json"]["metadata"]
assert_eq((t["bus"], t["address"]), (2, 6), "no serial number and a twin: matched by the place " + str(t))
assert_eq([d["held_by"] for d in host()["devices"] if d["id"] in ("2-5", "2-6")], [[], [{"environment": e, "machine": "db"}]], "only the chosen twin is held")

# Unplugged: it stays attached, and is not present.
usb_fake_host([HUB, KEYBOARD, TWIN_A, TWIN_B])
assert_eq([x["present"] for x in api_request("GET", base + "web/usb")["json"]["metadata"]], [False])
assert_eq(len(status(e, "web")["usb"]), 1)
usb_fake_host([HUB, BOARD, KEYBOARD, TWIN_A, TWIN_B])

# ---- the command line ----
nowhere = temp_dir("nowhere")
out = cli("usb", "list", cwd = nowhere)["output"]
assert_contains(out, "0483:df11")
assert_contains(out, "attached to " + e + "/web")
assert_contains(out, "not attachable")
assert_not_contains(out, "SECRET-SERIAL-1")
ids = {}
for line in cli("global-status", "--machine-readable", cwd = nowhere)["output"].split("\n"):
    f = line.split(",")
    if len(f) >= 5 and f[2] == "metadata" and f[3].startswith("machine-id-"):
        ids[f[3][len("machine-id-"):]] = f[4]
names = {}
for line in cli("global-status", "--machine-readable", cwd = nowhere)["output"].split("\n"):
    f = line.split(",")
    if len(f) >= 5 and f[2] == "metadata" and f[3].startswith("machine-name-"):
        names[f[3][len("machine-name-"):]] = f[4]
home = {}
for line in cli("global-status", "--machine-readable", cwd = nowhere)["output"].split("\n"):
    f = line.split(",")
    if len(f) >= 5 and f[2] == "metadata" and f[3].startswith("machine-home-"):
        home[f[3][len("machine-home-"):]] = f[4]
web = [ids[k] for k in ids if names.get(k) == "web" and home.get(k) == env["project"]][0]
r = cli("usb", "attach", web, "2-5", cwd = nowhere)
assert_contains(r["output"], "Attached 10c4:ea60")
assert_contains(r["output"], "matched by its place")
r = cli("usb", "attach", web, "2-6", cwd = nowhere, check = False)
assert_true(r["code"] != 0, "the twin is db's")
assert_contains(r["output"], "db")
assert_contains(cli("usb", "status", web, cwd = nowhere)["output"], "0483:df11")
cli("usb", "detach", web, "10c4:ea60", cwd = nowhere)
assert_eq(len(status(e, "web")["usb"]), 1)
r = cli("usb", "detach", web, "10c4:ea60", cwd = nowhere, check = False)
assert_true(r["code"] != 0, "nothing of those ids is left to detach")

# ---- detach ----
r = api_request("DELETE", base + "web/usb/" + a["id"])
assert_eq(r["status"], 200, str(r))
assert_true("usb" not in status(e, "web"))
assert_eq(by_id(host(), "1-3")["held_by"], [])
assert_eq(api_request("DELETE", base + "web/usb/" + a["id"])["status"], 404)
# And it goes to another machine now.
assert_eq(api_request("POST", base + "db/usb", body = {"device": "1-3"})["status"], 201)

# ---- destroy detaches ----
destroy(e)
assert_eq(by_id(host(), "1-3")["held_by"], [], "a destroyed machine holds nothing")
up(e)
assert_true("usb" not in status(e, "db"), "a machine made again has nothing: the attachment was the old instance's")

# ---- the change log ----
entries = api_request("GET", "/changes?kind=usb&limit=100")["json"]["metadata"]["entries"]
actions = [(x["action"], x["outcome"]) for x in entries if x["environment"] == e]
assert_contains(actions, ("attach", "ok"))
assert_contains(actions, ("detach", "ok"))
assert_contains(actions, ("refused", "refused"))
for x in entries:
    assert_not_contains(str(x), "SECRET-SERIAL-1")
assert_true(all([x["by_class"] == "person" for x in entries if x["environment"] == e and x["action"] != "detach" or x["detail"] != "the machine was destroyed"]), "who: " + str(entries))

# ---- a Vagrantfile's wish is refused naming the field, while usb.spec is refuse ----
bad = machine("lab", usb = [{"vendor_id": "0483", "product_id": "df11"}])
r = api_request("PUT", "/environments/usb-wish", body = {"project_path": temp_dir("wish"), "owner": env["owner"], "machines": [bad]})
assert_eq(r["status"], 400, str(r))
f = r["json"]["metadata"]["fields"][0]
assert_eq((f["pointer"], f["code"]), ("/machines/0/usb", "usb_spec_refused"), str(f))
assert_contains(f["reason"], "usb.spec")
