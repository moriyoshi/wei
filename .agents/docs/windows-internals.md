# Windows machines: notes for the code

What users need is in [docs/windows.md](../../docs/windows.md); the design and what
each round proved are in [design/windows-guests.md](design/windows-guests.md).

- **The long connection (`mux`).** The daemon starts our agent's `mux` command with one
  `incus exec` and carries all its requests to our agent as streams over that exec's
  input and output (`internal/agent/mux`: flow control per stream, control frames
  first, bounded buffers, a ping every 5 s at each end and a lost session after 20 s of silence; for a Linux guest the daemon asks every 10 s and the guest every 14 s, so only the daemon does while it lives: `mux.PingHost`, JOURNAL.md 2026-12-31).
  `WEI_AGENT_MUX=on` in the daemon's environment uses it for every machine
  (the tests do that on Linux), `off` for none.
- **The mount tag of a synced folder.** Incus names the device of a folder
  `provision-folder-N` and gives it the mount tag `incus_` plus the name (cut to 30
  characters by a hash when longer). Incus keeps that rule inside itself, so `MountTag`
  in `internal/agent/api` copies it, and `TestMountTagIsIncusRule` reads the rule from
  the source of the Incus module we build against and fails when it changes. If you
  update Incus and that test fails, the guest would not find the folders
  (`virtiofs.exe` says that the tag has no device and `up` reports it, with the tag):
  change `MountTag`, the fake in `internal/incus/incustest` (it uses `MountTag` too)
  and the test together.
- **The terminal's pseudo console is made by the user.** The session program (SYSTEM) starts
  `wei-agent conpty-host COLS ROWS` as the machine's user (a token from
  `openIdentity`) and that helper calls `CreatePseudoConsole` and starts PowerShell on it
  (`internal/agent/guest/terminal_windows.go`, frames in `conptyframes.go`: keystrokes and resizes
  go in framed, output comes out raw, the exit status is the helper's). A pseudo console whose conhost
  belongs to SYSTEM and whose client is the user works for text but answers every
  `ReadConsoleOutput` with "Access is denied" (0x5): `Get-ComputerInfo` and `Format-List` fail. Measured
  on a real Windows Server 2025 with a small harness: SYSTEM-to-SYSTEM and user-to-user work, SYSTEM-to-user
  fails, with the filtered token, the linked token and a token with session 0 alike. The helper is in the
  job object that ends with the session's handle, so it and the shell end together.
- **The user's token is the elevated one.** `openIdentity` swaps the filtered token of a signed-in
  session for its linked token (`elevatedToken`), as an S4U logon (nobody signed in) is elevated by
  itself, so a terminal or a `privileged: false` job doesn't change rights when someone signs in.
  The desktop helper keeps the session's own token (it is the person's desktop).
- **Tests with fakes.** The daemon's reading of Windows machines without asking the
  Incus agent, and the guard that restarts the `Incus-Agent` service, are tested
  against models of the fault in `internal/agent/host` and `internal/agent/guest`,
  not on a real Windows (see the user page for what ran for real).
- **Console sign-in** (user's view: [docs/windows.md](../../docs/windows.md#console-sign-in)).
  - Agent: `PUT /v1/signin` (`internal/agent/api`: `SignInRequest`, `SignInStatus`). The decision is `applySignIn`
    in `internal/agent/guest/signin.go` over a `signInSystem` (tested on Linux with a fake, `signin_test.go`); the real
    one is `signin_windows.go`: `LogonUserW` (network, then interactive logon) to ask whether a password is the account's
    (answers that come after the password was checked, such as a disabled account or one that must change, count as "yes"),
    `NetUserSetInfo` level 1003, `LsaStorePrivateData("DefaultPassword")` and the Winlogon values `AutoAdminLogon`,
    `DefaultUserName`, `DefaultDomainName` (a `DefaultPassword` registry value is deleted: it is readable by everyone).
    The password is in the request body and in function arguments only; no message, error or reply holds it. The
    account is "initial" while it has the random password that `createLocalUser` gave it (`random_password` in the
    agent's `users.json`); the host may set the first one then. Otherwise the password may be replaced only if it is the one the host holds (`Previous`), or one
    it held before (`Earlier`: a restored snapshot), or `Reset` is set.
  - Host: `internal/engine/incusengine/signin.go`. `signInStep` runs in `setupPass` at every `up` (also when the setup is
    done), `signInExchange` is the one exchange (also used by `ResetSignIn`). The record of the state, without the
    password, is the instance key `user.wei.sign-in`; the notes carry the sentence for `changed` and `unavailable`.
    The password file is `keys/INSTANCE/console-password` (0600, folder 0700), earlier ones in `console-password.earlier`
    (three); `removeKey` deletes the folder at destroy. What the guest says back is scrubbed of the passwords before it is
    used. `Package` calls `scrubSignIn`: it starts the halted machine, has the agent switch sign-in off and give the
    account a new unknown password (`Forget`), halts it, forgets the host's copy, and only then publishes; if any step fails
    nothing is published.
  - A first `up` restarts the machine once (`restartWhy`) when sign-in turns on and `DesktopWindows` says `no_session`.
  - REST: `internal/rest/provision/signin.go` (`GET .../sign-in`, `POST .../:reset-sign-in`); an MCP token is no session on
    the web listener (`TestMCPEndpointExistsOnlyWithATokenAndOnlyForIt`), and no MCP tool names the password
    (`TestNoToolShowsAConsolePassword`). Everything the REST layer answers is `no-store`.
  - Fakes: `incustest` (`SetSignIn`, `WindowsSignIn`, `ChangeWindowsPassword`, `RestoreWindowsDisk`), `enginetest.Fake`
    (`MakeWindows`), the web mock (`/__mock/signin`).
