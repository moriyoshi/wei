# Sound in the screen viewer (built 2026-12-20)

User-facing text: [docs/screens.md](../../../docs/screens.md#sound), [docs/mcp-screens.md](../../../docs/mcp-screens.md#the-machines-sound).

## What was found

- **When Incus gives a VM a sound device.** `driver_qemu.go` (lxc/incus main) adds `[audiodev "qemu_sound-audiodev"]` with `driver = "spice"`
  (or `none` without SPICE) and `[device "qemu_sound"]` `virtio-sound-pci` when all of these hold: QEMU reports the `virtio-sound` feature,
  the guest OS is **not Windows**, `migration.stateful` is not true, and the architecture is not s390x. There is no config key. The commits
  are "Add support for SPICE audio" (2025-10) and "enable SPICE audio via feature gate" (2026-03). That is why the Debian VM had it
  and `win-desktop` did not.
- **Windows.** Incus excludes it, and the virtio-win ISO 0.1.285 (`build/windows-image/iso/virtio-win-0.1.285-1.iso`, directory listing read
  from its ISO 9660 tree) has no sound driver: Balloon, NetKVM, amd64, fwcfg, pvpanic, qemufwcfg, qemupciserial, qxl, qxldod, smbus, sriov,
  viofs, viogpudo, vioinput, viomem, viorng, vioscsi, vioserial, viosock, viostor. So the box builder installs nothing for sound, and the page
  says so ("No sound device in this machine", with the reason). `raw.qemu.conf` could add a device, but there is no driver to bind to it.
- **Desktop (container).** Nothing carried sound out. Our desktop is `wei-agent desktop run`: our compositor and our SPICE
  server (`internal/screen/spiceserver`) in a process of the signed-in user, one `desktop connect` exec per channel. So the same SPICE
  playback channel serves both kinds, and the viewer has one audio path.

## Design

```
Console (VM):  guest -> virtio-sound -> QEMU spice audiodev -> SPICE playback channel -> Incus console socket
Desktop:       programs -> libpulse -> $XDG_RUNTIME_DIR/pulse/native (our sound server, internal/agent/pulse, in the desktop process)
                  -> mixer: 20 ms chunks, 48 kHz stereo s16 -> spiceserver playbackChan (bounded queue) -> SPICE playback channel
both:          -> daemon (relay only: allowed type 5, one per session, 1 MiB/s cap, counted) -> WebSocket
               -> Go/wasm client (playback.go parsing, bounds) -> worker (audiodec.ts: s16 -> f32, or Opus via WebCodecs AudioDecoder)
               -> postMessage -> page (audio.ts: AudioContext + GainNode) -> AudioWorklet (audioring.ts: jitter buffer, resampler)
```

- **Protocol** (`internal/screen/spice/playback.go`): START (channels 1..8, S16, rate 8000..192000), MODE (raw or Opus; CELT is refused), DATA
  (at most 256 KiB), STOP, VOLUME, MUTE, LATENCY (ignored). A hostile value ends the *sound channel* and tells the page; the session goes on
  (`Client.audioFailed`). Fuzzed: `FuzzPlaybackDecoders`.
- **Opened on demand.** The client opens the playback channel only after `SetAudio(true)` (the person's switch) and closes it on off, so a
  machine whose Sound is off is asked for nothing and the desktop runs no capture. A sound device that appears after the screen was opened
  (a desktop's sound server starts a second after the desktop) is found with `RefreshAudio` (a second ATTACH_CHANNELS).
- **Codecs.** The client advertises Opus only when the worker's `AudioDecoder.isConfigSupported({codec:"opus"})`; else raw PCM. QEMU's
  SPICE server chooses Opus when the client says it plays it. The desktop sends PCM only (48 kHz stereo S16 is 192 KB/s, bounded,
  nothing after half a second of silence). Opus for the desktop would need an encoder in the
  agent, which must stay libc-free: a pure Go Opus encoder does not exist in a form we can rely on, so it is a follow-up (a helper
  program, or PCM over the wire is acceptable on a local link).
- **Latency.** The jitter buffer plays after 120 ms are buffered, drops the oldest down to 120 ms when 300 ms are held (counted), and goes
  silent and re-buffers when dry (counted as an underrun). The desktop's mixer makes 20 ms chunks; its server queue holds
  at most 400 ms and drops the oldest. No SharedArrayBuffer: the page's headers do not make the page cross-origin isolated, so chunks
  are `postMessage`d with their buffers transferred (about 50 messages a second).
- **Page.** Sound switch in the toolbar (off in every session; the volume and mute are kept in `localStorage["wei.sound"]`; a
  popover, not a row, so the toolbar keeps its one row). No device: the switch says "none" and a click shows "No sound device in this
  machine" with the reason for the kind. The AudioContext is made from the press. Never logged, never stored.
- **Daemon** (`screensession`): channel type 5 passes for a person's session, never a watch; one playback channel a session; more than 1 MiB
  in a second closes it (`sound over its rate limit`); bytes are counted in `ScreenRelayStats.audio_bytes`. Record (6) stays refused: no
  microphone anywhere.
- **MCP** `screen_audio_capture`: the daemon's own viewer opens the channel for the length of the clip, whether or not a browser listens.
  Needs the `screen` permission and an open screen. 1 to 30 s, WAV PCM16, mono or stereo, 16 or 48 kHz (default 16 kHz mono), at most 4 MiB. The
  clip is made in memory (gaps where the machine sent nothing are zeros, so the clip is as long as asked), levels are peak and RMS dBFS,
  silent means a peak under -60 dBFS. One capture at a time per screen (`busy`), "no sound device" is a named refusal. The audit line
  has `audio_seconds=` and nothing of the sound. Returned as MCP `AudioContent`.

## The desktop's sound server (2026-12-20)

Why our own, in pure Go, in the desktop process (the same reasoning as the compositor, [screens-internals.md](../screens-internals.md): the
guest is a container we know nothing about, nothing may be required of it, and what a program needs from the desktop is a small protocol we can
serve ourselves):

- A container has **no sound card**, so PipeWire and WirePlumber create no output: no default sink, and `@DEFAULT_MONITOR@` does not exist, so
  `parec` has nothing to capture. PulseAudio needs a `module-null-sink` that its default configuration does not load without a card.
- **WirePlumber wants a session D-Bus** (and `XDG_RUNTIME_DIR` with systemd's user manager); the desktop's private session has a bus only when
  `dbus-daemon` is installed, and a wireplumber started by hand fails with D-Bus errors.
- The packages (pulseaudio or pipewire, pipewire-pulse, wireplumber, pulseaudio-utils for `parec`) must be installed in the guest.
- The web terminal's `XDG_RUNTIME_DIR` may be `/run/user/UID` (see JOURNAL, "Terminal variables, one path") while the desktop's server lived in
  its private directory, so programs started from the terminal did not find it. `PULSE_SERVER=unix:<rd>/pulse/native`, an absolute path like
  `WAYLAND_DISPLAY`, is now part of `ShellEnv` and so of `DesktopStatus.Env` (the host allows it by name, and only as `unix:` and an absolute path).

**The server** (`internal/agent/pulse`, no cgo, no native code; `libcfree_test.go` still passes) listens on `$XDG_RUNTIME_DIR/pulse/native` of the
desktop (directory 0700, socket 0600, `SO_PEERCRED` uid equal to ours or 0). A socket that nothing answers on is stale and replaced; one that
answers is another sound server's, and is left alone (`ErrInUse`): the page says "this machine's own sound server is in use", and its sound
is not captured (no `parec` path: it would bring back the dependency this removes).

Protocol subset (version 35 advertised; a client's version is used up to that, 8 and above):

| Area | Commands |
| --- | --- |
| Session | AUTH (any cookie; the version flags for shared memory are not echoed, so clients send data inline), SET_CLIENT_NAME, UPDATE/REMOVE_CLIENT_PROPLIST |
| Playback | CREATE/DELETE_PLAYBACK_STREAM, REQUEST/UNDERFLOW/OVERFLOW/STARTED/PLAYBACK_STREAM_KILLED (to the client), CORK, FLUSH, TRIGGER, PREBUF, DRAIN, GET_PLAYBACK_LATENCY, SET_PLAYBACK_STREAM_BUFFER_ATTR, UPDATE_PLAYBACK_STREAM_SAMPLE_RATE, SET_PLAYBACK_STREAM_NAME, UPDATE/REMOVE_PLAYBACK_STREAM_PROPLIST |
| Info | GET_SERVER_INFO, GET_SINK_INFO(_LIST), GET_SOURCE_INFO(_LIST), GET_CLIENT_INFO(_LIST), GET_SINK_INPUT_INFO(_LIST); empty lists for modules, cards, samples, source outputs; STAT; LOOKUP_SINK/SOURCE |
| Control | SET_SINK_VOLUME/MUTE, SET_SINK_INPUT_VOLUME/MUTE, SET_DEFAULT_SINK/SOURCE (accepted for our names), SUSPEND_SINK/SOURCE (accepted), MOVE_SINK_INPUT (to our sink), SUBSCRIBE and its events (sink, sink input, client) |
| Refused with PA_ERR_NOTSUPPORTED | CREATE_RECORD_STREAM and the other record commands (until the microphone exists: then CREATE_RECORD_STREAM maps to it), upload streams and the sample cache, KILL_*, LOAD/UNLOAD_MODULE, source volume and mute, ports, cards, SHM/memfd/srbchannel |
| Other | EXIT: PA_ERR_ACCESS; EXTENSION: PA_ERR_NOEXTENSION; an unknown number: PA_ERR_COMMAND |

One sink, `desktop` (description "Desktop", index 0, s16le 2ch 48 kHz), and its monitor source `desktop.monitor`. The names `@DEFAULT_SINK@`,
`@DEFAULT_SOURCE@`, `@DEFAULT_MONITOR@`, and no name, mean them.

Streams: any rate 1..384000, 1 to 8 channels, formats u8, s16, s24, s24-32, s32, float32 (le and be); a-law and mu-law are refused. A client that
names its format (version 21+, `pa_stream_new_extended`: GStreamer's pulsesink does, and first probes with a bare "pcm" and an empty sample
spec) is answered with the spec chosen from the `format.*` properties it gave (a range or a list leaves the choice to us: 48 kHz stereo s16, or
the spec if that is valid); a value that cannot be played is PA_ERR_INVALID. Channels are downmixed by their channel map (mono to both sides,
front pairs as they are, rear and side at 0.8, centre at 0.707, LFE dropped, AUX by parity). Volume is PulseAudio's cubic scale, the
mean of a stream's channels, at most +12 dB; the sink's volume is per output channel. Resampling is linear (up) or a box average (down).
Buffer attributes follow `fix_playback_buffer_attr`: target 250 ms, request size 20 ms, prebuffer = target, maximum 2 MiB, all on frame boundaries.

**Mixer and clock.** `RunClock` ticks every 20 ms from a monotonic deadline (a stall of more than 200 ms is skipped, not caught up) while any
stream exists, and sleeps when there is none. Each tick every stream that has prebuffered and is not corked contributes 960 frames; the stream
asks its client for what is missing when that is at least one request (`REQUEST`), reports a dry queue once (`UNDERFLOW`, or answers a pending
DRAIN) and goes back to prebuffering. The sum is clamped to s16 and handed to the listeners (the SPICE playback channels that are open). With
no listener nothing is converted; the clock and the streams run all the same, which is what clients need. Silence is sent for half a second
after the last sound, then not at all, as before. A muted stream or sink makes silence.

**Bounds.** Frames: a packet at most 256 KiB, audio data at most 1 MiB, anything with a shared-memory flag ends the connection; an unauthenticated
connection has 30 s to send AUTH. 32 clients, 64 streams (16 a client), 2 MiB a stream and 32 MiB in all (data beyond it is dropped, the client gets
OVERFLOW, `Stats` counts it). Tagstruct reading never goes past the packet (sticky error, lengths checked before they are used, proplists keep at most
64 text values of 1 KiB). A client that does not read (512 frames waiting, a 10 s write deadline) is closed. A protocol error ends only that
connection. Fuzzed: `FuzzPacket`, `FuzzTagReader`, `FuzzData`.

**Latency.** The server's own is one chunk, 20 ms (the sink's reported latency); the viewer's jitter buffer adds 120 ms. Measured on the real
container: `paplay` started at t, the page's first received sound at t + 241 ms (including `paplay`'s own start and a 40 ms poll), 100 to
120 ms buffered on the page afterwards, no underrun, no drop.

**Sources and licences.** The wire format was read from PulseAudio's source (`src/pulsecore/native-common.h` for the command numbers,
`tagstruct.c`/`tagstruct.h` for the tags, `protocol-native.c` for the argument order of each command and its reply by version,
`pstream.c` for the frame descriptor and the seek modes, `src/pulse/stream.c` for what libpulse checks in a reply) and GStreamer's
`ext/pulse/pulsesink.c` and `pulseutil.c` for what a format-based client expects. PulseAudio is LGPL-2.1-or-later and GStreamer LGPL-2.1-or-later:
they were read as the specification of a protocol, and no code was copied; the numbers and layouts are facts of the protocol, and the code in
`internal/agent/pulse` is ours. No other implementation was copied from; pure-Go clients such as `jfreymuth/pulse` (MIT) exist and were not used.

**Real tests** (Debian 13 container, no PulseAudio or PipeWire installed, only clients): `pactl info`, `list sinks|sources|sink-inputs|clients|modules|cards`,
`stat`, `set-sink-volume`, `set-sink-input-volume`, `set-sink-mute`; `paplay`, `pacat`, `sox play`, `aplay -D pulse` (ALSA's pulse plugin),
`gst-launch-1.0 audiotestsrc ! pulsesink`, and Firefox ESR (a sink input "AudioCallbackDriver", float32 stereo 48 kHz); `parec` (record) and
`pactl play-sample` are refused with "Not supported". `test/screen` and the unit tests cover the same with a client written to libpulse's
behaviour (`client_test.go`).

## Not done: the microphone (record channel)

Design only. A VM's SPICE record channel would let a page send the person's microphone to the machine. Rules if it is ever built:

1. **Consent**: a separate switch, "Microphone", off in every session, never remembered on; turning it on states what it does ("the machine
   hears your microphone while this is on").
2. **Browser permission**: `getUserMedia({audio})` is asked from the press; a refusal leaves the switch off and says why. The browser's own
   recording indicator is the second signal.
3. **Per-session**: ends with the session, the tab hidden for more than a minute, or the screen being taken over.
4. **Never stored**: no recording on the page or in the daemon; the daemon relays bytes (type 6 allowed only then, one channel, capped at
   the same 1 MiB/s) and counts them; nothing is logged. A watch and the MCP tools never get it. AI clients never receive or send microphone data.
5. The Opus encoder is the browser's (`AudioEncoder`) or raw S16.

## Windows

Nothing to install: see above. The page's reason for a console says Incus gives no device and Windows has no driver.
