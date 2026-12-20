# The catalog of ready-made boxes

The catalog is a list of boxes that the daemon **builds on your computer** from a recipe, when a machine needs one. Nothing is
downloaded ready-made except the base image the recipe starts from and the packages or release files it installs. Their names begin with `wei/`
(or `catalog/`, for [your own recipes](#your-own-entries)).

```ruby
Vagrant.configure("2") do |config|
  config.vm.box = "wei/base"
end
```

`wei up` finds that `wei/base` is not built, builds it as the first stage of the `up`, and makes the machine from it. The next
`up`, of this machine or any other, finds the box and does not build again.

## What is in it

| Name | What it is |
|---|---|
| `wei/base` | Debian 13 with OpenSSH's server installed and enabled, and nothing else. A machine made from it has an SSH server from its first start, so `wei ssh` and `wei ssh-config` work with no provisioner. Containers and virtual machines, amd64 and arm64. |
| `wei/postgres` | PostgreSQL 19, 18, 17 (the default), 16 or 15, from the PostgreSQL project's own package repository, as a [service](#services). Containers, amd64 and arm64. |
| `wei/mariadb` | MariaDB 11.8, from Debian 13's packages, as a [service](#services). Containers, amd64 and arm64. |
| `wei/valkey` | Valkey 8.1 (the series that Debian 13 keeps current), from Debian's packages, as a [service](#services). Containers, amd64 and arm64. |
| `wei/nats` | NATS 2.15.4 with JetStream, from the project's release binary, as a [service](#services). Containers, amd64 and arm64. |
| `wei/rustfs` | RustFS 1.1.0, an S3-compatible object store (a young project: marked *preview*), from the project's release binary, as a [service](#services). Containers, amd64 and arm64. |
| `wei/seaweedfs` | SeaweedFS 4.59 as one node (master, volume server, filer and S3 gateway), from the project's release binary, as a [service](#services). Containers, amd64 and arm64. |
| `wei/gossip-image` | The image of a plugin, not a box for machines (see below): Debian 13 with Git and the certificate authorities' list, the account the plugin's program runs as, and the units that wait for a network switched off. Containers, amd64 and arm64. |
| `wei/k3s` | k3s 1.37.4, a one-node Kubernetes, from the project's release files, as a [service](#services), in an **unprivileged container** with nesting ([below](#k3s-kubernetes-in-a-container)). Containers, amd64 and arm64. |

Entry names are lowercase letters and digits, with a single hyphen between words allowed (`wei/postgres`, `catalog/shop-base`).

A built-in entry can also be **the image of a plugin** (`plugin_image: NAME` in its file; `wei/gossip-image` is the one that ships): the daemon builds it for that plugin's container ([plugins.md](plugins.md#the-image)), and it is not a box for machines. The catalog lists it with the plugin's name, a machine that names it is refused
(`config.vm.box`), and an administrator's entry with `plugin_image` is left out with the file and the field named.

`wei box catalog list` shows the entries and which versions are built here, and `wei box catalog show base` shows one: what it
is, its licence, the versions, and the **destinations its build may reach**. A name that is not in the list is refused, with
the names there are:

```
$ wei up
Error: The daemon refused what the Vagrantfile asks for:
  Vagrantfile: config.vm.box: "wei/nosuch" is not in the catalog; the catalog has: wei/base, wei/k3s, wei/mariadb, wei/nats, wei/postgres, wei/rustfs, wei/seaweedfs, wei/valkey
```

`wei/base-13` names the version when an entry has several (the version is the one of the software the entry is about, `13` here for
Debian 13); `wei/base` is the entry's default version.

## Building by hand

```
wei box catalog build base            # the default version, as a container
wei box catalog build base@13 --type vm
wei box catalog build base --force    # even when it is built from this recipe already
```

The same is the API's `POST /boxes/:create` with a `catalog` source (see [api-compat.md](api-compat.md)), and the **Catalog** section of the web UI's **Boxes** page
([In the web UI](#in-the-web-ui)).

A build that finds the box built already from the same recipe and the same base image does nothing and says so. `wei box
outdated` tells which boxes of the catalog were built from a recipe that has changed since (the recipes come with the daemon, so a new
version of the package can change them), and `wei box update --box wei/base` builds them again. The base image can
have moved too: `box outdated` asks the image server for that, and `box catalog build` compares it as well.

`wei/` and `catalog/` are the catalog's: `wei box add wei/mine`, `wei package --output catalog/mine` and the like are refused, so that a name
means the same on every computer.

## In the web UI

The **Boxes** page has a **Catalog** section below the boxes you have. It is `wei box catalog list` and `build` on a page.

![The Catalog section of the Boxes page: a table of entries, each with its name, whether it is built in or from a team directory, its versions with the default marked, the hosts its build reaches, and which of its boxes are built here, with a Launch... and a Build... button; a table of two entries that were left out follows, with their file, field and reason.](images/web-ui/boxes-catalog.png)

*The Catalog section.*

- **Entries.** One row per entry: its name (`wei/postgres`, `catalog/shop`), its title, and badges: **Built in** or **Team** (from the administrator's directory,
  with the directory in the row), **Service** (a machine made from it runs a service: [Services](#services)), **Preview** (a young project) and
  **Not for this computer** (an entry for another architecture; its **Build...** is off, with the reason).
- **Versions** and the type each entry comes in (container, virtual machine), with the default version marked.
- **Needs.** What the build may reach (its `egress`: the hosts and ports of the downloads, the only ones the build machine can use), and what a machine
  made from the box is given (`grants`, such as *Nesting* for k3s).
- **Built here.** Which of the entry's boxes you have, as `17: built` or `16: out of date` (built from a recipe that has changed since). A box that was
  built is in the list of boxes above, from which you launch machines as from any box.
- **Build...** opens a window that explains the entry (the license, the project's address, what the entry gives its machines, the service's ports and parameters)
  and asks for a version and a type when there are several. It says whether that box is built here and from which recipe, and for a box that is built
  from today's recipe the button says **Build again** (the same as `--force`). While it builds, the window shows the stages (resolve, launch, isolate, build, stop,
  publish, clean up) with **Cancel**, and a link to the operation's log; **Continue in background** closes it and the Boxes page says that a box of the catalog is being built.
  When it ends, **Launch a machine** makes one from the new box. The daemon's refusals are shown in the window as it words them: a build already
  running, a daemon with no egress feature, a version or a type the entry doesn't have.
- **Launch...** on a row makes a machine from the entry's box, in an environment of its own. When the box is built here the launch dialog opens at once, with the entry's **Parameters** group
  ([the parameters](#the-parameters)); when it is not, a window offers **Build and launch**: it builds (the same stages as **Build...**), and when the box is in the list it opens the launch dialog. To put another machine of a built box in an environment that exists, use **Add a machine...** on that environment's page ([web-ui.md](web-ui.md#add-a-machine)). A build that fails stays in its window with the error and launches nothing.
  The window of **Build...** also lists the entry's parameters with the `i.parameter` line to answer them.
- **Left out of the catalog.** Entries of the administrator's directory that the daemon could not use, each with its file, the field
  and the reason (the same list as `GET /box-catalog/problems`). The section is there only when an entry was left out. The directory is read when the daemon starts, so fix the
  file and restart the daemon.

The page asks for the catalog again when the boxes change, so a build that another window or the command line made shows up in it.

## How a box is built

The build is an operation like any other (it shows in **Activity**, with its output, and it can be cancelled). It has stages, each
with a time limit:

| Stage | What happens |
|---|---|
| resolve | The base image is looked up, and the recipe and the base image decide whether the box is built already. |
| launch | A temporary machine is made from the base image. It is **not** one of your machines: it is not in any environment and its name starts with `provision-catalog-`. |
| isolate | The machine gets no network of its own. Its only way out is the proxy of its guest agent, and the daemon lets through **only the destinations the recipe lists** (for `base`, `deb.debian.org` on ports 80 and 443). Nothing else is reachable, and nothing asks you. See [egress.md](egress.md). |
| build | The recipe's scripts run in the machine as root; what they print is the operation's output. Files a recipe downloads are checked against the SHA-256 it pins. When they are done the proxy is taken out of the machine, and the build fails if anything of it is left in `/etc`, so that the box carries no proxy settings. |
| stop | The machine is stopped, gracefully and then by force. |
| publish | The image is published under the box's name, and replaces the one of an older build. |
| cleanup | The temporary machine and its rules are removed. This runs after a failure or a cancel too. |

Only one catalog build runs at a time on a daemon; a second `box catalog build` is refused as busy, and an `up` that needs a
build waits for the one that runs.

If the daemon stops or is killed during a build, the temporary machine and what belongs to it are removed when it starts again. It
removes only what it made (it marks its machines), never an Incus object it did not create.

## Where the boxes are

The built boxes are ordinary boxes: images of Incus with aliases that start with `provision-box/`, shown by `wei box list` with
the word `catalog`. `wei box remove wei/base --all` removes them, and they are built again when needed. `box prune` leaves them alone.

## Services

`wei/postgres`, `wei/mariadb`, `wei/valkey`, `wei/nats`, `wei/rustfs`, `wei/seaweedfs` and `wei/k3s` are **services**: boxes that run one server for the other machines of the environment.
A service machine is made like any other, and it has four things that a plain box has not: its **credentials**, its **parameters** (what you
answer for it), a **first start** that sets the server up with both (a hook of the box's [lifecycle](#the-lifecycle-of-a-box)), and a **state** that the machine shows.

```ruby
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"

  config.vm.define "db" do |m|
    m.vm.box = "wei/postgres"
    m.vm.provider :incus do |i|
      i.parameter "database", "shop"     # a parameter of the entry; all of postgres's have defaults
    end
  end

  config.vm.define "app" do |m|
    m.vm.provider :incus do |i|
      # Joining the credentials: the app machine is a member of the db machine's secret volume.
      i.volume "db-credentials", kind: :secret, path: "/srv/secrets/db"
    end
  end
end
```

After `wei up`, the machine `app` has the files `url`, `user`, `password`, `host`, `port` and `database` in `/srv/secrets/db`
(a memory file system; they are never on its disk), and a program there connects with `psql "$(cat /srv/secrets/db/url)"`.

### The credentials

At the first `up` of a service machine the daemon makes a **secret volume** named `NAME-credentials` (`db-credentials` for the machine
`db`; the entry may say another name, `wei box catalog show postgres` tells). It is a volume of the environment like any other
([volumes.md](volumes.md)): the machine is a member, it is removed with the environment's last machine, a person can see and change
who else is a member (`wei volume member add db-credentials app`), and what it holds is never shown: not by the API, not in the change log,
not in a log line, not in an error.

- The **password** is made by the daemon from the computer's random numbers (32 letters and digits) and is written only into the volume.
  It is **not** in the machine's configuration, in the Vagrantfile, in a script's arguments or environment, or in the operation's output.
  The first start reads it from the volume's files, where the guest agent has put them.
- A **fixed password** for development is allowed: `i.service_option "password", "dev-password-1"` (8 to 128 of `A-Z a-z 0-9 . _ ~ -`, so
  that it never needs quoting in a URL, a shell or SQL). It goes into the same volume. A Vagrantfile is kept in version control, so
  the fixed password is as secret as the project is; the CLI hides it in its own output, and the daemon's stored spec hides it when read
  (`***`), as it does for `sensitive_env`. It takes effect before the machine's first start only: another password for a service that has been set up is
  refused by `up`, naming `parameters/password` (destroy the machine and make it again, or take the password out of the Vagrantfile; the same password, or none, is fine).
- `url` has the password in it, inside the volume only. What is shown **outside** the volume, the **connection string** (`postgres://app@db-1a2b.incus:5432/app`),
  never has it: the machine's Overview in the web UI shows that string, with a copy button, and says where the password is.
- The `host` in the files is the machine's name on the environment's network: its own name when the machine is isolated with `isolation = :peers`
  (the daemon puts it into the other machines' hosts files), else the name that Incus's own DNS gives it (`<instance>.incus`).

A machine that is not a member of the volume can't read the files, and the daemon does not hand them out: **membership is the permission**.

### The parameters

What an entry lets you choose is its **parameters**: a list in the entry's `parameters:` (a name, a title and a description for the person who answers, a
pattern the value must match, and a default, or `required: true` and none). `wei box catalog show postgres` lists them; the catalog page of the web UI does too.
A machine answers them in its provider block:

```ruby
m.vm.provider :incus do |i|
  i.parameter "database", "shop"                              # text; a number or true is written as text
  i.parameter "license", from_env: "SHOP_LICENSE"             # read from the environment when you run `wei up`
  i.parameter "license", ENV["SHOP_LICENSE"]                  # the same line
  i.parameter "keystore", from_file: "secrets/store.p12", encoding: "base64"   # a file of the project: at most 4 KiB
end
```

- **Checked when the environment is stored.** A name the entry does not have, a value that does not match the pattern, is longer than the parameter's `max_length`
  (256 characters unless the entry says more, at most 5464), is not UTF-8 or has a control character (a parameter declared `multiline: true` also allows a line break and a tab)
  is refused naming the parameter (`/machines/0/parameters/zone`), with the reason and never the value. At most 17 parameters are given to a machine (16 declared, and `password`).
- **Required ones are asked for.** `wei up` asks for the required parameters that a machine about to be made has no answer for, on a terminal, one question each (`db.zone: Zone (required):`),
  and checks the answer before it sends anything; `wei up --ask-all` asks for the others too (an empty answer takes the default). Without a terminal (a script, `--no-tty`, a pipe) it
  asks nothing and refuses **before anything is made**, naming every machine and parameter that has no answer and the line to add to the Vagrantfile
  (`i.parameter "zone", "VALUE"`, or `wei up -P db.zone=VALUE`). A machine that exists is never asked again: it keeps the answers it was made with.
- **`-P MACHINE.NAME=VALUE`** (repeatable, on `up`) gives an answer on the command line, over the Vagrantfile's; `-P NAME=VALUE` is enough when the Vagrantfile has one machine.
  The web UI's launch dialog asks for the parameters of the box in its own **Parameters** group.
- **From the environment or a file.** `from_env:` (or `ENV["NAME"]` as the value) is read by the command line when it runs; a variable that is not set is refused naming the Vagrantfile's
  line. `from_file:` is a regular file of the project (a path that is not absolute is relative to the Vagrantfile's folder) of at most 4 KiB: UTF-8 text, with one line break at the end left out,
  or with `encoding: "base64"` any bytes, given as base64 text. The value is what the daemon gets: it is stored in the environment's spec like any other answer.
- **Where the answers go.** The daemon makes a second secret volume for the machine, **`NAME-parameters`** (`db-parameters`), with one file for each parameter of the box (the answers, and the defaults for the ones
  you left out), mounted at `/mnt/volumes/NAME-parameters`, with **the machine as its only member**. The first start's script is given the folder in `WEI_PARAMETERS_DIR` and read
  `$WEI_PARAMETERS_DIR/zone`. The volume follows the answers at each `up`, and it is deleted **with its machine** (not with the environment's last machine, as the credentials volume is):
  the answers are given again when a machine is made again. A volume of that name that is not the daemon's is refused naming it, and a machine whose name would make the
  volume's name longer than 63 characters (the machine's name is at most 52 characters when its box has parameters) is refused naming `/machines/N/name`.
- **Changing an answer.** Every parameter says what a changed answer does (`apply:`), and `up` does that for a machine that exists (see [changing an answer later](#changing-an-answer-later)):
  `refuse` (the default) refuses the whole `up`, naming every parameter that changed, with both values; the way to change one is to destroy the machine and make it again. `none` changes the file
  only, `configure` runs the box's configure step, and `restart` also leaves the application waiting for a restart. The password is always `refuse`.
- **Not in this version.** A parameter that is `secret: true` or `when: build`, and a parameter declared by a box of your own (a packaged box), are refused naming the field: *not supported yet*. Parameters belong to a service entry; an entry that is not a service and declares some is refused.

`i.service_option` is gone (this is the same thing under its new name, with no alias): a Vagrantfile that still has it is refused as an unknown setting, naming the line.

### The lifecycle of a box

What a service box knows of the application inside it is its **lifecycle**, a `lifecycle:` block of the entry (the box carries it, and `GET /box-catalog` and a built box's `lifecycle` say it):

```yaml
lifecycle:
  launcher:
    unit: valkey-server.service      # the systemd unit that runs the application
  ready:
    tcp: 6379                        # or `exec: [...]`: when the application answers
  data: /var/lib/valkey              # where it keeps its state
  hooks:
    first_start: { script: first-start.sh }
```

- **`launcher.unit`** is the unit the agent watches for `failed`, and the one it restarts for a `restart` parameter (`restart_timeout`, 1 to 1800 seconds, default 300, is how long the application may take to answer again after that restart). An `exec` launcher is not supported yet and is refused naming the field.
- **`ready`** is `tcp` (a port of the service's `ports`) or `exec` (a command that ends with status 0 when the application answers). **`data`** is an absolute path.
- **`hooks`** are the scripts the box ships, by name: `first_start`, `configure`, `backup`, `restore` and `upgrade`. A hook is `{script, timeout, from}`. `script` is a plain file name of the entry's **folder**
  (`[A-Za-z0-9][A-Za-z0-9._-]{0,63}`; an entry that is a single file can't have hooks, and two hooks can't share a file). `timeout` is in seconds and may not be over the hook's limit (`first_start` 3600, default 900; `configure` 600, default 120;
  `backup`, `restore` and `upgrade` 7200, default 1800); `from` (versions, for `restore` and `upgrade` only) is for a later version. **This version runs `first_start` and `configure`**; the others are accepted so that an entry can say them, and nothing runs them yet.

The build **puts the scripts into the box**, in `/usr/lib/wei/hooks/NAME` (root's files, mode 0700), and a machine runs the box's own copy: the daemon sends the agent the name of the hook and of the script, never the text. A hook runs as root,
in `sh` (or as its own interpreter when its first line is a `#!` line, except one that turns on a shell trace, which the agent warns about and runs with `sh` instead, because a trace would print what the script reads).
It is given `WEI_HOOK`, `WEI_VERSION` (the box's version), `WEI_CREDENTIALS_DIR`, `WEI_PARAMETERS_DIR` (when the box has parameters), `WEI_PUBLISH_DIR` (when the entry publishes files) and, for `first_start` and `configure`, `WEI_CHANGED` (the names of the parameters that changed, comma separated: at the first start every parameter that has an answer) and, for `configure`, `WEI_RUNNING` (`1` when the application's unit runs, `0` when not).

**What its status means.** `0` is done. **`3` is a refusal**: the hook looked first and says no, and **nothing was changed**; the first line of its standard error is the reason (`up` fails saying it was the box that refused and why, the change log says *refused*, the machine is not marked set up, and the next `up` runs the hook again).
Any other status, or running past the timeout (the agent sends SIGTERM to the hook's process group and SIGKILL ten seconds later), is a failure: `up` fails with the status, and the next `up` runs the hook again. What a hook prints is the output of the `up`. The agent and the daemon both take the machine's secrets (the entry's credential files that hold the password) out of every line before it is shown;
this is an exact-value mask, so a hook that prints a secret in another encoding (base64, upper case) is not covered. **Never print a secret.**

**A box built before this version is out of date.** The scripts used to be sent with each machine and are now in the box, so the **recipe of every service entry changed**: each service box that you built (`wei/postgres`, `wei/mariadb`, `wei/valkey`, `wei/nats`, `wei/rustfs`, `wei/seaweedfs`, `wei/k3s`) shows as out of date in `wei box outdated`, and `wei box update` (or the next `up` that needs it) builds it again.
A box that was not rebuilt has no hooks directory, and a machine made from it fails its first start saying the box has none. `wei/base` is not a service and keeps its recipe. A changed hook script is another recipe, so it makes the box out of date like any change to the build.

An old entry spelling is refused naming the new place: `first_boot` is `lifecycle: {hooks: {first_start: {script: first-start.sh}}}`, `service.unit` is `lifecycle.launcher.unit`, `service.ready` is `lifecycle.ready` and `service.data` is `lifecycle.data`.

### The first start

The `first_start` hook runs **once per machine**, as root, after the machine has started and the credentials are in it, and
**before** the provisioners of the Vagrantfile (so a provisioner may use the service). Its output is the output of the `up`. It makes the
server's own data (for PostgreSQL the cluster, the user and the database), writes the settings that need the password, and starts
the server; the box has the server installed and stopped. The guest agent keeps a mark that the first start is done, so a restart
of the machine, a second `up` and a `reload` do not run it again; one that failed or refused is run again by the next `up`. An agent that is too old to do
this (it has no `lifecycle/1`; `wei agent list` shows the version) makes `up` of a service machine fail **before** anything is made of the service, saying to update the
agent (`wei agent update`, or leave `agent_auto_update` on): a service machine with no credentials and an unstarted server would only look as if it worked. This also covers a box with parameters: an agent from before `lifecycle/1` would have run the script without
the parameters directory, so it is refused too.

### Changing an answer later

What `up` does for a parameter whose answer in the Vagrantfile differs from the machine's depends on its `apply:` (an entry says it for each parameter; `wei box catalog show NAME` shows it):

| `apply` | What `up` does |
|---|---|
| `refuse` (the default, and always the password) | Refuses the whole `up` before anything is written, naming every such parameter with both values. Destroy the machine and make it again. |
| `none` | Writes the new answer into the machine's parameters volume. Nothing runs. |
| `configure` | Writes it, then runs the box's `configure` hook once for all the names that changed (`WEI_CHANGED`). The change takes effect by itself, with **no restart** of the application. The entry must have a `configure` hook. |
| `restart` | As `configure`, and the application keeps running with the old value until it is restarted: the machine says **restart pending** for the parameter. The entry must have a `configure` hook or a launcher unit. |

- **The application is never restarted unasked.** `wei up` on a terminal asks `Restart the application on NAME now? [y/N]`; `wei up --restart-app` restarts it without asking, `--no-restart-app` neither asks nor restarts.
  With no terminal (a script, CI) it does not restart: the files and the configure step are applied, `up` prints `Restart pending` and exits `0`. `wei app status` shows what waits, `wei app restart NAME` restarts the application of a
  machine now (and waits until it answers; the unit's `restart_timeout` is how long). The one exception is a machine that was **halted**: its next `up` starts it, runs the configure step and restarts the application without a question,
  because the machine has just been started.
- **A pending restart is decided by the guest agent**, from the parameter files and the start of the launcher unit, not by the daemon: a restart by anyone (`systemctl restart`, a crash and the unit's own restart, a reboot) clears it. Only the
  names of the parameters reach the daemon.
- **The configure step may refuse.** A hook that ends with status `3` says nothing was changed: `up` fails saying the box refused and why, and the old answers are put back in the files and the machine's record. One that fails any other way leaves the new
  answers (the files hold them) and the next `up` runs the step again. A restart that fails is **not rolled back**: the application may be down; the message says so, the answers stay, and you change the answer back and run `up`, or restore a snapshot.
- **At the first start** the configure step runs **before** the first start, with every answer in `WEI_CHANGED`, so one script puts the answers into the application's files for the first start and for every change after it.
- **Needs a guest agent with `lifecycle-apply/1`** (`wei agent update`); an older one makes an `up` that changes a `configure` or `restart` answer fail naming the parameter before anything is changed. A Windows machine has no hooks and refuses such a change.

`wei/valkey` has one such parameter, `databases` (how many logical databases the server has, 1 to 9999, default 16, `apply: restart`: the server reads it only when it starts). The configure step writes it into `/etc/valkey/wei-settings.conf`, which the server's configuration includes:

```ruby
m.vm.provider :incus do |i|
  i.parameter "databases", "32"
end
```

`wei up` then prints `Restart pending` for `databases` and the server keeps its 16 until `wei app restart cache` (or `wei up --restart-app`).

### What the machine says

`wei status` and the machine's page show the service: `starting` (the first start has not finished, or the server does not listen yet), `ready`,
`failed` (its unit failed) or `unknown` (the machine is not running, or the agent has not said yet). The state comes from the guest agent, which looks at the listening
sockets of the machine every 5 seconds (that costs the server nothing, and its log has nothing about it) and asks the server itself
only while it listens and has not answered yet: `pg_isready` for PostgreSQL, `valkey-cli ping` with the password from the volume for Valkey,
the monitoring port's `/healthz` for NATS, `mariadb-admin ping` over the socket for MariaDB, `/health` of the S3 port for RustFS and SeaweedFS, and the API server's `/readyz` for k3s. Measured on a real Incus, none of these made a line in the server's log. A state that changed is a line
of the [change log](configuration.md#the-change-log) of kind `service` (`ready`, `not_ready`, `failed`), made by the machine; a line says the state and no
text of the guest's. The guest is not trusted: its report is checked by the daemon (the state must be one of the three, the text is cut and cleaned) and a guest
that reports more than a few dozen times a minute is not listened to for two minutes.

### The entries

| Entry | Versions | Installs from | Parameters (besides `password`) | The machines reach it at |
|---|---|---|---|---|
| `wei/postgres` | 19, 18, 17 (default), 16, 15: the versions the PostgreSQL project supports (its versioning page, checked 2026-12-25) and its repository has for Debian 13 on both architectures. `wei/postgres` is 17, the version that Debian 13 ships as its own `postgresql`; ask for another with `wei/postgres-19` | `apt.postgresql.org`, with the repository's key pinned by its fingerprint (`B97B 0AFC AA1A 47F0 44F2 44A0 7FCC 7D46 ACCC 4CF8`, checked by the build) | `database` (default `app`), `user` (default `app`) | port 5432, `postgres://USER@HOST:5432/DATABASE`; the server listens on all interfaces and lets the machines of the environment's network in with `scram-sha-256` |
| `wei/mariadb` | 11.8: Debian 13's own series (a long-term one that the project maintains until 2028-06-04), with Debian's security fixes | Debian 13's packages (`mariadb-server`, `mariadb-client`), no repository of the project or of Oracle | `database` (default `app`), `user` (default `app`) | port 3306, `mysql://USER@HOST:3306/DATABASE`; the server listens on all interfaces, and the user's account is for the machine's network and for the machine itself (the administrator's account is for the machine's own root only) |
| `wei/valkey` | 8.1 | Debian 13's packages (`valkey-server`, `valkey-tools`) | none | port 6379, `redis://HOST:6379/0`, with the password (`requirepass`) |
| `wei/nats` | 2.15.4 | the project's release binary, pinned with the SHA-256 that the release publishes (`SHA256SUMS`), for amd64 and arm64 | `user` (default `app`) | port 4222, `nats://USER@HOST:4222`; JetStream is on, its streams are in `/var/lib/nats`; the monitoring port is for the machine itself |
| `wei/rustfs` | 1.1.0 (preview) | the project's release (the static `musl` build, a zip pinned with the SHA-256 in the release's `SHA256SUMS`), plus Debian's `unzip` to open it (Apache License 2.0) | `access_key` (default `app`) | S3 on port 9000, `http://HOST:9000`; the console is on 9001. The **secret key is the password**. Objects are in `/var/lib/rustfs` |
| `wei/seaweedfs` | 4.59 | the project's release (`linux_amd64.tar.gz`, `linux_arm64.tar.gz`, pinned with the SHA-256 that GitHub shows for each file; Apache License 2.0) | `access_key` (default `app`) | S3 on port 8333, `http://HOST:8333`. The **secret key is the password**. Only that port is on the network: the master, the volume server, the filer and the gRPC ports listen on the machine's loopback, because none of them has a password unless the project's `security.toml` is set up. Objects are in `/var/lib/seaweedfs` |
| `wei/k3s` | 1.37.4 (Kubernetes 1.37, maintained until 2027-10-28) | the project's release binary and the images of its add-ons (`k3s-airgap-images`), pinned with the SHA-256 that the release publishes (`sha256sum-ARCH.txt`; Apache License 2.0) | `kubeconfig_mode` (default `0600`), `kubeconfig_group` (default `root`) | API on port 6443, `https://HOST:6443`; see [k3s](#k3s-kubernetes-in-a-container) |

The credentials of the S3 entries are the files `access_key`, `secret_key` (the same text as `password`), `endpoint`, `host`, `port`, `region` (`us-east-1`) and `url`
(`http://ACCESS:SECRET@HOST:PORT`), so a program takes them from `/srv/secrets/NAME` as it would from the environment of an AWS client. The client of
the project's own tests is `curl --aws-sigv4 aws:amz:us-east-1:s3 --user "$(cat access_key):$(cat secret_key)" "$(cat endpoint)/bucket"`.

PostgreSQL 18 and 19 make their cluster with data checksums on (the project's own default since 18; 17, 16 and 15 have them off). The versions are the ones that the projects support at the time of writing; an entry that the project stops supporting is taken out. A parameter is checked
against the entry's pattern when the environment is stored, and a name that the entry does not have is refused with the parameter named. The parameters are read at the machine's first start only: `up` refuses another value for a machine that exists, naming the parameter, and the way to change one is to destroy the machine and make it again (see [the parameters](#the-parameters)):

```
Vagrantfile:5: i.parameter "colour": wei/postgres has no parameter "colour" (it has: password, database, user)
```

Each entry lists the destinations its build may reach (`wei box catalog show postgres`): Debian's packages for MariaDB and Valkey (and `unzip`
for RustFS), `apt.postgresql.org` and `www.postgresql.org` (the repository's key) for PostgreSQL, and `github.com` and `release-assets.githubusercontent.com`
for the entries that come from a release (NATS, RustFS, SeaweedFS, k3s; SeaweedFS and k3s name nothing else). A test fetches only what is listed and checks that
each destination was used.

### k3s: Kubernetes in a container

`wei/k3s` is a one-node Kubernetes (k3s, with its server and its agent in one process) in an **unprivileged container**, never a privileged
one and never a virtual machine unless that is asked for with a VM entry of your own. It gets there by three things:

- **Nesting, by name.** The entry says `grants: [nesting]`: a setting the daemon knows by that name and applies (`security.nesting=true` on the machine's
  container). It is not the raw `incus_config` of a machine, which the daemon holds until a person allows it ([vagrant-compat.md](vagrant-compat.md#incus-options-incus_config)); a machine of the entry that sets `security.nesting` to
  anything but `true`, or `security.privileged`, is refused naming the field (`/machines/N/incus_config/security.nesting`). An entry that asks for another
  name, or one that a virtual machine entry could not use, is refused when it is loaded. `wei box catalog show k3s` says what an entry asks for.
- **The kubelet in a user namespace.** The first start writes k3s's settings with `kubelet-arg: feature-gates=KubeletInUserNamespace=true` (the setting of k3s's own
  rootless mode), the `native` snapshotter for containerd (it copies layers and mounts no overlay, which an unprivileged container may not), and
  `conntrack-max-per-core=0` for the proxy (which may not write `nf_conntrack_max`). `/dev/kmsg`, which the kubelet reads and the container does not have, is a link to `/dev/console` made at every start.
- **The images of the add-ons are in the box** (CoreDNS, the metrics server, Traefik, the local-path provisioner, the pause image and busybox), so the cluster is ready
  with no registry; a pod of your own pulls what it names through the machine's own network.

A first start does what the credentials volume cannot know in advance: the **kubeconfig** is made by k3s when it runs, so the first start **publishes** it: the guest
agent returns the file to the daemon, which checks it (only the names the entry lists, UTF-8 text with no control characters, 8 KiB a file) and puts it into the
credentials volume next to `token` and `server`. Its `server:` is `https://HOST:6443`, with the machine's name instead of `127.0.0.1`, and the certificate of
the API server names the machine too. Another machine that is a member of the volume runs `kubectl --kubeconfig /srv/secrets/kube/kubeconfig get nodes`.
An agent from before `lifecycle/1` (which has what `service-publish/1` was) is refused for every service, saying to update the agent.

What the container needs of the computer: the **cpuset** controller in the cgroup that Incus makes the container in (k3s refuses to start without it: `failed to find cpuset cgroup (v2)`).
A machine whose systemd gives a user session only `cpu memory pids`, which is what a rootless Podman gets, doesn't have it: run the daemon as a service (root), or give the user the controller.
The test `catalog_service_k3s` skips with that reason where it is missing.

#### Who may read the kubeconfig in the machine

k3s writes the cluster administrator's kubeconfig, `/etc/rancher/k3s/k3s.yaml`, every time it starts, owned by root and closed (`0600`).
Two parameters of the entry are k3s's own `write-kubeconfig-mode` and `write-kubeconfig-group` ([k3s server options](https://docs.k3s.io/cli/server)),
written into the machine's k3s settings at its first start, so that a user of the machine, not only root, can run `kubectl`:

| Parameter | Default | Allowed |
|---|---|---|
| `kubeconfig_mode` | `0600` | `0400`, `0440`, `0444`, `0600`, `0640`, `0644` (and the other modes in which the owner reads, and the group and others read or have nothing: `^0?[46][04][04]$`). A mode in which the group or others may **write or execute** is refused. |
| `kubeconfig_group` | `root` | the name of a group that exists in the machine when it first starts (`^[a-z_][a-z0-9_-]{0,31}$`), such as `vagrant` or `adm` |

The file is the administrator's own credential for the cluster, so the entry is careful with it: nobody but root may change it, and the default is the closed
one. A mode that lets everyone read it (`0644`, the mode that k3s's documentation shows) is allowed, because the machine is yours and so are its other users; know that
every account in the machine (and every program that runs as one) is then a cluster administrator. `0640` with a group is the narrower way:

```ruby
Vagrant.configure("2") do |config|
  config.vm.define "kube" do |m|
    m.vm.box = "wei/k3s"
    m.vm.provider :incus do |i|
      i.parameter "kubeconfig_mode", "0640"
      i.parameter "kubeconfig_group", "adm"       # a group that the machine has; the group's members run kubectl
    end
    m.vm.provision "shell", inline: "usermod -aG adm vagrant"
  end
end
```

After `wei up`, `wei ssh kube -c "k3s kubectl --kubeconfig /etc/rancher/k3s/k3s.yaml get nodes"` works for the `vagrant` user (a new login is needed to
see the new group; `k3s kubectl` reads the file given by `--kubeconfig`, or by `KUBECONFIG`). A group of your own user (`vagrant`) also works where the machine has one when it first starts; the first start does not wait for the SSH user's account. The group is **not made**: one that the machine does not have makes the first start refuse (status 3: nothing was changed), before
k3s starts, saying `parameters/kubeconfig_group`, and nothing is half set up (take a group the image has, or one of a box of your own).

Both are `apply: configure`, so they can be **changed later**: `wei up` with another mode or group runs the entry's configure step in the running machine, which checks them again, rewrites the two keys of k3s's settings (atomically, `0600`),
and sets the mode and group of `/etc/rancher/k3s/k3s.yaml` itself, **without restarting k3s** (k3s writes the file with the same values at its next start). A group that the machine does not have is refused by the step (status 3: nothing was
changed): `up` fails naming `parameters/kubeconfig_group`, and the file, the settings and the answers are as they were. The answers are files of the machine's parameters volume (`/mnt/volumes/NAME-parameters/kubeconfig_mode`,
read by both scripts as `$WEI_PARAMETERS_DIR`), no longer files of the credentials volume.
The copy of the kubeconfig in the credentials volume (`/srv/secrets/NAME/kubeconfig`, for the other machines) is not affected: it stays readable by its members only.

Where the controller is there (a WSL distribution with Incus as root, `cpuset cpu io memory hugetlb pids rdma`), the cluster runs: the node is `Ready`, CoreDNS and the add-ons run, and a pod of your own
runs and answers `kubectl exec` and `kubectl logs`. Two things to expect on a first start: the `native` snapshotter copies every image's layers, so CoreDNS and the metrics server may show
`CreateContainerError` for the first minute or two (the kubelet retries; they become Ready by themselves), and a machine is `starting` for a minute after every start while the cluster comes back (a pod that
was running is started again by the kubelet).

## Your own entries

The daemon also reads the entries in **`/etc/wei/catalogs/`** (an administrator's directory: the `--catalog-dir` of `weid serve`), one per file or folder, in **the same
format and by the same strict loader** as the built-in ones: a file `NAME.yaml` for an entry whose scripts are inline, or a folder `NAME/` with `entry.yaml` and
the scripts it names (`script: build.sh`, and a service's hook scripts, which only a folder can have). There is no top-level catalog file. The built-in entries are the examples (`internal/catalog/entries/` in the source; `wei box catalog show NAME`
shows one).

- **The name is `catalog/NAME`.** `wei/` is reserved for the entries that come with the program, so an entry of the directory can never stand in for one of them and
  a name means the same on every computer; `catalog/NAME` is its box (`config.vm.box = "catalog/shop"`), built and kept like any other (`wei box catalog build catalog/shop`). The `name:`
  inside the file is `NAME` alone (the prefix is made by the daemon), and it must be the file's or folder's name. An entry may have the name of a built-in one (`catalog/postgres` and `wei/postgres` are
  two entries). A person's own `wei box add catalog/x` is refused, as it is for `wei/`.
- **`wei box catalog list` shows the source** of each entry (`built-in`, or the directory) and, below the list, the entries that were **left out**, each with the file
  and the field: `/etc/wei/catalogs/typo.yaml /egres: unknown field (known: arch, base, ...)`. A broken entry never stops the others, and never the daemon. The same list is `GET /box-catalog/problems`, and the daemon's log has a `WARN` line for each.
- **It is read once, when the daemon starts.** A change is read by a restart (`systemctl restart weid`); there is no reload. An entry that was built stays a box when its file is removed (`wei box remove`).
- `suggested_plugins:` is the one field that names something outside the catalog: the plugins that [the box suggests](#suggested-plugins).
- The same rules apply as for the built-in entries: the build reaches only the `egress` the entry lists, a download is pinned with its SHA-256, `grants` is a name from a short list, and an
  option is checked against its pattern. What an administrator's file may not do is exactly what a built-in one may not do. The entry runs as root in a build machine that has no network of its own, and
  its scripts are the administrator's: the directory is as trusted as `/etc/wei/` is.

## Suggested plugins

A box can **suggest plugins**: the built-in [plugins](plugins.md) that usually go with it. A suggestion turns nothing on. When you launch a machine from the box the launch dialog opens
with the suggested plugins already ticked and its **Plugins** group open, each showing what it may do and the permissions it requires, and the button says **Accept and launch**; you can untick any of
them, and only what is ticked is sent (see [Turning one on as the machine is made](plugins.md#turning-one-on-as-the-machine-is-made)).

- **An entry may suggest.** `suggested_plugins: [certs]` in an entry's file (built-in or your own) names up to 8 plugins, each once. The loader checks only that a name is a plugin's name; a
  plugin this daemon doesn't ship is shown as *unavailable* in the dialog and left out of the launch. No entry that comes with the program suggests any in this version.
- **You may suggest for any box.** **Add a box** in the web UI has a closed **Suggested plugins** group, `wei box add NAME --suggest-plugin certs --suggest-plugin gossip` does the same, and a box's page (or
  `wei box plugins NAME --suggest certs`, `--clear` for none) changes the list later. What you say replaces the entry's list for a box of the catalog; an empty list says "none, even where the entry suggests".
  The daemon keeps it for the box's name (every version and type of it) and forgets it when the last box of that name is removed. Only built-in plugins can be suggested, and a name the daemon doesn't ship is refused
  naming `/suggested_plugins/N`.
- **A machine that is made another way is not affected.** `wei up` and a Vagrantfile's `config.wei.plugins` work as before; a box's suggestions are for the launch dialog.
- **A box you make from a machine suggests what its environment has on.** **Make a box...** and **Package as a box...** in the web UI tick the
  built-in plugins that are on in the environment (and let you untick or add), and `wei package` does the same unless you say `--suggest-plugin NAME` or `--no-suggest-plugins`
  ([cli.md](cli.md#package)). A plugin you installed as a package is not suggested.

## What it does not do yet

The web UI does not ask the image server whether a built box's base image has moved (the API's `check_base`, which `wei box outdated` uses): the **out of date** mark in it is the recipe's alone. It can't edit or reload a team entry either. A new version of an entry is a new version of the program (a
recipe pins the exact release it installs), and the entries of your own directory have no signature: they are as trusted as the files in `/etc/wei/`. k3s runs one node
(no cluster of several machines) and needs the cpuset controller of the cgroup (see above).
