# The SPICE agent inside our guest agent (vdagent)

Status: built for Windows machines; Linux is a documented next step.

## Why

QEMU gives every VM of Incus a SPICE agent channel: the config has
`[chardev "qemu_spice-chardev"] backend = "spicevmc" name = "vdagent"` on a virtio serial port named
`com.redhat.spice.0`. The viewer (`internal/screen/client`, Go/wasm in a Worker) already speaks the other end: it
sends `MONITORS_CONFIG` for "Resize the machine's screen" and the clipboard messages for the Clipboard switch. The
images we use do not run `spice-vdagent`, so on a VM console both did nothing, and the page said nothing either.

## What was built

- `internal/agent/vdagent`: the guest's end of the protocol, free of any operating system. `wire.go` is framing and
  limits (VDIChunkHeader, VDAgentMessage, capabilities, monitors config); `agent.go` is the conversation, over a
  `Backend` (`SetScreen`, `ClipSeq`, `ClipRead`, `ClipWrite`). It does not import the viewer's codec on purpose: the
  tests build the host's side with the viewer's codec (`internal/screen/spice`) and read ours with it, so each checks the other.
- `internal/agent/guest/vdagent_windows.go`: the port (`\\.\Global\com.redhat.spice.0`, the vioserial driver's name for it,
  opened for overlapped I/O, because a read that waits on a synchronous handle holds up every write to it) and the start
  (`Server.startSpiceAgent`, from `serveOn`). `vdagent_backend.go` is the backend, over the session helper.
