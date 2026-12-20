# Lossy compression of damaged tiles (plan, 2026-12-20; phases 0 and 1 built, see "What was built" at the end)

Companion to [screen-video.md](screen-video.md). That note shows a video area costs 25 to 29 MB/s as LZ4 and sketches MJPEG streams. This one plans the
step before streams: send *regions that change like a photograph* as JPEG, keep text and UI lossless, and make the lossy picture sharp again once it
is still. Sources for protocol facts are listed at the end.

## 1. Today's path and cost

- `compositor` calls `displayChan.Present(frame, damage)` (`internal/screen/spiceserver/display_chan.go:119`) with a **list of damage rectangles**, not a tile
  grid. Each is copied to a pooled XRGB buffer (alpha byte 0), at most `MaxQueuedJobs` frames queued (else the damage waits for `SinkReady`).
- `doFrame` cuts each rectangle into **bands of at most 256 rows** (`maxBandRows`), LZ4-compresses each (`spice.EncodeLZ4Image`) when the client has the LZ4 capability
  and the result is smaller, else sends a raw 32-bit bitmap, as one `DRAW_COPY` (Rop PUT, no mask). One message per band; `srv.dispBytes/rawEq` already count wire bytes vs raw.
  So there is no per-tile state anywhere: nothing remembers what was sent where or how often it changed.
- Measured earlier (screen-video.md, JOURNAL 2026-12-19): player area ~250k px at 30 fps = 25 to 29 MB/s, ~320 KB a draw message (LZ4 barely compresses video: ~1.0 MB for 250k px raw
  is 4 B/px, so LZ4 is ~90 to 100% of raw), 2.1 ms (3.8 p95) wasm decode a message, 56 to 60 fps, arrival to paint 7 / 30 / 84 ms (WebGL2, p50/p95/max).
- The client decodes only raw bitmaps, LZ and LZ4 (`internal/screen/client/display.go:352 imageRGBA`; everything else, JPEG included, hits `default:` "image type ... not supported" and the draw is
  dropped). The wire parser already reads `ImageJPEG` and `ImageJPEGAlpha` (`spice/image.go:136,172`). The client asks the server for `PreferredCompression` off/lz/lz4 only (`client.go:689`).
- The perfdesk `animation` workload (`internal/screen/perfdesk/main.go:176`: 30 Hz, window of the whole screen less 80 px, content that does not compress) is the existing rig for the byte budget.

## 2. Classifying damage

Work on a **grid of 16x16 cells** (the JPEG MCU for 4:2:0), kept per display channel: for each cell a small record (`changes` bitmask of the last 32 frames, `lastChange` time, `class`, `classSince`,
`stillSince`). Memory: 1920x1080 is 8160 cells at ~16 B, under 150 KB; bounded by the surface size, which the viewer limits (`MaxSurfaceDim`).

Per frame, from the damage list and the frame's pixels (only pixels already being copied; no extra pass over undamaged cells):

