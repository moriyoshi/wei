# Windows boxes from an installation ISO (plan)

Asked for on 2026-12-18: a fast way to a Windows box; then, instead of a download by us, an area on the Boxes page where the
user drops the installation ISO. Status: **the upload, the inspection, the operation, the CLI, the page and the real builder (`internal/winbox/winbuild`) are built (2026-12-18).** See "Built" for what the real run showed. Nothing here has been tried except what "Known" says.

## What the user gets

On the Boxes page, "Create a Windows box":

1. **Drop the ISO** there, or choose it with a button. (Or on the command line: `wei box create --iso FILE`.)
2. The page says what it is: product, version, language, editions, evaluation or not. An ISO we don't support is refused,
   with the reason, before the long part starts.
3. A short form: edition, box name, product key (only when it isn't an evaluation), disk size, and the licence terms **from that
   ISO** with a box to tick. Nothing is ticked beforehand, and the API refuses without it.
4. The build runs as an operation, with its stages, a time limit for each, Cancel, and "Watch the installation" (the VM's console,
   which the page can already show).
5. The box is in the list, "evaluation, until DATE" where that applies. `up` with it works like any Windows machine.

Not part of it: downloading Windows, finding or storing keys, activating Windows, giving boxes to others, Linux ISOs.

## Licence

We ship no part of Windows, and no link that fetches it. The user brings the file and accepts Microsoft's terms as the person
who uses it. Read on 2026-12-18. The text on the evaluation ISO of Server 2025 (the same for Standard and Datacenter) is only a summary. It says
that by accepting or using the software one agrees to the terms at `aka.ms/useterms`. The terms there for
[Windows Server 2025](https://www.microsoft.com/content/dam/microsoft/usetm/documents/windows-server/2025-datacenter-and-standard/oem/UseTerms_OEM_WindowsServer2025_DatacenterAndStandard_English.pdf)
(July 2024; the copy for preinstalled systems, we found none made for the evaluation) say:

| Question | Text | What we make of it |
|---|---|---|
| Evaluation for a team's daily work? | 3.l: limited versions not "for commercial, non-profit, or revenue-generating activities"; 3.l.ii: for evaluation, test or demonstration, not "in a production environment", not "after the evaluation period" | **No.** The page offers it for trying things out, and says so before the build |
| A box, and several machines from it? | 3.g: "create and store any number of instances" for a licensed server, only to use one's own right to run them; 1.c, 3.d: Standard up to two virtual machines per set of licences, Datacenter any number | Yes with a licence. The page names the limits |
| Giving the box to others? | 3.g: "you may not distribute instances to third parties" | No sharing in the product; `package` of a machine from such a box warns |
| Unattended installation? | Nothing in the text for or against it | The person accepts before the build, with the text and the link in front of them |

So a team needs its own licence for daily work. Which one (volume licence, a developer subscription) is for the team to settle
with Microsoft; its terms take the place of these.

The text isn't a file on the disc: it's in `install.wim`, under `Windows/System32/en-US/Licenses/`, compressed. Our reader must be
able to unpack a file from the WIM, not only read its list. The page shows the text **and** the link to the full terms.

We are not lawyers: where the text leaves room, the page shows the text and claims nothing.

`incus-windows`, which makes our test image, has no licence. **Nothing is copied from it.** The answer file and scripts are
written from Microsoft's documentation, by somebody who hasn't read its files.

## How it works

**Getting the ISO in.** The browser sends the dropped file to the daemon on the same computer. It is 5 to 8 GB, and today's
`POST /uploads` takes one request of at most 8 GB and keeps it 24 hours. So: a new upload in pieces (16 MB each) that goes on after
a reload, checks the free space first, and is bounded per user. The command line takes the path and reads the file with
the rights of the caller (it opens the file, as `box add` does), so no second copy is sent through a browser.

**Reading it.** In Go, with libraries; tried on the real ISO of Server 2025 (2026-12-18). Nothing is unpacked or mounted: the editions
and the licence text came out of the 6 GB file in 60 ms.

| Need | Library | Found |
|---|---|---|
| UDF, the disc's file system | **Our own reader, built: `internal/udf`** (standard library only; written from ECMA-167 and OSTA UDF 1.02/2.60, without reading another reader's code) | Read only; one partition; File Entry and Extended File Entry; short and long allocation descriptors, content in the entry, files in several pieces (`install.wim`, 5.2 GB, comes in five), continuation of descriptor lists. Tags, checksums and CRC checked as the standard says; every size, count and depth is limited; metadata, virtual and sparable partitions, strategies other than 4 and the rest are refused by name. About 940 lines of code (1110 with comments) and 2800 of tests with a writer of test images; two fuzz targets (open; read), 2 to 4 minutes each with no crash. On the real disc: opens in a few ms; 3000 damaged variants of it end in an error or a result, never a crash, in 4 GB of address space. Its tree, sizes and checksums equal those of the second opinion in the next row |
| | [ejfkdev/udf](https://github.com/ejfkdev/udf) `udffs` v0.7.9 (MIT, 2026), trial copy in `build/iso-go/udffs` | Not used. In the trial it read the real disc in 40 ms and refused 3000 damaged ones with an error. Kept as the second opinion: our reader and this one list the same 1167 entries, with the same sizes, and give the same SHA-256 for the 1065 files under 50 MB and for the 5.2 GB `install.wim` in its five pieces |
| | [mogaika/udf](https://github.com/mogaika/udf) (BSD, 2017) | Reads the disc, but a damaged one made it ask for 20 GB of memory, which ends the program |
| | carbon-os/diskiso (MIT) | On 2026-12-18 its repository and account were gone (404). Not used |
| WIM: editions, licence file | [Microsoft/go-winio](https://github.com/microsoft/go-winio) `wim` v0.6.4 (MIT), behind `internal/winiso` | Built: `internal/winiso` (about 860 lines with RTF-to-text; editions, licence bytes and text, the errors listed in the plan). 4 editions and the 6725-byte licence (sha256 `ad893f93…`) from the real disc in 1.8 s with the race detector. Reads both the XML (editions) and the licence file. Only for `install.wim`; for `.esd` (other compression) we say "this disc has install.esd, which isn't supported yet". **Two things we found.** (1) go-winio makes a slice of 8 + 24 bytes for each security descriptor that the metadata of an image says it has, before it reads the length of the block: a count of 2^32 asks for 137 GB, which ends the process (a fuzz test found it: 28 GB from 76 KB, and the machine stopped). We read and check the security block ourselves before go-winio sees the image. (2) Its directory reader skips ahead in its stream and forgets where it is, so a second directory read from the same reader gives garbage or "size too short"; we call `Reader.Close()` before every directory read, which drops the stream and the position |
| Writing our small disc | [kdomanski/iso9660](https://github.com/kdomanski/iso9660) (BSD) | Not used: its path table is empty, so Setup finds no file. We write the disc ourselves, ISO 9660 plus Joliet, in `internal/isowrite` (ported from the trial's `mkdisc`, with tests that read it back with an independent reader). No external tool (xorriso, mkisofs) is run |
| | [go-filesystems/iso9660](https://github.com/go-filesystems/iso9660) (BSD, 2026) | Careful reader with limits and fuzz tests, but a Windows disc has only a `README.TXT` in its ISO 9660 part ("This disc contains a "UDF" file system"). Its writer shortens the name to `AUTOUNAT.XML`, which Setup doesn't look for |

The file is untrusted: limits for every size and depth, fuzz tests, and a child process without rights. Mounting it with the
kernel as root is not an option.

**The installation.** A temporary VM with three discs:

| Device | Bus | Why |
|---|---|---|
| empty disk | `nvme` | Windows has the driver itself |
| the Windows ISO, unchanged | `usb` | as above; Windows Setup needs no driver from us to see it |
| our small disc: `autounattend.xml`, scripts, drivers | `usb` | Setup looks for the answer file on every removable disc |

So the ISO needn't be repacked (no `xorriso`). "Press any key to boot from CD" is answered by a key press through the VM's
console, with the SPICE client that we already have. Whether nvme and usb are enough is the first thing to try; the usual way is
virtio drivers in the answer file.

**Drivers.** For networks, the Incus agent's socket and shared folders the installed Windows needs the virtio drivers and WinFsp.
They aren't in the ISO. The form asks once before we fetch them from their makers (pinned versions and checksums, about 800 MB),
or takes a dropped `virtio-win.iso`. We don't put them in our package: their licences are mixed, and they're large.

**Finishing.** Drivers, Incus's agent from Incus's own disc (`agent:config`), then `sysprep`, shut down, publish as a local
image with the properties a Windows box needs, and remove the VM, the discs and (unless the user wants to keep it) the ISO.

**Passwords.** None is public. The build uses a random one that exists only during the build. Every machine made from
the box gets a new random administrator password from our agent at its first start; remote desktop, WinRM and file sharing
are closed. Terminals, files and the desktop go through our agent, as today.

**When it fails.** Each stage has a limit and a name. On failure the VM is kept for an hour for looking at its console, then removed.
A restart of the daemon ends the build and cleans up; it doesn't go on in the middle.

## API

`POST /uploads/sessions`, `PATCH /uploads/sessions/{id}` (a piece, with its offset), `GET` (how far it got), `POST …/:finish`.
`GET /uploads/{id}/windows`: what the ISO is and its licence text. `POST /boxes/:create`: upload, edition, name, key,
disk, `accept_licence` (must be true, with the hash of the text that was shown). Action `box_create`. The key is never in a log, an
event, an error or a stored record. Not a tool for AI clients, since a person has to accept the terms.

## Supported first

Windows Server 2025 and 2022, x86-64, evaluation and licensed, in any language that the ISO has. Windows 11 later: it
asks for a TPM, secure boot and 4 GB of memory, and VMs of that size crash with secure boot on AMD under WSL. We don't switch its
checks off.

## Order of work

1. **Read the licence text.** Done, see "Licence".
2. **Trial by hand** (real Windows, the evaluation ISO that the tests use): nvme + usb, an unchanged ISO, our own answer file, the key press,
   down to a machine that `up` starts. Decides whether the rest goes as planned.
3. ISO reader with fuzz tests; the upload in pieces. **Done.**
4. The operation, the API, the command line; a fake of the installation for the tests. **Done** (`WindowsBuilder` in `internal/winbox`).
5. The page: drop area, form, progress; tests with the mock. **Done**; against a real daemon only upload and inspection can run.
6. The real builder (`internal/winbox/winbuild`), the E2E scenario `vm_windows_box_from_iso` with the capability `windows-iso` (off by default, about an hour), documentation. **Done**, see "Built".

## Decided (2026-12-18)

Windows Server 2025 and 2022 first, Windows 11 later. The daemon may fetch the drivers after asking each user once; a dropped file
works too. The ISO is deleted after the build unless the user wants to keep it. Steps 1 and 2 may go ahead; building the rest is
decided after them.

## Built (the real builder)

- Code: `internal/winbox/winbuild` (stages, answer file, drivers cache, console, hang detection, leak check), `internal/isowrite` (the
  small disc), glued in by `internal/engine/incusengine/windowsbox.go`. The scenario is `e2e/scenarios/vm_windows_box_from_iso.star`;
  run it with `WEI_TEST_WINDOWS_ISO=/path/to/the.iso` (capability `windows-iso`) and `--scenario-timeout 90m`.
- Differences from the plan above and the trial:
  - The stages are prepare, install, finish, publish, as the operation shows them (the build script that installs the drivers is the end of install; limits prepare 60 min, install 40, finish 15, publish 15). `build.ps1` no longer runs sysprep: it
    ends with `Stop-Computer`, and the daemon starts the machine again, runs the check for the build password, then runs sysprep
    through the agent. The extra start costs about 1 minute and is what makes the password check possible.
  - Drivers: the new request field `fetch_drivers` is the user's one-time agreement; without it and without cached files the request is
    refused with 400 naming `/fetch_drivers`. The virtio-win ISO is pinned (0.1.285, sha256 in `winbuild/drivers.go`; the short
    `virtio-win.iso` URL redirects to plain http, so the pinned URL is the final one) and is attached as a third `usb` disc.
  - `keep_iso` (default false) deletes the upload after a successful build; `fetch_drivers` as above.
  - Two 64 MiB spare disks (virtio-scsi and virtio-blk) are attached during Setup so that the storage drivers bind at first boot.
  - The installation machine has `user.wei.winbuild`; the operation's environment is `winbuild` and its steps carry
    `machine=<vm>` so that the page can offer "Watch the installation". `Reclaim` at daemon start removes only machines with that key.
  - Incus treats a disk as a CD only when the path ends in `.iso`: the upload (named by its hash) is hard-linked as
    `windows.iso` in the build's work folder.
  - A running Windows machine must not be asked for its state (Incus asks the agent, which hangs the call while the agent is
    unreachable): `incus.WithoutGuestContact` strips it, and disk use comes from the storage volume (`API.VMDiskUsage`).
  - The console sample for hang detection reads the picture after it has settled (a new SPICE session first shows an unfinished one).

## Known

- Incus 7.7 takes `io.bus` `nvme` and `usb` for disks, and attaches an ISO as a CD drive (read in its source).
- Our own test image took 16 minutes to build (4 CPUs, 2800 MiB) and 14.5 GB before compression; the ISO is about 6 GB.
- A Windows Setup run by Incus with virtio drivers works (our test image). With nvme and usb only: not tried.
