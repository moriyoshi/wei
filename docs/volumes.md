# Volumes

A volume is a place for files that belongs to an environment and is given to the machines you name. There are three kinds:

| Kind | What it is | Who writes the files |
|---|---|---|
| `shared` | A directory that several machines share, read-write or read-only: a build cache, the files that two services exchange. The files live in the daemon's Incus storage. | The machines |
| `config` | Files that the daemon holds and each member machine gets, **read-only**, and again when you change them: the settings of a service. Like a Kubernetes ConfigMap. | You (the Vagrantfile, the command line, the API, the web UI) |
| `secret` | The same for values that must not be seen again: tokens, passwords, keys. **Write-only**: the daemon never returns, prints or logs a value, and the machine keeps the files in memory. Like a Kubernetes Secret. | You, who can set, replace and remove a value but never read it |

A volume is not a synced folder: nothing on your computer is behind it.

A volume **lasts as long as the environment**. It stays when the machines stop and start, when you `halt` and `up`, and when the daemon
restarts. It is removed when the last machine of the environment is destroyed (or when you delete it, or the environment): the Destroy dialog of the web UI and `wei destroy`, which ask first, name the volumes that would go, so that you can leave a machine and keep them. The one exception is the data of a [plugin](plugins.md#where-it-keeps-its-data), a volume named `wei-plugin-NAME` that no machine has: it stays when the last machine is destroyed, and a person can't change it while the plugin is on. A plugin's [skills](plugins.md#skills-for-coding-agents) are config volumes named `wei-skills-PLUGIN-SKILL` that every machine has read-only at `/usr/share/wei/skills/PLUGIN/SKILL` while the plugin is on; a person can't change or delete them either, and they don't count toward the limit of volumes. An environment that was launched from a box is forgotten when its last machine is destroyed, unless a plugin is on in it or has data in it: it stays, with its machine not created, so that the plugin's data has an environment to be removed with. An environment whose
machines were never created, or were all destroyed, is removed with `wei env remove` or the web UI, which ask what becomes of its volumes (a plugin's data is not asked about: it is deleted):
[Removing an environment](#removing-an-environment).

## Making one

In the Vagrantfile:

```ruby
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  config.vm.define "producer" do |m|
    m.vm.provider :incus do |i|
      i.volume "exchange", size: "2GiB", path: "/srv/exchange"        # read-write (the default)
    end
  end
  config.vm.define "consumer" do |m|
    m.vm.provider :incus do |i|
      i.volume "exchange", size: "2GiB", access: :ro                  # read-only, at /mnt/volumes/exchange
    end
  end
end
```

The machines that name a volume make one volume, so they must agree on its `size` (a shared volume: 512 MiB to 1 TiB, 1 GiB when no one says) and its
kind. The options of a member are `path` (default `/mnt/volumes/NAME`), `access` (`:rw` or `:ro`; config and secret volumes are read-only whatever is
said), `mount: :on_demand` (see [Mounting on request](#mounting-on-request)) and, for a config or secret volume, `owner` and `mode`. A volume that no one machine owns (a cache for the whole environment) can be declared once at the top
of the Vagrantfile, with its members in the line (`config.volume "cache", size: "4GiB", members: ["web", "worker-*"]`): see
[vagrant-compat.md](vagrant-compat.md). A Vagrantfile never carries
what is in a volume: the loader refuses a key such as `value`, `password` or `token`, naming it. A config volume names files of the project instead
(see [Config volumes](#config-volumes)).

From the command line, any time, for the machines that exist:

```sh
wei volume create exchange --size 2GiB --member producer
wei volume create app --kind config --member web --file app.yml=./config/app.yml
wei volume create creds --kind secret --member web --secret-from-file token=./token.txt
wei volume member add exchange producer --path /srv/exchange
wei volume member add exchange 'worker-*' --ro        # a pattern: * and ?
wei volume                                           # the volumes, their members and how each stands
wei volume show exchange
wei volume member remove exchange 'worker-*'
wei volume delete exchange                           # and the files in it
```

The same is in the API under `/environments/NAME/volumes`. A member is a machine name or a pattern;
a name beats a pattern, and a longer fixed part beats a shorter one. A member added later takes effect for machines created later too.

Who may change them: **a person**. The command line and the API of a signed-in person can; a machine, an MCP client and anything else
can't. Over a plain `http` address of another computer the daemon refuses (`insecure_origin`).

## Where it appears

| Machine | What happens |
|---|---|
| A container | The volume is attached as a disk, **while it runs or is stopped**. Adding or removing a member takes effect at once. |
| A virtual machine | The disk is attached at the next start (`up`, `reload`): a VM takes no disk while it runs, so the volume shows `pending_restart` until then. A VM that has volumes can't save its state to disk (stateful stop). |
| A Windows machine | A **shared** volume is a member of it too, through the guest agent ([Windows machines](#windows-machines)). A config or secret volume is projected by the guest agent, [with a weaker guarantee for secrets](#windows-machines). |

A read-only member gets a read-only mount: the machine can't write, even as root. The files keep the ids they were written with, as the containers of one environment share Incus's default id map, so two containers see
the same owners (the files of a volume made by `root` in one are `root` in the other). A container with an id map of its own (the
`raw.idmap` that a synced folder gives it) sees ids that are not its own; the volume is not shifted for it, because Incus can't do that
on every host.

`wei volume show NAME` says how the volume stands on each machine: `attached`, `pending_restart`, `detached`, `unsupported` or `error`
with the reason. `size` is a quota of the storage pool; if the pool can't hold one (a plain directory pool), the volume is made without
and says `size_enforced: false`: the figure is then what it was asked for, not a limit.

A volume is an Incus custom volume that carries the mark `user.wei.managed=true`. The daemon changes and deletes only volumes with the mark. If
one with the same name that it did not make exists, the request is refused (`volume_foreign`) and that volume stays as it is.

## Mounting on request

A member written with `mount: :on_demand` (or `--on-demand`) is not mounted when the machine is built. A program in the machine, or you, asks for the
mount when it needs it, and the daemon decides:

- **The permission is the membership.** A machine that is not a member gets `403 volume_not_member`. A person adds it; nothing a machine sends can.
- **The path is the member's** unless the request gives another, which must be an absolute path with no `..`, and not a system directory
  (`/`, `/etc`, `/usr`, `/var/lib`, `/proc`, `/dev`, `/root`, and the like). The host never uses a path from the machine.
- **It is remembered.** The mount comes back after `halt` and `up` and after the daemon restarts, until it is unmounted or the member is removed.
- **It is limited:** 16 mounts per machine, 32 requests a minute (then `429 volume_rate_limited`), 32 volumes per environment, 64 members per volume.
- **It is in the change log.** `wei volume log` (and **Activity** in the web UI) lists the changes, mounts and refusals of the environment: who, which machine, which path, the outcome. The log is kept on disk and survives restarts.

```sh
wei volume mount exchange --machine worker-1 --path /mnt/x
wei volume unmount exchange --machine worker-1
```

A person asks with the command line or the API (`PUT` and `DELETE` of `/environments/E/machines/M/volumes/V/mount`), or in the machine's Settings in the
web UI. A program in the machine asks with the guest agent: see [Asking from inside the machine](#asking-from-inside-the-machine).

## Config volumes

The daemon holds the files; the guest agent in each member machine writes them under the member's path (default `/mnt/volumes/NAME`),
**read-only**, and writes them again whenever you change one, within a moment, and when the agent starts or the machine boots.

```sh
wei volume create app --kind config --member web --member 'worker-*' --file app.yml=./config/app.yml
wei volume file set app limits.conf --from-file ./limits.conf     # or --stdin; --text 'a=1' for a short one
wei volume file list app
wei volume file show app app.yml                                  # prints it
wei volume file rm app limits.conf
wei volume member add app db --path /srv/app --owner postgres --mode 0440
```

From the Vagrantfile, a config volume names files of the **project** (the folder of the Vagrantfile); the command line reads them and sends them:

```ruby
i.volume "app", kind: :config, path: "/srv/app", owner: "www-data", mode: "0440",
         files: { "app.yml" => "config/app.yml", "limits.conf" => "config/limits.conf" }
```

A path that leaves the project (also through a link), a file that is not a regular file, a file over 1 MiB and a name that looks like a secret's
(`password`, `token`, `secret`, `credential`, `api_key`, `private_key`, or a name ending in `.key`, `.p12`, `.pfx`, `.jks`; the same words in Japanese, Chinese and Korean, such as `パスワード`, count too) are refused, naming the key: a Vagrantfile
and the files it names are kept in version control. A key that the Vagrantfile declared and later stops declaring is removed; a key a person added stays.

Limits: 128 files, 1 MiB each, 4 MiB in all. A PATCH changes only the keys it lists:
`content` or `content_base64` sets, `remove: true` removes, a key not listed stays. If anything in a request is wrong, nothing changes.

### File names

A file's name is any ordinary name, in any script: `レコーディング (2).m4a`, `my notes [final].txt` and `party 🎉.txt` are fine. It is one name, at most 255 bytes of UTF-8,
and it is stored in its composed form (NFC), so a name typed on a Mac, which decomposes `é` into two characters, is the same file as the same name typed elsewhere.
The daemon says what is wrong with a name it refuses, and where:

| Refused | Why |
|---|---|
| `/` and `\` | A name is one name, not a path. |
| Control characters, and invisible format characters (a right-to-left override that makes `exe.txt` read `txt.exe`, zero-width characters, the joiner of an emoji sequence), private-use and unassigned characters, U+FFFD | They hide what a name says. |
| `<` `>` `:` `"` `\|` `?` `*` | Windows does not allow them in a name. |
| A name that starts with a dot | The machine keeps `..data` and the older versions of the files under such names. |
| A space at the start or end, a dot at the end | Windows drops them, so two names would become one. |
| `CON`, `PRN`, `AUX`, `NUL`, `COM1` to `COM9`, `LPT1` to `LPT9`, with or without an extension (`con.txt`) | Windows opens them as devices. |

Two names of one volume that are the same apart from case (`App.yml` and `app.yml`) are refused as one: the folder of a Windows machine does not tell them apart. To rename a file only
in its case, remove the old name and set the new one in the same change. In the web UI an upload is reviewed before it is sent, and a file that can't be taken says why.
In a URL the name is written once-escaped (`wei` does it for you); a name that holds `%` is written `%25`, and an escaped `/` is refused.

### What the machine sees

```
/srv/app/
  app.yml      -> ..data/app.yml            (a link; the file is mode 0444 by default, owned by root unless the member says)
  ..data       -> ..2026_12_23_04_20_22_0a1b2c3d/
  ..2026_12_23_04_20_22_0a1b2c3d/app.yml
```

This is the layout Kubernetes uses. An update writes a new directory, then replaces the `..data` link in one atomic step, then removes the old directory.
A program that reads `app.yml` always reads one complete version: never a file that is missing, empty or half old and half new. (Two files that are read one after the other may
come from two versions; a program that needs both from one version opens `..data` once.) A crash in the middle leaves the old version and the agent cleans up at its next start.
The agent writes only inside the path it made for the volume, and does not follow a link in the path; a path that exists already and is not the agent's is left alone and the member shows `error`.

The member shows `attached` with the `version` the machine holds; it is the volume's `generation` when the machine is up to date. A stopped machine shows `pending_restart`:
it gets the files when it starts. The files are in the machine's disk (a config volume is not secret), and are removed when the member is removed or the volume is deleted.

## Secret volumes

A secret volume has the same layout and the same commands, with these differences:

- **A value is written, never read.** The daemon returns the key and the size of each file (`set`), never a value and never a hash of it. `wei volume file show` refuses on a secret.
  The command line takes a value from standard input (`--stdin`, `--secret-stdin KEY`), from a file (`--from-file`, `--secret-from-file KEY=PATH`) or typed on the terminal with
  nothing shown; **a value on the command line (`--text`) is refused**, because every program on the computer can see a command line and the shell keeps it.
- **A Vagrantfile cannot fill one**: `files:` is refused for a secret volume, naming the setting. The Vagrantfile says that the volume exists and who has it; a person sets the values.
- **The daemon keeps the values in `volumes-secrets.json`** in its state directory (mode `0600`, in a `0700` directory), and nowhere else: not in `volumes.json`, not in the change log, not in a log line,
  not in an error, not in an event. The file is pruned with the volumes.
- **The machine keeps the files in memory.** The guest agent mounts a `tmpfs` (mode `0700`) on the volume's path and writes the files there; the files never reach the machine's disk, and a reboot forgets them (the
  agent brings them back at the next start). If the agent cannot mount a `tmpfs` (a container that forbids it), the member shows `unsupported` with the reason and **nothing is written**: a secret is never put on a disk
  because the better place was not there. Default `owner` root and `mode` `0400`.
- **Changing and removing.** Setting a key replaces its value; `remove` takes the key away; a key that is not named stays. Deleting the volume or removing a member removes the files (and unmounts the `tmpfs`).

What the web UI shows of a secret: the key, the size and a `set` badge. The value is typed in a password box (or read from a file you choose), sent in one request, and cleared from the form when the request has been sent.

## The credentials of a service

A machine made from a service of the catalog ([catalog.md](catalog.md#services): `wei/postgres`, `wei/mariadb`, `wei/valkey`, `wei/nats`, `wei/rustfs`, `wei/seaweedfs`, `wei/k3s`) has a secret volume of its own, made
by the daemon at the machine's first `up`: `NAME-credentials` (the machine's name; `db-credentials` for `db`). It is an ordinary secret volume with these differences
in how it comes to be:

- The daemon fills it: `password` (made from the computer's random numbers, or the fixed one the Vagrantfile gave with `i.parameter "password", ...`),
  `user`, `host`, `port`, and the entry's other files (`database`, `url`, ...). The `url` has the password in it; only here. The daemon does not read them out again:
  like every secret, the API shows the keys and sizes.
- The machine is a member (its source is `plugin:catalog`, so it is listed with the Vagrantfile's), and the first start of the service reads the files from the path where the guest
  agent has put them. The volume belongs to the environment: it is removed with the last machine, like every volume.
- The machine has a second volume of the daemon's, **`NAME-parameters`** (a secret volume with one file for each parameter of the box, and the machine as its only member: [catalog.md](catalog.md#the-parameters)).
  It is deleted with its machine, not with the environment's last machine, and a person does not add members to it.
- **Other machines join through the Vagrantfile**, by naming the volume: `i.volume "db-credentials", kind: :secret, path: "/srv/secrets/db"`. Whichever machine
  is made first, the volume is the same one. A person may also add a member (`wei volume member add db-credentials app`).
- A volume of that name that is not a secret volume (a config volume that somebody made) is refused naming it: the service does not take over a name.
- The daemon does not change the password of a volume that has one. A fixed password is taken before the machine's first start only.

## Asking from inside the machine

The guest agent has a small command for programs in the machine (run as root; the agent's socket is for root only):

```sh
wei-agent volume list                      # the volumes this machine is a member of, where and how they stand
wei-agent volume mount NAME [PATH]         # mount a member that is mounted on request (or at another path)
wei-agent volume unmount NAME
```

The agent carries the request to the daemon on the stream it already has, and the daemon decides by the **same rules as a person's request**: the machine is the one whose agent sent it (a request says no
machine of its own; the guest's words are never a machine or a path for the host), **membership is the permission** (a machine that is not a member is refused, naming the volume: `volume_not_member`), the path must be
absolute with no `..` and not a system directory, and the limits and the audit are the same (the audit says that the guest asked, with the program's name, user and process number). A shared volume is attached as for a person; a config or secret volume is written by the agent.

## Requests of machines that are not members

By default a machine that is not a member is refused and that is final (`volume_not_member`). When the daemon is set to let it ask
([configuration.md](configuration.md#volumes): `volumes.ask_nonmembers: true`), the same `wei-agent volume mount NAME` instead makes a **request**
that waits for a person, and the program waits with it (up to 2 minutes, then it is told that nobody answered).

The request is a card in the web UI's **Requests from machines** tray (the shield in the sidebar counts it, with the network and SSH-agent requests) and a line in `wei volume request`. It names the machine, the volume, its kind and the path the program asked for. What the program says about itself
(its name, its user, the path) is cleaned of control and direction characters and shortened: it is a guest's text and is shown as text. A person answers in one of three ways:

| Answer | What happens |
|---|---|
| **Allow once** (`wei volume request allow ID`) | The machine gets the volume, read-only unless you choose read-write (a shared volume only), mounted on request, **until it stops**. The volume lists the machine as a member from `request`; the line goes when the machine is seen stopped or destroyed. |
| **Allow as a member** (`--member`) | The machine becomes a member (you choose read-only or read-write, a shared volume only): it is a person's member for good, mounted when the machine starts, and it is in the volume's member table like any other. |
| **Deny** (`wei volume request deny ID`) | The program is refused, naming the volume. Asking again for the same volume within 30 seconds is refused at once with no card (`volume_denied`). |

![The request tray of the web UI with a card: the machine web asks for the volume cache at /srv/cache, with the program's name and user, and the buttons Allow once, Allow as a member and Deny.](images/web-ui/volume-request.png)

Only a signed-in person answers, from the web UI or the command line: a machine, an MCP client and anything over plain `http` from another computer
can't (`insecure_origin`), and a second window that answers the same card is told that it was answered (`already_decided`). A config or secret volume is always read-only, so asking for read-write is refused naming `/access`. The limits: at
most 4 requests wait from one machine and 32 for one environment (`volume_rate_limited` otherwise); a request for a volume that is a member is not a request. A card that is not answered ends after 2 minutes. A request is written in the change log
(`ask` when it waits, then `decide`, by the person who answered) like every other change of a volume.

```sh
wei volume request                       # the ones that wait, and the last answered
wei volume request allow vr_3f9a1c       # once, read-only
wei volume request allow vr_3f9a1c --member --rw
wei volume request deny vr_3f9a1c
```

## Limiting the size

`volumes.max_total_bytes` in the daemon's config caps the sizes of **all the shared volumes of all environments** together (the default, 0, is no cap; [configuration.md](configuration.md#volumes)). A volume that
would take the total over it is refused naming the size field (`/size_bytes` for a new volume or a resize; `/volumes/N/size_bytes` in a spec), with how much is left. Lowering the cap does not touch the volumes that exist: it only refuses more. The
web UI's Volumes tab shows the total against the cap as a meter, with the part that snapshots take marked in it, and without a cap says what the volumes add up to. Config and secret volumes have their own limit (4 MiB each) and are not counted.
**Snapshots are counted**: each snapshot of a shared volume counts at **its volume's size**, so a volume of 2 GiB with three snapshots counts 8 GiB. That is a ceiling, not a measure: Incus can't say what a snapshot holds (its API has no usage for a snapshot on any pool; a `dir` pool copies the files, a `btrfs` or `zfs` pool keeps only what changed, and a `dir` pool can't say what a volume holds at all), and a cap that did not hold on one pool would not be one. A volume has at most 16 snapshots. A **snapshot**, a **resize** and a **new volume** that would take the total over the cap are refused, naming `volumes.max_total_bytes` and what is left (`409 volume_cap_reached` for a snapshot or an [import](#export-and-import); `400 /size_bytes` for a size, as before). Deleting a snapshot gives its share back. A volume that was over the cap before the cap was set or lowered stays, and takes no more snapshots. Config volumes' snapshots (copies in the daemon's own files) are not counted, nor is a config or secret volume.

![The Volumes tab with a meter, Shared volumes, all environments, 3.0 GiB of 4.0 GiB (75%) with the part for snapshots, 1.5 GiB, marked in the bar, and the sentence that the daemon allows 4.0 GiB in all (volumes.max_total_bytes) and that each snapshot counts for its volume's size.](images/web-ui/volumes-cap.png)

## Changing the size

```sh
wei volume resize cache 4GiB
```

changes the quota of a **shared** volume, while the machines run (a config or secret volume has a fixed limit: `400 /size_bytes`). A larger size that would take the total over `volumes.max_total_bytes` is refused as above. A smaller size than the
volume holds is refused, `400 /size_bytes`, with how much it holds, when the pool can say what a volume holds (the *holds* figure of `wei volume show`). A `dir` pool can't say (its volumes show no figure), so the command can't tell either, and
Incus did not refuse on the test host (a `dir` pool): the new size is the quota and the files that are there stay. If the pool can't hold a volume to a size at all, `resize` says so, as `create` does.

## Snapshots

A **snapshot** keeps the files of a volume as they are now, so that you can go back to them:

```sh
wei volume snapshot save cache before-upgrade
wei volume snapshot list cache                  # newest first
wei volume snapshot restore cache before-upgrade
wei volume snapshot delete cache before-upgrade
```

(`--env NAME` as for every `volume` command.) The name is a name as a volume's is: letters, digits, dots, dashes and underscores, up to 63 characters. A volume has at most 16 snapshots. They are removed with the volume, and kept with it when an environment is removed with its
volumes kept ([below](#removing-an-environment)).

| Kind | What a snapshot is | Restore |
|---|---|---|
| **shared** | An Incus snapshot of the custom volume, in its pool. It is taken while the machines run, so it holds the files as they are at that moment: a file that a program is writing may be half written (stop the writers first when that matters). | **Refused while any machine that has the volume mounted is running**, `409 volume_machines_running`, naming the machines. Incus itself refuses to restore a volume that a running instance has, and wei does not work around it: stopping a machine or taking its mount away under its programs is your decision, not a side effect. Stop the machines named (`wei halt web worker`), restore, start them. A machine that is a member but is stopped, or one whose mount is on request and not mounted, does not stand in the way. |
| **config** | A copy of the files that the daemon holds, kept with the volume (at most 8 MiB together for one volume). | At once: the files become the snapshot's, the volume's generation goes up, and the machines that have the volume are given the files like any other change. A file that the Vagrantfile declares is put back by the next `up`. |
| **secret** | **None**: `409 volume_no_snapshots`. A secret's values are write-only, and a snapshot would keep values that a person has set aside (a rotated password would come back with a restore, and nothing shows what a snapshot holds). Set the values again. | |

A restore loses everything written after the snapshot; the snapshot itself and the other snapshots stay. Saves, restores and deletes are lines of the [change log](#the-change-log) (`snapshot`, `restore`, `snapshot_delete`; a refused restore says which machines ran).
Only a person does any of it (the web session or the Unix socket), as for every change of a volume.

![The shared volume cache with its members in a table and, below, its Snapshots part: two snapshots (clean, saved 5 hours ago, and before-upgrade, 3 days ago), each with Restore and Delete, the button Save a snapshot, and, in the foot of the volume, Export and Delete.](images/web-ui/volume-snapshots.png)

In the web UI each shared and config volume has a **Snapshots** part: **Save a snapshot...**, and for each snapshot **Restore** and **Delete**, both of which ask first. The restore dialog of a shared volume names the machines that run and have it, and tells you to stop them first. Each shared or config volume has an **Export** button (a secret volume says why it has none), which saves the archive as a file (a browser download, see [Export and import](#export-and-import)), and **Import a volume...** at the top of the tab takes one: see [Export and import](#export-and-import). The cap meter marks the part that snapshots take.

## Export and import

A volume can leave as one file and come back as another volume, in this environment or another one, on this daemon or another:

```sh
wei volume export cache                    # wei-volume-ENV-cache.tar.gz here (it must not exist)
wei volume export cache /backups/cache.tgz
wei volume export cache - > cache.tgz      # standard output (not to a terminal)
wei volume import cache.tgz                # under the name the archive has
wei volume import --name cache2 cache.tgz  # or - for standard input
```

(`--env NAME` as for every `volume` command.) What the archive is depends on the kind:

| Kind | The archive | Import |
|---|---|---|
| **shared** | An Incus **backup of the custom volume**, a gzip tar as `incus storage volume export` makes it: `backup/index.yaml`, `backup/volume/...` and `backup/volume-snapshots/NAME/...`. It holds the files, **with their permissions, owners and links, and the snapshots**. It is taken while the machines run (the files are as they are at that moment, as with a snapshot), and streamed from the pool to you: the daemon keeps nothing of it in memory or in Incus. | A new shared volume of the size the archive says (1 GiB when it says none; more when the files need it), with its snapshots. |
| **config** | A gzip tar of ours (`wei-volume/1`): `wei-volume.json` (the name and, for each file, its size and SHA-256), `files/KEY` and `snapshots/NAME/KEY`. **The snapshots are in it.** | A new config volume with the files and the snapshots, each file checked against the manifest. |
| **secret** | **None: `409 volume_no_export`.** A secret's values are write-only and never leave the daemon; to move them, set the files again in the other volume. | A secret volume can't be made from an archive. |

A volume that is **kept** (its environment was removed with the volumes kept) can be exported: that is how its files are got out, since a kept volume can't be restored to an environment. Only a person exports and imports, as for every change of a volume.

An import makes a volume **with no members**: the machines of an environment are not the archive's business (`wei volume member add NAME MACHINE`). It gets the daemon's own labels, not the archive's: whatever setting a backup carries other than the size is dropped. The name is `--name`, else the one in the archive; it follows the rules of a volume's name and must not be in use (`409`, naming `--name`). The volume has to fit **`volumes.max_total_bytes`** with its snapshots counted ([above](#limiting-the-size)), else `409 volume_cap_reached`, naming the cap. The environment has at most 32 volumes.

**What an import takes.** A tar file, plain or compressed with **gzip** (`.tar.gz`, `.tgz`: what an export writes), **xz** (`.tar.xz`, `.txz`) or **zstd** (`.tar.zst`, `.tzst`). The daemon tells which from the first bytes, not from the name of the file, so `wei volume import` needs no flag. **bzip2, zip and 7z are refused**, each by name: a zip or a 7z does not keep owners, permissions or symbolic links, so make a tar. A xz or zstd file may ask for a dictionary or window of at most 128 MiB (what `xz -9` and `zstd --long=27` use, at the most); a bigger one is refused. An export is always gzip. The daemon decodes an xz or zstd archive itself and hands Incus a gzip one, so Incus never has to decode them.

**An import needs disk for the whole archive, briefly.** The daemon first stores the archive **in full** under its state directory (in `volume-import/`) and checks it all before Incus sees a byte, so an import needs that much free space there, up to the **upload limit of 8 GiB** (a larger body is `413`), for as long as the check and the import take. The file is private to the daemon (mode 0600) and is **removed when the import ends**, whether it worked or not, and any left by a stop of the daemon in the middle is removed at the next start. What counts is the size of the file you send (the compressed one), not of the volume; what the archive unpacks to goes to Incus's pool, not to this directory. The same state directory holds `volumes.json` and `changes.jsonl`: a state directory that is nearly full is a reason to import in another place or to free space first.

**The archive is not trusted.** The daemon reads all of it once, into that private file (it needs room for the archive), before it makes anything, and refuses (`400`, the field `/archive`, saying what is wrong and where) an archive that:

- has an entry with an absolute name, a `..` or an empty part, or outside `backup/`; a device, a pipe, or anything but files, directories, links and symbolic links; a hard link out of its volume; a symbolic link that is absolute or points out of the volume; or an entry below a symbolic link;
- has no `backup/index.yaml`, one that is not an Incus backup of a custom volume made by wei (`user.wei.managed`, a valid `user.wei.volume`), an optimized one, one with a setting wei never makes (anything but `size`, `user.wei.*` and Incus's `volatile.*`), or more than 16 snapshots;
- is larger than the daemon takes (`413`; at most 8 GiB as sent, the same limit as an upload), unpacks to more than a volume's archive can hold (a compression bomb is stopped at that bound while it is read, not after it is unpacked), or whose files together are more than a volume can hold;
- for a config archive: has a file that the manifest does not list or whose size or SHA-256 differs, a file name that a volume does not allow, a secret or shared kind in it, or more files, or more bytes, than a config volume holds.

**In the web UI**, **Export** is an ordinary browser download, in every browser: the page asks the daemon for a **download token** (with your session), and the browser follows a link that carries it, saving the archive to the disk as it arrives, however big it is (the page holds none of it, and the browser's download list shows the progress and a failure). The token is made for this one volume, works **once** and lasts **a minute**; a link that you copy from the download list does not work a second time, and a stale one says so (`401`, `export_token_invalid`), so click **Export** again. A volume that can't be exported (a secret one, or one that is gone) is refused when the token is asked for, in the page, not as a download that fails. The command line and the Unix socket do not use tokens: they send their own credentials with the export. The token is never written to the daemon's log.

An import and an export are lines of the [change log](#the-change-log) (`export`, `import`; a refusal is one too, with the reason).

*Not measured:* the export of a volume on `btrfs`, `zfs` or `lvm` pools has been run only against the `dir` pool; the format is the same, the speed is the pool's.

## Removing an environment

An environment whose machines are all not created (never `up`, or destroyed) is removed with **Remove environment...** in the web UI (the environment's **More** menu; it is off while a machine exists, and says which) or with:

```sh
wei env remove NAME [--keep-volumes | --delete-volumes]
```

What is forgotten with it is the same as with `wei global-status --prune`: its egress rules, its SSH-agent policy and its introspection grants. **What becomes of its volumes is asked, and never decided for you**: the web
UI lists each volume (name, kind, size) and wants you to choose *Keep* or *Delete* (and the environment's name typed for Delete); the command line asks the question at a terminal and without one wants `--keep-volumes` or
`--delete-volumes` (the daemon wants `?volumes=keep|delete` and refuses a call without it, naming `/volumes`; an environment with no volume of yours needs no word). `wei global-status --prune` keeps volumes.

**A plugin's data is not yours to keep, so it is not asked about.** When the environment is removed, its plugins are stopped and their volumes (`wei-plugin-NAME`: the certificate authority and the certificates the `certs` plugin issued, Gossip's repository, and so on) are deleted, whatever you answer for your own volumes. The dialog and the command say which plugin's data goes. A request to keep it is refused: `wei env remove --keep-volumes` (or `?volumes=keep`) on an environment whose only volumes are plugins' data answers `400` naming `/volumes` and the plugin, and removes nothing; leave the word out, or say delete. The change log has a line for each (`delete`, "for the plugin NAME"). Destroying machines, the last one included, still leaves the data (and keeps a launched environment that has it, which would otherwise be forgotten with its last machine); only removing the environment deletes it. An environment of the same name that is made again starts with no data (a new certificate authority, an empty repository).

![The Remove environment dialog: the environment's volumes listed with their kinds and sizes, and the choice between Keep and Delete, with the name to type for Delete.](images/web-ui/environment-remove.png)

**Kept volumes** (proposed behaviour; the files of a volume are not thrown away because a name went) stay under the environment's name. They are listed by the Overview page of the web UI and by `wei volume list --env NAME`, and a person can delete them (`wei volume delete`, or the web UI); nothing else works
on them (no member, no file, no resize: `404`), no machine mounts them, and they are not removed for lack of machines. If an environment of the same name is made again it finds them as its own, members and files included. Config and secret volumes follow the same choice. **Snapshots are kept with their volume**, and can be listed and deleted while it is kept (not taken or restored).

![The Overview page with a Kept volumes card: the volumes of a removed environment with their kind and size, an Export button for each that is not a secret, and a Delete button for each.](images/web-ui/volumes-kept.png)

## Windows machines

A **shared** volume can have a Windows machine as a member. Incus attaches the volume to the machine as a file-system share (virtiofs, so the machine must be a virtual machine that has the guest agent), and the guest agent mounts
it at a Windows path, like a synced folder: `C:\ProgramData\wei\volumes\NAME` unless the member says another Windows path (the same rules as below). The volume says `attached` for that machine only when the agent says it is mounted; until then it is
`pending_restart` (the share arrives at the next start, as for any virtual machine) or `error` with the reason. A read-only member is a read-only device; the machine can't write. **This has been built against a fake agent, with unit tests of the agent's code and
a cross-compile, and has not been run on a Windows machine**: whether the share mounts, and whether read-only holds on a real one, is not proved.

A config or secret volume can have a Windows machine as a member. The default path is `C:\ProgramData\wei\volumes\NAME`; a member may give another Windows path (`D:\conf\app`), never a system folder (`C:\Windows`, `C:\Program Files`, ...).
A Unix path for a Windows machine, or a Windows path for another machine, is shown as `error` for that machine, naming the path. The agent writes the files into a folder that only SYSTEM and the Administrators can open.

**The guarantee for a secret is weaker than on Linux.** The files are on the machine's disk, protected by the folder's permissions, not in memory: Windows has no per-folder memory file system that a service can make, and the agent
does not put a secret on a RAM disk it could not trust. Anyone who can read the disk (an offline copy, a snapshot, an administrator) can read them. `owner` and `mode` do not apply. The update is a swap of two folders, which a reader may see for a moment as missing. The agent says how it protected the folder, and the audit of the daemon repeats it. This path has been built and cross-compiled, but not run on a Windows machine.

## The change log

Every change of a volume is a line of the daemon's **change log** (the same log as the operations and the network rules: [web-ui.md](web-ui.md#activity), [configuration.md](configuration.md#the-change-log)): creates and deletes, members, mounts and refusals, **which keys of a volume were set or removed** (names only, never a value), and what the daemon did in machines (`project`, `unproject`). `wei volume log` is `wei changes --kind volume` for the environment, and the web UI's volumes tab links to the same list in **Activity**. The log is a file in the daemon's state directory (it survives a restart; it is cut by size, so the oldest lines go first), and the daemon's own log has the same lines.
A request that a program in a machine made is marked `by machine:NAME`, and what the program wrote (the volume, the path, its name) is cleaned and shortened.

## A volume that the Vagrantfile stops declaring

A volume that the Vagrantfile made stays when you remove its lines, as a person's volume with no Vagrantfile members: it holds files, and the daemon
does not delete files because a line went. Delete it yourself (`wei volume delete`). A member that the Vagrantfile wrote can only be changed in the Vagrantfile
(`member_from_vagrantfile`); a person's member for the same machine is replaced by it.

## In the web UI

The environment's page has a **Volumes** tab (`/environments/NAME/volumes`) with **Add a volume...** at its top right: each volume with its kind, its members, a table with a row for each (the machine, the path, the access, how each stands on its machine, and a Mount or Unmount button for a member that mounts on request, and **Remove**; **Add a member...** is at the top right of the volume),
its size (a config or secret volume: how many files and how much of the 4 MiB), and for a config or secret volume its files, which you add, edit (a config file's text is shown in a box), replace
(a secret: an empty box, the old value is not shown) and remove. You can **upload** several files or a whole folder (buttons, or dropping them on the list): a dialog lists every file first, with what it adds, what it replaces and what can't be taken and why (a file in a subfolder: the names are flat; a bad or dotted name; over 1 MiB; a secret-like name in a config volume; over 128 files or 4 MiB in all), and sends them all in one `PATCH` of the volume's `files`, which the daemon applies whole or not at all. The tab shows the daemon's cap on shared volumes as a meter, and a machine's request for a volume as a card in the tray ([Requests of machines that are not members](#requests-of-machines-that-are-not-members)); a member that came from a request is marked *Allowed on request*. A machine's own page has the volumes it has in its **Settings** tab, because mounting on request acts on the running machine at once. The section follows
the daemon's `volumes` event, so a change made by the command line shows at once.

## What is not here

- A size change of a volume in the web UI: snapshots, export and import are there, a resize is the command line (`wei volume resize`) or the API.
- Import of a secret volume, and an archive that has a volume's members: an import makes a volume with none.
- Snapshots of a secret volume, and snapshots that expire by themselves.
- A config or secret volume in `/etc`, `/run` or another system directory: the same list of paths applies to every kind. Put the files in `/srv/app`, `/opt/app/conf` or the default and link to them.
- Notifying a program that its files changed: a program watches `..data`, or reads the file when it needs it.