| signal | text/UI (lossless) | photo/video (lossy candidate) |
|---|---|---|
| change frequency of a cell | rare, bursty (typing, scrolling steps) | changed in at least 12 of the last 20 frames at 10 Hz or more |
| colour count in the cell (hash of the 256 pixels into 64 buckets) | few (< 16 distinct) | many (> 48 of 64 buckets) |
| horizontal gradient energy / edge ratio | long flat runs, hard edges, repeated rows | smooth, noisy, no flat runs |
| region size | small | connected cells forming a region of 96x96 px or more (screen-video.md's figure) |
| surface (Wayland) | the window's app id and role are *hints*: a surface whose damage is a rectangle covering most of the surface for 15 of 20 frames is a video/game surface; a terminal, an editor or a toolkit with a regular grid of damage is not | see left |

The surface hint is the strongest, because the compositor knows which `wl_surface` a damage came from (`internal/screen/compositor/surface.go`, `render.go`) and a video player damages
one big sub-rectangle every frame. Cell-level signals decide for content the surface rule cannot see (a browser page with a video inside is one surface, mostly still).

**Hysteresis.** A cell becomes `lossy` only after the lossy signals held for 0.3 s (6 of 8 frames at 20 fps), and goes back to `lossless` only after 1 s with no change (which is also when refinement ends, section 4) or when
the colour-count signal says "few colours" for 10 frames in a row (a player's black bars, a pause screen). The region's rectangle is the bounding box of connected lossy cells, snapped to 16 px, and only
grows or shrinks by whole cells and no more than once per 250 ms, so the border does not crawl. A region is never smaller than 96x96 px: below that the CPU and the seam cost more than the bytes save.
Anything doubtful stays lossless: the cost of wrongly lossy text (blur) is higher than of wrongly lossless video (bytes).

## 3. Encodings and where they decode

**Image types in SPICE.** `SPICE_IMAGE_TYPE_JPEG` (105) carries a JFIF stream for an opaque image; `JPEG_ALPHA` (108) carries a JPEG plus a separate alpha channel (a
flags byte, jpeg size, data size, then jpeg + alpha as LZ). Both are already parsed by `spice.DecodeImage`. Our frames are opaque (the guest's alpha byte means nothing; WebGL forces alpha 1), so we use JPEG only and
never JPEG_ALPHA. The cursor is on its own channel and is untouched.

**Decoder: in Go, in the wasm client, not `createImageBitmap`.** The Go client keeps the framebuffer synchronously in wasm memory and applies draws in message order; an asynchronous browser decode (`createImageBitmap` /
`ImageDecoder` in the Worker) would reorder against later lossless draws over the same box and needs a round trip through the bridge. `image/jpeg` is in the Go stdlib, compiles to wasm, and decodes into `YCbCr`
(then a conversion loop to RGBA, the only code to write). **The wasm decode time was not measured** (no browser here): native numbers below; plan on 2 to 3x slower in wasm and measure it in phase 0.
The existing `createImageBitmap` path (`web/src/screen/video.ts:164`) stays for MJPEG *streams*, where order is the stream's own.

**Go encoder, benchmarked** (`image/jpeg`, Go 1.27, native linux/amd64 on this 16-core WSL machine, one goroutine, `-p MemoryMax=1G`; a throwaway program, not in the repo: the encoder over synthetic 256x256, 640x390 and 1280x720 images).
"photo" is fractal value noise with 3% grain, "grainy" the same with 12% grain, "perfdesk" the animation workload's pattern (the worst of the three). Raw is 4 B/px.

| content | size | quality | bytes | % of raw | encode | decode | PSNR |
|---|---|---|---|---|---|---|---|
| photo | 1280x720 | 60 | 29 KB | 0.8 | 12.0 ms | 4.7 ms | 39.1 dB |
| photo | 1280x720 | 75 | 40 KB | 1.1 | 12.3 ms | 4.8 ms | 39.8 |
| photo | 1280x720 | 95 | 180 KB | 4.9 | 15.7 ms | 7.2 ms | 40.8 |
| photo | 256x256 | 75 | 3.4 KB | 1.3 | 0.86 ms | 0.40 ms | 39.8 |
| photo | 256x256 | 95 | 13 KB | 5.1 | 1.08 ms | 0.51 ms | 40.8 |
| grainy | 640x390 (250k px) | 60 / 75 / 85 | 23 / 35 / 57 KB | 2.3 / 3.5 / 5.7 | 3.7 / 4.0 / 4.4 ms | 1.6 / 1.8 / 2.3 ms | 29.1 / 29.3 / 29.4 |
| perfdesk | 640x390 | 60 / 75 / 85 | 22 / 28 / 38 KB | 2.2 / 2.8 / 3.8 | 3.4 / 3.5 / 3.7 ms | 1.6 / 1.7 / 1.8 ms | 25.3 / 25.9 / 26.3 |
| UI (pseudo text on flat) | 256x256 | 75 / 95 | 33 / 60 KB | 13 / 23 | 1.3 / 1.4 ms | 0.8 / 1.0 ms | 30.6 / 43.1 |

Reading: (a) **cost is almost flat in quality and linear in area, about 14 ns/px (3.5 ms per 250k px, 12 ms per 1280x720)**: one core at 30 fps spends about 10% on the player area, 35% on a 720p
video; strips of 64 rows in a few goroutines bring a 720p frame under 4 ms wall time (the agent runs on the user's machine: cap at 2 goroutines and 25% of one core's budget, section 5). (b) Bytes: the player
area at q75 is **28 to 35 KB a frame, 0.85 to 1.05 MB/s at 30 fps, 25 to 30 times under LZ4's 25 to 29 MB/s**; q60 saves a further 20%, q85 costs 40% more. (c) Text is where JPEG is bad: the UI tile is
13% of raw at q75 (LZ4 does better on flat colour) and 30 dB, with visible ringing. This is why classification matters. (d) My synthetic images are noise with smooth structure; a real film frame
has more structure and compresses somewhat differently, so the figures are order-of-magnitude. The real check is the perfdesk rig with a recorded clip (section 6).
Go's encoder fixes **4:2:0** chroma and standard tables (no `Options` for subsampling, no optimised Huffman): at q85 and above 4:2:0 shows on red/blue edges, which is why *sharp* uses refinement
instead of a high JPEG quality. A 4:4:4 encoder would be a fork of `image/jpeg` (about 300 lines changed); not planned.

**WebP lossy.** Not in Go's stdlib (`golang.org/x/image/webp` decodes lossless/lossy but does not encode); encoding needs libwebp (cgo, banned in the agent: `libcfree_test.go`) or a pure-Go VP8 key-frame
encoder that does not exist. Browsers decode it, but our decode is in Go wasm and x/image's decoder is slow. Not worth it; revisit only with the helper process below.

**Streams (the next level).** For a region that changes at video rate for seconds, SPICE `STREAM_CREATE/DATA_SIZED/CLIP/DESTROY` (decoded by the viewer already, `client/video.go`, `web/src/screen/video.ts`) saves
per-message overhead, lets the *browser* decode (MJPEG via `createImageBitmap`; the GPU path), and gives one logical frame per tick that the WebCodecs queue can drop (latest wins), which a DRAW_COPY series cannot. Byte cost
equals per-region JPEG. **Order: JPEG draws first (works for any change rate, also for the long tail of mixed regions), MJPEG streams second (same encoder, only the message wrapping, and a
`STREAM_CLIP` for window overlap), VP8/H.264 only through an optional helper process** (as screen-video.md says: 0.25 to 1 MB/s for the player area, a quarter to a half of MJPEG; needs stream reports and keyframes). Stream
data is also only sent if the viewer advertised the codec, which the viewer does from `isConfigSupported` plus MJPEG.

## 4. Progressive refinement

A lossy cell must never *stay* lossy. Per region (the bounding rectangle of cells that have been lossy and are now still):

1. When a cell/region is first sent lossy, mark it `dirtyLossy` and remember the frame it came from only as "needs a lossless send" (the pixels are re-read from the compositor's current frame; no copy kept).
2. After **N = 250 ms** (sharp 150, balanced 250, fast 500) with no new damage in the region, the next `doFrame` sends it again: the same box, **lossless LZ4** (or raw if larger), as an ordinary `DRAW_COPY`.
   If a cell changed meanwhile, the timer restarts; a cell that is the target of a new lossy send is not refined.
3. The refinement is **cut into cells of at most 64 rows, sent at low priority**: it is skipped when a frame job is queued, never in the window of messages the client has not acked (`sendWindowed` already
   gives the bound), and capped at 4 MB/s and 1 outstanding refinement message. The queue is the list of `dirtyLossy` regions, at most 64 regions (a 65th merges to the bounding box), and a region whose
   size exceeds 1/4 of the screen is refined in bands from the top, each only after the previous one was acked. Nothing grows without bound: the state is the grid.
4. **No flicker.** The client applies a DRAW_COPY to its framebuffer in one `PutPixels` and paints with the frame, so old pixels are replaced with new ones in one paint; there is no clear. The
   only visible effect is the lossy-to-lossless change itself (sharpening). A paint may be between the two messages of one region; refinement messages for one region are sent in one burst (the scheduler
   paints once per burst, `scheduler.ts`). The refined pixels are close to the lossy ones (PSNR 30 to 40 dB), so no luminance jump; the 4:2:0 chroma bleeds at q85, and refinement removes it.
5. **Text stays sharp** because text is classified lossless to begin with; refinement is the safety net for a misclassified cell (a page that scrolls fast, then stops: the lossy tiles are sharpened 250 ms after the last scroll).
6. A client that connects mid-stream, a resize or a `PreferredCompression` change forgets the grid and sends the whole frame lossless (the full frame goes through `Resized`).

A lossless re-send of 250k px is up to 1 MB once, 250 ms after the video stops: a one-time cost, small against the saving (1 s of lossy video is about 1 MB; of LZ4, 27 MB).

## 5. Adaptivity and settings

**Controller** (in the display channel, once a second, cheap): inputs are the *link* (bytes the server sent and acked per second; the SPICE ack window already ties sends to client acks, so the
unacked window is a direct queue-depth signal), and the *client's own numbers* (the scheduler's arrival-to-paint p95 and decode share, reported back; today the client keeps them in `Arrivals` and `DrainDrawTimes` but sends
nothing: a small new client-to-server message on the display channel, or the daemon reading them off the stats endpoint it already serves, `GET .../screens/{id}/stats`; decision for phase 2).
Action space is three values per region, not continuous: JPEG quality (50 / 65 / 78 / 88), a frame cap for lossy regions (60, 30, 20, 15 Hz) and the lossy-region size threshold. Rules: if the unacked window is
over 50% for 1 s or arrival-to-paint p95 is over 60 ms, step down one notch (quality first, then frame rate); if both are good for 5 s, step up one notch; one notch per 2 s (hysteresis against oscillation);
a global per-session cap on lossy bytes (default 6 MB/s, which is the WAN-ish bound) and a CPU cap (at most 25% of one core in encode time per session, 2 goroutines; over that the cap drops
the frame rate first, so the user's machine is never driven by a video). A second session gets its own grid and its own controller; the guest has one viewer anyway.

**Setting** "Picture" in the screen options (`ScreenTab`/the desktop settings, stored with the desktop's other settings, API field named in `api/openapi.yaml` first): **Sharp** (lossless always; the
controller off; today's behaviour), **Balanced** (default: classification on, q65 to 78, refinement at 250 ms), **Fast** (q50 to 65, lower thresholds, 15 Hz lossy cap, refinement at 500 ms). Refuse unknown values
naming the field (AGENTS.md). The viewer sends nothing; the server decides, so an old viewer works: it only gets JPEG if it advertised the capability (below).

**Capability.** SPICE has no capability for JPEG (a client is assumed to decode every image type it gets; spice-server tests `enable_jpeg` and the compression mode, not a client cap). So we add our *own*
display capability bit (in the unused range, next to `DisplayCapLZ4Compression`, documented in `spice/constants.go`), which the new client advertises. The server sends JPEG only to a client with it. Old
viewers and the daemon's own watchers over the read-only server (`screenwatch`) get lossless. Tests prove both.

**MCP screenshots are always lossless.** An agent reads the picture to decide things (text, small icons, pixel values), a 250 ms blur window or a 4:2:0 colour shift would be an invisible, intermittent
error in its input, and bytes do not matter there (the daemon is the viewer, no link; `screenwatch.Hub` copies the framebuffer, not the lossy stream). The hub reads the compositor's pixels or the daemon's client framebuffer after
refinement, never a lossy wire image; and the watcher server in read-only mode runs the "Sharp" policy. A screenshot taken while a region is still lossy (the viewer's framebuffer) is therefore not what the hub copies
from; the hub's source is the daemon's own viewer of the guest, which gets the lossless refinement too, so a screenshot call waits at most one refinement delay (`wait_for_stable`-style) if a lossy region is open.

## 6. Correctness, safety and tests

- **Colour.** Go's `image/jpeg` encoder converts RGB to YCbCr with the JFIF full-range BT.601 matrix, and its decoder inverts it; the round trip within our code has no gamma step (pixels are sRGB bytes in and out;
  nothing converts to linear). The browser-side `createImageBitmap` path must pass `colorSpaceConversion: "none"` (stream path only) to avoid colour management drift. Test: a ramp of 256 grey levels and the six primaries, mean
  absolute error under 2 levels at q75, no per-channel bias over 1.
- **Alpha.** Only the opaque desktop surface 0 is lossy. Cursor is separate; transparent surface contents are already composited by the compositor into the XRGB frame. JPEG_ALPHA unused. Guard: lossy is never
  used when `f.Pix` carries a non-opaque alpha (it does not today; assert in the code, test it).
- **Seams.** DCT blocking shows at the boundary of two regions with different treatment, and the 4:2:0 chroma of a block averages neighbours *inside* the encoded rectangle only. Rules: lossy
  rectangles are snapped outward to 16 px (the extra pixels come from the frame, so they are correct, only re-encoded); a region is one JPEG per rectangle (not per tile), so interior tiles have no
  seams at all; neighbouring lossy and lossless regions share a border, so a 1-cell feather (refined first) is not needed at 16-px snapping. Test: encode a video region next to text, assert the
  difference between each decoded boundary column and the lossless frame stays within the interior error and shows no step (the column-difference pattern at x=region edge is no larger than
  at x=8 inside), PSNR and SSIM (7x7) thresholds on golden images (`internal/screen/spiceserver/testdata/lossy/*.png`, a photographic crop, a UI crop, a mixed one): photo at q75 above 30 dB, SSIM above 0.92; UI never lossy.
- **Both painters.** Lossy pixels land in the client's framebuffer (`PutPixels`) like any draw, so the WebGL2 (`texSubImage2D` from wasm memory) and the 2D painter show the same bytes; one Playwright check on each
  (`E2E_PAINTER=webgl2` and `2d`) that a refined region equals the lossless frame after 600 ms.
- **Memory and DoS.** The grid is bounded by the surface; a JPEG from a server is limited by the existing 16 MiB / dimension checks plus `image/jpeg`'s own limits, the decoder allocates `w*h*1.5` bytes (size checked against
  `MaxSurfaceBytes` *before* decoding via `jpeg.DecodeConfig`); a hostile server sending a JPEG whose header size differs from the DRAW_COPY box is refused (`checkSource` style). Fuzz: `jpeg` data into `imageRGBA`, capped under
  `systemd-run MemoryMax` (see memory note).
- **CPU in the guest.** Encode is counted (`Server.encNanos`, like `LZ4Nanos`) and capped by the controller; with the setting on "Sharp" or no JPEG capability the lossy code is never reached.
- **Tests that fail without the feature.** (1) *Byte budget*: perfdesk `animation` at 640x390, 30 Hz, 10 s, Balanced: the server sends under 1.5 MB/s (today 25 MB/s; asserted as under 5% of the LZ4 total) and `rawEq`
  is unchanged. (2) *Text stays sharp*: a scripted window with text scrolls while a video region plays; text cells stay byte-identical to the frame on the wire (never lossy), and a text cell that was
  forced lossy equals the frame within 600 ms of the last change. (3) *Controller*: a fake slow link (`spiceserver` test hooks `MaxQueuedJobs` and delayed acks) lowers the quality in at most 3 notches and
  raises it back; no oscillation (at most 2 changes in 10 s of steady state). (4) *Old viewer*: no JPEG capability means no JPEG on the wire. (5) *Hostile JPEG* in `client`. (6) Refinement queue bounded: 1000 random
  regions leave at most 64 queued and the grid's memory unchanged.

## 7. Phases and VM consoles

| phase | what | estimate | measure |
|---|---|---|---|
| 0 | Client decodes `ImageJPEG` (Go `image/jpeg` to RGBA, size checks, fuzz) plus our capability bit; wasm decode benchmark in a browser; unit tests | 2 days | wasm ms per 250k px (expected 3 to 5), decode share in the Performance panel |
| 1 | Server grid and classifier (surface hint plus cell signals, hysteresis), JPEG DRAW_COPY for lossy regions, refinement at 250 ms, Picture setting (Sharp/Balanced/Fast) in API, UI, docs/screens.md; MCP stays lossless | 6 to 8 days | perfdesk bytes/s and encode ms/frame; PSNR/SSIM goldens; misclassification on terminal, editor, browser scroll workloads |
| 2 | Controller driven by acks and client arrival-to-paint, per-session caps; stats in the Performance panel | 3 days | quality over time under `tc` throttling in the podman rig; p95 arrival to paint |
| 3 | MJPEG streams for sustained regions (STREAM_CREATE/DATA/CLIP, keyframe-free), same encoder | 3 to 4 days | message count, browser decode share vs phase 1 |
| 4 | Optional VP8/H.264 helper (`ffmpeg`/VA-API package), stream reports | 1 to 2 weeks, only if bytes over slow links stay a complaint | 0.25 to 1 MB/s |

**Expected saving, video workload (250k px, 30 fps):** 25 to 29 MB/s down to about 0.8 to 1.1 MB/s in Balanced (q65 to 78), a 25 to 30 times cut, at 10% of one core for the encode (native; the
agent's budget caps it). After a video stops, a one-off lossless refinement of up to 1 MB. VP8/H.264 would add another 2 to 4 times, at the cost of a helper and latency.

**Risks:** misclassifying text (blur; mitigated by lossless default, hysteresis, refinement), wasm decode cost in the browser (measure in phase 0; if it is above 8 ms a 250k px message, move to
`ImageDecoder` in the Worker with order kept by sequence numbers), CPU use in the guest, no 4:4:4 in Go's encoder, extra state in the display channel, client/server skew (capability bit protects).

**VM consoles.** What we get depends on QEMU's SPICE server, whose Incus-generated config is `[spice] addr, disable-ticketing, unix` only (screen-video.md); `raw.qemu.conf` with a `[spice]` section works (VM stopped).
spice-server does produce JPEG, but **only in the QUIC branch of `dcc_compress_image`** (`case SPICE_IMAGE_COMPRESSION_QUIC: if (can_lossy && enable_jpeg ...) compress_jpeg`), which is reached when the compression
mode is QUIC or auto-glz/auto-lz choosing QUIC for photographic bitmaps. `enable_jpeg` is on for `jpeg-wan-compression=always`, or `auto` when the connection is low-bandwidth (`dcc_is_low_bandwidth`);
quality is **fixed at 85** (`jpeg_quality = 85` in the DCC constructor): not configurable. Our client sends PREFERRED_COMPRESSION lz/lz4/off (`client.go:689`) and **cannot decode QUIC, GLZ or JPEG**, so the server never
takes that branch for us: JPEG on a console needs (a) Phase 0's JPEG decode, (b) a QUIC decoder in Go (about 1 week; the format is in spice-common `quic.c`), since QUIC is also what the server uses when `can_lossy` is false, (c) `jpeg-wan-compression=always` and `image-compression=quic` (or auto_glz plus a GLZ decoder) in `raw.qemu.conf`. The QEMU option names (`image-compression`,
`jpeg-wan-compression`, `zlib-glz-wan-compression`, `streaming-video`) are from QEMU's documentation and **were not tried on a real VM here**. Earlier measurement: QEMU's console draws are many small (~400 px)
rectangles at 2600 a second, 2.4 to 4 MB/s, which is a small-rectangle problem more than a photograph problem; lossy would help little and risks QUIC blur on text. **Recommendation: nothing for VMs
beyond phase 0** (the client then survives a server that sends JPEG: today it drops those draws and the area freezes); revisit with a measured WAN case. A *client-side* alternative for VMs: none (the bytes are
already sent).

## What was built (phases 0 and 1, 2026-12-20)

**Protocol (private, ours only).** Capability `DisplayCapLossyPicture = 96` (the server announces it only when lossy is allowed; the viewer announces it when it can decode JPEG), client
message `MsgcDisplayPicture = 200` (u8 mode 0 sharp, 1 balanced, 2 fast; u8 flags, bit 0 = "send the whole picture exact"), image flag `ImageFlagRefine = 1<<7` on the LZ4 images
that make a lossy area exact (statistics only). A viewer without the capability is never sent JPEG; a read-only server (screenwatch) and `Options.NoLossy` never offer it. The daemon's own
MCP viewer does not ask for it, so `screen_screenshot` is always lossless. An unknown mode ends the channel.

**Viewer (phase 0).** `internal/screen/client/jpeg.go`: `jpeg.DecodeConfig` first (size equals the descriptor, inside the surface, at most 4 MiB of data) and only then the decode, BT.601 to
RGBA (alpha plane of `JPEG_ALPHA` through `spice.DecodeLZAlpha`, **not checked against a real JPEG_ALPHA producer**: our server never sends it). A draw that cannot be decoded drops only
itself, is counted (`jpegDrops`), and the area is asked for again (resync, at most once a second). `FuzzJPEG` ran 25 s under a 4 GB cap, 428 000 inputs, no crash.
*Decode time*, native Go: 8.1 ms for 1280x720. In the wasm build (node's engine): 1.65 ms for 256x256, 6.0 ms for 640x390, **22 ms for 1280x720**, and in Chromium on the perf rig 24.6 ms for the
animation's 640x390-ish area. That is over the 8 ms the plan allowed, so the fallback was built: for images of at least 64k pixels the Worker hands the bytes to `createImageBitmap`
(`colorSpaceConversion: "none"`), reads the pixels back through an `OffscreenCanvas` and writes them into the wasm memory; the display goroutine waits for it, so **draw order is kept** (a
`JPEGDecode` hook in `client.Options`; an error falls back to the Go decoder). Small images stay in wasm (about 1.5 ms for 256x256). Measured in the rig, 640x390 area: 9.2 ms a message in
the browser path (worker busy 29%) against 18.6 ms in wasm (busy 57%); 1280x720 photo: 11.7 against 22.1 ms. `?screen-jpeg=wasm` (or the `wei.screen-jpeg` key of localStorage)
forces the Go decoder, for comparison. The wasm file grew from 1 258 093 to 1 260 522 bytes gzipped (limit 1 300 000).

**Server (phase 1).** `spiceserver/lossy.go`. The compositor tells which surfaces look like video (`Frame.Hints`: at least 15 of the last 20 commits damaged at least half of the surface, within
2 s, at least 96x96; it expires after 1 s without damage). The display channel keeps a copy of the frame (the shadow) and a 16x16 cell grid. A cell touched by damage is *busy* when it
changed within `gap` of the last time and either its surface is hinted and it changed in at least `hintFreq` of the last 20 frames, or in at least `freq` of them. A busy cell is a candidate
when it has at least `colours` colours (occupied buckets of 64 over the cell's pixels; 128 pixels at least) or, when hinted, more than 15 colours. A cell goes lossy after `lossyAfter` of
continuous candidacy and exact again after 3 missed touches, 10 touches with fewer than 16 colours, or `stillBack` (1 s) without damage. Lossy cells form connected regions, kept only when
their bounding box is at least 96x96 and they hold at least 24 cells; they are recomputed at most every 250 ms. Each frame sends one JPEG per rectangle of lossy cells (16-aligned: a JPEG
box never starts or ends inside a cell, so no seams) and the exact remainder as LZ4; a JPEG over a quarter of the raw size is sent exact. The picture of each setting:
Balanced q72, lossy after 0.3 s, refine after 250 ms; Fast q55, 0.15 s, refine after 500 ms; Sharp never. **Refinement:** a pending list of at most 64 rectangles (nearest ones are merged), sent
as LZ4 in bands of at most 64 rows by a 4 MB/s token bucket, only while no new damage is queued. The viewer's choice is per channel, changes at run time and "resync" queues one full-screen
exact job (never two). Counters in `Stats` (`LossyBytes`, `RefineBytes`, `ExactBytes`, `LossyDraws`, `RefineDraws`, `EncodeNanos`) and in the viewer's snapshot
(`bytesLZ4/JPEG/Refine`, `jpegNanos`, `jpegDrops`), shown in the Performance panel ("Decode ... JPEG %", "Picture bytes by encoding").

**The page.** A **Picture** select (Sharp, Balanced, Fast) for a desktop, not for a console (QEMU is not told: phase 1 does nothing for VM consoles) and not for a watch. It is in the status
line, left of "Performance", **not in the toolbar**: with it the toolbar wrapped to two rows at 1280x800 (it is 1002 px wide there and was already full), which `fit.spec.ts` rejects. It is kept in
`localStorage["wei.picture"]`, sent on connect and when changed.

**Deviations from the plan.** The first lossy picture comes after about 0.7 s, not 0.3 s (12 of the last 20 frames must be busy, about 0.4 s at 30 fps, then the 0.3 s hold). The plan's gradient
energy signal was not needed: colour count with the video hint separated every workload we have (text, editor, flat pages, animation, photographs). Quality: on a photograph with grain
Balanced gives PSNR 38.7 dB / SSIM 0.971 and Fast 37.3 dB / 0.967 (tests require 30/0.92 and 29/0.90).

**Measured.**

| workload (perfdesk, the real compositor and SPICE server, scripted Chromium, 10 s) | Sharp | Balanced |
|---|---|---|
| animation 640x390 at 30 fps, server side (Go test) | 26.0 MB/s | 1.00 MB/s (26.0 times less), exact 1.5 s after it stops |
| animation, bytes into the viewer | 51.9 MB/s | 1.99 MB/s (the window includes the first 0.7 s, which is exact) |
| photo 256x256 | 7.83 MB/s | 0.31 MB/s |
| photo 1400x820 desktop | 52.1 MB/s | 2.57 MB/s |
| animation, arrival to paint p50 / p95 / max | 9 / 20 / 38 ms | 10 / 12 / 13 ms |

Painters: `2d` and `webgl2` give the same bytes; decode and paint numbers differ by under 5%. A real video (a YouTube weather bulletin, 640x360 inside Firefox ESR in a Debian 13
container, played in the guest only, nothing downloaded or kept): **10.15 MB/s Sharp, 3.75 MB/s Balanced (2.7 times less)**, 0.94 MB/s of it JPEG, 345 JPEG draws in 10 s, no drop, arrival to
paint p50 7.8 ms (Sharp) and 5.9 ms (Balanced). The saving is far below the photograph's 26 times because that video is mostly flat graphics and large captions: those cells have few colours, so they
stay exact (as the rule says) and LZ4 already makes them cheap, and the surface is not hinted when Firefox repaints only part of its window. A terminal window of 60x24 beside the playing video
stayed exact: the viewer's picture shows its text sharp, no JPEG box touched it (the same property is a test: `TestTextAreaIsNeverLossyBesideVideo`). Not measured: a QEMU console, a slow link
(phase 2), CPU in the guest (native encode cost is in `EncodeNanos`; not read on the real container).

**Tests.** The tests that play a video give the server a virtual clock (`Server.TestSetLossyClock`) and paint frame by frame, waiting for the server to start each one, so that the rates and the 250 ms refinement are the test's time, not the machine's (a loaded CI runner played 5 frames a second and nothing went lossy). `spiceserver/lossy_internal_test.go` (classifier, bounded pending list, rectangle subtraction, PSNR/SSIM goldens, colour round trip, seams), `lossy_test.go` (byte budget on a played
animation, old viewer gets no JPEG, read-only server never sends JPEG, text beside video is never lossy and the picture is exact at rest, run-time Picture change, resync, unknown mode, screenshot
viewers), `TestCompositorHintsAVideoSurfaceNotATerminal` in `lossy_test.go` (video surface hinted, terminal not), `client/jpeg_test.go` (draw lands, bad ones drop and ask again, huge header, gray, alpha, fuzz), `web/e2e/screen-lossy.spec.ts`
(both painters: JPEG from the browser and the client path, three kinds of bad draw, a real desktop that sends JPEG and is exact 600 ms after it stops, Sharp sends none, the choice is kept).
Checked to fail without the feature: classification off (3 tests fail), capability not checked (`TestOldViewerGetsNoJPEG`), refinement off (2 tests fail).

## Sources

- spice-protocol `spice/enums.h`: `SPICE_IMAGE_TYPE_JPEG = 105`, `JPEG_ALPHA = 108`, `SPICE_DISPLAY_CAP_*`, `SPICE_IMAGE_COMPRESSION_*`; `spice/protocol.h` message layout (`SpiceJPEGAlpha` is flags, jpeg_size, data_size).
- spice-server `server/dcc.cpp` (`dcc_compress_image`: JPEG only in the QUIC case, `can_lossy && enable_jpeg`), `server/dcc-encoders.cpp` (`jpeg_quality = 85`), `server/display-channel.cpp` (`enable_jpeg` from
  `jpeg_state`: AUTO follows `dcc_is_low_bandwidth`, ALWAYS/NEVER fixed), fetched from gitlab.freedesktop.org/spice/spice on 2026-12-20.
- This repository: `internal/screen/spiceserver/display_chan.go`, `internal/screen/client/display.go`, `internal/screen/spice/image.go`, `web/src/screen/video.ts`, `screen-video.md`, JOURNAL 2026-12-19.
- Benchmark: Go 1.27.5 `image/jpeg`, native, single goroutine (a throwaway program, not kept).
