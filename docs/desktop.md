# wei Desktop preview

The native Windows client connects to a running daemon through its loopback web listener. The standalone application leaves the daemon and distribution running when you close it. Keep your usual distribution launcher or terminal open.

## Connect automatically

1. Install Windows App Runtime 1.8 for your Windows 11 architecture (x64 or ARM64). Extract the matching preview archive into a directory you control.
2. Finish first-run setup and start `wei-desktop.exe`. Desktop detects `wei` and `incus-provision-dev` and uses the distribution's default account and configured loopback listener. If both are installed, it uses the one already running when exactly one is active. Otherwise it asks you to choose. Opening the app can start the distribution.
3. The overview opens when connected. **Settings → Sign out** ends the session. Choose **Connect locally** to reconnect, or relaunch the app.

The desktop requests a one-time link through the daemon socket and exchanges it in memory. Your distribution account needs socket access, normally through the `incus-admin` group. The app does not open a browser or use the clipboard for automatic connections.

### If automatic connection fails

Run `wsl --list --verbose` in PowerShell. Enter the exact **Distribution name** and choose **Connect locally**. This also works for a renamed distribution. If Desktop reports a socket error, run `systemctl status weid` inside that distribution. If Windows cannot reach the address, check that another distribution has not taken the same port.

To connect manually, run `weid ui --no-open` on the host. Expand **Use a login link** and paste the full loopback link into **Login link** and select **Sign in** within one minute. Keep the link private and clear it from your clipboard. See [web access](web-ui.md) for listener settings.

## Manage machines

The navigation pane shows the running and total machine counts for each environment. **Overview** groups machines by environment and shows host resources and the last half hour of CPU, memory, network and disk activity when available. A dash means the figure is unavailable. Use the menu button to show navigation in a narrow window.

Choose a machine’s state for power commands, or **More** for provisioning and destruction. Environment headers apply commands across eligible machines. Review the listed targets before confirming a command. To destroy machines from an environment page, type the exact environment name, even if only one machine is eligible. **Activity** filters recent operations by environment and status and lets you select one to follow its output or request cancellation. Closing the app leaves operations running.

Use **Boxes** to add or launch an image. Use the CLI for Vagrantfile projects. Choose **View snapshots** for an environment or **Snapshots** on a machine. Refresh the list after an operation. Restoring a snapshot discards later changes.

On a machine, choose **Show Usage** under **Overview** or open **Telemetry** or **Logs** to request details. In small windows, use the **Section** list to switch views. Logs can contain secrets. Use **Hide and clear** when done.

## Optional guest terminal

The terminal is built into Desktop. Open **Terminal** and choose **New guest terminal** on a running machine, then **Connect**. Closing a window detaches you. To return, choose **Show saved sessions** or **Refresh sessions**, then **Attach** and **Connect**. Desktop and the web UI share the same [kept shells](web-terminal.md). Other viewers can see the output and type commands. **End session** stops the shell for everyone. Use Ctrl+Shift+C to copy selected text and Ctrl+Shift+V to paste a single line. Use Shift+PgUp and Shift+PgDn for scrollback.

## Native screen preview

Open the machine’s **Screen** section. On a running container, choose **Open guest desktop**. On a VM, choose **Open VM console**. Select **Connect** in the new window and click the picture to direct input to the guest. Resizing the window scales the picture. Closing it releases the connection. Desktop leaves other viewers in control when a screen is busy.

Desktop uses GPU acceleration when available. If you see display glitches, close Desktop and run these commands in PowerShell from the folder containing the executable to use the bitmap renderer for this launch.

```powershell
$env:WEI_DESKTOP_RENDERER = 'bitmap'
try { .\wei-desktop.exe } finally { Remove-Item Env:WEI_DESKTOP_RENDERER }
```

Choose **Browse guest desktop apps** on a container to search for programs and open one in the guest. The console has a **Send Ctrl+Alt+Del** button for sign-in.

The preview sends keyboard strokes with modifiers and supports pointer input and scrolling. For held keys, audio, clipboard sharing, advanced input and viewing another client's session, use the [web screen](screens.md). Detailed historical charts, tailnet settings and AI client administration also remain in the web UI.
