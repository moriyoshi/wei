# USB redirection: a person's USB device inside a machine (study, 2026-12-25)

Status: **a study and plan, not decided.** Nothing is built and no code was changed. Asked for on 2026-12-25: a person plugs a USB device
into their own computer and uses it inside a machine, in the web UI, through WebUSB in the browser and SPICE's usbredir to the guest.

How to read the marks: **read** is from public documents or upstream source (listed under "Sources") and was not run. **Found in the repository**
is from this tree. Nothing here was **measured**, except that this machine's WSL kernel has `vhci-hcd` as a module. No Incus, QEMU,
browser or USB device was used; every claim about what a real Incus VM or a real browser does is therefore a claim to prove in phase 0.

## What the person gets

On a running **virtual machine** with a screen open in a Chromium-based browser: a **USB** button next to Sound in the viewer's
toolbar. **Add a device...** opens the browser's own chooser; the person picks one device; wei shows what it is (name, vendor and
product id, its interfaces, which of them cannot be passed on) and asks to confirm that **this machine** may use it. The device
then appears in the machine as if plugged into it (`lsusb`, Device Manager). Up to three at once (a limit of how Incus builds the
VM, see below). **Disconnect** (or closing the screen, stopping the machine, unplugging the device, ending the login) gives it back.
Nothing is remembered: the next time, the person chooses again.

What it is for: dev boards and probes (flashing and debugging: DFU, CMSIS-DAP, ST-Link and J-Link class vendor devices), `adb` and
`fastboot` phones, USB serial adapters, software-defined radios, 3D printers, scanners and printers, and other devices that have a
vendor-specific or application-specific interface. What it is **not** for: keyboards, mice, gamepads, security keys, webcams,
microphones, USB sticks, Bluetooth dongles (see "What can work", this is a browser rule and not ours to lift).

## What exists today, in the code (found in the repository)

- **A VM's screen is its Incus console**: `Engine.openConsole` (`internal/engine/incusengine/screens.go`) calls
  `Incus.OpenVGAConsole(name, force)` (`internal/incus/conn_console.go`, `ConsoleInstanceDynamic` with `Type: "vga"`). Incus holds one
  operation per console; each `connect` of the operation is one more connection to QEMU's SPICE unix socket, that is, one SPICE channel.
  Incus allows one console operation per machine (`screen_in_use`, `take_over`).
- **A container's desktop is ours**: `wei-agent desktop run` serves its own compositor and its own SPICE server
  (`internal/screen/spiceserver`), one `desktop connect` exec per channel. Its channels are the ones the server implements: main,
  display, inputs, cursor, playback. A desktop is for containers only; a VM has the console (`desktopRefusal`).
- **The browser** (`web/src/screen/*`): the page makes a session (`POST .../screens`), gets a `ticket`, and a Go client built to wasm,
  in a Worker (`worker.ts`), opens **one WebSocket per SPICE channel** to `screens/{id}/channel?ticket=` (`wsdial_js.go`, binary
  messages, the browser's own `Origin`; the ticket replaces the token on the web listener). The client does the SPICE link and the
  channel list of the main channel (`openChannels`, `openChannel(typ, id, connID)`), and opens the playback channel on demand
  (`SetAudio`, `RefreshAudio`: a second `ATTACH_CHANNELS`). So **the worker already has the pieces a USB channel needs**: dialing a
  channel by type and id, the connection id of the main channel, and a switch the person turns on.
- **The daemon is a bounded relay** (`internal/screensession/session.go`): it reads each channel's link message, then
  `allowedChannel` passes main, display, inputs, cursor and playback (never on a watch). The comment there says the rest (record,
  smartcard, **usbredir**, webdav, port) "would give a viewer more reach into the machine than a screen needs". The type constants
  are in `internal/screen/spice/constants.go` (`ChannelUSBRedir = 9`). Per-channel byte caps, counters and close codes (1008
  with a reason) are the pattern: the playback channel is counted and closed above 1 MiB/s. Eight channels per session, 32 sessions.
- **Who may decide** (`.agents/docs/design/ssh-agent.md`, decision 7; egress decisions): only a person (web session or Unix
  socket), never an MCP token, never the guest. The change log (`.agents/docs/design/change-log.md`) is the one record of changes.
- The Windows desktop client (`desktop/`) has a native viewer and is not looked at here.

## What the platform gives: Incus and QEMU (read)

Incus 7.7.0 (the module this repository builds against; source read from the module cache):

- **A VM already has the plumbing.** When the host's QEMU reports the `spice` feature (and the architecture is not s390x),
  `driver_qemu.go` adds `[spice]` (`unix`, `disable-ticketing`, socket `qemu.spice` in the instance's run directory) and
  `qemuUSB` (`driver_qemu_templates.go`): a `qemu-xhci` controller (`qemu_usb`, 8 USB 2 and 8 USB 3 ports, `qemuSparseUSBPorts`) and
  **three** pairs of `[chardev "qemu_spice-usbN-chardev"] backend = "spicevmc", name = "usbredir"` and
  `[device "qemu_spice-usbN"] driver = "usb-redir"`. The config test (`driver_qemu_config_test.go`, `qemu_usb`) pins the text.
  So **no `raw.qemu` is needed**: every VM that Incus gives SPICE has three usbredir channels (ids 0, 1, 2 of channel type 9) behind
  an xHCI controller. That is where "up to three devices" comes from. The same condition gives the console, so the machine
  that has a console has USB redirection. Windows guests get the same devices (the virtio-win ISO has no xHCI driver and does not need one:
  Windows has an inbox xHCI driver; **to prove in phase 0**).
- **The console socket carries all channels.** `Console("vga")` dials `qemu.spice`; "SPICE clients open one socket per channel" (a
  comment in the Incus source), which is what our client already relies on for display and playback. A usbredir channel is one more
  connection of the same console operation, so USB redirection **lives and dies with the machine's console session**: close the screen
  and the devices are gone; `incus console --type vga` by someone else holds the one console (`take_over`).
- **The QEMU side can filter.** QEMU's `usb-redir` device has a `filter` property (`hw/usb/redirect.c`, `DEFINE_PROP_STRING("filter")`:
  rules `class:vendor:product:version:allow` joined by `|`, `-1` for any; a device that matches no rule is rejected and the guest
  side sends `filter_reject`), `streams` and `debug`. It can be set per device with Incus's `raw.qemu.conf` (add `filter` to the
  section `device "qemu_spice-usb1"`; the VM must be restarted). A filter is defence in depth, not needed for phase 1.
- **Incus's own `usb` device is a different feature** (`doc/reference/devices_usb.md`): it passes a USB device **of the Incus host**
  through, with hotplug. Containers get only the `libusb` node (`/dev/bus/usb/BBB/DDD`; kernel-driver devices need `unix-char` or
  `unix-hotplug`); a VM gets the whole device through QEMU's host-device passthrough ("it vanishes from the host"). Keys: `vendorid`,
  `productid`, `serial`, `busnum`, `devnum`, `uid`, `gid`, `mode`, `required`. A restricted project blocks it by default
  (`restricted.devices.usb`). It does nothing for the person's own computer.
- **spice-server side** (`server/spicevmc.cpp`): the channel carries `SPICE_MSG_SPICEVMC_DATA` (101) both ways with the raw usbredir
  stream as body; data above 1000 bytes may use `SPICEVMC_COMPRESSED_DATA` (102, LZ4) if the client sets the capability
  `SPICE_SPICEVMC_CAP_DATA_COMPRESS_LZ4` (our client has LZ4; optional); a channel takes **one client**; a second connection is
  refused. `MAX_UNCOMPRESSED_DATA_SIZE` is 16 MiB.
