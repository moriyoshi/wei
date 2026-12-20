# Screens: notes for the code

What users need is in [docs/screens.md](../../docs/screens.md).

- **AltGr on Windows browsers.** A browser there sends AltGr as `ControlLeft` followed
  at once by `AltRight`. The viewer holds a Ctrl back for 40 ms and drops it, with its
  repeats and its release, when `AltRight` follows within 20 ms; any other key, a mouse
  button or its own release sends it first, in order. A lone Ctrl is therefore up to
  40 ms late. Linux (`AltGraph`) and macOS need no filter. It is tested with recorded
  event sequences; no Windows browser was used.
- **Input errors.** If the connection for keys and mouse fails while a screen is
  open, the page says once that some input did not arrive; scripts see it as
  `inputErrors` in the stats.
- **Layouts.** The 737 layouts are in `internal/kblayouts`, built from xkeyboard-config
  2.42 with a throwaway program; `keymaps_test.go` compares every one with
  libxkbcommon's results. `Layout.WithoutSecondGroup` and
  `TestPodmanShortcutsFailWithoutTheSecondGroup` are the negative control for the `us`
  second group of non-Latin layouts.
- **Where the tests are.** The desktop scenarios (`desktop_*`, `screen_*`, `chain_*`),
  `podman_layouts_test.go` and the web UI's browser tests; see [testing.md](testing.md).
- **Watching a screen an AI client holds** (`internal/screenwatch`). The daemon's own viewer of the
  client's screen (`mcpscreen.Session`, a `scrclient`) is the picture; nothing is asked of the guest, so it
  works for a desktop and a console alike and the guest's one-viewer rule is not touched. Each held screen has a
  `Hub`: a copy of the picture in the daemon's memory (uint32 pixels, as the compositor has them), kept up to
  date from the viewer's damage rectangles (`Options.OnDamageRect`), at most every 25 ms, only while somebody
  watches. Each watcher is its own `spiceserver.Server` in `ReadOnly` mode over that copy (`Watch` is a
  `spiceserver.Source` whose inputs do nothing), so the page's viewer is the ordinary one. A watch is an
  `engine.Screen`, so tickets, the 8 channels, the idle rule and the end reasons are the screen sessions'
  own (`screensession.OpenWatch`).
  - *Read-only twice.* The server in `ReadOnly` mode reads and drops everything on the inputs channel,
    answers only the attach and mouse-mode messages on the main channel (agent messages, clipboard, text,
    resize requests are dropped unread), and the source has no path to the client's viewer or the guest.
    `TestHostileViewerReachesNothing` sends every input, clipboard, text and resize call and raw bytes of
    each kind through a spy guest and compares its counters. The same viewer on a server that is not
    read-only does reach the spy (`TestReadOnlyServerNeverCallsItsSource`), so the test can fail.
  - *Slow watchers.* A watcher has a damage list (at most 32 rectangles, then their bounding box) and the
    server's two-job queue; a full queue keeps the damage until `SinkReady`. The hub never waits for one.
    A watcher is sent at most `PixelRate` (24 Mpx/s) pixels a second: more is joined into fewer, larger
    updates. The LZ4 images are encoded once for all watchers (`encCache`, keyed by the content; the first
    asks, the others wait): without it the cost is the encoding per watcher.
  - *Bounds.* The copy is never made for a size beyond `spice.MaxSurfaceDim` / `MaxSurfaceBytes`, which
    are the limits of the viewer that feeds it; a hostile guest's size changes are the viewer's.
    8 watchers a screen, 32 in the daemon, counted apart from the 32 screen sessions.
  - *Ends.* `Hub.End(code, reason)` ends every watcher with a close code of the daemon's own (4001, 4010,
    4011; `api.ScreenClose*`), and `mcpscreen.EndKind` says which a session's end is. A person's own
    session that an AI client takes over (`take_over`) ends with 4001 only when the client's screen is open and
    registered (`screensession.BeginTakeover` marks the sessions before the engine opens the screen, and the
    mark is committed or taken off after): so the page's watch at once finds the client's screen, and a
    failed open leaves the person alone. A session whose screen is cut by the take-over itself in between
    (the guest's one viewer) also ends with 4001, which is right unless the client's attach then fails; that
    window is accepted. A console that is taken from another Incus viewer by force (`take_over` on the
    console) is ended by Incus itself and can't be given back.
  - *The viewer prefers the daemon's code.* A guest's server says "disconnecting" on the main channel, and
    the daemon's close frame with the code is on another: the SPICE client waits for up to 250 ms for a code
    of 4000 and over before it settles on the server's words (`Client.fail`), so a person whose desktop was taken
    sees `taken_over`, not a generic close.
  - *Measured* (a 1920x1080 picture, the server side in one process, the watchers in another, an otherwise idle
    16-core machine): see the journal entry of 2026-12-17.

- **A desktop is for containers only.** `desktopRefusal` in `internal/engine/incusengine/desktop.go` is the one
  place that says no VM (Linux or Windows) has a desktop: `desktopInfo` lists it `available: false` with the reason,
  and `openDesktop`, `InstallDesktopDeps`, `SetDesktopKeymap`, and the launch routes that are not a console's refuse
  with `screen_unavailable` before the agent is asked. A VM's console calls (applications, launch, windows and
  switching for a Windows console, served by the windesk helper) do not go through it. The web page drops the desktop
  entry from the list of a VM (`ScreenTab.tsx`). The guest agent's desktop code is left in place.

