describe("A Windows box is built from the user's own installation ISO by the real daemon: the ISO is uploaded in pieces and inspected, the evaluation edition is installed unattended in a temporary virtual machine (nvme disk, the ISO and our small disc on usb, Enter pressed at the boot prompt, virtio drivers, WinFsp and the Incus agent, sysprep), the build password is checked not to be in the image, the box is published, the uploaded ISO is deleted, and a machine made from the box starts, runs a provisioner and a terminal, shares a folder and is destroyed. About 25 minutes, and about 800 MB of downloads (virtio-win and WinFsp, checked against known checksums) unless the daemon has them cached. Needs the capability windows-iso: WEI_TEST_WINDOWS_ISO names the ISO (Windows Server 2025 or 2022).")
targets("host")
requires("incus", "vm", "windows-iso")

load("lib/spec.star", "machine", "shell", "folder")

NAME = "winiso-" + RUN_ID

# --- The ISO goes up in pieces and is inspected -------------------------------------------------------------
t0 = now()
iso = upload_file(windows_iso_path())
log("uploaded %d bytes in %d s" % (iso["size"], now() - t0))
disc = windows_iso(iso["id"])
assert_contains(disc["product"], "Windows Server")
ed = None
for e_ in disc["editions"]:
    if e_["evaluation"] and "Desktop" in e_["name"] and ed == None:
        ed = e_
assert_true(ed != None, "the ISO has no evaluation edition with a desktop")
lic = [l for l in disc["licences"] if l["sha256"] == ed["licence_sha256"]][0]
assert_true(len(lic["text"]) > 100)

# --- The build, by the real builder ---------------------------------------------------------------------------
before = [i["name"] for i in incus_query("/1.0/instances?recursion=1")]
r = windows_box_create(iso["id"], ed["id"], NAME, accept_licence = True, licence_sha256 = lic["sha256"], fetch_drivers = True, disk_gib = 40)
assert_eq(r["status"], "succeeded")
ev = op_events(r["id"])["events"]
steps = [e["message"] for e in ev if e["kind"] == "step"]
for st in ["prepare", "install", "finish", "publish"]:
    assert_contains(steps, "Stage: " + st)
for e_ in ev:
    if e_["kind"] == "progress" and e_["message"].startswith("Stage "):
        log(e_["message"])   # how long each stage took
named = [e_ for e_ in ev if e_["kind"] == "step" and e_.get("machine", "").startswith("provision-winbuild-")]
assert_true(len(named) > 0, "no step names the installation machine, so the page can't offer to watch it")
assert_eq(op_get(r["id"])["environment"], "winbuild")

# What the build used is gone: the machine, its discs, the uploaded ISO.
after = [i["name"] for i in incus_query("/1.0/instances?recursion=1")]
assert_eq([n for n in after if n.startswith("provision-winbuild-")], [])
assert_eq(sorted(after), sorted(before))
windows_iso(iso["id"], expect_fail = 404)

# The box is listed, as an evaluation, and the password of the build is nowhere in what the daemon says.
bx = [b for b in boxes() if b["name"] == NAME]
assert_eq(len(bx), 1)
assert_eq(bx[0]["type"], "vm")
assert_true("evaluation_until" in bx[0])
listing = cli("box", "list")["output"]
assert_contains(listing, NAME)
assert_contains(listing, "evaluation, until")
img = incus_query("/1.0/images/" + [a for a in incus_query("/1.0/images/aliases?recursion=1") if a["name"] == "provision-box/v/" + NAME][0]["target"])
assert_eq(img["properties"]["os"], "Windows")
assert_eq(img["properties"]["requirements.cdrom_agent"], "true")
assert_eq(img["properties"]["requirements.secureboot"], "false")
assert_eq(img["properties"]["provision.managed"], "true")
assert_eq(img["properties"]["provision.box"], NAME)
assert_true("provision.evaluation_until" in img["properties"])

# --- A machine from the box -------------------------------------------------------------------------------------
proj = temp_dir("winisoproj")
write_file(proj + "/from-host.txt", "hello-from-host\n")
LEAK = """
$a = 'AdministratorPassword>\\s*<Value>'
$roots = 'C:\\Windows\\Panther', 'C:\\Windows\\Temp', 'C:\\Windows\\System32\\Sysprep', 'C:\\Windows\\Setup', 'C:\\Users', 'C:\\ProgramData'
$hits = @(Get-ChildItem $roots -Recurse -File -Force -ErrorAction SilentlyContinue | Where-Object { $_.Length -lt 50MB } | Select-String -Pattern $a -List -ErrorAction SilentlyContinue)
if ($hits.Count -gt 0) { 'LEAK ' + (($hits | ForEach-Object { $_.Path }) -join ',') } else { 'NO-LEAK' }
if (Test-Path 'C:\\Windows\\Panther\\unattend-original.xml') { 'LEAK panther copy' } else { 'NO-PANTHER-COPY' }
'ADMIN-ENABLED=' + (Get-LocalUser -Name Administrator).Enabled
"""
env = env_put([machine("win", box = NAME, type = "vm", memory_mib = int(getenv("WEI_E2E_WINDOWS_MEMORY_MIB", "2048")), cpus = 2, boot_timeout_seconds = 1800,
    synced_folders = [folder(proj, "C:/vagrant")],
    provisioners = [
        shell("who", "whoami\nhostname\n"),
        shell("read", "Get-Content C:\\vagrant\\from-host.txt\nSet-Content C:\\vagrant\\from-guest.txt 'hello-from-guest'\n"),
        shell("leak", LEAK),
    ])], project = proj)
e = env["name"]
u = up(e)
assert_contains(op_output(u, machine = "win", provisioner = "who").lower(), "nt authority\\system")
assert_contains(op_output(u, machine = "win", provisioner = "read"), "hello-from-host")
assert_eq(read_file(proj + "/from-guest.txt").strip(), "hello-from-guest")
leak = op_output(u, machine = "win", provisioner = "leak")
assert_contains(leak, "NO-LEAK", "the image has a copy of the answer file: " + leak)
assert_contains(leak, "NO-PANTHER-COPY")
assert_contains(leak, "ADMIN-ENABLED=False", "the built-in Administrator is still enabled")

# a command in a terminal, as the machine's user
t = terminal(e, "win", [
    ("send", "Write-Output ('READY-' + (20 + 22))\r"),
    ("expect", "READY-42"),
    ("send", "exit 3\r"),
    ("eof",),
], cols = 120, rows = 30)
assert_eq(t["exit_code"], 3)

destroy(e)
assert_eq([n for n in [i["name"] for i in incus_query("/1.0/instances?recursion=1")] if n not in before], [])
