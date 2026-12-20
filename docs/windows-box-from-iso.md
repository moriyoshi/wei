# Create a Windows box from an installation ISO

You bring a Windows installation ISO that you have the right to use; the daemon reads it on this computer. Nothing is downloaded
from Microsoft and the file is not sent anywhere. The daemon installs Windows from it, unattended, in a temporary virtual machine,
and publishes the result as a box. The daemon accepts Windows Server 2025 and 2022 (x64), but only the Windows Server 2025 evaluation ISO has been built
for real (see [features.md](features.md)); Windows 11 is not supported. It needs an Incus that can run virtual machines
(KVM), and about 20 minutes. The ISO is used as it is; nothing is repacked.

## In the web UI

On the **Boxes** page open **Add box** and choose **Create a Windows box...**.

1. Drop the ISO on the drop area, or choose the file. It is sent in pieces of up to 16 MiB. If the page is closed or the
   connection is lost, open the dialog again and choose the same file: the upload goes on from where the daemon stopped.
   (The same name and size, and the same first and last megabyte, count as the same file.)

![The Create a Windows box dialog before a file is chosen: a drop area that says Drop the ISO file here, with a Choose a file button, and a Close button.](images/web-ui/windows-box-drop.png)

*The dialog opens with a drop area.*

![The Create a Windows box dialog while a file is being sent: the line Sending windows-server-2025-eval.iso, 32.0 MiB of 80.0 MiB (40%), a progress bar and a Cancel upload button.](images/web-ui/windows-box-upload.png)

*An upload half way. The file name is an example.*
2. The daemon says what the file is: product, version, languages and editions. A file that is not a Windows installation disc is
   refused, with the reason.

![The dialog after a file that is not a Windows installation disc was chosen: the red notice This file can't be used, with the reason, and the buttons Close and Choose another file.](images/web-ui/windows-box-refused.png)

*A file that is not a Windows installation disc is refused, with the reason.*
3. Choose the edition and a name for the box, and the disk size (default 64 GiB, at least 32). A product key is asked only for an
   edition that is not an evaluation; it is used for the installation and is never stored, logged or shown again.
   Tick **Download the Windows drivers** when this computer doesn't have them yet (see "Drivers" below), and **Keep the ISO** if
   you want to make another box from it later.

![The dialog after the disc was read: the product and version, the edition, a notice about evaluation editions, the box name, the disk size, the options to download the drivers and to keep the ISO (both ticked), the licence terms from the disc in a box that scrolls, and a tick box to accept them.](images/web-ui/windows-box-form.png)

*The disc was read. The terms shown here are placeholder text of the manual's example; a real disc shows its own.*
4. Read the licence terms of the edition, which come from the ISO, and the link to the full terms. Tick the box to accept them.
   The button stays off until you do.

![The same dialog with the tick box for the terms ticked, and the Create the box button now enabled.](images/web-ui/windows-box-accepted.png)

*The Create the box button works once the terms are accepted.*
5. The progress shows the stages: prepare, install, finish, publish. **Cancel** stops the work and removes what it made.
   **Watch the installation** opens the console of the installation machine. After a failure the installation machine is kept for
   one hour so that you can look at it, then removed.

![The dialog while the box is built: four stages, Prepare done, Install in progress, Finish and Publish waiting, a progress bar, and the buttons Watch the installation, Cancel, View log and Continue in background.](images/web-ui/windows-box-building.png)

*The stages of the build.*

![The dialog after the build: all four stages done and the notice The box was created. Nothing is running yet: launch a machine from it.](images/web-ui/windows-box-done.png)

*The build is finished.*
6. When the box is made, the uploaded ISO is deleted (it takes 5 GB or more) unless you chose to keep it. After a failed or
   cancelled build it stays for its usual 24 hours, so that the next try needs no second upload.

An evaluation box shows "evaluation, until DATE" on the Boxes page and in `box list`.

![The Boxes page with the new box winserver-2025 in the list: its description, a mark evaluation, until a date, the type vm and its size, with Launch and Remove.](images/web-ui/windows-box-listed.png)

*The finished box in the list.*

## On the command line

```
wei box create --iso FILE [--edition ID] [--name NAME] [--key-file FILE] [--disk GIB] [--accept-licence]
                           [--fetch-drivers] [--keep-iso]
```

The file is opened with your own rights and sent in pieces, with progress. The command shows what the ISO is and the licence text,
and asks you to accept it; `--accept-licence` accepts without asking (the text's SHA-256 is still sent, so the daemon knows which
text was accepted). The key is read from `--key-file` or asked for without echo, never taken from an argument.

## What the daemon does

1. **prepare**: makes the small disc (the answer file, the scripts and the WinFsp installer) and an empty virtual machine with an
   NVMe disk, the ISO and the small disc as USB discs, the virtio drivers disc and Incus's agent disc. It has 4 CPUs, 2560 MiB of
   memory, no network and no secure boot (a VM of 2816 MiB or more with secure boot crashes on AMD under WSL).
2. **install**: starts the machine and presses Enter at the console for 8 seconds, which answers "Press any key to boot from CD or
   DVD". Windows Setup then runs from the answer file without anyone typing. Setup is taken to be stuck when the machine's
   disk doesn't grow and its screen doesn't change for 3 minutes (somebody watching the console counts as a change). At the
   first logon the build script installs the drivers, WinFsp and the agent, closes remote desktop, remote management and file
   sharing, and shuts the machine down; the stage ends then.
3. **finish**: starts the machine again, looks in it for copies of the build password and, for a licensed edition, the product key
   (the build fails when one is left), and runs sysprep. If the agent stops answering, the machine is restarted by force once
   (a known fault of the virtio-win 0.1.285 drivers); the operation says so.
4. **publish**: publishes the stopped machine as an image with the alias `provision-box/v/NAME`, then removes the machine, the discs
   and the temporary files.

Time limits: prepare 60 minutes (it may download the drivers), install 40, finish 15, publish 15. A stage that takes
longer fails with its name. A restart of the daemon ends a build and removes what it made.

The build password of the built-in Administrator is random for each build, exists only in the installation machine and the answer
file on its disc, and is never logged, shown or kept. The built-in Administrator is disabled when the box's first machine starts;
the machine's own user is made by our agent as for any Windows machine. Remote desktop, remote management and file sharing are off.

## Drivers

A Windows machine needs the virtio drivers (network, storage, shared folders, ...) and WinFsp (shared folders), which are not on
the Windows ISO and not in our package. They come from their makers at fixed versions, each checked against a fixed SHA-256:
virtio-win 0.1.285 (about 790 MB, from fedorapeople.org) and WinFsp 2.2 (from github.com). The daemon fetches them only when you
agreed (`fetch_drivers`; the box in the dialog, `--fetch-drivers` on the command line), and keeps them in its `drivers` folder
(`/var/lib/wei/drivers`), so the question is asked once. You can put a `virtio-win.iso` of your own in that folder
instead; it is then used as it is, without a check against the known version. Without them, the request is refused with `400`
naming `fetch_drivers`.

## Limits

- At most 3 upload sessions and 32 GiB in progress per kind of caller (socket, web, proxy); at most 8 GiB for one file; free space
  for the file plus 1 GiB must be there.
- An upload session expires after 24 hours without a piece, and sessions are removed when the daemon restarts.
- One Windows box is built at a time. The installation machine needs 2560 MiB of memory and the disk size you chose, in Incus's default storage pool.
- The daemon reads the ISO in a separate process with a memory limit and a time limit.
- The API is in [api-compat.md](api-compat.md); creating Windows boxes is not offered to AI clients.