- **How the picture is painted** (`web/src/screen/painter.ts`, `perf.ts`, `worker.ts`). The worker picks one painter at the
  start, because a canvas can have only one kind of context. `probeWebGL2` tries WebGL2 on a throwaway `OffscreenCanvas`
  (context with `failIfMajorPerformanceCaveat`, both shaders, the link, `WEBGL_debug_renderer_info`) and refuses a software
  renderer (SwiftShader, llvmpipe: `SOFTWARE_RENDERER`); anything refused is the 2D painter with the reason in the Performance
  panel. The probe is what makes a fallback possible after a shader failure: the real canvas is not touched until it passes.
  - *WebGL2.* One RGBA8 texture (`texStorage2D`) of the guest's size, reallocated when the surface changes; a damage rectangle
    is `texSubImage2D` with `UNPACK_ROW_LENGTH`/`SKIP_PIXELS`/`SKIP_ROWS` straight from a view of the wasm memory (no copy
    in JS); one fullscreen triangle from `gl_VertexID`; alpha is forced to 1 because the guest's alpha byte means nothing. The
    drawing buffer is the box in device pixels (`view` message from `ScreenController.layout`, which also listens for a change
    of `devicePixelRatio`), so the GPU scales; NEAREST for 1:1 and whole-number enlargement, LINEAR otherwise (no mipmaps: a
    reduction under one half aliases text; the 2D path's browser scaling does better there). Pacing is the old
    one: paint at once when idle, on `requestAnimationFrame` when busy; the client's own damage union already joins what comes
    between two frames.
  - *Context loss.* `webglcontextlost` is `preventDefault`ed; frames are dropped while it lasts, and `webglcontextrestored`
    rebuilds the program and texture and paints the whole picture from the client's memory (`surface()` in the wasm entry
    point). A canvas that has had a WebGL2 context can't be given a 2D one, so there is no switch to 2D at that point; the
    worker waits for the restore. `WEBGL_lose_context` has to be taken while the context is alive (a lost one returns null for
    every extension): the test hook `testLoseContext` and `screen-painter.spec.ts` use it.
  - *Screenshots* read the guest's pixels from the wasm memory (`surface()`), not the canvas: the same for both painters and
    independent of the scale.
  - *Forcing a painter* (tests, measurements): `?screen-painter=webgl2|2d` in the page's address, or
    `localStorage["wei.screen-painter"]`; `webgl2` also skips the software refusal. `E2E_PAINTER=` sets it in the
    Playwright runs (`scripts/pw.sh` passes it on). Not offered to the person.
