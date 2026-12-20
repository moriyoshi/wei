# wei Desktop preview

The native Windows client connects to a running daemon through its loopback web listener. The standalone application leaves the daemon and distribution running when you close it. Keep your usual distribution launcher or terminal open.

## Connect automatically

1. Install Windows App Runtime 1.8 for your Windows 11 architecture (x64 or ARM64). Extract the matching preview archive into a directory you control.
2. Finish first-run setup and start `wei-desktop.exe`. Desktop detects `wei` and uses the distribution's default account and configured loopback listener. If it is not found, it asks you to enter the distribution name. Opening the app can start the distribution.
3. The overview opens when connected. **Settings → Sign out** ends the session. Choose **Connect locally** to reconnect, or relaunch the app.

The desktop requests a one-time link through the daemon socket and exchanges it in memory. Your distribution account needs socket access, normally through the `incus-admin` group. The app does not open a browser or use the clipboard for automatic connections.

### If automatic connection fails

Run `wsl --list --verbose` in PowerShell. Enter the exact **Distribution name** and choose **Connect locally**. This also works for a renamed distribution. If Desktop reports a socket error, run `systemctl status weid` inside that distribution. If Windows cannot reach the address, check that another distribution has not taken the same port.

To connect manually, run `weid ui --no-open` on the host. Expand **Use a login link** and paste the full loopback link into **Login link** and select **Sign in** within one minute. Keep the link private and clear it from your clipboard. See [web access](web-ui.md) for listener settings.

## Manage machines

The navigation pane shows the running and total machine counts for each environment. **Overview** groups machines by environment and shows host resources and the last half hour of CPU, memory, network and disk activity when available. A dash means the figure is unavailable. Use the menu button to show navigation in a narrow window.

Choose a machine’s state for power commands, or **More** for provisioning and destruction. Environment headers apply commands across eligible machines. Review the listed targets before confirming a command. To destroy machines from an environment page, type the exact environment name, even if only one machine is eligible. **Activity** lists what changed (operations, volumes, network rules) and filters by environment, kind and who made the change, and lets you select an operation to follow its output or request cancellation. Closing the app leaves operations running.

Use **Alt+Left** to go back and **F5** to refresh. In Activity, **Pause** keeps your place while the operation continues. Use **Earlier** and **Later** to read the output, then **Jump to latest** to resume. **Copy text** and **Save as…** include the retained output for the selected filter, which can contain secrets. Desktop keeps a bounded history, so older output may have been dropped.

Use **Boxes** to add or launch an image. Use the CLI for Vagrantfile projects. Choose **View snapshots** for an environment or **Snapshots** on a machine. Refresh the list after an operation. Restoring a snapshot discards later changes.

On a VM-capable host, open **Boxes** and choose **Create a Windows box…**. Select a local installation ISO to upload it to the daemon. Review the edition, disk size, driver options and licence before accepting. For a non-evaluation edition, copy the product key just before choosing **Accept terms, paste key and create box**. Clear the Windows clipboard afterward.

On a machine, choose **Show Usage** under **Overview** or open **Telemetry** or **Logs** to request details. In small windows, use the **Section** list to switch views. Logs can contain secrets. Use **Back to Logs settings and clear** when done.

## AI clients and Tailnet

Under **AI clients**, inspect connected clients and their activity or get connection instructions. Watching a session is read-only. Check who is connected before taking control.

Use **Tailnet** to check service status, manage keys and review membership. Check whether a change affects defaults, an environment or individual machines. Review the result for each machine after a batch change. Pasting a key leaves it on your clipboard. Clear it when finished.

## Choose where sessions open

Terminals, guest desktops and VM consoles open in the main window by default. Set **Open** to **In a new window** before starting a session to keep the machine page visible. Desktop remembers this choice for the rest of the app run.

To move an active session, select **Open in new window** at the top right. A terminal reattaches to the same shell. A screen briefly disconnects and reconnects in the same role. Watch-only sessions stay read-only. Use a separate window for full screen or to keep the session visible while browsing other pages.

**Back** or navigating away detaches an embedded session. The shell or guest programs keep running. Signing out disconnects both embedded and separate sessions.

## Guest terminal

The terminal is built into Desktop. Open **Terminal** and choose **New guest terminal** on a running machine. The terminal connects automatically. Choose **Detach** to leave the shell running. To return, choose **Show saved sessions** or **Refresh sessions**, then **Attach**. Desktop and the web UI share the same [kept shells](web-terminal.md). Other viewers can see the output and type commands. **End session** stops the shell for everyone. Use Ctrl+Shift+C to copy selected text and Ctrl+Shift+V to paste a single line. Use Shift+PgUp and Shift+PgDn for scrollback.

## Native screen preview

Open the machine’s **Screen** section. On a running container, choose **Open guest desktop**. On a VM, choose **Open VM console**. The viewer connects automatically. Click the picture to direct input to the guest. Resizing the window scales the picture. Choose **Disconnect** to release the connection. Press Shift+Escape to return focus to the viewer controls. If an AI client holds the screen, choose **Watch without control** to observe. **Take over…** asks you to confirm before interrupting the controller.

Desktop uses GPU acceleration when available. If you see display glitches, close Desktop and run these commands in PowerShell from the folder containing the executable to use the bitmap renderer for this launch.

```powershell
$env:WEI_DESKTOP_RENDERER = 'bitmap'
try { .\wei-desktop.exe } finally { Remove-Item Env:WEI_DESKTOP_RENDERER }
```

When controlling a container desktop, you can work directly from the viewer toolbar.

- **Apps** searches installed programs. Select a result or press Enter to open the first match. An already running program comes to the front.
- **Run a command** starts a program as the guest user. Put arguments containing spaces in quotes. The viewer sends arguments directly to the guest without shell expansion.
- **Keyboard** lists guest layouts. Search by name or code and choose a result to change the layout while apps keep running.
- **Windows** lists open tasks. Select a title to switch to it. The dot marks the focused window. The × beside a title requests a close. Check the guest for a save prompt if the window stays open.
- **Sharp** keeps the picture exact. Choose **Balanced** or **Fast** to reduce video traffic on compatible desktops.
- **Guest tools → Stop desktop…** closes all guest applications after confirmation. Save your work first. Use **Disconnect** to leave programs running.

VM consoles have a **Send Ctrl+Alt+Del** button for sign-in. Use the VM’s own desktop to change its keyboard layout and manage programs.

**Performance** shows the picture size, displayed frames per second, traffic and decoding errors. **Copy** copies these figures. **Reset** starts a fresh measurement.

When you control the screen, use **Guest tools** for available sound, display and text clipboard options. Enable only the transfer directions you need.

Select the camera button to open the full-resolution guest picture in **Snipping Tool**. This also works while watching. Use **Save as** in the editor to keep a copy. Desktop uses a temporary PNG and tries to remove it after one minute or when Desktop exits. If Windows cannot open the editor, choose **Save PNG…** in the viewer to save that same picture.

Desktop sends keystrokes with modifiers, pointer motion, clicks and scrolling. For software that needs a key to stay pressed, use the [web screen](screens.md).