- The session helper (`wei-agent desktop-helper`, in the signed-in user's session) got two operations:
  `display` (`windesk_display.go`, with `ChangeDisplaySettingsEx` in `desktop_display_windows.go`) and `clipseq`
  (`GetClipboardSequenceNumber`). The clipboard itself is the existing one (`windesk_clipboard.go`): text only, the
  "private" formats of password managers are respected, and errors never carry text.
- Page (`web/src/screen/controller.ts`): a console on which no agent answers, and a machine that does not take the size it
  was asked for, are said in the notices. The Go/wasm client sends one more message (the resize hint, below).

## Protocol decisions

- **Capabilities we announce**: monitors config, reply, file transfer disabled (13), and clipboard by demand when the
  machine has a clipboard. Not announced: selections (Windows has one clipboard), line-end bits (the backend converts
  `\n` and `\r\n` itself), display config, audio volume, sparse monitors, positions (one monitor).
- **We announce first** (`request=1`) and answer a request with `request=0`. A viewer that connects later asks us.
- **Writes never block the reader.** The port may take nothing while no viewer is connected (the host reads only then), so
  messages go through a bounded queue and a writer goroutine; a full queue drops and logs once.
- **Sizes**: a chunk is at most 64 KiB (the protocol says 2 KiB), a message at most 1 MiB + 64; a larger message is
  skipped as it streams, never held; a protocol number other than 1, or a message that says it has more than 64 MiB,
  ends the connection and the port is opened again. A monitors config takes the first monitor, between 64 and 16384.
- **Resizes**: one worker; the last ask wins; each is answered (`VD_AGENT_REPLY`) when the viewer announced replies.
- **Clipboard from the viewer** is fetched when the viewer grabs: the machine asks for the text at once, and sets it
  (Windows' delayed rendering needs a window that owns the clipboard; the helper has none). It is taken only if we
  asked, only while the viewer's capabilities say by-demand (the viewer announces it only while the switch is on), only
  UTF-8, valid, at most 1 MiB.
- **Clipboard to the viewer**: while sharing is on, the clipboard's sequence number is read every 500 ms; a change
  (not one we made) is read, and if it is shareable text a grab goes out. The text itself goes only when the viewer
  requests it. What was on the clipboard when sharing began is not offered.
- **Standing aside**: a port that cannot be opened (another agent has it) is logged once per reason and tried again every
  30 s. The file `no-spice-agent` in the agent's state directory turns it off for a machine where the SPICE guest tools
  are wanted.
- **Never logged**: clipboard text, keys, sizes of text.

## Windows display modes

See JOURNAL (the entry on the VM console's screen size) for what the VirtIO GPU driver (`viogpudo`) takes. The helper
tests the exact size first (`CDS_TEST`), then applies it; if the driver refuses, it applies the closest size on its list
that fits in the one asked for (the smallest one there is when none fits), and the answer says which size it has.
The change is for the session only (no `CDS_UPDATEREGISTRY`).

## Linux (not done)

The channel is `/dev/virtio-ports/com.redhat.spice.0`. Resize on X11 would be an XRandR client in pure Go (a new mode
with `RRCreateMode` and `RRAddOutputMode`, as `spice-vdagent` does), the clipboard would be the X11 selection protocol
(`CLIPBOARD`, `INCR` for large texts); Wayland has no way in for a program outside the compositor, and a text console has
neither. That is more than a small piece of work and needs a graphical Linux image to test on, so our agent does not
open the port on Linux: a machine that runs `spice-vdagent` keeps it, and the page says what is true when nothing answers.

## What a real virtio-gpu Windows machine does (2026-12-20)

Tried on Windows Server 2025 with `virtio-vga`, viogpudo ("Red Hat VirtIO GPU DOD controller") and no `viogpuap`.

- QEMU (`ui/spice-display.c`, `interface_client_monitors_config`) handles the standard `MONITORS_CONFIG` itself, as a
  UI-info change of the virtio GPU, and does not forward it to the agent. Our agent saw the viewer's announcement and nothing else.
- viogpudo takes only its 19 listed modes (`EnumDisplaySettings`; 1024x768, 1280x720, 1280x800, 1920x1080, ...) plus exactly
  one custom mode: the size the host asked for last. `ChangeDisplaySettingsEx(CDS_TEST)` is the way to ask; 1111x777 was
  refused, and after the viewer asked for 820x506, 820x506 became acceptable and the previous custom size did not.
  Windows does not switch to it by itself (virtio-win's `viogpuap` normally does that; we do not require it). The EDID in the
  registry, WMI and `DisplayConfigGetDeviceInfo` do not show the custom size.
- So the viewer also sends a message of its own, `AgentMsgResizeHint` (type `0x49500005`, `u32 width, u32 height`), to an agent
  that announced capability 50. QEMU passes it on untouched. The agent applies it like a monitors config, without a reply.
  The driver learns the size a moment after the host asked, so `setDisplay` tries the exact size for up to 1.5 s before it
  chooses the closest listed one. The standard message stays: hosts that forward it (QXL, other setups) work as before.
- `fake`: `scriptspice` has `HostResizes` (the device takes the monitors config, the agent never gets it) and `ResizeHint`;
  `TestResizeOfAVirtioGPUMachineWithoutTheHintChangesNothing` and the Playwright variants `virtiogpu` / `virtiogpunohint`.

## Lesson: OVERLAPPED on a goroutine stack

The first version kept the `OVERLAPPED` of a read on the goroutine's stack. The kernel writes to it when the I/O completes;
Go moves stacks, so the host's data never arrived (the agent logged nothing after the port opened). A raw C# read proved the
port did deliver the viewer's announcement. The structure, the byte count and the event now live in a heap struct (`opState`).

## The pointer (2026-12-20)

spice-server gives a client-mode console's pointer to the agent (`VD_AGENT_MOUSE_STATE`) when `agent_mouse` is on and a vdagent
device is registered, which QEMU does when the guest opens the port; there is no capability to gate it. An agent on the channel
must therefore do the pointer, or the console's mouse is dead. `vdagent` queues states (moves of the same buttons are joined,
button changes kept) and calls `Backend.Pointer`; on Windows the pointer goes to the input process (below), not to the session helper. The fake `scriptspice`
`AgentMouse` option routes the pointer like spice-server does.

### The input process (2026-12-20)

The session helper runs with the user's token: for an administrator with UAC that is the filtered, medium-integrity token. UIPI
keeps `SendInput` from such a process from reaching an elevated window (Server Manager starts elevated at logon on a Server), a
consent prompt or the lock screen (another desktop). So the pointer is done by `wei-agent input-helper`
(`guest/input_windows.go`, `windesk_pointer.go`, `pointer_input.go`):

- **Process and token.** Started by the service with a copy of its own token (SYSTEM) whose `TokenSessionId` is set to the active
  console session (`WTSGetActiveConsoleSessionId`), `CreateProcessAsUser` on `winsta0\default`, in a kill-on-close job. It is
  started with the first pointer message, again when the console session id changes or the process dies (waiting 1 s, doubling
  to 30 s, while starts fail or it keeps dying; the count resets after an answered message), and ended with the agent. It also works
  while nobody is signed in: the console session then shows the sign-in screen (Winlogon desktop).
- **Desktop.** The process locks its goroutine to one thread, and before each message opens the input desktop (`OpenInputDesktop`),
  compares its name with the one it is on and does `SetThreadDesktop` when it differs (Default, Winlogon: lock screen, sign-in,
  UAC's secure desktop), closing the old handle after. Opening can fail while a prompt comes or goes: tried once more after 50 ms.
- **Channel.** The inherited, anonymous ends of two pipes as standard input and output (no name, no ACL to get wrong; only the
  service holds the other ends). Fixed 16-byte request (magic `WPT1`, x, y as int32, buttons), 8-byte answer (magic, status: 0, a
  Windows error number, or `0xFFFFFFFF`). A bad message (wrong magic or length, x or y outside 0-65535, a button bit that is not
  known) ends the process; the service starts a new one after the wait. The process does the pointer and nothing else.
- **Errors.** What `SendInput` or the desktop calls say comes back as the status and is logged by the agent (once for each
  text). The user helper's `pointer` operation is gone; `SecureDesktop` is no longer asked for the pointer (it also took any
  failure of `OpenInputDesktop` for a secure desktop, which is how a screen nobody had locked was reported as locked).

