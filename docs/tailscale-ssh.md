# Tailscale: SSH and SFTP

Reaching a machine with SSH, SFTP and scp through its device. Read the [overview](tailscale.md) first. To open the **web UI** from your tailnet, which is another matter, see [Through your tailnet](configuration.md#through-your-tailnet).

## SSH and SFTP

With `--ssh` the device answers on its port 22 with an SSH server of the program's own, **in place of the machine's own sshd**: the
machine's sshd cannot be reached on port 22 through the network while it is on. Without `--ssh` port 22 is the machine's own.

- **Who may sign in.** No password or key is asked, as with Tailscale SSH, and the network's own SSH rules (the `ssh` section of
  its policy) are **not** consulted. A device that your network's access rules let reach port 22 of this device gets a session. Write
  the rule for the port, with the tag of the key. Each session is tied to the device that opened it (a device the network cannot
  name is refused) and logged, with the user name and the device, in the program's log.
- **As which user.** Sessions run as the machine's normal user (the one the guest agent names for the machine), with that user's login shell. Any other user name is refused: `user "root" is not allowed on web-shop; allowed: ubuntu`.
  Connect as that user, `ssh ubuntu@web-shop`, or with no name.
- **What works.** Shells and single commands, with their exit status, separate error output, window sizes and signals. **SFTP and
  `scp`** (OpenSSH's scp uses SFTP): files go in and out as that user, binary files unchanged. They run the machine's own
  `sftp-server`, from the first of `/usr/lib/openssh/sftp-server`, `/usr/libexec/openssh/sftp-server`, `/usr/lib/ssh/sftp-server`,
  `/usr/libexec/sftp-server`, `/usr/lib/sftp-server`. A machine without one answers `SFTP is not available on this machine: it has
  no sftp-server (on Debian and Ubuntu: apt install openssh-sftp-server)` and the transfer ends with status 127.
- **What does not.** Port forwarding (`-L`, `-R`, `-D`), agent forwarding and X11 are refused with a message. Other subsystems
  are not offered. At most 8 sessions are open on one machine; the ninth is refused.
- **Host key.** The device has its own host key, made once and kept in its folder: the same after a restart, different from the
  machine's sshd key.
- You can switch it per machine at any time (`tailnet enable --ssh`, or again without it); the device closes or opens its listener,
  and the machine and its connections are not restarted.

---

Other pages: [overview](tailscale.md), [setting it up](tailscale-setup.md), [machines on the network](tailscale-machines.md), [SSH and SFTP](tailscale-ssh.md), [from the web UI](tailscale-web.md), [the `tailnet` command](tailscale-cli.md), [the API](tailscale-api.md), [troubleshooting, limits and security](tailscale-troubleshooting.md).