- **Measuring the viewer.** The worker keeps rings of 512 frames (`PaintPerf`): upload and draw time, interval, damage area;
  the Go client counts decode and draw time per message (`Stats.DecodeNanos`, `LZ4Nanos`, `DamagePx`, and a ring of the last 1024
  per-message times, `DrainDrawTimes`). `stats().perf` is what the panel shows. For numbers from a machine without a person,
  `PERF=1 [E2E_PAINTER=..] scripts/pw.sh e2e/perf-screen.spec.ts` runs workloads (idle, repaint, resize on the scripted server;
  idle, terminal scroll, full-screen animation, resize on `internal/screen/perfdesk`, our compositor and SPICE server with
  scripted applications) and writes one JSON line each, with the browser processes' CPU use (`SystemInfo.getProcessInfo`), which
  is where the GPU process's share shows. The container's Chromium has no GPU: WebGL is SwiftShader, so its numbers compare
  painters only with each other. The results are in the journal entry of 2026-12-19.
- **Arrival timing** (where a delay in the picture begins). Off until asked, then bounded rings, nothing logged.
  - *Browser.* `client.Arrivals` (`internal/screen/client/arrivals.go`): the browser WebSocket connection (`jsConn`, an
    `ArrivalSetter`) takes a stamp when the `message` event is delivered, before the bytes are copied, and gives it to the
    recorder with the size; `channel.loop` tells it each display message's type (draw operations, `CopyBits` and stream data
    are draws; acks, pings, surface and monitor messages are the others), and `TakeDamage` tells it the changes were taken
    for painting. A *message* here is one WebSocket message, which is what the daemon read from the machine in one go; a
    *burst* is messages less than 4 ms apart, and the draws of a burst are counted as they are read, so a busy worker
    attributes some of them to the next burst; *arrival to paint* runs from the start of the burst that carried the first
    unpainted draw (a lower bound when the worker is busy: the worker's own busy figure is in the verdict's note). Pauses of
    2 s and longer are `idle`, not gaps. It reaches the page through the stats map (`arr:*`, microseconds), `perf.ts`
    (`arrivalFrom`) and `stats({timing: true})`: the worker turns it on at the first such request and off 5 s after the last.
  - *Daemon.* `screensession/relaystats.go`, in the pump from the machine to the browser of display channels only
    (`lm.ChannelType == Display`; the pump reads at most 64 KiB, so a *chunk* is one read and one WebSocket message). The
    wait is the time spent in `front.Read` and does not include the time the daemon spent in the previous write, so a slow
    browser connection shows as relay delay and cannot look like a gap at the machine; the relay delay is the write's time
    (it blocks when the connection takes the data slower than it comes, which is also how a stalled link looks from here,
    so "in the daemon" means "the daemon waited to hand the data on"). `GET .../screens/{id}/stats` is what turns it on (the
    first answer is empty; it stays on 10 s after each request; `reset=true` starts over). Only the login that opened the
    session may ask on the web listener. A read already waiting when it was turned on is not recorded.
  - *The verdict* is `web/src/screen/verdict.ts`, in the order the data takes: the daemon's waits over 50 ms at half the
    browser's rate or more mean the machine; else the relay's p95 over 20 ms or three writes of 20 ms or more mean the daemon;
    else the browser's own gaps mean the network. Under three gaps over 50 ms it says there are none. Rates, not counts, are
    compared, since the two windows start a poll apart.
  - *Mock.* `web/mock/relaystats.mjs` is the daemon's recorder in node, `web/mock/screens.mjs` times the display channel with it
    and holds chunks back where `/__mock/screen/relay` says (`where: relay|network`, `every`, `stall_ms`); a gap at the machine is
    the test pausing between `ctl/paint` calls. `e2e/screen-arrival.spec.ts` checks the four verdicts.
