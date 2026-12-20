# Getting started

This page takes you from a fresh install to a running machine, in the command line and in the web UI. It assumes the
daemon is installed and running: on Debian see [install.md](install.md), on Windows [install-wsl.md](install-wsl.md).

## 1. Get access

The daemon's socket belongs to the `incus-admin` group. Join it, then log in again:

```sh
sudo adduser YOU incus-admin
```

Check that the daemon is up:

```sh
wei version
systemctl status weid
```

## 2. Make a project

A project is a folder with a `Vagrantfile`. If you know Vagrant, this is the file you know; if you do not, the one that
`init` writes is a fine start.

```sh
mkdir hello && cd hello
wei init images:debian/13/cloud
```

The argument is the box: here an Incus image. `init` writes a `Vagrantfile` in the folder:

```ruby
Vagrant.configure("2") do |config|
  config.vm.box = "images:debian/13/cloud"
  # ... commented examples: hostname, forwarded ports, synced folders ...
  config.vm.provider "incus" do |incus|
    # incus.type = "container"   # or "vm"
    # incus.memory = 2048
  end
end
```

Machines are **containers** unless you say `incus.type = "vm"`. A virtual machine needs what Incus needs for them
([install.md](install.md#requirements)). The commented lines show the settings most projects want; the whole list of what a
Vagrantfile may say is in [vagrant-compat.md](vagrant-compat.md) and [cli.md](cli.md).

## 3. Bring it up

```sh
wei up
```

The first run fetches the image, so it takes a while. `up` creates the machine, starts it, waits until it is ready and runs
its provisioners. When it ends:

```sh
wei status         # what runs
wei ssh            # a shell in the machine
wei ssh -c 'uname -a'
wei port           # forwarded ports
```

The project's folder is shared into the machine as `/vagrant`. A machine made from an `images:` cloud image has no SSH
server; `ssh` then opens the API terminal instead ([cli.md](cli.md#ssh-and-the-api-terminal)).

## 4. Look at it in the web UI

```sh
wei ui
```

prints a one-time link and opens it if your `$BROWSER` is set. The environment you just made is listed, with its machine.
[web-ui.md](web-ui.md) walks through the pages. From the machine's page you can:

- open a **terminal** that stays when you reload the page ([web-terminal.md](web-terminal.md));
- open its **screen**, a desktop for graphical programs ([screens.md](screens.md));
- see what it **uses** ([usage.md](usage.md));
- take and restore **snapshots**.

## 5. Change it, stop it, remove it

Edit the Vagrantfile, then apply it:

```sh
wei reload          # applies the file, restarts the machine
wei provision       # runs the provisioners again
wei snapshot save before-upgrade
wei halt            # stops it, keeps it
wei destroy -f      # removes it
```

The commands are Vagrant's, with Vagrant's options and exit codes. Where they differ, [cli.md](cli.md) and
[vagrant-compat.md](vagrant-compat.md) say so.

## Without a Vagrantfile

The Vagrantfile is how you describe an environment you keep, repeat and share. For a quick single machine, one can also be launched from the web UI: **Boxes**, add a box (an Incus image name, or a download address), then
**Launch a machine**. It gets an environment of its own with the same name. See [web-ui.md](web-ui.md#boxes).

## Next

| If you want to | Read |
|---|---|
| Let an AI client such as Claude Code work in a machine | [mcp.md](mcp.md) |
| Run Windows guests | [windows.md](windows.md) |
| Change how the daemon behaves | [configuration.md](configuration.md) |
| Call the API yourself | [api-compat.md](api-compat.md) |