- **QEMU needs `usb-redir`** compiled in (`libusbredirparser`; packaged apart on some distributions, for example Alpine's
  `qemu-hw-usb-redirect` in Incus's own installation notes). If a host's QEMU has SPICE but no usb-redir, Incus still writes the
  config and the VM fails to start; that is the host's problem and already true today.

## usbredir (read)

The protocol (`docs/usb-redirection-protocol.md`, version 0.7, 2014; the library is 0.15.x) tunnels the USB traffic of **one device**
(not a hub) over any reliable ordered byte stream. Roles: the **usb-host** owns the physical device (here: the browser); the
**usb-guest** uses it (here: QEMU's `usb-redir` device, which feeds the guest's xHCI). All integers are little endian, structs packed.

- **Packet**: `type u32, length u32, id u32` (id is u64 if both sides have `cap_64bits_ids`), then a type-specific header, then data.
  The `hello` packet is always first from both sides, always with a 32-bit id: a 64-byte version string and capability words
  (`bulk_streams`, `connect_device_version`, `filter`, `device_disconnect_ack`, `ep_info_max_packet_size`, `64bits_ids`,
  `32bits_bulk_length`, `bulk_receiving`). A capability changes a header's shape only when **both** sides have it; that is the whole
  negotiation, and a parser must keep both capability sets.
- **Control packets** (handled one at a time by the host, and "should only be sent when no data packets are pending on the
  device"): `hello`, `device_connect` (speed, class, subclass, protocol, vendor, product, bcd; sent by the host **after** `ep_info`
  and `interface_info`), `device_disconnect`, `reset`, `interface_info`, `ep_info`, `set_configuration`/`get_configuration`/
  `configuration_status`, `set_alt_setting`/`get_alt_setting`/`alt_setting_status`, `start_iso_stream`/`stop_iso_stream`/
  `iso_stream_status`, `start_interrupt_receiving`/`stop_...`/`interrupt_receiving_status`, `alloc_bulk_streams`/`free_...`/
  `bulk_streams_status`, `cancel_data_packet`, `filter_reject`, `filter_filter` (a filter string, sent after `hello`),
  `device_disconnect_ack`, `start_bulk_receiving`/`stop_...`/`bulk_receiving_status`.
- **Data packets**: `control_packet` (endpoint, request, requesttype, status, value, index, length + data), `bulk_packet`,
  `iso_packet`, `interrupt_packet`, `buffered_bulk_packet`. Statuses: success, cancelled, inval, ioerror, stall, timeout, babble.
- It is **a few thousand lines in C** (parser plus the host library on libusb), and I found **no** implementation in JavaScript,
  TypeScript or Go. The libusb project has a WebUSB backend through Emscripten and Asyncify (web.dev article), so compiling
  `usbredirhost` to wasm on top of it is conceivable; it would bring a C toolchain, Asyncify's cost and an LGPL library into a
  tree that is Go and TypeScript, and it does not remove the need to fit WebUSB's restrictions. Not recommended; noted.
- How native clients do it (spice-gtk, `remote-viewer`): the client lists devices, `usbredirhost` opens the device through libusb,
  claims every interface, and speaks to the channel; Windows clients need UsbDk. Client-side filters decide what is offered or
  auto-connected, and QEMU's `filter` is the machine's side. Limits named by the project: the number of devices is the number of
  channels; USB 3 is less tested than USB 2.

## WebUSB and the browsers (read)

- **API**: `navigator.usb.requestDevice({filters})` (**window only**, needs a transient user activation, shows the browser's chooser),
  `getDevices()` (devices this origin may already use; **also in workers**: `USB` is `Exposed=(Worker,Window)`, `WorkerNavigator.usb`
  exists), `connect`/`disconnect` events. A `USBDevice`: `open`, `selectConfiguration`, `claimInterface` (exclusive), `selectAlternateInterface`,
  `controlTransferIn/Out`, `transferIn/Out` (bulk and interrupt), `isochronousTransferIn/Out`, `clearHalt`, `reset`, `releaseInterface`,
  `close`, `forget`. The device's parsed configurations, interfaces and endpoints are available; raw descriptors are not.
- **Secure context only**; the Permissions Policy feature `usb` (default allowlist `self`). Our pages are loopback `http://`
  (a secure context) or `https` through a public URL; `.agents/docs/web-ui-security.md` already says what the Host and Origin must be. No
  `Permissions-Policy` header is set today (found: none), so the default holds.
- **Protected interface classes** (`claimInterface` and control transfers addressed to such an interface or its endpoints fail with
  `SecurityError`): Audio `0x01`, HID `0x03`, Mass Storage `0x08`, **Hub `0x09`**, Smart Card `0x0B`, Video `0x0E`, Audio/Video `0x10`,
  Wireless Controller `0xE0` (Bluetooth, RNDIS, wireless USB). The check is **per interface**: a composite device with one HID and one
  vendor interface can use the vendor one. Control transfers whose recipient is the *device* are not covered by the check in the
  specification. Chromium also keeps a **blocklist** of devices (`blocklist.txt` in the WebUSB repository: security keys, YubiKeys and
  the like, by vendor:product[:bcd]). The only exception is the Permissions Policy `usb-unrestricted`, which Chromium gives **only to
  Isolated Web Apps** (a signed, packaged app with a manifest); its explainer says plainly that WebUSB's restrictions make it
  "unsuitable for the USB redirection features" of VDI and remote desktop. Whether wei's web UI could be shipped as an Isolated Web
  App is a larger question (it is served by the daemon on a loopback or tailnet URL); **not studied**.
- **Support**: Chrome since 61, Edge since 79 (and other Chromium browsers, with the Android build); **Firefox and Safari do not
  ship it, and both vendors have a negative standards position** (caniuse; the web-features explorer). Firefox is adding Web Serial (in Nightly
  behind a preference, reported in a community thread; not confirmed in a release); WebHID: Chrome and Edge 89 only.
  A feature built on WebUSB is therefore **a Chromium feature**, hidden elsewhere with the reason said.
- **Per OS** (the specifics vary and need proving per device): on Windows a device (or a function of a composite) must be bound to
  **WinUSB**; one that Windows binds to `usbser`, a vendor serial driver or another class driver cannot be opened, and a device
  advertises WinUSB through Microsoft OS descriptors or an INF. On Linux the device node must be writable (udev rule or the
  `plugdev` group; the Chrome page says so) and a kernel driver already bound has to be taken from it (does Chromium
  detach it for `claimInterface`, and does it give it back? **not verified**; matters for FTDI, CP210x, CH34x serial adapters and for
  `usb-storage`-like drivers that are protected anyway). macOS and ChromeOS have their own rules. A device that Windows or Linux uses
  on the person's own computer (a serial adapter with a driver) may be unusable through WebUSB for that reason alone.
- **Isochronous** transfers exist in the API (`isochronousTransferIn(endpoint, packetLengths)`), but WebUSB is request/response; a
  usbredir iso stream (`start_iso_stream` with several URBs in flight) can be approximated and the devices that need it (audio,
  video) are the protected ones. **Iso is left out of the first phases** (the machine's side is told `ioerror`/`inval`).
- **Complements**: **Web Serial** (Chrome 89, desktop, per-port chooser; the OS driver stays in place, so it works for the serial
  adapters that WebUSB cannot take on Windows) and **WebHID** (Chrome 89; reports, not USB; FIDO keys and generic keyboards and mice
  stay blocked). Neither gives a *USB device* to a guest. Web Serial gives a *serial port*, which is the most common development need
  (see option D).

### What can work, by class (the first version)

| Device | Works? | Why |
|---|---|---|
| Vendor-specific (`0xFF`), application-specific (`0xFE`, DFU), `adb`/`fastboot`, CMSIS-DAP v2, ST-Link, J-Link, SDR dongles | **yes** | not protected; the intended case of WebUSB. Windows needs WinUSB on the device. |
| CDC (`0x02`/`0x0A`) serial, FTDI, CP210x, CH34x | **maybe** | allowed by class; opening fails when the OS has a driver bound (Windows `usbser`/vendor drivers; Linux kernel driver) |
| Printer (`0x07`), imaging (`0x06`, PTP/MTP phones), scanner | maybe | allowed by class; same driver question; the guest needs its own drivers |
| CDC-ECM/NCM network (`0x02`, subclass 6/13), vendor USB network adapters | technically yes | **but a network path around egress isolation** (see Security) |
| HID (keyboards, mice, gamepads, security keys), mass storage, audio, video, smart cards, hubs, Bluetooth/RNDIS (`0xE0`) | **no** | protected: not claimable by a normal web page, and the blocklist covers many keys |
| Composite device with a protected and an allowed interface | **partly** | only the allowed interfaces; the others are hidden from the guest (below) |

## Options

### A. Browser WebUSB, daemon WebSocket, QEMU's SPICE usbredir channel (VMs)

```
person's USB device
  -> browser (worker): WebUSB  <->  usbredir host side (state machine, descriptors, transfers)
  -> WebSocket (channel type 9, id 0..2)  [ticket, daemon: grant, limits, log]
  -> Incus console operation -> qemu.spice -> spice-server spicevmc (SPICEVMC_DATA) -> usb-redir -> qemu-xhci -> guest
```

- **Pros**: nothing in the guest (no agent, no kernel module, no privilege; any OS with an xHCI driver, Windows included); the
  plumbing exists in Incus 7.7 and in our relay; the device is shown **in the guest's own USB stack**, so its drivers do the work;
  the protocol is documented and the guest end is QEMU's (a real, widely used implementation to test against); the trust
  boundary is where we like it (what is granted is decided by a person's click in the browser, the guest is the untrusted end).
- **Cons**: VMs only; tied to the console session (one console per machine; `take_over` conflicts); Chromium only; every WebUSB limit
  above; we write the **usb-host side of usbredir** (nobody has done it for the web); latency (browser to daemon to QEMU, two
  WebSocket hops on the tailnet) hurts chatty protocols (a bulk loop with a round trip per transfer: `adb` is fine, bit-banged
  JTAG with thousands of tiny transfers is slow); three devices; no isochronous.

### B. USB/IP into the guest through the agent (VMs, maybe containers)

The kernel's USB/IP (`vhci-hcd` in the guest) with the daemon playing the USB/IP server: the agent makes a socket pair, writes
`port sockfd devid speed` to `/sys/devices/platform/vhci_hcd.0/attach` (**root only**, `DEVICE_ATTR_WO`; the socket must be
`SOCK_STREAM`, so a Unix stream pair works) and carries the stream to the daemon over its mux; the daemon translates USB/IP URBs
(`CMD_SUBMIT`/`RET_SUBMIT`/`CMD_UNLINK`, big endian, 48-byte headers) to the browser's WebUSB.

- **Pros**: independent of SPICE and of the console session (a machine without a screen works); no three-device limit (a vhci has 8
  ports a controller by default, `CONFIG_USBIP_VHCI_HC_PORTS`); Linux guests in any Incus VM, and a VM the person never opened a
  console of; the daemon can hold the session itself.
- **Cons**: the guest needs `vhci-hcd` (a module: Debian and Ubuntu kernels have it, cloud and minimal kernels may not; this
  machine's WSL kernel has `CONFIG_USBIP_VHCI_HCD=m`); the agent must be root and the guest kernel parses a descriptor stream
  that the browser made (in a VM that is the guest's own kernel, which is fine, but it is **new guest-side code and privilege**); there is
  **no equivalent for Windows guests** that we could ship (a third-party signed driver); and it adds a *second* protocol to
  translate (URBs, not usbredir's, with the same WebUSB limits). The WebUSB limits are the same as in A. Only worth it for guests
  where SPICE is not available (NetBSD, a host QEMU without SPICE).
- **Containers**: the kernel is the host's. A container cannot attach a vhci port (`/sys` is read-only to it; the file is root-only
  and the controller is the *host's*), and a new device would appear in the host's USB tree, not in the container's `/dev`.
  Only `weid` (root on the host) could attach it; then Incus's `usb` device (libusb node) or `unix-char` would hand it to the
  container. See C, and the security cost below.

### C. Incus `usb` device passthrough for devices on the Incus host itself (a separate, simpler feature)

`POST .../machines/{m}/usb` with a host device (listed from Incus's resources: `usb.devices`) adds an Incus `usb` device to the
instance (VM: whole device, container: libusb node), removes it the same way, and logs it. The daemon is root and the instance is ours.

- **Pros**: small (no protocol work, no browser); works for **containers and VMs** and for **every class and speed** (a VM gets
  the whole device, protected classes included, isochronous included); for people who run wei on a machine with the hardware (a
  lab host, a Linux laptop, a bench machine) it is the right tool. On WSL: devices that Windows attached to the WSL VM with
  `usbipd-win` (`usbipd attach --wsl`, admin once for `bind`) appear in the WSL kernel's USB tree and could then be handed to a
  machine this way, which is the escape hatch for devices WebUSB refuses (the person does the Windows-side step).
- **Cons**: it is the **host's** device, not the person's computer's (a person on another machine in the browser cannot use it); a
  container only gets libusb nodes; the device **vanishes from the host** (wei must not list or take devices the host needs:
  its own input devices, the disk it boots from, hubs, anything it did not offer; the rule "never change what we didn't create"
  makes the host-admin's explicit choice and a denylist of host-critical classes necessary); match by bus and device number, not only
  vendor and product, so another device with the same ids is never taken; restricted projects forbid it (`restricted.devices.usb`).

### D. A serial bridge (Web Serial, daemon, agent pty) for containers and VMs

Chromium's Web Serial gives the page a **serial port** (the OS driver stays bound; Windows `usbser` and vendor drivers work). The
bytes go to the daemon and over the agent's mux to a pty the guest agent makes (`/dev/ptmx`, pure syscalls, no libc, so the agent
stays libc-free), with a stable name (`/dev/wei/ttyUSB0`) and the control signals (DTR, RTS, break) mapped to the port's `setSignals`.
- **Pros**: works in **containers and VMs**, Linux and (agent permitting) Windows guests; no kernel module, no privilege beyond
  the agent's; no usbredir; the most common need (flashing and watching an ESP32, Arduino, STM32 or Pico; a router console).
- **Cons**: only serial; baud and line settings must be passed on (`TIOCSSERIAL`-like settings on a pty do not reach the device
  unless the agent forwards `termios` changes: needs design); tools that want USB itself (`dfu-util`, `openocd`, `adb`) do not work.
- It is also the answer to "what do containers get": **of A to D, only C and D can serve a container.**

### E. Other ideas, not pursued

- **A native helper on the person's computer** (the Windows desktop client, or a small `wei usb` command) that is a real
  `usbredirhost` on libusb/WinUSB: no browser restrictions (HID and mass storage can be passed), but then the person installs
  something and a *hostile guest can reach keyboards and disks* of the person's computer. A different risk class; the desktop
  client is the place to consider it, not the web UI.
- **WebHID bridges**: translating reports to a virtual HID device needs the device's raw report descriptor (WebHID gives parsed
  collections) and a virtual device in the guest. Not worth it.
- **`adb` over WebUSB** at the application layer (browser-side ADB libraries exist; not searched for or evaluated) with a port
  forward to the machine: the one use that many people have, without usbredir. A feature of its own.
- **Isolated Web App** shell for wei's UI to get `usb-unrestricted`: removes the protected-class limit, and with it the safety the
  limit gives (a guest gets the person's keyboard). Not recommended without a very good reason.

### Comparison

| | A: WebUSB + usbredir | B: USB/IP via agent | C: Incus `usb` | D: serial bridge |
|---|---|---|---|---|
| Whose device | person's computer | person's computer | the Incus host | person's computer |
| VM / container | VM | VM (container: host only) | both | both |
| Guest needs | an xHCI driver | `vhci-hcd`, root agent | nothing | the agent |
| Windows guest | yes | no | yes | possible |
| Classes | WebUSB's unprotected ones | the same | all | serial only |
| Browsers | Chromium | Chromium | any | Chromium (Firefox is adding it) |
| Work | large (usb-host side, UI, policy) | larger | small | medium |

## Recommendation

**A for VMs as the feature**, built in phases; **C** and **D** are separate, smaller features that answer different questions
(host devices; containers) and could come before or after. Do not build B unless SPICE is unavailable somewhere that matters.

Phases (each has to pass its tests before the next one starts):

0. **Spikes, no browser** (a few days): (a) on a real Incus VM (the dev distribution, `--target host`), list the channels in the console's
   `CHANNELS_LIST` (expect type 9, ids 0, 1, 2), open id 0 with the existing client's `openChannel`, and see QEMU's `hello`
   (version string, capabilities, whether it sends `filter_filter`); (b) answer with a hand-made host that presents a **fake
   vendor-class device** (descriptor tables in Go) and check that the guest (Debian, and a Windows box) shows it (`lsusb -v`) and
   can run a libusb echo against it; (c) check that Incus restarts, VM reboot, console `take_over` and a stopped machine end the
   channel cleanly; (d) the three-device limit; (e) Chromium's behaviour for kernel-driver-bound devices on Linux and WinUSB on
   Windows with two or three real devices (one `adb` phone, one CMSIS-DAP probe, one FTDI adapter).
   Exit: the owner sees a fake device in a VM from a Go test and a decision on the open questions.
1. **Protocol and daemon** (no browser UI): `internal/usbredir` (codec, capability negotiation, the usb-host state machine over a
   `Device` interface), golden vectors, a fuzz test; the daemon's allowance of channel type 9 behind a grant, the limits, the change
   log; the OpenAPI additions; a VM end-to-end test with the fake device. See "The protocol work".
2. **The browser**: a WebUSB adapter for `Device` (worker), the USB popover and the consent dialog, the `?usb-fake` hook, Playwright
   with a fake `navigator.usb`, the user document `docs/usb.md`; manual checks with real devices on Chrome for Linux, Windows and macOS.
3. **Policy and hardening**: isolated machines (refused unless the person says otherwise, see Security), optional QEMU filter
   through `raw.qemu.conf`, per-machine switch in the spec, the introspection listing of redirected devices (read only), the Windows desktop
   client's decision.
4. Optional: C and D as their own items.

## What it reuses, and what is new

Reused: the session, ticket and the eight-channel bound; `openChannel`, the channel list and the on-demand opening of
the playback channel (`SetAudio`) as the model for `SetUSB`; the daemon's link-message check, close codes, rate cap and counters
(`audioMaxPerSec`, `ReasonSoundRate`); `scriptspice`, the fake SPICE server, for a fake QEMU end; the change log; the person-only
decision rule; the popover pattern of the Sound switch; the Playwright harness and its mock daemon (`web/mock/screens.mjs`).

New: the usbredir codec and host state machine; a `Device` interface and its WebUSB adapter; the grant and consent; one more channel
kind for the daemon (type 9, id below the machine's slots); the popover; the guest-agnostic fake device.

### The protocol work: which end parses what

The QEMU end is the *usb-guest*; the browser is the *usb-host*. Both ends parse what the other sends, and the daemon in the middle
should **also** parse, because it is the only one of the three that is ours, trusted and always there:

- **Browser (the usb-host) must parse everything QEMU sends**: that is guest-controlled (the guest chooses every control request,
  every length, every endpoint, whether to reset or to set a configuration) and goes to a real device. It validates each request
  against what was granted and what WebUSB allows **before** calling WebUSB: endpoint belongs to a claimed interface; a control
  transfer's recipient and index match a claimed interface or the device; lengths are bounded; no more than N packets are in
  flight; `reset` and `set_configuration` follow their rules. Anything else is answered `inval` or `stall`.
- **The daemon parses the header stream in both directions** (type, length, id; capabilities from both `hello` packets so that the id
  width is known) and enforces: a packet length limit (default 1 MiB, what `cap_32bits_bulk_length` allows is far more), bytes per
  second, packets in flight, the first packet is `hello`, `device_connect` **matches the grant** (vendor, product, class, interface
  classes) and comes once (a re-plug needs a new grant), and writes the log entry. It does not interpret transfers beyond that.
  A violation closes the channel with `1008` and a reason (`usb over its rate limit`, `usb device differs from its grant`, ...).
- **Where the code lives (leaning)**: the codec and the usb-host state machine in **Go** (`internal/usbredir`, no cgo), compiled into
  the worker's wasm client (it is where SPICE linking already is) and, as the codec only, into the daemon; the `Device`
  interface is implemented in TypeScript over WebUSB (promises are natural there) and by a Go fake in tests. That keeps the part
  that needs fuzzing and test vectors in the language of the existing fuzz and test harness, and the daemon's checks share the
  parser instead of re-implementing it. The cost: every transfer crosses the Go/JS boundary (a copy each way; USB through WebUSB is a few
  MB/s, so it is fine) and Go/wasm's async story for a promise-returning `Device` (done already for the WebSocket). The alternative,
  everything in TypeScript with a raw-channel hook in the Go client, is a smaller diff for the browser but leaves the daemon's
  parser and the tests in a second language. **A decision for the owner (below).**
- **Descriptor handling the host must do**: `device_connect` needs the device's class and ids, `interface_info` and `ep_info` need the
  parsed configuration (WebUSB provides it); `GET_DESCRIPTOR` for the configuration is a control transfer that the real device
  answers with **all** interfaces, including protected ones the host cannot claim. The host must **rewrite** that reply (drop the
  protected interface blocks and any interface association descriptor that covers only them, fix `wTotalLength` and
  `bNumInterfaces`), or the guest will bind a driver (HID, `usb-storage`) to an interface that cannot answer. The same rewrite is the
  mitigation that stops a hidden HID interface from ever appearing in the guest. Test vectors: real configuration descriptors of
  composite devices.
- **Test vectors**: generate them with the C library (`usbredirparser`, built in a container, a few packet builders in a test
  program) and keep the bytes in `testdata`, so that our codec is checked against the reference, not against ourselves (the vdagent
  work did the same with the viewer's codec). QEMU itself is the interop test (phase 0 and the VM end-to-end).

## Security

The guest is untrusted; **the person's browser is trusted for what the person clicked**. A redirected device is, to the guest, a
full USB device on a bus it controls.

**What a hostile guest can do with a redirected device** (everything the device accepts over its claimed interfaces and its device-level
control endpoint): read its data; send it vendor commands; **update or replace its firmware** (DFU, a bootloader's vendor request,
a dev board in programming mode); change its configuration; reset it. The harm that outlasts the session is **BadUSB-style**: a
re-programmed device is later plugged into the person's own computer and behaves as a keyboard, a network adapter or a disk. WebUSB
cuts a part of this by its design (a device that can only act as HID is not redirectable; a hidden HID interface is dropped from
the descriptors, above), but a programmable board that the guest flashes with HID firmware is exactly the risk, and **a person who flashes
boards cannot be protected from a guest they asked to flash**. What we can do is to say it, ask each time, and not make it easy to
leave devices attached.

**Rules:**

1. **A grant is a person's act, for one device, one machine, one USB session** (the owner's answer of 2026-12-25, see the last sections; the first draft
   tied it to the screen session). The page asks the browser for the device (a user
   gesture, the browser's chooser), shows what it is and what is hidden, and asks for confirmation; only then does it `POST` a
   grant to the daemon with the device's vendor, product, class and interface list (**never the serial number** in the log or
   the grant: it is a fingerprint; it may be shown in the page). The grant makes a redirection session; its WebSocket (`usb-redirects/{id}/channel?ticket=`) is the only way in
   (as built: the daemon is the SPICE client, see "Phase 1 as built"). A grant covers **one** channel and **ends with its own session** (the
   WebSocket's end, the machine's, the login's); no
   persistence by default (a "remember for this machine" option is a later and separate decision).
2. **Only a person grants**: the web session or the Unix socket; never an MCP token, never the guest (same rule as ssh-agent
   confirmation and egress decisions, `insecureOrigin` for plain http included). WebUSB's own **user-activation requirement is a
   second, structural lock**: no script, and no AI client, can start `requestDevice` without a click in the page.
3. **Not for AI clients.** The MCP `screen` permission lets a client hold a screen; the allowance of channel type 9 is **for a person's
   session only**, never a watch, and a client's held screen (`mcpscreen.Session`, the daemon's own viewer) never opens it. No MCP
   tool lists, grants or revokes. An AI **in** the machine sees the device because it is in the machine (that is the point of the
   feature, for example flashing a board); the introspection tools may *list* what is redirected (read only, later).
4. **The change log** gets kind `usb`, actions `attach`, `detach`, `refused`, subject `vendor:product (class summary)`, `by`
   `person`, the machine, the reason for a refusal; no serial number, no descriptor strings from the device (they come from hardware
   the guest may have re-programmed: cleaned like every guest text). `Activity` shows it with the other kinds.
5. **Limits** (all in the daemon, all closing the channel with `1008` and a reason): 3 channels (the machine's slots, from the
   console's channel list, not from the guest), 1 grant per channel; packet length 1 MiB; 32 MiB/s and 2 000 packets/s a channel
   (numbers to be set by measurement in phase 0); packets in flight 64 (as built: 256, 2026-12-31: a bulk-heavy device queues more than 64 before the first answer); a `hello` within 10 seconds; the link message is the usual
   4 KiB. The browser applies its own, lower, caps on what it hands to WebUSB (control length 64 KiB, bulk 1 MiB).
6. **The guest cannot name anything on the host**: the daemon never takes a path, command or address from the usbredir stream; the
   channel id comes from the console's own channel list, the grant from the person; a descriptor is parsed as data, strings are
   cleaned before they reach a log or the page; the device's vendor and product come from the grant and must match `device_connect`.
7. **Isolation is network-only, USB is a different path.** A redirected USB network adapter (CDC-ECM/NCM, a vendor Ethernet or
   Wi-Fi adapter, a phone in tethering mode) gives an **egress-isolated machine** a network that does not pass the agent and its rules.
   (Superseded 2026-12-25: the owner said isolated machines are **not** refused by default; as built the change log says that the device
   came from the browser, and the study's blanket refusal below is not built.) So on a machine with isolation on, redirection would be **refused** by default, naming the reason and the field (`isolation`), and the
   person is told how to turn isolation off for that machine; whether the owner wants an explicit "allow USB on an isolated machine"
   is an open question. Devices that are network-class by their descriptors are refused anyway on isolated machines; vendor adapters
   cannot be recognised, hence the blanket refusal.
8. **Consent is also needed at the end of the line**: the device goes to the guest only after `device_connect`, which is sent only
   after the grant is checked; a `device_disconnect` is sent when the screen closes, the machine stops, the login ends or the person
   clicks Disconnect; `releaseInterface`/`close` on the browser side restore the device to the person's computer (a Linux kernel
   driver that Chromium detached is, to check in phase 0, re-attached).
9. **Containers**: not offered in A. C and D for containers: C puts a host device in a container, which is the **host admin's** act
   with a denylist; D carries bytes through a pty and needs nothing else. A vhci attached on the **host** for a container (B in a
   container) would let a browser-supplied descriptor stream reach the **host kernel's** USB drivers (the USB/IP kernel code has had security fixes; not
   researched here), with `weid` as root: **not recommended**.
10. **Browsers other than Chromium** show the USB button disabled with the reason ("This browser does not support WebUSB").

## API and page sketch (OpenAPI first, when it is decided)

- `ScreenInfo` (console kind) gains `usb: { available, slots, reason }`: unavailable for a container (no controller), a machine whose
  host has no SPICE, an isolated machine, a stopped machine. `ScreenRequest` gains `usb: true` (the page can do WebUSB): channel type 9
  is allowed only then.
- `POST .../screens/{id}/usb` (grant: vendor, product, class, interfaces, hidden interfaces) answers a one-time `grant`;
  `GET` lists the session's attached devices; `DELETE .../usb/{grant}` disconnects. The channel's WebSocket takes `usb_grant`.
  Close reasons are part of the contract, as for sound.
- The page: a USB popover in the viewer's toolbar (the pattern of Sound), the consent dialog (device, interfaces, "this machine will be
  able to reprogram this device", for an isolated machine the refusal), a list of attached devices with Disconnect, and the
  message "this browser cannot do WebUSB". The design system and its skill apply (switch pane, dialog, notices); `docs/usb.md` for the
  person.

## Testing strategy

1. **Codec**: golden vectors from the reference C library; round trips; a fuzz test of the decoders with the capability combinations (the
   id width and the optional header fields are the places that break); a test that the daemon's header parser and the codec agree.
2. **A fake QEMU end** in `internal/screen/scriptspice` (a usbredir channel with a scripted usb-guest: `hello`, `filter_filter`, a
   `GET_DESCRIPTOR` sequence, a bulk loop, a reset, a hostile guest sending oversized and out-of-order packets), the way the other
   QEMU behaviours (`HostResizes`, `AgentMouse`) are faked. The bug-found-on-real-Incus rule applies: a real-VM surprise gets a fake that behaves like it and a test.
3. **A fake device** (Go): a vendor-class device with one bulk-in, one bulk-out, a control endpoint, a descriptor set with a
   protected interface among them (to test the rewrite), one with only protected interfaces (refused), DFU-like, babble and stall
   behaviours.
4. **Daemon tests**: channel type 9 refused without a grant, on a watch, on a held (MCP) screen, with an id beyond the slots, with a
   `device_connect` that differs from the grant, over the limits, after the session ended; the grant is single-use; the change-log
   lines; an isolated machine's refusal. A test that greps the log and finds no serial number.
5. **Browser**: a `FakeUSB` (`?usb-fake` and `localStorage`, like `screen-painter`; not offered to the person) implementing
   `getDevices`/`requestDevice` and a `USBDevice` over the Go-side fake, available **in the worker** too (an init script does not reach
   a dedicated worker, so the worker takes the fake itself); specs for the chooser, the consent, the disconnect on unplug, the
   isolated refusal, Firefox's refusal text (user-agent override), and the axe checks. No Chromium test API for WebUSB is available
   to a normal Playwright run (the web-platform-test helper needs a special build), so the fake is ours.
6. **VM end to end** (phase 0 and after; Incus with VMs, `--target host` in the dev distribution; the existing VM scenarios are the
   model): the fake device through the real console to a Debian VM and a Windows box; `lsusb`, a libusb echo and an `ioctl` stall test; stop,
   reboot, `take_over`, three devices, a fourth refused. `usbredir`'s own host-side `usbredirserver` or test client could serve as an
   independent peer (**to check**: whether they are packaged).
7. **By hand, with real devices** (a checklist in the doc, not CI): `adb`, a CMSIS-DAP probe, an FTDI adapter, a DFU board, on Chrome
   for Linux, Windows and macOS; the Windows WinUSB case; an HID-and-vendor composite device.

## Option C as planned: the host's USB devices into machines (2026-12-25)

The owner chose C first: a person sees the USB devices of the host (on WSL, those that `usbipd-win` attached to the WSL distribution) and attaches one
to a machine, and detaches it. **Incus does the work**; wei adds a `usb` device to the instance and removes it. Every decision below that the owner
has not made is marked **proposed** and takes the conservative side; change them here, then in the code.

What Incus gives (read; the pages of the Incus documentation for the version this repository builds against, 7.7.0, and its source):

- The `usb` device type: <https://linuxcontainers.org/incus/docs/main/reference/devices_usb/> (containers: only the libusb node `/dev/bus/usb/BBB/DDD`;
  VMs: the whole device by QEMU's host passthrough, "it vanishes from the host"; hotplug for both). Keys `vendorid` and `productid` (four lower-case
  hex digits), `serial`, `busnum`, `devnum`, `uid`, `gid`, `mode`, `required` (default false), `attached`. **A `usb` device with neither `vendorid` nor
  `productid` matches every USB device**, and one device entry takes *every* device that matches all its keys (`usbIsOurDevice` in
  `internal/server/device/usb.go`): the rule below on pinning follows from that.
- The resources API: `GET /1.0/resources` (<https://linuxcontainers.org/incus/docs/main/api/#/server/server_resources_get>), the `usb` part: per
  device `bus_address`, `device_address`, `vendor_id`, `product_id`, `vendor`, `product`, `serial`, `speed` and the interfaces with `class_id`,
  `subclass_id` and the bound `driver` (`shared/api/resource.go`, `ResourcesUSBDevice`). The Go client calls it `GetServerResources`.
- WSL: <https://learn.microsoft.com/windows/wsl/connect-usb> (`usbipd bind`, then `usbipd attach --wsl`; the device then shows in the distribution's
  `/sys/bus/usb`, which is what Incus reads). Nothing in wei does the Windows side.

### Decisions (all proposed)

1. **Who attaches: a person.** The routes are for the web UI's session and the Unix socket (the command line); over plain http from another computer
   they are refused as every person-only decision is (`insecureOrigin`). An MCP token never reaches the routes (MCP is served beside the REST API and has no
   USB tool; `TestNoMCPToolMentionsUSB` checks the server's tool list), and the guest has no way to name a host device: `usb*` is on the introspection
   catalog's never-grantable list (a test) and the guest agent has no route. The host list is also person-only.
2. **A Vagrantfile may declare a wish**, `i.usb vendor: "0557", product: "2221"` (optionally `serial:`, `required:` is always false): the spec's
   `usb` list. **It counts only when the daemon says so**: `usb.spec` is `refuse` (the default) or `honor`. Under `refuse`, storing a spec with a `usb`
   entry is a 400 naming `/machines/N/usb/M`, with the way out in the text (nothing is silently ignored). Under `honor`, `up` attaches each wish (as
   `by: vagrantfile`) when the device is on the host, within the rules below, and leaves a note when it can't (device absent: the Incus device is still
   added so that it is hot-plugged when it appears; several identical devices and no `serial`: not added, said in the note; held by another machine:
   not added, said). It removes the devices it added that the spec no longer lists. A wish is not a pending request in this version (a person could
   `wei usb attach` it); that can come later like `egress.spec_rules: propose`.
3. **One device, one machine.** A second attach of a device that a machine already has is a 409 naming that machine (`usb_device_in_use`).
   A device that an Incus instance that is not a wei machine has (a `usb` device that matches it) is refused the same way, naming the instance, and is
   never changed. The match is Incus's own: all keys of the device that are set must equal the host device's.
4. **Isolated machines refuse by default.** A USB network adapter hands an isolated machine a network that bypasses egress. Attach to a machine whose
   isolation is `peers` or `alone` is a 409 `usb_isolated` naming the field (`isolation`) and the setting `usb.allow_isolated`. With the setting on,
   it is allowed and the change log says the machine is isolated. A machine that has USB devices and is isolated later (`up` with a new spec) is
   **not started** until the devices are detached (`checkBeforeStart`), with the same naming. The refusal does not depend on the device's class:
   vendor adapters can't be recognised.
5. **Detached on destroy.** Incus deletes the instance's devices with the instance; the engine writes the `detach` entries (by `daemon`, detail
   "machine destroyed") first.
6. **What survives a machine's re-creation: nothing.** The attachment is a device on the instance and a record `user.wei.usb-ID` that names the
   instance's `volatile.uuid`. `destroy` then `up` is a new instance: no attachment. A device we added whose record names another UUID (the
   instance was copied) is not shown as an attachment and is removed at the next `up`. A snapshot restore brings back what the snapshot had
   (Incus restores devices): **known gap**, the host list then shows two holders.
7. **What can't be attached** (`attachable: false` and a reason in the list, a 409 `usb_refused` with the reason on attach): a **hub** (any interface of
   class 9, and Linux's own root hubs, vendor `1d6b`); a **HID boot keyboard or mouse** (class 3, subclass 1: the host's own input devices cannot be told
   from a spare one, and a keyboard that vanishes from a host is a lock-out); a device the daemon's `usb.deny` lists; and, when `usb.allow` is not
   empty, every device it does not list. Whether a device is in use by the host (a mounted disk, the console) is **not knowable** from the resources
   API; the person is told so in the docs, and storage devices are listed with their class so that they are noticed.
8. **Pinning.** Every device we add has `vendorid` and `productid`. With a serial number, `serial` is added (it survives a re-plug). Without one, or
   when another host device has the same ids and serial, `busnum` and `devnum` are added (the same plug, and not a twin). The device is then
   never a wider match than the device the person chose. The serial number is shown to the person, kept in the instance's record, and **never**
   written to the change log or to a Vagrantfile-less log line. `required: false` always.
9. **Marking what is ours.** Device name `wei-usb-<vendorid>-<productid>-<six hex of a hash of serial or bus and device number>`
   (not `provision-`: `up` replaces every `provision-` device from the spec, and USB attachments must outlive it) and the record
   `user.wei.usb-<same suffix>` (JSON: by, time, instance uuid, vendor and product names, ids, serial, bus and device number). Devices without
   the prefix are never touched, whatever their type.
10. **The change log**: kind `usb`, actions `attach`, `detach`, `refused`; subject `vendor:product`; `by` `person` or `vagrantfile` or `daemon`; the
    machine; detail the product name (cleaned, from the host's USB database) and, for a refusal, the reason. No serial number.
11. **Containers** get the libusb node only. A device that needs a kernel driver in the machine (a serial adapter's `/dev/ttyUSB0`) is not handled by this;
    the docs say so and name Incus's `unix-char` and `unix-hotplug` devices for it. No `uid`, `gid` or `mode` are set (Incus's defaults: root, 0660).
12. **The machine's state**: attach and detach work on a stopped, running or frozen machine (hotplug is Incus's). A VM may take only so many
    hot-plugged USB devices; Incus says when it can't and its message is passed on (cleaned).
13. **State events**: the devices are in `Machine.usb`, so a change reaches open pages as the environment's usual `environment` event (the
    engine's `publishEnv` sends it when the view differs). The host's own list has no event: a page asks again when it opens and when a person presses Refresh.
14. **Daemon settings** (`usb:` in config.yaml): `enabled` (default true; false: every USB route answers 409 `usb_off`), `spec` (`refuse`, `honor`),
    `allow_isolated` (false), `allow` and `deny` (lists of `vendor:product`, `*` for either side).

### As built (2026-12-25)

Differences from the plan above, and what was learnt on the way:

- Where it lives: the API in `api/usb.go` (types, codes, the target and id grammar) and the `usb` tag of `api/openapi.yaml`; the engine part is the optional
  interface `engine.USB`, implemented by `incusengine/usb.go` (Incus) and `enginetest/usb.go` (the in-memory engine of `e2e-fake`); the refusal rules
  that both share are `internal/usbhost`; the fake Incus teaches `usb` devices and the resources API (`incustest/usb.go`); the handlers are
  `rest/provision/usb.go`; the command is `vagrantcli/cmd_usb.go`.
- A spec's `usb` entries are judged by the REST layer (`usbSpecErrors`, in `PutEnvironment`) and not by `api/validate.go`, because the verdict depends on
  the daemon's `usb.spec` and that file is shared with other work. If the engine is reached without the REST layer, `up` still carries out wishes only
  under `honor`, and takes away what a Vagrantfile attached when the daemon stops honoring.
- `up` replaces the devices of the spec by `machine.Merge`, which wipes every device named `provision-*`: that is why ours are `wei-usb-*`. A test keeps
  the device across a reload.
- Incus's own behaviour that shaped the rules (read from `internal/server/device/usb.go`): a `usb` device with no `vendorid` and no `productid` matches
  every device; one entry takes every device that matches all its set keys, so twins are pinned by bus and device number.
- The in-memory engine reads the host's devices from the JSON file named by `WEI_FAKE_USB_FILE` at every call (the scenario builtin
  `usb_fake_host` writes it), so a scenario can plug and unplug.
- The fake Incus keeps a device visible in the resources list while an instance has it. Real Incus's behaviour for a VM ("it vanishes from the host") is
  not simulated; `held_by` comes from our own records and from the instances' device lists, not from the resources list, so the result is the same.
- Not built: the web UI; a "propose" mode for a Vagrantfile's wish (like `egress.spec_rules: propose`); an event for the host's list; a check at snapshot
  restore (the two-holders gap above); a class check for a wished device that is not plugged in yet (it is added without being looked at, and the
  rules apply when the device appears: Incus passes it in then, so a hub or keyboard that is wished for by its ids is not stopped until the host
  list shows it; the `usb.deny` list is the remedy).
- Unproven: everything on a real Incus (a container's `/dev/bus/usb` node, a VM's passthrough, hotplug on a running VM) and on WSL with `usbipd-win`.

- **Serial numbers (found by the spike of the same day; supersedes decision 8).** Incus 7.7's resources API reports `serial` as empty for every device (it
  reads a sysfs file `iSerial`; the attribute is `serial`), while the `usb` device matches on the real one (it reads `serial`). So `incusengine` reads
  the serial from `/sys/bus/usb/devices/*/serial` by bus and device number (`usbhost.SysfsSerial`, `Options.USBSerial` for tests) and the fake Incus
  reproduces the empty list serial (`TestUSBSerialNumbersComeFromSysfsNotFromIncusResources`). The kernel gives a device a **new device number at every re-attach**
  (also seen with the spike's vhci device): the pin is therefore ids, plus the serial when sysfs has one, and **bus and device number only for twins** (the same
  ids and serial). A device with no serial and no twin is pinned by ids alone, and Incus hot-plugs it again after a re-plug (the spike saw it within 3 s). Not
  decided: a twin that appears *after* an ids-only attachment is passed to the same machine by Incus; the host list shows it as held, and the docs say so.
  Also from the spike: root hubs are not in Incus's list (our hub refusal is for other hubs), vendor names come only from `usb.ids`, hot-plug into a running
  container and `required: false` with the device absent were seen to work on a real Incus. Not repeated here: the e2e-podman case (kernel events inside a
  container) and VM passthrough.

### As built: the web UI (2026-12-25)

`web/src/pages/machine/UsbSection.tsx`, mock in `web/mock/usb.mjs`, tests `web/tests/usb.test.tsx` and `web/e2e/usb.spec.ts`. Where it differs from the plan below:

- **It is in the Settings tab, beside Volumes, not in the Overview.** Attach and Detach are acts on the running machine, as Mount and Unmount are, and the Overview
  only reads out what a machine is. The Overview has one read-only row, **USB** (`ov-usb`), shown only when the machine has a device, with a link to `#usb`.
- What a machine has comes from `Machine.usb` of the state stream (a device attached from the command line shows up at once); `GET .../usb` is asked only for
  `present` ("Plugged in"), and again when `usb` changes. There is no event for the host's list: the attach window asks `GET /usb` again every 3 seconds while it is open
  (and once when it opens), and the rows are reconciled by device place so that the keyboard focus and the choice survive each answer.
- The attach window lists every device, also the ones that can't be given, greyed with the daemon's `reason` (`attachable: false`) or the holder (`held_by`), so that
  a person sees why; a refusal at the press is shown in the daemon's words and the list is asked for again. Before the press the page knows two refusals and says them:
  `usb_off` (the `GET /usb` answer, shown as the daemon words it) and an isolated machine while `settings.allow_isolated` is off.
- Not built: the WSL `usbipd-win` instructions in the page (they stay in docs/usb.md), a way to choose a device by ids that the host doesn't have yet, and
  `Vagrantfile` wishes (they are the spec's, shown as "By the Vagrantfile").

### What the web UI needs (as planned)

The API is in `api/openapi.yaml` (tag `usb`). A **USB** section on a machine's page: the machine's devices (`Machine.usb`, each with Detach), a button
**Attach a device...** that opens the host's list (`GET /usb`: name, ids, speed, classes, `attachable` and its reason, the machine that holds it), and
the daemon's settings in words when a refusal came (`usb_off`, `usb_isolated`). On a machine that is isolated, the section says why attaching is
off. Nothing in the page needs WebUSB or a browser permission.

## Userland loopback devices (2026-12-25)

**Study, not decided.** The question: can a *virtual* USB device be made without `raw_gadget`/`dummy_hcd` (which this machine's kernel lacks and
which must never be given to a guest), by tricks in userland? Two uses: **(a)** a test fixture, so that option C (and A, B) can be tested
without a physical device; **(b)** a product route that brings a person's WebUSB device into a **container** (the study says the SPICE route is
VM-only).

### Facts about this machine (read with `zcat /proc/config.gz`, `lsmod`, `ls`; nothing was loaded or changed)

Kernel 6.6.87.2-microsoft-standard-WSL2. `CONFIG_USB=m`, `CONFIG_USB_XHCI_HCD=m`; **`# CONFIG_USB_GADGET is not set`** (so no `dummy_hcd`, `raw_gadget`,
FunctionFS, gadgetfs, configfs gadgets, and no usbip `vudc`); `CONFIG_USBIP_CORE=m`, **`CONFIG_USBIP_VHCI_HCD=m`** (`VHCI_HC_PORTS=8`, `VHCI_NR_HCS=1`),
`CONFIG_USBIP_HOST=m`; `CONFIG_FUSE_FS=y`, **`CONFIG_CUSE=m`**; `CONFIG_INPUT_UINPUT=m`, **`# CONFIG_UHID is not set`**, `CONFIG_HIDRAW=y`; class drivers `cdc_acm`,
`usb-storage`, `usbhid`, `usbserial` (ftdi, cp210x, pl2303), `uvc` and `usbnet` are modules. The matching `.ko` files are in `/lib/modules/6.6.87.2-...`
(`vhci-hcd.ko`, `usbip-core.ko`, `usbip-host.ko`, `cuse.ko`, `uinput.ko`, `usbcore.ko`), so `modprobe` would work; none is loaded now (`/sys/bus/usb`
does not exist yet). `/dev/cuse` and `/dev/uinput` exist, root-only (0600); there is no `/dev/uhid`. libusb 1.0.27 is installed; `umockdev` and `usbip`
are not. A custom WSL kernel (`.wslconfig`) could add the gadget options, but that is a per-person kernel build and not something wei can ask for.

### The seven routes

| # | Route | What it enables | Kernel / privilege | Guests (untrusted) | Effort | Maturity | License |
|---|---|---|---|---|---|---|---|
| 1 | **Userspace USB/IP device + host `vhci_hcd` + Incus `usb`** | fixture; **product route for containers and VMs** (any device class the host drivers or the guest's libusb handle) | host: `vhci-hcd` module (present on WSL), root to write `attach` | the guest never gets a gadget, `/dev/cuse` or `/dev/raw-gadget`; it gets one libusb node (container) or one passed-through device (VM) | small to medium | protocol is stable and documented; several userspace device libraries exist | ours (protocol) / MIT libraries |
| 2 | **umockdev** (`LD_PRELOAD`: fake sysfs, udev, `/dev`, usbdevfs ioctls) | fixture for **a libusb program run under it**; no product route | none; no root, no kernel module | not applicable (in-process, not a device) | small for replay, medium for a live fake device | 0.20.0 (2026-11); used by other projects' USB tests | LGPL-2.1+ |
| 3 | **A libusb-compatible `libusb-1.0.so` or an `LD_PRELOAD` shim of libusb calls**, RPC to the agent or the daemon | product route for **dynamically linked libusb programs in a container**, no host kernel part | none | the shim runs in the guest; the guest can bypass or replace it, so the trust boundary stays at the RPC server; needs files in the guest | large (API surface, hotplug, async transfers, per-program quirks) | prior art is 2010-era and dead | GPL-2 (prior art) |
| 4 | **CUSE emulating `/dev/bus/usb/BBB/DDD`** | in principle a libusb-open-by-fd program; **not generic libusb enumeration** | host: `cuse` module, `/dev/cuse` (root); the node appears in the host's `/dev` | giving a guest `/dev/cuse` lets it create character devices in the host's `/dev`: never | large, and the sysfs side is missing | no usbfs-over-CUSE project found | n/a |
| 5 | **A usbfs-faking `LD_PRELOAD` of our own** (`open`/`ioctl`/`read`/`poll` on `/dev/bus/usb`, plus fake sysfs) | what umockdev does, with our own live backend (the browser) | none | as route 3 | large (umockdev is already most of it) | n/a | n/a |
| 6 | **uinput** (UHID is absent) | evdev input devices only (gamepad, keyboard, mouse); WebHID would need a report-to-evdev mapping | `uinput` module, root | injects input into the **host**: never for a guest, and a keyboard is a lock-out risk | medium, niche | in-kernel, stable | n/a |
| 7 | **Web Serial + pty** (option D) | serial devices into containers and VMs, any browser with Web Serial | none | pty in the guest is the guest's own | small | already in this study | n/a |

(`raw_gadget` + `dummy_hcd`, FunctionFS, gadgetfs and usbip's `vudc` all need a UDC: kernel gadget support. They stay out on this kernel, and a
distribution kernel may have them (check with `zcat /proc/config.gz` on the target; not checked here).)

### 1. A userspace USB/IP device, `vhci_hcd` on the host, Incus `usb` (the best route found)

```
fixture or WebUSB device
  (a Go USB/IP "device side" in weid: answers CMD_SUBMIT / CMD_UNLINK with RET_SUBMIT / RET_UNLINK)
  <-- socket pair -->  host kernel vhci_hcd  (echo "port sockfd devid speed" > /sys/devices/platform/vhci_hcd.0/attach)
  -> a normal USB device on the host (usbN root hub, /dev/bus/usb/BBB/DDD, /sys/bus/usb/devices/N-P)
  -> Incus `usb` device -> container (the libusb node) or VM (QEMU usb-host, whole device)
```

- **How it works.** The USB/IP protocol is small (<https://docs.kernel.org/usb/usbip_protocol.html>: `OP_REQ_IMPORT`/`OP_REP_IMPORT` with a 312-byte
  device record, then 48-byte big-endian `CMD_SUBMIT`/`RET_SUBMIT`/`CMD_UNLINK`/`RET_UNLINK` headers). When the server is **in the same process**, the `OP_*`
  handshake is not needed: the daemon makes a socket pair, writes `port sockfd devid speed` to `attach` (write-only, root; `attach_store` in
  `vhci_sysfs.c`), and speaks the URB part on its end (the study's option B uses the same file inside a guest). `devid` is `busnum << 16 | devnum`
  and the speed is the kernel's enum. The kernel then assigns the real bus and device numbers, which the daemon reads back from sysfs
  (`/sys/devices/platform/vhci_hcd.0/usb*/`) to build the Incus `usb` device.
- **Existing userspace device libraries** (none was run here; all read as data from their READMEs and metadata):
  - Python `usbip` (PyPI 0.7.0, MIT, created 2026-07, 0 stars: very young): "your program *is* a USB device" (keyboard, serial, disk, webcam, sound, custom
    vendor interfaces with bulk endpoints), a Wireshark/pcapng option; needs only Python 3.8+. The quickest spike to see the whole chain work.
  - Rust `usbip` (jiegec, 0.8.0 of 2026-01, MIT, 552 stars): simulates HID keyboard and CDC ACM devices; its CI boots a QEMU guest with `vhci-hcd` and checks that the
    serial port and the keyboard work: **independent evidence that the vhci route is testable end to end**. API "not finalized".
  - Rust `usbip-device` (a `usb-device` crate bus; "not for production"), and Go: `sing-usbip` (cross-platform; its server side uses the kernel's `usbip-host`, so
    it exports real devices; licence not stated by the API) and `usbip-go` (Apache-2.0, pure Go, 2026-04; client = `vhci_hcd` attach, server = real devices
    through `usbip_host`). **Neither Go library emulates a device**; they would give us the attach and the wire format only. We would write the **device side**
    ourselves in Go (about the size of the protocol: a few hundred lines, plus a small descriptor builder and endpoint behaviours for the fixture).
  - `usb-vhci` (an out-of-tree kernel module with a userspace library, GPL-2, last change 2016): not used; mainline `vhci_hcd` does the same job.
  - `usbipd-win` is the Windows-side *real device* exporter that the WSL feature uses with the same `vhci_hcd`; it proves the kernel half works on this kernel family.
- **Product route for a WebUSB device (b).** The same Go device side, with the browser behind it: each `CMD_SUBMIT` becomes a WebUSB transfer (control, bulk, interrupt;
  isochronous maps to `isochronousTransferIn/Out`), `CMD_UNLINK` becomes "drop the result", and the descriptors are the device's own. This is the study's option B with the
  server moved **from the guest's agent to the daemon on the host**, and the delivery into the guest done by Incus (route C) instead of a guest kernel module. It therefore
  needs nothing in the guest, and it covers **containers and VMs alike** (a VM gets the device as QEMU's `usb-host` through xHCI, any guest OS, with no SPICE session and no
  console held; whether QEMU's host passthrough is happy with a vhci device's resets and timing is **to verify**).
  The WebUSB limits are the study's: protected classes can't be claimed, so the person's HID, mass storage, audio, video, hub and smart-card devices stay out; the same
  Chromium-only browser support; the same two-hop latency.
- **Security against an untrusted guest.** The guest cannot create devices; it can only send URBs to the one device it was given, through the container's libusb node
  or the VM's xHCI. The daemon is the mediator: it validates every URB (lengths, endpoint addresses, the control requests that the study already says must be refused or
  rewritten: `SET_CONFIGURATION`, `SET_INTERFACE`, `CLEAR_HALT`, port reset, anything on a protected interface) before WebUSB sees it, as in option B. The host-side exposure is new:
  **the host kernel parses the device's descriptors and binds drivers** to it (`cdc_acm`, `usb-storage`, `usbhid`, ...). Here the descriptors come from the person's own
  device (or from our fixture), not from the guest, so the guest does not control them; but a person who attaches a hostile or broken device to their own machine can now
  expose the *host's* USB stack, which WebUSB option A (QEMU's usbredir in the VM) never did.
- **Stopping host drivers from binding** (what was read, not tried):
  - `usbcore` lets root write `0` to `/sys/bus/usb/devices/usbX/authorized_default` (per root hub, so only the `vhci_hcd` hub; set **before** the attach). But an
    unauthorized device is not configured and usbfs can't use it, so it is only half an answer (the daemon, root, could authorize it later, which binds the drivers again).
  - `interface_authorized_default=0` stops drivers from binding to interfaces, **but `devio.c` also refuses a usbfs claim of an unauthorized interface** (`if (!iface->authorized)`), so
    libusb in the guest could not claim it either.
  - What is left: a vendor-specific class (no host driver matches: the fixture's case, and adb, fastboot, DFU and most flashing and debug probes); a `modprobe.d` `install <driver> /bin/false`
    list for the classes we do not want on the host (global, so it affects real devices too: no); or a udev rule that unbinds right after the bind (a race).
    **Open**: the proposal is to **refuse devices with a class the host would bind** (HID, storage, serial, audio, video, hub, ...), which the WebUSB protected-class rule mostly does already; the
    serial-class devices go to option D.
- **Privilege.** Root for `attach` (weid is root in the package) and a module (`modprobe vhci-hcd`, which needs `usbcore` and `usbip-core`); the daemon must
  be on the same host as Incus (it is: the Unix socket). Distribution kernels usually have the module (in Ubuntu, in an "extra modules" package; not checked here).
  Eight ports per controller by default on this kernel (high-speed and super-speed hubs each), and a single vhci "bus" for every wei attachment: a **device count limit** of 8 or
  fewer, shared with anything else the host has attached (including `usbipd-win` attachments). The vhci ports and the module are the host admin's; wei must use only ports it
  took itself, never `detach` another's (the rule "never change what we didn't create").
- **Effort and unknowns.** A Go device side with a fixture: 1 to 2 weeks, tests included. Unknown: whether **Incus's `usb` device sees a vhci device** as an ordinary one (its
  resources code reads sysfs and its hotplug listener reads kernel uevents; both should treat a vhci device like a real one, **to verify** with the spike), and whether it works in
  the **`e2e-podman` harness**: kernel uevents (the hotplug path) are delivered to listeners in the initial network namespace only, so an Incus running inside a container would see
  the device in sysfs at start but get no hotplug event (from the reading of the kernel's `kobject_uevent`; **to verify**). The fixture then runs on the real host (`--target host`
  in the development distribution, the way VMs do), not in the container harness.

### 2. umockdev

- **What it is.** A test sandbox: `libumockdev-preload` (an `LD_PRELOAD` library, started by `umockdev-wrapper` or `umockdev-run`) re-routes `open`, `stat`, `opendir`, `readlink`, `ioctl`, `access` and
  the netlink uevent socket for `/sys`, `/dev`, `/proc` into a temporary tree `$UMOCKDEV_DIR`; `/sys` is fully replaced, `/dev` and `/proc` fall through to the real ones for missing paths.
  Libraries: C, Vala, GObject introspection (Python and JavaScript). It needs no root.
- **USB.** Device records (`*.umockdev`: sysfs attributes and udev properties of a device, recorded with `umockdev-record /dev/bus/usb/BBB/DDD`), and three kinds of usbdevfs behaviour: the **ioctl tree**
  (`--ioctl DEV=file`: recorded `USBDEVFS_SUBMITURB`/`REAPURB`, `CLAIMINTERFACE`, `RESET`, `CLEAR_HALT`, `GET_CAPABILITIES`, ...; replay can answer out of order), a **pcap** replay
  (`--pcap SYSFS=file`; a usbmon capture; in order; handles control transfers), and, since 0.16, **custom handlers** (`umockdev_testbed_attach_ioctl(dev, handler)` with a subclass of
  `IoctlBase` whose `handle_ioctl` completes each ioctl itself, plus read and write): a **live scripted device is possible**, in C, Vala or Python through the introspection
  bindings (the handler lives in the test process, the program under test in the sandbox, joined by a socket). The README names libgphoto2 and libmtp (PTP/MTP) and a libfprint fingerprint
  driver test as users.
- **Which programs.** Programs that find the device by sysfs or udev and talk through usbfs ioctls: **libusb** users (a libusb built with udev, as the distributions' are (**to verify**), enumerates through libudev, which reads the fake sysfs; its `open()`
  of `/dev/bus/usb/BBB/DDD` is redirected), `lsusb` and anything that does `open`/`ioctl` on a usbfs node through libc. Also evdev, spidev, tty "scripts", Unix sockets and `/proc` files.
- **What it does not cover.** (1) **Anything that does not go through libc**: statically linked programs, and runtimes that issue raw syscalls (Go's `syscall` and Rust crates such as `nusb`
  that call usbfs with direct syscalls), which also means **Incus itself and weid cannot be run under it**. (2) A program that needs a **kernel driver** (`/dev/ttyACM0`: it can be mocked as
  a pty or file node, but then it is a serial script, not a USB device; HID through hidraw; mass storage). (3) Another process that did not start in the sandbox: a device
  made by umockdev is invisible to the host, to Incus and to a different container. (4) Timing: nothing real; the pcap replay is strict in order and the ioctl replay is loose.
  (5) Some usbfs ioctls (those that the replay marks as no-state: claim, release, reset, clear halt) always succeed; `USBDEVFS_IOCTL` is `ENOTTY`; `USBDEVFS_GETDRIVER` is `ENODATA`. (6) `adb` and
  other programs that use their own usbfs code are covered as long as they go through libc `open` and `ioctl` (**to check** for the adb that a person uses).
- **Use for wei.** It cannot test the passthrough (option C is Incus's, not libusb's), but it can test **a libusb-using tool or the future guest-side helper in a machine** (for example, a libusb echo
  program that the e2e would run in a container) without hardware, and it gives a deterministic fake of a vendor device in a unit-level test. It is also the fixture for a **wei component that reads
  sysfs or libusb itself** if one is written in C. wei's Go code does not.
- **Effort and licence.** Small: `apt install umockdev`, a recorded or scripted device. LGPL-2.1-or-later (an `LD_PRELOAD` of it into a test is fine; nothing is linked into the product).

### 3. A libusb replacement or an `LD_PRELOAD` shim of libusb calls

- **Two ways.** (i) **Intercept `libusb_*` calls** with a preloaded library (the old `libusbnet` did that for TCP: "libusbnet is a wrapper for libusb to enable communication with USB devices over TCP/IP",
  with an `usbnet` runner and an `usbexportd` server; GPL-2, last change 2010-04, libusb-0.1 era; a student thesis and a libusb mailing-list post of 2010 describe the same). Or (ii) ship a **substitute
  `libusb-1.0.so.0`** that implements the API with an RPC backend, reachable through `LD_LIBRARY_PATH`. libusb has no environment variable for the usbfs path, and the Linux backend hard-codes
  `/dev/bus/usb` (`USB_DEVTMPFS_PATH`) and `/sys/bus/usb/devices` (`SYSFS_DEVICE_PATH`) in `linux_usbfs.c`: there is no configuration to point it elsewhere. `LIBUSB_DEBUG` is the only environment variable
  it reads (found in `core.c`).
- **libusb's own hooks.** `libusb_wrap_sys_device(ctx, fd, &handle)` (the Android route) wraps an **already open usbfs file descriptor** (it reads the descriptors from the fd and calls `USBDEVFS_CONNECTINFO`),
  and `LIBUSB_OPTION_NO_DEVICE_DISCOVERY` (`libusb_init_context`) skips enumeration. Both need **the program** to call them; no unmodified tool does. Useful only for a program we write ourselves, with
  an fd from an `open_device`-like helper (for example, a wei-owned libusb tool that gets a usbfs fd from the agent).
- **Coverage.** Dynamically linked libusb programs: `fastboot`, `dfu-util`, `openocd`, `avrdude`, `flashrom`, the rtl-sdr tools, `lsusb` (it uses libusb in newer versions and sysfs in older ones; not checked). Not
  covered: statically linked and Go/Rust-native programs; anything that needs a kernel driver; programs with their own usbfs code (**check adb**).
- **Judgement.** It gives a container a device **without** any host kernel part and without Incus `usb`, which makes it the only route that works on a host with no `vhci_hcd` (but all such hosts could use option D
  for serial). The cost is large and fragile: libusb's API is about 100 functions with asynchronous transfer semantics, hotplug callbacks, and event-loop integration (`libusb_get_pollfds`), and the shim
  has to live **inside the guest**, in files that the guest owns and may replace: the boundary is the RPC endpoint, not the shim. The guest agent stays libc-free, so the shim would be a separate C
  artifact delivered into the machine. Not recommended, except as a fallback if a host cannot load `vhci-hcd`.

### 4. CUSE as a usbfs node

- **What CUSE can do.** `/dev/cuse` (the `cuse` module; here `CONFIG_CUSE=m`, node root-only) lets a process register a **character device** whose open, read, write, poll and `ioctl` calls are forwarded to it as
  FUSE requests. It supports **unrestricted ioctls** (`CUSE_UNRESTRICTED_IOCTL`, `FUSE_IOCTL_UNRESTRICTED` in `cuse.c`): the server can ask the kernel, with `FUSE_IOCTL_RETRY`, to copy in and out memory at pointers that
  the ioctl argument contains, as usbfs's `struct usbdevfs_urb` (which points at a buffer) needs. `DEVNAME=bus/usb/001/005` would create a node in the host's devtmpfs. A single-threaded CUSE and libusb
  endpoint-to-file translator exists (`usbpiper`: one node per bulk or interrupt endpoint, "unfinished", isochronous ignored, hard-coded ids), which shows the mechanism works for USB data;
  **no project that emulates usbfs's ioctls over CUSE was found**.
- **Why it is not enough.** libusb enumerates through **sysfs** (and libudev) and only then opens the node. A CUSE node adds nothing to `/sys/bus/usb/devices`, so an unmodified libusb program does not find
  the device; only a program that calls `libusb_wrap_sys_device` on the opened node would. Faking sysfs needs a second mechanism (a bind-mounted FUSE tree over `/sys/bus/usb/devices` in the guest's mount
  namespace, plus a fake udev database), which is route 3's size again. The URB model (submit now, reap later, the pointer of the URB is the cookie, the kernel writes results back to the submitter's memory at
  reap) is also awkward over FUSE retries.
- **Privilege and security.** `cuse` is root-only on the host, the created node lives in the **host's** `/dev` and would have to be handed to the container as an Incus `unix-char` device (whose major and minor are
  dynamic). **A guest that is given `/dev/cuse` can create arbitrary character devices in the host's `/dev`** and must never get it, which is the same objection as to `raw-gadget`. Verdict: no.
- Route 1 gives sysfs, usbfs, udev events and driver binding with the kernel doing all the work. CUSE is strictly worse for this purpose.

### 5. A usbfs-faking `LD_PRELOAD` of our own

umockdev already is this, with the sysfs, udev, netlink and ioctl parts written and with a custom-handler hook; a new shim would reproduce it with the same limits (libc only). The only gain would be an
in-guest delivery with a browser-backed live device; then the effort is route 3's. Use umockdev's `attach_ioctl` if a live fake is needed. Not recommended.

### 6 and 7. Input devices, serial

- **uinput** (`CONFIG_INPUT_UINPUT=m`): a process with `/dev/uinput` creates evdev devices with chosen capabilities and injects events. It does **not** create HID or USB devices, so a WebHID device
  can be mapped only to an evdev device with a mapping we write (gamepad axes and buttons are plausible; arbitrary HID is not). **UHID**, the interface that creates a real HID device from a report descriptor (so that `hidraw`
  and HID drivers work), is **not in this kernel** (`# CONFIG_UHID is not set`). Never for a guest: the device would appear on the host and feed keystrokes to the host's consoles; at best, a container gets
  one event node by Incus `unix-char`. Niche; not a USB route.
- **Web Serial and a pty** (option D, unchanged): the browser's serial port to a pty in the machine's agent; works in a container or VM, needs no module, covers the serial-class devices that the
  protected-class rule keeps out of WebUSB, and that route 1 would hand to the host's drivers. It remains the right answer for ttyACM and ttyUSB.
- **qemu**: `usb-host` (a VM sees a host usbfs device; this is what Incus does for VMs, and would take a vhci device), `usb-redir` (a usbredir chardev; the SPICE route of A). **No vhost-user USB device was found** in
  QEMU's documentation reading; a stated gap in the search. The userspace **usbredir** libraries (`usbredirparser`, `usbredirhost`) are for the QEMU/host-device side: the host side needs a libusb device, so neither gives a
  virtual one; they could carry the protocol for route A.

### Comparison for the two uses

| | (a) test fixture | (b) container route | VMs too |
|---|---|---|---|
| 1. userspace USB/IP + vhci + Incus `usb` | **yes**, the real chain; vendor-class fixture binds no host driver | **yes** (libusb node only) | yes |
| 2. umockdev | yes, only for a libusb program under it; cannot reach Incus | no | no |
| 3. libusb substitute or shim | possible, in-guest | yes, libusb programs only, guest-side files | possible |
| 4. CUSE | no | no (sysfs; `/dev/cuse` for a guest) | no |
| 5. own `LD_PRELOAD` | no (umockdev exists) | as 3 | as 3 |
| 6. uinput | no | evdev only | evdev only |
| 7. Web Serial + pty | serial fixture, trivially | serial only | serial only |
| `raw_gadget` + `dummy_hcd` | yes, **where the kernel has it** (not WSL) | never | never |

### Recommendation (proposed)

1. **The best test fixture: a userspace USB/IP device in Go (route 1), run on the real host** in the way the VM tests run (`--target host` in the development distribution; `modprobe vhci-hcd`, root). The fixture
   is a **vendor-class device** with a control endpoint and a bulk in/out pair (echo, a stall, a short packet, babble), so that no host driver binds. It tests option C from the host list through the Incus
   `usb` device to a container (and VM) with a libusb echo program in the machine: the same chain a real device uses, with no gadget kernel and nothing the guest can abuse. Steps: a **spike** with Python
   `usbip` (an hour: does Incus list the vhci device, hot-plug it into a container, does `lsusb` and a libusb echo see it), then the Go device side in a new internal package when option C lands; the
   same package then serves route (b). For lower-level unit tests, keep **Go fakes of the Incus resources API** (they exist), and **umockdev** only for any libusb or sysfs consumer we write.
2. **The best container route: the same route 1 with the browser behind it** (a "USB/IP device side" in weid that bridges to WebUSB), reaching the machine through Incus `usb`. It reuses option C's code
   (attach, hold, detach, log, refusals), works for containers and VMs, needs nothing in the guest, and keeps the guest unable to create devices. Its price: host root, a kernel module, Chromium, WebUSB's protected-class limits, and a
   host driver exposure that must be handled by refusing classes the host would bind (serial to option D). **It is more work than option C alone but less than any shim, and it makes option A's SPICE part optional.**
3. **Not**: CUSE; `raw-gadget` or `/dev/cuse` for a guest; a libusb shim (keep as a fallback idea only); uinput (not USB).

### Open questions (for the owner)

1. Is a **host kernel module and root** (`vhci-hcd`, the host's USB tree) acceptable for the container route, when the alternative (option A) needs nothing on the host but works for VMs only? Is the weid host always
   the Incus host? (WSL: yes. A remote Incus: no.)
2. Does the owner accept the **host-driver exposure** (a hostile device the person plugged in is parsed by the host kernel) under a rule "refuse classes the host would bind", or must the host never see the
   device (which leaves only option A and shims)?
3. Spike first (Python `usbip`, vhci, Incus, one libusb echo), before any design of the Go package? (Recommended.) May the spike load `vhci-hcd` and attach a device on this machine (it changes the host's USB tree: it adds
   a root hub and a device; nothing of Incus's)?
4. Should the fixture also run in CI on hosted runners (kernel module availability unknown: a runner's kernel may not have `vhci-hcd`), or only by hand and in the development distribution?
5. Is the **8-port** vhci limit and a shared vhci "bus" acceptable (one WebUSB device per person, a few per host), or is a second controller (a kernel build option) to be asked for?
6. Does a hand-checked list of **tools** matter (which libusb programs the owner wants in a container: `adb`, a CMSIS-DAP probe, a DFU board), since route 3's coverage and umockdev's depend on
   whether each goes through libc?

### Sources (this section)

All read as data. Searches used generic terms only.

- umockdev: README <https://raw.githubusercontent.com/martinpitt/umockdev/main/README.md> (features, preload, scripts, usbdevfs replay, pcap, `/proc` and `/dev` fall-through, LGPL-2.1+), source
  `src/ioctl_tree.c` (usbdevfs ioctls: no-state claim/release/reset/clear-halt, `USBDEVFS_IOCTL`, `GETDRIVER`), `src/umockdev-pcap.vala` (the pcap handler's ioctls), `src/umockdev.vala`
  (`attach_ioctl`, since 0.16; `load_ioctl`, `load_pcap`), `src/libumockdev-preload.c` (the wrapped libc functions) under <https://github.com/martinpitt/umockdev/tree/main/src>;
  releases <https://github.com/martinpitt/umockdev/releases> (0.20.0, 2026-11-15, read through the API).
- libusb: `libusb/os/linux_usbfs.c`, `libusb/core.c`, `libusb/os/linux_udev.c` at <https://github.com/libusb/libusb> (hard-coded `/dev/bus/usb` and `/sys/bus/usb/devices`, `op_wrap_sys_device`,
  `LIBUSB_OPTION_NO_DEVICE_DISCOVERY`, the only environment variable `LIBUSB_DEBUG`); release v1.0.30 (2026-05).
- Linux kernel (raw sources at <https://raw.githubusercontent.com/torvalds/linux/master/>): `fs/fuse/cuse.c` (`DEVNAME`, `CUSE_UNRESTRICTED_IOCTL`), `drivers/usb/usbip/vhci_sysfs.c` (`attach`, write-only),
  `drivers/usb/usbip/Kconfig` (`USBIP_VHCI_HC_PORTS` range 1 to 15, `NR_HCS`), `drivers/usb/usbip/vhci.h` (each controller has a USB 2 and a USB 3 hub of that many ports), `drivers/usb/core/devio.c` (claim refused for an unauthorized interface), `drivers/usb/core/driver.c`
  (no probe for an unauthorized device or interface), `Documentation/usb/authorization.rst` (`authorized_default`, `interface_authorized_default`); USB/IP protocol <https://docs.kernel.org/usb/usbip_protocol.html>.
- Userspace USB/IP device libraries: Python <https://pypi.org/project/usbip/> (and its repository <https://github.com/jabezwinston/usbip-python>, MIT); Rust <https://github.com/jiegec/usbip> (MIT,
  <https://docs.rs/crate/usbip/0.8.0>), <https://github.com/Sawchord/usbip-device>; Go <https://github.com/abilisoft/usbip-go> (Apache-2.0), <https://pkg.go.dev/github.com/sagernet/sing-usbip>;
  the out-of-tree virtual host controller <https://sourceforge.net/p/usb-vhci/wiki> (GPL-2, 2016). A usbipd-win (real device exporter) page is in the first Sources list.
- LD_PRELOAD and libusb-over-network prior art: <https://github.com/pettair/libusbnet> (GPL-2, 2010), <https://sourceforge.net/p/libusb/mailman/message/24548568/>, the 2010 thesis
  <https://www.fekt.vut.cz/conf/EEICT/archiv/sborniky/EEICT_2010_sbornik/01-Bakalarske_projekty/09-Pocitacove_systemy/04-xvavru00.pdf> (title and abstract from a search result), <https://github.com/forensix/libusbip>
  (from a search result, not opened), <https://www.linuxjournal.com/article/7795> (the preload technique; from a search result).
- CUSE and USB: <https://billauer.se/blog/?p=5981> (`usbpiper`: CUSE and libusb endpoint files; unfinished); the usbfs ioctl list <https://www.chiark.greenend.org.uk/doc/linux-doc-3.2/html/usb/usbfs-ioctl.html>;
  raw gadget (for contrast) <https://kernel.org/doc/html/v5.8/usb/raw-gadget.html>.
- This machine: `zcat /proc/config.gz`, `lsmod`, `ls /lib/modules/6.6.87.2-microsoft-standard-WSL2`, `/proc/filesystems`, `/dev/cuse`, `/dev/uinput`, `dpkg` (libusb 1.0.27).

### Spike results (2026-12-25)

**Verdict: route 1 works end to end for a container, with a Go device side of about 250 lines.** A userspace USB/IP device side attached through `vhci_hcd` is a
normal host USB device; Incus lists it, hot-plugs it into a running container, and a program in the container talks to it through usbfs. Run on this machine
(kernel 6.6.87.2-microsoft-standard-WSL2, Incus 7.7, the `wei` WSL distribution as root; the device side ran in the other WSL distribution and reached the
attach side over `127.0.0.1`, since both share a network namespace). The code is in the scratchpad, not in the repository: a Go device server
(`usb-spike/dev/main.go`), a Go attach helper (`attach/main.go`: dial TCP, `File()`, write `attach`) and a Go usbfs probe (`probe/main.go`).

1. **A vhci device is a host USB device.** `modprobe vhci-hcd` loaded `vhci_hcd`, `usbip_core`, `usbcore`, `usb_common` (`/sys/bus/usb` did not exist before) and
   made two root hubs (`usb1` high speed, `usb2` super speed, 8 ports each). The attach (`echo "0 <sockfd> 65537 3" > /sys/devices/platform/vhci_hcd.0/attach`;
   port 0, devid `1<<16|1`, speed 3 = high) produced, in about 0.3 s: `usb 1-1: new high-speed USB device number 2 using vhci_hcd`, `/sys/bus/usb/devices/1-1`
   (`idVendor=1209 idProduct=7e1c manufacturer=wei spike product=Loopback Echo serial=SPIKE0001 bDeviceClass=ff speed=480 busnum=1 devnum=3`), `1-1:1.0`, and
   `/dev/bus/usb/001/003` (`189,2`). `status` showed `hs 0000 006 003 00010001 000007 1-1` (port, state, speed, devid, sockfd, local bus id). The kernel assigns
   `busnum`/`devnum` (the devid we pass is only the kernel's own record), and the device number grows with each attach (2, 3, 4, 5, 6): **always read it back**.
   A usbfs program on the host (`GET_DESCRIPTOR` through `USBDEVFS_CONTROL`, string descriptors, `CLAIMINTERFACE`, bulk OUT then IN, a vendor request that stalls) all worked.
2. **Incus sees it.** `GET /1.0/resources` `usb.devices` lists it with `bus_address 1`, `device_address 3`, `vendor_id 1209`, `product_id 7e1c`,
   `product "Loopback Echo"`, `speed 480`, one interface of class 255 and **`driver ""`**. The root hubs are not listed. `incus info --resources` shows the same.
   **Trap found: `serial` is `""` and `vendor` is `""`.** Incus 7.7 (`shared/resources/usb.go`) reads the sysfs file `iSerial`, which does not exist (the attribute is `serial`),
   and takes the vendor name only from its `usb.ids` table. So this holds for **real devices too**: our "pin by serial" (`internal/usbhost`) cannot work from Incus's resources alone, and the
   serial must be read from sysfs by us (or `bus`/`address` pinning used). Not tied to vhci; found with it.
3. **Container hot-plug works.** In a running container with no device: `incus config device add NAME usbdev usb vendorid=1209 productid=7e1c required=false`
   -> `/dev/bus/usb/001/003` (`crw-rw-r-- root`, `189,2`) appears inside within 3 s (the directory `001` is created, `/dev/bus/usb` did not exist before); `/sys/bus/usb/devices` in the
   container is the host's whole tree (a container shares the host's sysfs, so it also shows the two root hubs and nodes it cannot open). The probe inside the container
   did every call of step 1 and got the same answers; `usbutils` (`apt install usbutils`, `lsusb`, `lsusb -t`, `lsusb -v -d 1209:7e1c`) listed the device with its strings,
   `Driver=[none]`, `Vendor Specific Class`, `480M`. **Hot-unplug and re-plug**: `detach 0` on the host removed the node in the container within 2 s and left the Incus device and
   the container alone (the device config stays, `required=false`); the next `attach` created `/dev/bus/usb/001/004` in the container by Incus's hotplug listener, with no action by us, and the probe worked again.
   Detach while a process in the container holds the fd open: the node vanished, and the holder's ioctls returned `ENODEV` ("no such device") from then on (no hang, no crash).
   Removing the Incus `usb` device from the running container removed the node (the empty `/dev/bus/usb/001` directory stays). Restarting the container with the device absent is fine (`required=false`).
   The e2e-podman case (Incus inside a container, kernel uevents) was **not tested**; here Incus ran on the host in the initial namespace.
4. **A VM: only the QEMU half.** No VM image is cached (only the container alias; fetching one would add an image to the store), so no guest was booted. Instead the Incus-bundled
   `qemu-system-x86_64` 11.1.4 (`LD_LIBRARY_PATH=/opt/incus/lib`, `-L /opt/incus/share/qemu -bios .../seabios.bin`, `-S -machine q35,accel=tcg -device qemu-xhci -device usb-host,vendorid=0x1209,productid=0x7e1c`)
   realized the `usb-host` device on the vhci device, and `info usbhost` listed `Bus 1, Addr 6, Port 1, Speed 480 Mb/s, Class ff: USB device 1209:7e1c, Loopback Echo`. That shows that QEMU opens and
   claims a vhci device through libusb; it does **not** show a guest enumerating it, resets, or bulk traffic (the machine was paused with `-S`). `/dev/kvm` exists, so a real VM test is cheap once a VM image is at hand (about 10 minutes of work: not done).
5. **Vendor class stays unbound.** `1-1:1.0` has `bInterfaceClass ff`, no `driver` link, `lsusb -t` says `Driver=[none]`; no host driver (and none of the class drivers listed in the study) touched the device.
   Not tested here: a class that a host driver would bind (HID, CDC ACM, storage); that was **not run**, so the "refuse classes the host binds" rule is still reading only.
   **Detach**: `echo 0 > .../detach` (the port number) returns at once, disconnects the device (`usb 1-1: USB disconnect`), and writes `invalid argument` if the port is not in use. **Closing the device-side socket
   has the same effect**: killing the device server made the kernel log `vhci_hcd: connection closed / stop threads / release socket / disconnect device` and the node left the container; so the daemon holding the socket is the lifetime of the device,
   and a daemon crash detaches it (good for cleanup, bad for a long-running session). After detach `status` shows the port free (`004 000 00000000 000000 0-0`) and the same port can be attached again at once.

**The URB flow the device side needed** (a TCP stream, no `OP_REQ_IMPORT`/`OP_REP_IMPORT`: the kernel starts reading `CMD_*` headers from the socket right after `attach`):

- Header, 48 bytes, big endian: `command, seqnum, devid, direction (0 out, 1 in), endpoint`, then 28 bytes by command. `CMD_SUBMIT` (1): `transfer_flags, transfer_buffer_length, start_frame, number_of_packets, interval, setup[8]`, then
  the OUT data if `direction` is out (and iso packet descriptors, none here). `RET_SUBMIT` (3): `status (int32, negative errno), actual_length, start_frame, number_of_packets, error_count, 8 bytes padding`, then the data for an IN. `number_of_packets = 0xffffffff` for non-iso.
  `CMD_UNLINK` (2): the seqnum to cancel at offset 20; `RET_UNLINK` (4): `status` at offset 20 (`-ECONNRESET` = -104 if it was still pending, 0 if it had completed).
- **What the kernel sends on enumeration** (the whole sequence, seen in the device's log): `GET_DESCRIPTOR(device, 64)`, then `GET_DESCRIPTOR(device, 18)`, `GET_DESCRIPTOR(config, 9)`, `GET_DESCRIPTOR(config, 32)`,
  string 0 (language), 2, 1, 3, then `SET_CONFIGURATION(1)`. **`SET_ADDRESS` never reaches the device** (vhci answers it itself: `SetAddress Request (3) to port 0`). Later usbfs and `lsusb` add more `GET_DESCRIPTOR`s.
  Answering `SET_CONFIGURATION`, `SET_INTERFACE` (`rt 0x01 req 11`) with an empty `RET_SUBMIT` is all that is needed; unknown requests get `status -32` (`EPIPE`, a stall: the probe saw "broken pipe").
- The bulk echo (OUT on endpoint 1, IN on endpoint 1 held until data exists) needed `CMD_UNLINK` handling for held IN URBs; in this run no unlink arrived (the probes' IN found data waiting), so **the unlink path is written but unproven**.
- **Descriptor trap**: a high-speed bulk endpoint must say `wMaxPacketSize 512`; with 64 the kernel printed `bulk endpoint 0x1 has invalid maxpacket 64` and the endpoints were unusable. Check the descriptor against the speed given to `attach`.
- Port numbers: ports 0 to 7 are the high-speed hub, 8 to 15 the super-speed hub; the speed argument must match (`3` = high; super speed is `5`). Only port 0 and speed 3 were tried.

**What it means.**

- **Fixture (a): yes.** A Go USB/IP device side plus the host-side attach is enough to test option C and the container chain without hardware or a gadget kernel, on a host where the daemon is root and `vhci-hcd` loads
  (`--target host` in the WSL development distribution). No Python `usbip` was needed (the Go side is smaller than reading its source), and the attach side is **a socket and one file write**; both distributions-on-one-kernel only because this WSL shares a network namespace (a real daemon would use a socket pair in one process).
- **Container route (b): yes, as predicted.** Nothing in the container but the Incus `usb` device; `lsusb` and a usbfs program worked; hot-plug and hot-unplug need no help from us except the `usb` device with `required=false`. What remains is the WebUSB end of the device side, the refusal rule for classes the host binds, and the e2e-podman limit.
- **To change in the plan**: (1) read the serial from sysfs, not from Incus's resources (`serial` is always empty there); (2) the `devnum` changes at every attach and the Incus `usb` device should be pinned by `vendorid`/`productid` (plus `busnum`/`devnum` only while attached, or not at all for a fixture with a unique id), never by the number from an earlier attach; (3) the daemon's socket lifetime is the device's lifetime; (4) the kernel module load order left `usb_common`, `usbcore`, `usbip_core` and `vhci_hcd` loaded: unloading is `modprobe -r vhci-hcd usb_common` after every port is detached, and wei must not do that if the host admin or `usbipd-win` uses them.
- **Not proven**: a VM guest (only the QEMU half); a class that host drivers bind; isochronous; the unlink path; the super-speed hub (ports 8 to 15); more than one device; the `e2e-podman` harness; throughput and latency (a TCP loopback was in the path).

## Open questions for the owner

1. **Is a Chromium-only VM-only feature worth it?** It serves flashing and debugging hardware, `adb` and serial dongles; not keyboards,
   disks, cameras or keys. C (host devices) and D (a serial bridge, containers included) are smaller and could ship first; which first?
2. **Tied to the console session or a session of its own?** A needs the console open; a USB-only session would hold Incus's single
   console (blocking `incus console --type vga` and `take_over`). Is "USB works while the screen is open" acceptable for the first version?
3. **Isolated machines**: refuse by default (recommended), allow with an explicit per-machine setting, or allow with a warning?
4. **Persistence**: nothing remembered (recommended), or "reconnect this device to this machine at the next screen session"?
5. **Where the protocol lives**: Go in the wasm client and the daemon (leaning) or TypeScript in the worker.
6. **`raw.qemu.conf` filter** as defence in depth (needs a VM restart, and the key may hold the user's own text): wanted in phase 3, or never?
7. **Isolated Web App** (for protected classes): a no.
8. **The Windows desktop client**: a native, unrestricted route (E) later, or never?
9. **Hardware to test with**: which devices does the owner care about (the checklist), and may a real VM test be run in the dev distribution?
10. **Whether to say anything to people about Firefox and Safari** (no WebUSB, negative positions of both vendors) beyond a disabled button.

## What to add to TODO.md (for the orchestrator)

- "USB redirection (study done: `.agents/docs/design/usb-redirect.md`; not decided)": owner's answers to the open questions; then phase 0
  (spikes on a real Incus VM: channels 0 to 2 of type 9, `hello`, a fake device seen by a guest).
- Separately, if wanted: "Host USB devices into machines (Incus `usb` device, option C)" and "Serial bridge for containers and VMs (option D)".

## Sources

All pages were read as data; nothing on them was acted on. Searches used generic terms only.

- WebUSB specification (the WICG address redirects here): <https://usb.spec.whatwg.org/> (API, workers, protected classes, `usb` and
  `usb-unrestricted` policy features, claimInterface and control-transfer checks), its blocklist
  <https://raw.githubusercontent.com/WICG/webusb/main/blocklist.txt>, the explainer
  <https://github.com/WICG/webusb/blob/main/unrestricted-usb-explainer.md>, and the Chromium intent to ship
  <https://groups.google.com/a/chromium.org/g/blink-dev/c/hXgwRCYta-k> (title only, from a search result)
- Chrome's WebUSB guide: <https://developer.chrome.com/docs/capabilities/usb>; Web Serial: <https://developer.chrome.com/docs/capabilities/serial>;
  WebHID: <https://developer.chrome.com/docs/capabilities/hid>
- Support and positions: <https://caniuse.com/webusb>, <https://web-platform-dx.github.io/web-features-explorer/features/webusb> (from
  search results, not opened directly)
- libusb on WebUSB: <https://web.dev/articles/porting-libusb-to-webusb>; WinUSB: <https://learn.microsoft.com/windows-hardware/drivers/usbcon/automatic-installation-of-winusb>
- usbredir: <https://www.spice-space.org/usbredir.html>,
  <https://gitlab.freedesktop.org/spice/usbredir/-/raw/main/docs/usb-redirection-protocol.md> (protocol 0.7)
- SPICE: <https://gitlab.freedesktop.org/spice/spice-protocol/-/raw/master/spice/enums.h> (channel and `SPICEVMC` message numbers),
  <https://gitlab.freedesktop.org/spice/spice/-/raw/master/server/spicevmc.cpp> (one client, LZ4, limits)
- QEMU: <https://gitlab.com/qemu-project/qemu/-/raw/master/hw/usb/redirect.c> (`filter`, `streams`, `debug`),
  <https://gitlab.com/qemu-project/qemu/-/raw/master/chardev/spice.c>, <https://www.qemu.org/docs/master/system/devices/usb.html> (xHCI, `usb-host`)
- Incus 7.7.0, read from the Go module copy (upstream path in brackets): `internal/server/instance/drivers/driver_qemu_templates.go` (`qemuUSB`),
  `driver_qemu.go` (`spiceConfig`, `Console`, USB and SPICE conditions), `driver_qemu_config_test.go`, `doc/reference/devices_usb.md`,
  `doc/reference/instance_options.md` (`raw.qemu.conf`), `doc/config_options.txt` (`devices-usb`, `restricted.devices.usb`)
  [<https://github.com/lxc/incus/tree/v7.7.0>]
- USB/IP: <https://docs.kernel.org/usb/usbip_protocol.html>,
  <https://raw.githubusercontent.com/torvalds/linux/master/drivers/usb/usbip/vhci_sysfs.c> (`attach`, write-only, `SOCK_STREAM`),
  <https://raw.githubusercontent.com/torvalds/linux/master/drivers/usb/usbip/Kconfig> (`USBIP_VHCI_HCD`, ports); WSL:
  <https://learn.microsoft.com/windows/wsl/connect-usb>, <https://github.com/dorssel/usbipd-win>; Docker Desktop's USB/IP:
  <https://blog.golioth.io/usb-docker-windows-macos/> (from a search result)
- Prior work: Guacamole, a request for WebUSB still open: <https://issues.apache.org/jira/browse/GUACAMOLE-522>; Proxmox SPICE (USB
  from a native client): <https://pve.proxmox.com/wiki/SPICE>; Kasm's peripheral support (smart cards, gamepads, webcams; no generic USB found):
  <https://docs.kasm.com/docs/tutorials/user-guide/peripheral-support/index.html>; Codespaces: <https://code.visualstudio.com/docs/remote/codespaces>
  (cannot see USB devices of the local machine); a patent on USB redirection through a browser VDI client, not read:
  <https://patents.google.com/patent/US10798201>. **No project that bridges WebUSB to usbredir was found** (searches for it
  returned only the pieces separately); that is a statement about the searches, not proof that none exists.

### As built: proven on a real Incus with the loopback device (2026-12-25)

Run in the `wei` WSL distribution (Incus 7.7, the package built from the working tree, root; the spike's device server and attach helper copied in, built with `CGO_ENABLED=0`; the
modules `vhci-hcd`, `usbip_core`, `usbcore` and `usb_common` loaded for the test and unloaded after). Two containers of one environment, made by `wei up`. The daemon's `usb` settings were the
defaults (on); `usb.deny` was added to `/etc/wei/config.yaml` for one check and the file restored (same SHA-256).

What was seen (all as designed; no bug in the USB code):

- `wei usb list` showed the device at `1-2` with `1209:7e1c`, `Loopback Echo`; the API's `serial` was `SPIKE0001`, read from sysfs (Incus's own list leaves it empty).
- `wei usb attach web 1-2` made the Incus device `wei-usb-1209-7e1c-10bc4b` (`vendorid`, `productid`, `serial`, `required: "false"`) and our record. In the container `/dev/bus/usb/001/002` appeared at
  once; `lsusb` and `lsusb -v` read the device; the spike's usbfs probe read the descriptors, claimed the interface and did the bulk echo. `wei usb status` and `wei usb list` said who held it.
- **Unplug and plug again** (`detach 0`, then a new socket and `attach`; the kernel gave device numbers 2, 3, 4, ...): the node left the container, `wei usb status` said `[not plugged in now]`, the
  attachment and the Incus device stayed, and at the next plug Incus made the new node (`/dev/bus/usb/001/003`, then `004`, ...) by itself; the probe worked again. Pinning by ids and serial, as designed.
- A stopped and started machine got the device back; a restart of `weid` kept the attachment; `wei destroy` of a machine that held the device logged `usb/detach ... the machine was destroyed`.
- Refusals: a second machine (by place and by ids) named the holder; the same machine again said "already attached"; `9-9` and `1209:ffff` and the root hub's ids were 404; a machine with
  `isolation: alone` said `usb_isolated`; `usb.deny` said "listed in usb.deny" and the change log had a `usb/refused` line for each; an Incus instance of someone else (made with `incus init`,
  `incus config device add ... usb`) was named as the holder and left alone.
- **New: Incus's resources list is cached for 10 seconds** (`shared/resources/resources.go`: `lastRun.Add(10*time.Second)`). Measured: after an unplug or a plug, `wei usb list` caught up after
  5 to 9 seconds, in each of three trials. So a device just plugged in is `404` for `attach` for up to 10 seconds, and one just unplugged is still listed. Incus's hotplug into a machine that
  already has the device is not affected (it is event-driven). We did not bypass the cache (the list would then come from sysfs only, and `held_by`, the speed and the interface classes
  would need a second source); the 404 now says that the list can be that old, and `docs/usb.md` says so. A person who hits it waits and asks again.
- Not tried: a virtual machine (no VM image was at hand), a real device or `usbipd-win`, a class that a host driver binds, the two-holders snapshot gap, the web UI against the real daemon, Incus
  inside a podman container (kernel events).
- The first `incus init` of the test hung when its standard input was not a terminal and not closed (`incus init ... < /dev/null` works): a note for scripts, not for the daemon.


### Phase 0 spike results (2026-12-25)

Items (a) to (d) of phase 0 were run on a **real Incus 7.7 with QEMU 11.1.4 and KVM**, in the `wei` WSL distribution (as root), against a Debian 13 VM
(`images:debian/13`, 1 GiB, 2 CPUs, made with `incus launch ... --vm`, kernel 6.12). The recommendations of this study were assumed (isolated machines refused, nothing
remembered, tied to the console session); **none of them is decided**, the owner's answers are still pending. The spike code stayed outside the repository (a Go program in
the scratchpad: Incus's `ConsoleInstanceDynamic` with `Type: "vga"`, exactly as `internal/incus/conn_console.go` calls it, then our `internal/screen/spice` link code copied
in, then a hand-made usbredir usb-host). Not run: **(e)** real devices in Chromium (no browser here), and **any Windows guest**.

**Which console path was used.** The VM was made with plain `incus launch`, not `wei up`, so the guest has no wei agent. The SPICE side is the same either way: wei's engine
opens the console with the very same Incus call, and the spike made that call itself. The spike did not go through `weid` and its screen sessions: the daemon refuses
channel type 9 today (`allowedChannel`), which is the right behaviour.

#### (a) The channels, and QEMU's hello

`CHANNELS_LIST` of the console has nine entries: `2/0 4/0 6/0 5/0 9/2 9/1 9/0 11/0 3/0`, that is display, cursor, **record**, playback, **usbredir ids 2, 1, 0**, **webdav**, inputs.
Three usbredir channels, ids 0 to 2, as expected. The qemu.conf Incus wrote has the three `spicevmc`/`usb-redir` chardev and device pairs (`qemu_spice-usb1` to `3`) behind a
`qemu-xhci` with 8 USB 2 and 8 USB 3 ports. The spicevmc channel's link reply carries channel capability word `0x1` (SPICEVMC LZ4 compression, offered, not used).

QEMU speaks first, at once (12 ms after the link), and says:

```
version = "qemu usb-redir guest 11.1.4"      (64 bytes, zero padded)
caps    = 0xff = bulk_streams, connect_device_version, filter, device_disconnect_ack,
                 ep_info_max_packet_size, 64bits_ids, 32bits_bulk_length, bulk_receiving
packet  = type 0, length 68, id 0 (32-bit id in the hello's header)
raw     = 71656d75207573622d72656469722067756573742031312e312e34 00... ff000000
```

**No `filter_filter` is sent by default.** It is sent, right after the hello, only when the usb-redir device has a `filter` property. Tried through Incus's `raw.qemu.conf`
(sections `device "qemu_spice-usbN"`): with `filter = "0xff:-1:-1:-1:0|-1:-1:-1:-1:1"` QEMU sent `filter_filter` with the text `0xff,-1,-1,-1,0|-1,-1,-1,-1,1` (rules come back
re-written with commas), answered our `device_connect` of a class `0xff` device with `filter_reject` (empty body), and the guest never saw the device. The channel stayed up. So the
phase 3 filter works as the study says, and a usb-host must understand `filter_filter` and `filter_reject`.

#### (b) A fake vendor-class device, seen by the guest

The usb-host (Go, about 1000 lines with the console, link and logging code) sends its hello, `interface_info`, `ep_info`, `device_connect` (high speed, class `0xff`, `1209:7e10`, bcd 1.00), then answers
`control_packet`, `set_configuration`, `bulk_packet`, `reset`. Within 0.4 s the guest enumerated it; `lsusb -t` in the guest:

```
/:  Bus 001.Port 001: Dev 001, Class=root_hub, Driver=xhci_hcd/8p, 480M
    |__ Port 001: Dev 002, If 0, Class=Vendor Specific Class, Driver=[none], 480M
```

`lsusb -v -d 1209:7e10` printed the whole descriptor tree we served (one interface, class 255, bulk OUT 0x01 and bulk IN 0x81, 512 bytes, `iProduct WebUSB Echo 0`, `iSerial WUSB0000`),
and `dmesg` the usual `usb 1-1: new high-speed USB device number 2 using xhci_hcd`. A static usbfs probe in the guest (the one of the loopback spike, with a pattern argument) did
GET_DESCRIPTOR, claimed the interface, wrote 23 bytes to endpoint 1 and read them back from endpoint 0x81, and had its vendor request answered with a stall (`broken pipe`):

```
BULK IN: ret errno=errno 0 data="hello via usbredir 7e10"
vendor stall request: broken pipe
```

What QEMU sent on enumeration (from the usb-host's log): 3 to 4 `reset` packets (the xHCI port reset; there was no reply to send), then `control_packet` GET_DESCRIPTOR for the device (64, then 18
bytes), configuration (9, then 32), string 0, 2, 1, 3, then a `set_configuration` packet (type 6, not a control request). Later, when `lsusb -v` asked, GET_DESCRIPTOR for the
device qualifier (`0x600`) and for a descriptor of type `0x0a` were stalled by the fake device, and the guest took that in its stride.
**Packet ids are 64 bit and not small**: the bulk IN request had id 968032256.

Throughput through the real path, without a browser (guest usbfs, `USBDEVFS_BULK` OUT then IN, 1000 round trips each, logging off, the usb-host in the same machine):

| size | round trips/s | each way |
|---|---|---|
| 64 B | 1043 | 0.07 MB/s |
| 512 B | 1019 | 0.52 MB/s |
| 4 KiB | 988 | 4.05 MB/s |
| 16 KiB | 863 | 14.1 MB/s |

About 1000 round trips a second whatever the size looks like QEMU's xHCI doing one transfer per 1 ms frame, not our code (not proven). A chatty protocol is bound by that plus the real
network on top, as the study said. **The study's "2 000 packets/s a channel" is exactly at this limit** (1000 round trips are 2000 packets each way); the figure needs to be higher
(it is a safety cap, not a throughput goal), for example 8 000 packets/s, to be set once the browser is measured. 32 MiB/s is comfortably above the 14 MB/s seen.

**Capabilities the host must have (a surprise).** QEMU with the xHCI controller refuses a usb-host that lacks any of `ep_info_max_packet_size`, `64bits_ids` and `32bits_bulk_length`:
hosts with caps 0, `connect_device_version|filter|device_disconnect_ack|ep_info_max_packet_size`, the same plus `64bits_ids`, and the same plus `32bits_bulk_length`
were all answered with `filter_reject` and the QEMU log said `usb-redir error: usb-redir-host lacks capabilities needed for use with XHCI`; only all three together worked. So the codec for QEMU
needs **one shape only**: 16-byte headers with 64-bit ids (after the hello), a 10-byte bulk header with `length_high`, `ep_info` with `max_packet_size`. The 32-bit variants are not needed
unless another usb-guest appears (they need not be written in phase 1; the decoder should refuse a peer without these three).

**QEMU aborts on a wrongly sized packet (the most important surprise).** The first run sent `ep_info` as the full 288 bytes (type, interval, interface, max_packet_size and max_streams). The
header's length depends on **both** sides' caps: 96 bytes, plus 64 with `ep_info_max_packet_size`, plus 128 with `bulk_streams`; we did not offer `bulk_streams`, so 160 was right. QEMU's log:

```
qemu-system-x86_64: usbredirparser: error invalid packet type 5 length: 288
qemu-system-x86_64: ../hw/usb/redirect.c:1364: usbredir_chardev_read: Assertion `dev->read_buf == NULL' failed.
```

and **the whole VM stopped** (`incus list`: STOPPED, no guest shutdown). Reproduced on purpose with a flag (`wrong-ep-info`): same result. A parse error from the usb-host
therefore kills the machine, the same one the person is working in. For phase 1 this settles the question of "should the daemon parse too": yes. The daemon (and the codec
that builds our own packets) must check **every packet's type, exact header length for the negotiated caps, and data length** in the browser-to-QEMU direction before it reaches
QEMU, and close the channel with `1008` otherwise; and the test suite needs the sizes by cap combination as golden vectors (the reference-library vectors of the testing strategy will
catch this class). Other parse errors probably have the same effect (the assertion is after any parser error); only this one was tried.

#### (c) What ended the channel, and how

| Event | What the usb-host saw | The guest |
|---|---|---|
| **Guest reboot** (`systemctl reboot` inside) | **nothing ended.** The usbredir channel and the QEMU process stayed; QEMU sent two `reset` and a `set_configuration` at the machine reset, then four `reset` and a `set_configuration` when the rebooted guest enumerated the device. **No new `device_connect` is needed or wanted**: the device was re-enumerated by the rebooted guest (`usb 1-1: new high-speed USB device number 2` at 1.9 s). | device back after the boot |
| **Host asks to disconnect** (`device_disconnect`) | `device_disconnect_ack` from QEMU within 1 ms (it has the cap) | `usb 1-1: USB disconnect` |
| **Console take-over** (a second console with `force`) | all channels of the first console end at once: usbredir stream EOF, main channel EOF, and the console's **control socket closes with `websocket: close 1006 (abnormal closure)`**. A second console **without** force is refused (`This console is already connected. Force is required to take it over.`). No `DISCONNECTING` message and no `device_disconnect` come first. | `USB disconnect` at once, device gone |
| **`incus stop`** (graceful) | usbredir EOF, main EOF about 0.5 s before `incus stop` returned (1.7 s in all). **The console's control socket was still open 3 s later** (no error, not closed) | gone with the machine |
| **Guest `poweroff`** | the same: usbredir EOF, main EOF, about 1 s after the command | gone |
| **A second client on a channel in use** (9/0 again, same console) | **linked successfully, then closed without any data** (EOF while waiting for the hello); the first client was not disturbed | unchanged |
| **A channel id the machine does not have** (9/3) | the link reply never comes: EOF at once (no error code) | unchanged |

Consequence for the daemon: **do not use the console's `Done()` (control socket) as the end of a USB session**; on a stop it stays open for at least 3 s. The EOF of the usbredir channel and
of the main channel is the signal (the existing screen session already ends on the main channel's EOF; the new code must too, and tell the browser that the device went
away and why). Every end, including the take-over, comes without a SPICE message; the browser sees a closed WebSocket and must treat it as "the device was taken away".

**Not run: a restart of the Incus daemon.** `incus operation list` showed two live `exec` sessions in the owner's container, one of them 11 seconds old and not ours; restarting Incus
would cut them (their websockets die and Incus sends SIGPIPE to the command). The brief allowed a restart only when nothing but the owner's instance and ours ran, and it did not foresee live
sessions, so the item was skipped. What is read, not seen: console operations live in the daemon's memory, so a restart ends them like the take-over does (QEMU keeps running); the
usbredir channels then end with an EOF, and the VM is not touched. The unit has `KillMode=process`, so QEMU and `forkproxy` should survive. **To prove in a run where nobody else uses that Incus.**

#### (d) The three-device limit

Three fake devices (ids 0, 1, 2, products `7e10` to `7e12`) were connected at once; the guest listed them on ports 1, 2 and 3 of the same xHCI root hub (`lsusb -t`: three
`Class=Vendor Specific Class` devices, 480M) and all three left cleanly with `device_disconnect` + ack. A fourth channel (9/3) cannot be linked (EOF, above), and the list never
shows it. The limit is real and is enforced by QEMU/Incus, not by us; a daemon that takes the ids from the console's channel list needs no counter of its own beyond the free ones.

#### What it means for phase 1

- **The codec.** One packet shape (above); `hello` is parsed with a 12-byte header and all later packets with 16. Exact lengths per type and caps (`ep_info` 160 with our caps, the
  `interface_info` 132, `device_connect` 10, `control_packet` header 10, `bulk_packet` header 10 with `length_high`); the host must send `interface_info`, `ep_info`, then
  `device_connect`, in that order; `reset` needs no answer; `set_configuration`, `set_alt_setting`, `get_*` have status packets with the request's id; `cancel_data_packet` answers a pending bulk IN
  with status `cancelled` (written, **never exercised**); `device_disconnect` is acknowledged. One usbredir packet per SPICE `SPICEVMC_DATA` message worked in this direction; QEMU's chunking was
  not recorded, so the decoder must reassemble across messages anyway.
- **Parts of the existing SPICE code reused.** The link and ticket exchange, `ChannelsList` decoding, the mini header, SET_ACK/PING handling were enough as they are: the spike is
  `openChannel`'s sequence, with a `net.Pipe` standing in for the `Dial` hook. Missing in `internal/screen/spice/constants.go`: `SPICE_MSG_SPICEVMC_DATA` (101) and
  `SPICE_MSG_SPICEVMC_COMPRESSED_DATA` (102) and the client messages of the same numbers, and the channel capability bit 0 (LZ4). The daemon's relay (`allowedChannel`) needs type 9, ids
  below the machine's own count, behind the grant; it must also parse inside the SPICE message (the body of message 101 is the usbredir stream), not only count bytes.
- **Risks found.** (1) QEMU aborts on a malformed host packet, so the daemon's validation is a stability matter and not only a security one. (2) A second linker on a used channel
  succeeds and then gets nothing: the daemon should hand out channel ids itself and never trust the browser's. (3) The console control socket does not signal a stop. (4) Throughput is bound near
  1000 transfers/s by QEMU, which the limits must allow for. (5) xHCI needs the three caps: a codec that is "optionally 32-bit" is wasted. (6) Records and webdav channels exist in the list
  (6/0, 11/0): the daemon must keep refusing them. (7) The guest's xHCI gives the device a higher number at each re-connect (2, 3, 4, 5 ... seen): nothing in wei may depend on a guest device number.
- **What this proves for the guest side:** nothing in the guest was installed except `usbutils` for `lsusb -v`; the class driver question is moot for a `0xff` device (`Driver=[none]`).

#### Not tried

A Windows guest (Device Manager, an xHCI driver, WinUSB binding); any real device; Chromium and WebUSB (item e), including the kernel-driver question on Linux and WinUSB on Windows; isochronous,
interrupt endpoints and `start_interrupt_receiving`; bulk streams and `bulk_receiving` (we do not offer them); `cancel_data_packet` and the unlink-like paths; a control OUT with data from the guest;
a device behind a hub; USB 3 (super speed) devices; a restart of the Incus daemon; a VM started by `wei up` (a box with the wei agent); a guest other than Debian 13; and the cost of two WebSocket
hops (the daemon relay) on top of the measured throughput.

### The owner's answers on WebUSB (2026-12-25)

- 1: Chrome (Chromium) only is acceptable; **both containers and VMs** are wanted. For containers that means the browser's device is
  played on the host through `vhci_hcd` (the loopback route, "Userland loopback devices") and handed in with Incus's `usb` device.
- 2: **not tied to the screen**: a USB session is its own thing (it does not need the screen viewer open), but it need not survive a
  reload of the page.
- 3: isolated machines are **not** refused by default.
- 4: asked to elaborate (persistence).

## The owner's answer on persistence (2026-12-27)

Question 4: **reconnection is opt-in** ("remember this device for this machine"), off by default. The owner expects background
communication through service workers. WebUSB itself is to be tried later. (To check in that spike: as far as known, WebUSB is not
exposed to a web page's service worker, only to an extension's; a page can reopen a device it was already granted without a
gesture through `navigator.usb.getDevices()`.)

## Phase 1 as built: the protocol and the daemon (2026-12-31)

No browser page yet. Built: `internal/usbredir` (the protocol), `internal/usbsession` (the sessions), routes `.../usb-redirects` (tag `usb`),
the scripted QEMU end in `internal/screen/scriptspice`, and a shared console in `internal/screensession/share.go`. `docs/usb.md` still says that
the browser's USB is not available yet: nothing a person can do exists until phase 2.

**The shape.** `POST .../usb-redirects` is the grant (`USBRedirectRequest`: vendor, product, class, configuration, the interfaces that go, the
ones that are hidden; no field for a serial number, and a body that has one is a 400 naming it). It returns the redirection and a ticket.
`GET .../usb-redirects/{id}/channel?ticket=` is a WebSocket of binary messages with raw usbredir bytes. `GET` on the collection says `slots`, `used`,
`available` and `reason`; `DELETE .../{id}` ends one. Only a person: `insecureOrigin` is refused, there is no MCP tool (the test that
greps the tool list still holds) and a guest has no route; on the web listener a redirection is seen and ended only by its own login.

**The daemon is the SPICE client** (decision, taken by default, 2026-12-31). Channel type 9 of a VM's console needs the main channel's connection id,
and the usb-guest speaks first. If the browser spoke SPICE for it, `allowedChannel` would have to pass type 9 to anyone with a screen
session and the daemon could not check the protocol that follows. Instead `usbsession` links the console's main channel and one usbredir channel itself
(`spicelink.go`) and carries usbredir bytes as `SPICEVMC_DATA` messages. The screen relay still refuses type 9: a viewer never reaches it, a
grant is the only way. The slot comes from the console's own channel list (the first not used by this machine's other redirections).

**One packet shape, checked both ways.** `internal/usbredir` offers one capability set (`OurCaps`, 0x7e: no bulk streams, no
bulk receiving) and requires the machine's to include `connect_device_version`, `ep_info_max_packet_size`, `64bits_ids`, `32bits_bulk_length`. With those, every packet
has one exact length, so `Decoder` checks a type's header and a data packet's length exactly. `Guard` sits between the WebSocket and the SPICE
channel and lets only whole, allowed packets through, in both directions: QEMU stops the whole VM on a wrong-length packet (found in phase 0), so a hostile page must never
get one to it. It also checks the grant (the device and interface tables, the configuration, which request may answer which), the order (hello first, one
`device_connect`, after the tables), the iso refusal, and the rates (8000 packets/s and 32 MiB/s a direction, throttled and not closed, see the fixes below; 256 requests in flight). A refusal closes the WebSocket
with `1008` and a reason that names the rule and holds no bytes. `Host` is the usb-host that phase 2's browser code will mirror in TypeScript; it runs over a `Device` interface
(`FakeDevice` here) and rewrites the configuration descriptor so that hidden interfaces are gone (an interface association with any hidden member goes too).
Control requests that would change the device (`SET_CONFIGURATION`, `SET_INTERFACE`, `SET_ADDRESS`, `SET_DESCRIPTOR`, a request to an interface that
is not granted) are answered stall and never reach the device; the machine's `set_configuration` is accepted for the granted configuration only.

**Ends.** A session ends when its channel does: the machine's usbredir or main channel reaching EOF is the signal (the console's `Done()` does not
fire on a stop, phase 0), then `engine.WaitGone` says why; the browser's WebSocket ending (the machine is told `device_disconnect` first, and has a second to acknowledge); the browser's `device_disconnect` (a new device needs a
new grant: close `1000`, `the device was given back`); `DELETE`; the login; the machine stopping; the daemon. A grant that does not open its channel in 30 seconds expires.

**Console sharing.** *(Superseded twice: by "Phase 1 fixes (2026-12-31)", then by "Viewer and USB on one session (2026-12-31)" below: the viewer, an AI client's screen and the redirections are one SPICE client, and none ends another.)* Incus allows one console operation per machine, and a redirection and a viewer both need it. `screensession.Manager.AcquireConsole` shares it: a USB
session joins any open console, a viewer joins one that has no viewer, a viewer with `take_over` opens its own (and Incus ends the old one, which ends the redirection by the
rule above), and the last to let go closes it. An AI client's screen (`mcpscreen`) opens its own console: while a redirection holds the machine's console it gets `screen_in_use`
(to prove on a real Incus, and to decide whether it should join too).

**Limits and slots.** Three redirections per machine (`api.USBRedirectSlots`), a fourth is `409 usb_slots_full` naming `/machine/usb_slots`; 64 in the daemon.
Containers are refused, `400` naming `/machine`, with the reason (their route is phase 3, the vhci loopback; not this phase). A machine that is not running is a `409`.
`usb.enabled: false` answers `usb_off`. The change log gets kind `usb`, actions `redirect`, `unredirect`, `refused` (subject `vendor:product`, no serial, no device strings
except the page's cleaned `name`).

**Decisions taken by default (2026-12-31)**, for the owner to overturn: (1) the daemon is the SPICE client, as above; (2) requests in flight 256, not 64;
(3) the per-direction cap is 8000 packets/s (the doc's 2000 was a placeholder pending measurement; real QEMU's xHCI did about 1000 round trips a second in phase 0);
(4) a grant carries one configuration, and the machine cannot choose another; (5) a viewer and a redirection share the console as above; (6) the golden vectors in
`internal/usbredir` are hand-derived from the protocol text plus one real QEMU hello captured in phase 0, not generated by usbredir's C library (a later check against the library is still open); (7) USB
classes that WebUSB cannot claim are refused in `interfaces` (audio, HID, mass storage, hub, smart card, video, AV, wireless controller), listed in `hidden_interfaces` instead; (8) isolated machines are
not refused (the owner's answer), the change log is the only mark.

**Left for the real-VM proof** (a real Incus and a VM; phase 1 ran only against scripted ends): that QEMU's usb-redir accepts the packets `Host` writes (the one-shape tables
and the 10-byte `device_connect`), enumeration of a real guest (`lsusb`) and a bulk echo through the daemon, the rate numbers under load, the two ends of a machine stop (EOF vs `Done()`),
an AI client's screen beside a redirection, and a viewer's `take_over`. **Left for phase 2**: the browser (`web/`: WebUSB, the TypeScript usb-host, the toolbar, the confirmation page) and the
`docs/usb.md` chapter. Not in either: the vhci loopback for containers, reconnection ("remember this device", opt-in, owner's answer of 2026-12-27).

### Phase 1 on a real VM (2026-12-31)

Run on Incus 7.7 with QEMU 11.1.4 and KVM in the `wei` WSL distribution, on one new Debian 13 VM (1 GiB, 2 CPUs, with `usbutils` and `python3-usb` installed inside),
with the real `usbsession.Manager`, `Guard` and `Host` over a `FakeDevice` (vendor class, bulk echo): a throwaway program stood in for the web listener (the browser's
WebSocket was a pair of channels) and opened the console the way `internal/incus` does (`ConsoleInstanceDynamic`, type `vga`). The installed `weid` was not used. The
proof program is gone from the tree.

| Item | Result |
|---|---|
| QEMU accepts what `Host` writes | **Pass.** Hello (caps 0x7e), `interface_info` 148 bytes (16 + 132), `ep_info` 176 (16 + 160), `device_connect` 26 (16 + 10), `configuration_status`, control answers: no `usbredirparser: error`, `qemu.log` empty, VM `RUNNING` through every run. |
| The guest enumerates it | **Pass.** `lsusb`: `1209:7e10 Generic WebUSB Echo`, `lsusb -t` `Class=Vendor Specific Class, Driver=[none], 480M`, `lsusb -v` descriptor tree as served. A composite device (hid 0, vendor 1, mass storage 2, interface association) granted with interface 1 only shows `bNumInterfaces 1`, `wTotalLength 0x27`, interface 1 only: hidden interfaces and the association are gone. |
| Bulk echo (pyusb/libusb in the guest) | **Pass**, no mismatches. One thread, round trips/s and MB/s each way: 64 B 912 and 0.06; 512 B 888 and 0.45; 4 KiB 795 and 3.3; 16 KiB 560 to 800 and 9 to 13 (the Python loop is part of the cost). Two threads at 16 KiB: 1536 and 25 MB/s. About 1000 round trips a second is QEMU's xHCI again, as in phase 0. The Guard's counters agree (4000 packets/s a direction at 4 threads). |
| The Guard refuses a bad length on the real path | **Pass.** A 288-byte `ep_info` after the device was up: `packet type 5 of 288 bytes, not 160`, close `1008`; a 288-byte `interface_info` before any device: `packet type 4 of 288 bytes, not 132`, close `1008`. The VM stayed `RUNNING`, `qemu.log` stayed empty, the guest saw `USB disconnect`. Nothing malformed was sent without the Guard. |
| Ends | **Pass.** `incus stop`: the redirection ended at 0.95 s (`1001`, "the machine's USB channel closed", from the channel EOF), 0.4 s before `incus stop` returned. A guest `systemctl reboot`: **nothing ends**, QEMU sent `reset`s and `set_configuration`, the device was back in the guest, no new `device_connect`. A second console with `force`: the redirection ended within 5 ms (`1001`) and the guest saw the disconnect; without `force` Incus says `This console is already connected. Force is required to take it over.` |
| Three devices at once | **Fails through the daemon (bug below); passes on one shared main channel.** One main channel and three usbredir channels 9/0 to 9/2, each with its own Guard and Host: three `lsusb` entries on ports 1 to 3 and a bulk echo on one of them. A channel 9/3 is refused at the link (EOF), QEMU logs `reds_send_link_ack: Received wrong header: channel_type != SPICE_CHANNEL_MAIN` for each such try. |
| The golden hello against the real one | **Pass.** QEMU 11.1.4's hello, captured again, is byte for byte the vector in `vectors_test.go` (80 bytes, caps `ff000000`). The other vectors are still hand-derived; QEMU accepting the lengths above is the evidence for them. |

**Found: a second redirection ends the first (not fixed).** `Attach` links a main channel of its own for every redirection (`linkMain`, connection id 0), and
QEMU's SPICE server serves one client at a time: a new main link with connection id 0 is a new client, and the old client's channels all end with EOF. Proven on its own: client
A (main, 9/0, then 9/1 on A's connection id) kept both usbredir channels, and the moment a second main channel was linked all three of A's channels ended with EOF. Through the
manager, with an echo device each, the first redirection ended with "the machine's USB channel closed" 8 to 13 ms after the second was created, the second after the third, and
so on; only the last lives, so `usb_slots_full` could not even be reached (the earlier ones were gone). The scripted `scriptspice` allows many main channels, which is why no unit test
saw it. It follows that **a screen viewer's own SPICE client would end a redirection, and the redirection would end the viewer's**, the same way (not run: needs a viewer). The fix
the data points to: one main channel (one SPICE client) per console, shared by every redirection of the machine, with the usbredir channels linked on its connection id as phase 0 did
for three devices; and the viewer has to be the same client or not exist at the same time (to decide: it was Incus's console, one client, that the sharing in `AcquireConsole` assumed).
The scripted server should refuse a second main channel as QEMU does, so a test fails without the fix.

**Found: a hard close at the rate cap.** Four threads of 16 KiB round trips reached 34 MB/s a direction, over `DefaultBytesPerSec` (32 MiB/s), and the Guard closed the redirection
(`1008`, "usb over its rate limit"; the reason does not say bytes or packets). The packet cap (8000/s) was not near (about 4100/s). Working as designed, but a real high-speed bulk device
doing a sustained transfer would hit it, and a close is harsher than slowing the link; worth a decision (a throttle, a larger byte cap, or the reason naming the limit).

**Console `Done()`.** On a take-over `Done()` fired at once, with the channel EOF. On `incus stop` it fired only after the daemon let go of the console (the channel EOF came
first), so the channel EOF stays the signal, as phase 0 said.

**Not run.** An AI client's screen (`mcpscreen`, `screen_in_use`) beside a redirection, a viewer beside a redirection (see the bug), a restart of Incus, Windows, a real browser.

## Phase 1 fixes (2026-12-31)

Two bugs of the real-VM proof, fixed in the daemon and the scripted QEMU; the real-VM recheck is still to run.

**One SPICE client per machine console.** `usbsession` now has a `consoleClient` per machine (`Manager.clients`): one main channel (one
connection id), made by the first redirection and closed by the last, with the console reference it holds (`AcquireConsole`, role USB: one
reference per client, not per redirection). Every redirection links only its usbredir channel (9/n) on that connection id; the slot is the
lowest free id of the console's own list, taken under the client's lock (`reserve`), given back when the redirection ends (`release`).
The main channel is the machine's console: its EOF ends every redirection on the client with `whyGone`'s reason, and a client that ended
is not joined (a redirection that comes next makes a new one). Redirections that start at the same moment make one client between them
(the second waits for `ready`; the creator links under a context that the caller's cancellation does not reach, with the link timeouts
of its own). Found on the way: the session's end reason was lost when the machine acknowledged the `device_disconnect` that the end itself
sent (the reader took that as "the browser gave the device back", 1000), so a take-over's reason never reached the browser; now only the
browser's own `device_disconnect` makes the acknowledgement the end.

`scriptspice` behaves like QEMU: a new main channel (connection id 0) is a new client and ends every channel of the old one with no message
(`Server.sess` keeps one; an id of an ended client is nobody's), and a usbredir channel id of 3 or more is refused at the link
(`MaxUSBChannels`). The unit tests failed on the old code through this (three redirections at once; a fourth `409 usb_slots_full`
naming `/machine/usb_slots`; ending one keeps the others; a new one takes the freed slot on the same client; the last closes the console).

**The viewer: one holder of the console at a time** *(superseded by "Viewer and USB on one session (2026-12-31)" below: the owner chose option (a))* (decision, taken by default, 2026-12-31). Checked: the viewer's SPICE client is the
browser's, which the relay (`screensession/session.go`) carries byte for byte after the link message; its main channel is the browser's
own conversation with the machine (init, mouse mode, agent, clipboard). The daemon's usbredir channels could be linked on the viewer's
connection id (the relay already reads the viewer's link, and the connection id comes from the main init it relays), or the viewer's
channels on the daemon's, but not without the relay speaking or multiplexing the main channel, and a viewer that ended would take the
redirections with it. That is the phase 2 design question (it matters: the USB button is in the viewer). Until then, `share.go`:

| Arrives | While | Result |
|---|---|---|
| a redirection | redirections hold the console | joins the machine's client |
| a redirection | a viewer holds it | the viewer's sessions end (`a USB redirection took over the machine's console`, close 1001), the redirection joins the same Incus console, and its change-log `redirect` entry says `the console was taken from N screen viewer(s)` |
| a viewer | redirections hold it | refused, `409 screen_in_use` ("take it over"; the viewer UI's existing take-over prompt) |
| a viewer with `take_over` | redirections hold it | `Options.ConsoleTaken` ends them (`a screen viewer took over the machine's console`, close 1001, `unredirect` entries with the reason), then it opens its own console as before |
| an AI client's screen | redirections hold it | `People.InUse` is true for the console, so `screen_in_use` (as for a person); with `take_over` `BeginTakeover`'s finish ends them with the client's reason |
| a second viewer | a viewer holds it | as before: Incus's `screen_in_use` or take-over |

A redirection ends a viewer without asking where a viewer ends a redirection only with `take_over`: a grant is a deliberate act of a person
who confirmed it (phase 2 asks), while a plain viewer open must not end a device by accident. The viewer that is ended may be another
login's (the daemon has one console per machine whoever opened it); the viewer's close reason says why.

**The rate cap throttles** (decision, taken by default, 2026-12-31). `Guard` keeps a token bucket per direction (a second's worth of
`PacketsPerSec` and of `BytesPerSec`; it can go below zero, which is debt) and `Guard.Delay(dir)` says how long to wait until the debt is
paid. `usbsession.Run` calls it after each batch: the browser side stops reading the WebSocket, the machine side stops reading the SPICE
channel, so TCP and QEMU's chardev push back and nothing is dropped or reordered. Time held back is counted
(`stats.throttled_ms_to_machine` / `throttled_ms_from_machine` in the API; the Guard's `ThrottledToGuest/ToHost`). A close (1008) is kept only
for a side that is `AbuseSeconds` (4) of its budget below zero, which a side that is read at the pace `Delay` says never reaches (one
message with thousands of packets does), and its reason names the limit and the value: `usb far over its packet rate (8000/s)`, `usb far over its
byte rate (33554432 bytes/s)`; the in-flight limit says `usb has too many requests waiting (more than 256)`. The numbers did not
change (8000 packets/s, 32 MiB/s): the real-VM run reached 34 MB/s, so the byte cap now throttles that to 32 MiB/s instead of closing. Tests:
a fast sender (sequential 8-byte and 2 KiB round trips against a 200 packets/s and a 100 kB/s budget) is slowed, not closed, with the echo of
every round intact; a side far over the budget is closed with the reason that names it; Guard-level tests for Delay, the cap of a
second's savings and the abuse close.

**For the real-VM recheck.** Three devices through the daemon, with `lsusb` ports 1 to 3 and a bulk echo on each, and QEMU's log empty; end the
middle one (the other two keep echoing, a new one takes the slot); 4 threads of 16 KiB bulk through the daemon: no close, throughput at
about the cap, `throttled_ms_*` growing; a viewer's `take_over` and a plain viewer beside redirections; a redirection while a viewer is open
(the viewer's WebSocket closes with the reason; the guest sees the device); an AI client's screen beside a redirection; stop and reboot as before.

## Viewer and USB on one session (2026-12-31)

The owner chose option (a) of the phase 2 question: the screen viewer and the USB redirections of a machine are on **one SPICE session** to
QEMU. The daemon is the SPICE client of the machine's console (it already was, for the redirections), and it carries the viewer's channels on
that same session, with the same connection id, instead of relaying the browser's own SPICE session byte for byte. Built in
`internal/sharedconsole`; `usbsession`, the REST screens and the AI clients' screens (`mcpscreen`) use it, and `screensession/share.go`
(the arbitration of the fixes section) is gone.

**The parts.** `sharedconsole.Hub` holds one `Client` per machine: the Incus console (one operation), the daemon's main channel linked on it
(one connection id) and the console's channel list. It is made by the first holder and closed, with the console, by the last. Holders:

| Holder | What it is | How it joins |
|---|---|---|
| a person's screen viewer | an `engine.Screen` (`viewerHold`) given to `screensession.Manager.Open` | `Hub.Viewer(takeOver)` |
| an AI client's screen | the same, made by `Hub.WrapEngine(engine)`, which `mcpscreen` is given | `Hub.Viewer` through `OpenScreen` of kind console |
| a USB redirection | `USBHold`: one of the console's three usbredir channels, linked by the daemon | `Hub.USB` |

**The viewer's channels.** Display, inputs, cursor and playback stay the viewer's own SPICE: the relay still reads the link message and checks
the channel type (`allowedChannel`), and the viewer's `Screen.Channel` reads it again, rewrites the connection id to the daemon's (the one
thing it changes; whatever the viewer wrote there is not used), and carries the bytes to the console as before. A viewer's `Screen` also
refuses every type but those four (type 9 and the rest never reach the machine through it, tested). Nothing in the web client changed:
`web/` does not know.

**The viewer's main channel is virtual** (decision, taken by default, 2026-12-31). The daemon owns the real main channel and the viewer
talks to a main channel of the daemon's making: the link is answered with a key of the daemon's (the ticket is not checked, the viewer got
into the session with its own), and then, from what the real main channel told the daemon:

- `MAIN_INIT` (the real session id, the mouse modes, the agent's state, the multimedia time) and `CHANNELS_LIST` (display, inputs, cursor and
  playback only; the usbredir channels are not shown to a viewer) are the daemon's, answered at once. A viewer that comes later is told what the
  machine has now, not what it had when the console was opened.
- Mouse mode: the viewer's request is checked (a mode the machine supports) and passed on; the machine's answer goes to the viewer, and is kept
  for the next viewer. The mouse mode of a machine that a viewer left in client mode is not asked for again.
- Acknowledgements, pings, the viewer's client info: the daemon's connection to the viewer, not the machine's; nothing is passed on. A message
  type that a viewer's main channel does not send ends that channel.
- The guest agent (clipboard, monitors config, the private text input) goes through, with a flow control of the daemon's on each side
  (`sharedconsole/agent.go`): the daemon starts the machine's agent once, whether a viewer is there or not, gives each message of the agent its
  token back the moment it has dealt with it, and a viewer gets its own window (10 messages) and tokens. The viewer's chunks are put together
  into whole messages before the machine sees one (a viewer that leaves in the middle of a message leaves nothing half-said), a viewer that
  joins in the middle of a guest message is given the stream from the next message, and the agent messages that waited for a viewer's tokens are
  dropped when the agent goes. A viewer that has started the agent and leaves tells the guest's agent `VD_AGENT_CLIENT_DISCONNECTED`, which
  QEMU's SPICE server would have done when its client went (the daemon's own client stays).
- What waits for a viewer to read is bounded (4 MiB and 4096 messages): a viewer that does not read is ended with `the viewer did not keep up
  with the machine's console` and never holds the shared main channel back.

*Why this and not the others.* A byte-for-byte relay of the browser's main channel cannot share the connection id (its main channel is its own
conversation with the machine); making the browser speak a protocol of the daemon's would have meant changing the web client and the AI
client's. A virtual main keeps the SPICE the viewer speaks and the daemon checks what passes. The risk is in the main channel's few messages
(agent, mouse mode); the whole screen-client test-suite (about a hundred test runs against the scripted SPICE server: clipboard, text input,
resizes, mouse, audio, pictures) was run once through the virtual main (a temporary switch in the tests, not left in the tree) and passed,
except seven tests that drive the WebSocket front's own control routes (`/ctl/closeall`, `/ctl/notify`) or the SPICE password, which the
virtual main does not have.

**Rules among holders** (the owner's, 2026-12-31): a viewer never ends a redirection, a redirection never ends a viewer, an AI client's
screen is a viewer. `screen_in_use` because of USB, and "a USB redirection took over the machine's console", are gone.

| Event | Result |
|---|---|
| a redirection while a viewer is open | joins the client; the viewer is untouched; the change-log `redirect` entry has no word of a viewer |
| a viewer while redirections exist | joins the same client (no new console, no new main channel) |
| a second viewer, without `take_over` | `409 screen_in_use` (as Incus's one console was), nothing changed |
| a second viewer with `take_over` (or an AI client's) | the first viewer ends with `another viewer took the machine's screen over` (1001), the new one takes its place on the same client; the redirections go on |
| the last redirection ends | the viewer stays (and the console) |
| the viewer ends | the redirections stay (and the console); the last holder to go closes the console |
| the machine stops, or the console is taken from the daemon (`incus console --force`) | the real main channel ends; every holder ends with the machine's reason (the console's own word or the engine's state: `the machine stopped`) |
| the login ends / `DELETE` | only the holder that login or that id made |

A viewer's `take_over` that finds no client of the daemon's opens the console with Incus's `force` (it takes the console from `incus console`
or another daemon, as before); with a client there is nothing to force, and Incus is not asked.

**Decisions taken by default (2026-12-31)**, for the owner to overturn: (1) the main channel virtualized in the daemon, as above, over a
small daemon protocol; (2) one viewer at a time per machine, among people and AI clients alike (the AI client's own rules, `take_over`,
`PersonWindow`, are in `mcpscreen` and unchanged); (3) the daemon, not the viewer, starts the machine's agent, once; (4) the daemon tells the agent
`CLIENT_DISCONNECTED` when a viewer that used the agent leaves; (5) the SPICE password of a viewer's main channel is not checked
(a console has none; the viewer's other channels carry whatever it wrote to the machine's server, which checks); (6) the opening of a viewer now
links the main channel during `POST .../screens` (it did at the first channel before): the answer waits for the console's init, a few
milliseconds on a real console, at most 10 seconds.

**Tests.** `internal/sharedconsole` (against the scripted SPICE server, with the product's screen client as the viewer): a viewer and
three redirections all live on one main channel, a fourth refused naming the count; a second viewer refused, and with `take_over` the first
ended with the reason, the redirections and the main channel untouched; ending the last redirection keeps the viewer, ending the viewer keeps
the redirections, the last holder closes the console; the machine stopping ends the viewer and the three redirections with the machine's
reason; a viewer cannot have channel type 9 (or record, smartcard...), and a made-up connection id is replaced; the agent both ways (clipboard,
a resize through the monitors config), a second viewer finding the agent and the size as the machine has them; mouse mode asked once for two
viewers; `CLIENT_DISCONNECTED`; no agent; holders that start at once make one client and open the console once; an open failure is its caller's.
`FuzzAgentStream` (the framing of the agent's stream; 15 s, 1.7 million runs, no finding). `usbsession`: the same with real sessions and the relay's
`screensession`, and the guard, throttle and end tests as before. `rest/provision`: through the real routes and WebSockets, a viewer (the screen
client over the relay) with a redirection (a usb-host over its WebSocket and a bulk echo), the viewer's key reaching the machine, one SPICE
client, and a take over leaving the redirection open.

**Fix 1 checked.** The previous helper did not run these tests without the fix. With the hub temporarily made to link a main channel (a
client) for every redirection again (a switch in `Hub.USB`, an environment variable, removed after), 6 tests of `sharedconsole`, 5 of
`usbsession` (`TestThreeRedirectionsAtOnceShareOneClient`, `TestRedirectionsStartedTogetherMakeOneClient`,
`TestTheMachineStoppingEndsAllRedirections`, `TestViewerAndRedirectionsAreOneSession`, `TestARedirectionDoesNotEndTheViewer`) and 2 of `rest/provision`
(`TestUSBRedirectEndToEnd`, `TestUSBRedirectSurvivesAViewersTakeOver`) fail: "4 main channels were linked", "the previous client ended: 4 channels
closed" in the scripted QEMU's events, "timed out waiting for the guest". They pass with the fix. The scripted `scriptspice`
(a new main link ends the old client's channels, usbredir ids over 2 refused) is what makes them fail.

**For the real-VM recheck.** On one Incus VM with the viewer and the devices together: (1) a real browser (or the Go client over the daemon's
WebSocket) as the viewer, and three redirections at once with `lsusb` ports 1 to 3 and a bulk echo on each, QEMU's log empty, the
screen's picture and keys working during the echo; (2) end the middle one: the others and the viewer go on, a new one takes the slot;
(3) the viewer's `take_over` by a second viewer: the first closes with the reason, the redirections keep echoing; (4) the guest agent
through the virtual main on a guest with `spice-vdagent`: clipboard both ways, a resize (monitors config), and a viewer that reloads
the page while a device is redirected (the agent's start, the caps again, `CLIENT_DISCONNECTED` accepted by the guest and no hang of a
paste after it); (5) `incus stop`: viewer and redirections end with `the machine stopped`; a guest reboot: the viewer's picture comes back,
the device stays; (6) an AI client's screen (`screen_open` of a console) beside a redirection, and its `take_over` from a person's viewer;
(7) `incus console --type vga --force` by hand: everything ends with the console's reason; (8) the cost of the extra hop on the display
channel (a CPU number for the daemon at a moving picture, before and after: the hop is a rewritten first message, not a copy of the stream);
(9) a viewer's open while the machine's console is slow to answer.
