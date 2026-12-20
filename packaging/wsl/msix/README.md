# Windows x64 MSIX spike

Launch wei from Start. If `wei` is missing, the
launcher offers to open the bundled image with the Windows .wsl file handler.
No is the default and leaves the machine unchanged. Yes opens the same
installer as double-clicking the image. Complete the Linux account setup,
then launch wei again. The launcher does not assume installation
succeeded or replace an existing registration. It requires WSL with .wsl file
support. Another running Incus distribution can occupy ports 8443 and 8460.

When the registration exists, the launcher starts the tray supervisor. The notification area tooltip changes from
Starting to Ready when the image's wait-ready check succeeds. Closing a
terminal or the browser leaves the session attached. Click the tray icon
and choose Quit to release it. Active machines may stop when WSL idles.
A second launch reports that the supervisor is already running.

The supervisor binds `WslIsDistributionRegistered` and `WslLaunch` in the
system `wslapi.dll` through PureGo. It runs a fixed command as the default
user and keeps the foreground session attached using an open stdin pipe. On Quit it closes
the pipe. It never changes .wslconfig, terminates a distribution, or
restarts one after an external stop. Run `launcher.exe --diagnose` for the
read-only image and distribution registration check. Windows controls the .wsl file association and may invoke `wsl.exe` for installation.
The live test uses `wsl.exe` to independently observe the running list.

## Build from WSL

Use Windows 11 x64 with Windows PowerShell interop and the Windows SDK
(MakeAppx and, for signing, SignTool). From the repository root, use a fresh
output directory for each build. The builder refuses to overwrite an MSIX.

```sh
make wsl OUT_DIR=build/msix-input
make msix OUT_DIR=build/msix-input
make msix-verify OUT_DIR=build/msix-input
```

Keep the generated `launcher-notices.txt` beside `launcher.exe` when packaging.
The second command verifies the existing image, cross-compiles the GUI
launcher, and writes an **unsigned** `wei.msix` in that directory.
The third repeats the archive checks, including SHA-256 comparisons of both
payloads. Run `test-verify.ps1` in PowerShell for synthetic corruption tests.
The MSIX logos come from `assets/logo.svg` through `scripts/logo/render.sh`.

## Optional wei Desktop preview

For local testing with the sibling Reactor checkout, build the Desktop variant
from the same verified x64 image. See [Desktop build prerequisites](../../../desktop/README.md).
The desktop module and Reactor are only needed for this variant.

```sh
make msix-desktop OUT_DIR=build/msix-input
make msix-desktop-verify OUT_DIR=build/msix-input
```

This produces `wei-desktop.msix` (0.3.0.0) with the same Wei.Spike identity
as `wei.msix` (0.2.0.0). They are alternatives for the same app. Install
Windows App Runtime 1.8 x64 on the test machine first. Packaged Reactor
uses the manifest dependency to find WinUI. The build includes the client,
its notices and the project license. Confirm redistribution rights and pin
the Reactor checkout before distributing the preview.

Start wei and choose **Open wei Desktop** from the tray once the tooltip
says Ready. Desktop performs its own local login. Closing the client leaves
the distribution attached until you choose **Quit** in the tray. The base
package has no Desktop command or Windows App Runtime dependency.

## Test signing without installing a certificate

Run `make msix-test-signing OUT_DIR=build/msix-input` from WSL after building
the unsigned spike with the default publisher. It needs OpenSSL, Python 3,
osslsigncode with APPX support (tested with 2.8), and the Windows SDK.
The test signs a temporary copy with SignTool and a disposable certificate.
It pins that certificate for verification, flips a byte in the packaged
launcher, and checks for a signature hash mismatch. It deletes the copy and
key on exit and leaves Windows trust unchanged. This tests package integrity.
Windows still needs a trusted signature to install the normal build.

## Sign a test build

From Windows PowerShell at the repository root, use an existing trusted
code-signing certificate with a private key in the current user's personal
store. Set `$thumbprint` to its thumbprint before running these commands.

```powershell
$cert = Get-Item "Cert:\CurrentUser\My\$thumbprint"
$dir = '.\build\msix-input'
.\packaging\wsl\msix\build.ps1 -Launcher "$dir\launcher.exe" `
    -Image "$dir\wei.wsl" -Output "$dir\signed.msix" `
    -Thumbprint $cert.Thumbprint -Publisher $cert.Subject -Version 0.2.0.0
```

The script verifies the signature before publishing the file. It does not
install certificates or change trust settings. The package identity
`Wei.Spike` is for development. On an isolated test machine,
install the signed package, launch it twice from Start, then upgrade with
the same publisher and a higher version. Check that the tray reports Ready and that removing the app leaves distributions intact.


## Upgrade pair and deployment test

In Windows PowerShell, build a second version with the same publisher.
This example uses the unsigned default package for read-only checks.

```powershell
$msix = '.\packaging\wsl\msix'
$dir = '.\build\msix-input'
& "$msix\build.ps1" -Launcher "$dir\launcher.exe" -Image "$dir\wei.wsl" `
    -Output "$dir\wei-0.2.1.0.msix" -Version 0.2.1.0
& "$msix\test-upgrade.ps1" -Baseline "$dir\wei.msix" `
    -Upgrade "$dir\wei-0.2.1.0.msix"
& "$msix\test-upgrade-fixtures.ps1"
```

The first test checks the spike's manifest identity, application ID, executable
and increasing version. The fixture test simulates Windows deployment, including
a failed upgrade and an existing installation.

For real deployment, use a disposable Windows account with no existing spike.
Build both versions with the same trusted signing certificate as described
above. Pass those signed files to `test-upgrade.ps1` with `-Install`.
This installs the baseline, checks Start menu registration, upgrades in place,
checks registration and package family again, then removes the test package.
It does not activate the app or start a distribution. Test interactive launch
separately. The default command never installs a package.

## Live idle test

Use a disposable, initialized distribution named `wei-test-...`
with the default idle timeout and no other clients attached. Close its
terminals and run the following from a Windows-local checkout in PowerShell
with Go available, substituting the actual name.

```powershell
$env:WEI_TEST_DISTRO = 'wei-test-example'
go test -count=1 -v -run '^TestIdleHold$' ./packaging/wsl/msix/launcher/internal/check
```

The test waits 120 seconds after readiness, checks the running list without
entering the distribution, releases the pipe and allows 60 seconds for idle
shutdown. It neither imports nor unregisters distributions. Separately check
a running container and the web UI before releasing the hold.

## Tray smoke test

On an interactive Windows desktop, close any existing wei tray
app first. From a Windows-local checkout run this in PowerShell.

```powershell
$env:WEI_TEST_TRAY = '1'
Remove-Item Env:WEI_TEST_DISTRO -ErrorAction SilentlyContinue
go test -count=1 -v -run '^TestTrayLifecycle$' ./packaging/wsl/msix/launcher
```

The test uses a simulated hold by default. To use the native API instead,
set `WEI_TEST_DISTRO` to the name of an initialized disposable
distribution starting with `wei-test-` before running Go.
The test asks the Windows shell for the icon, starts a second process to
check the mutex, sends the same WM_COMMAND as the Quit menu item and checks
that the icon disappears. It does not move the mouse or click through the
Start menu. Test signed installation and upgrade separately.
