# Video in the screen viewer (study, 2026-12-19)

## Why

A container Desktop playing a video (our compositor, the spice server of `internal/screen/spiceserver`, LZ4 DrawCopy) sends about 25 to 29 MB/s and
about 320 KB per draw message to the browser; one message costs 2.1 ms (3.8 ms 95th) to decode in the wasm client. Delivery was fine (no gap over 50 ms) and the
frame rate 56 to 60. It is heavy rather than slow. SPICE has a way to send such a region as video, and a browser has decoders.

## What the viewer does now

SPICE display streams (STREAM_CREATE, DATA, DATA_SIZED, CLIP, DESTROY, DESTROY_ALL) are handled:

- Go (`internal/screen/client/video.go`) checks each message like a draw operation (sizes up to 8192, positions within 2^20 of the origin, at most 8 streams, 256
  clip rectangles, 16 MiB a frame, only the screen's surface, only codecs that were asked for) and hands the frames, still encoded, to a `StreamSink`. What it
  refuses is not shown and logged once.
- The wasm bridge passes them to the worker as tasks of their own (the client calls with its lock held, and baking a last picture calls it back).
- `web/src/screen/video.ts` decodes: MJPEG with `createImageBitmap` (WebCodecs has no MJPEG), VP8, H.264 (Annex B, profile and level from the SPS) and VP9 with
  `VideoDecoder` (`optimizeForLatency`, key frames only to start, a queue over 30 ends the stream). Capabilities are advertised from `isConfigSupported`
  plus MJPEG; with no codec the client advertises none.
- The painters draw the newest picture over the framebuffer: WebGL2 as a textured quad per clip rectangle with a scissor, 2D with `drawImage` under a clip path.
  A replaced VideoFrame is closed at once. A clip or place change repaints the framebuffer under it; when a stream ends its last picture is baked into the client's
  framebuffer (`PutPixels`) so that the area stays as the server left it.
- A decoder error ends that stream (frames dropped), says so once in the notices, and leaves the rest of the picture alone.

Not done: stream reports (`DisplayCapStreamReport`: the server could adapt its bitrate to us) and the preferred-codec message (below). A full redraw after a failure
is not in the protocol; the area stays on its last picture.

## The VM console (QEMU), measured

Incus 7.7 passes `[spice] addr, disable-ticketing, unix` and nothing about video, so `streaming-video` is at QEMU's default (off; the console never sends streams and the
viewer needs none). `raw.qemu.conf` with `[spice]` / `streaming-video = "filter"` or `"all"` works (the VM must be stopped to change it). A temporary Debian 13 VM
(4 vCPU, Xorg with openbox, Chromium without GPU playing the user's video; destroyed afterwards) with a probe built on the new client over the SPICE socket:

| setting | what came |
|---|---|
| default (off) | no streams; the player's area as raw bitmaps (QEMU did not use LZ or LZ4 at all: no LZ4 capability in its server) |
| filter, mpv test pattern and the video | no streams |
| all | streams only for tiny areas (32x10, 32x116: a few frames each), 33 in 12 s with the test pattern, 4 to 5 with the video; the player's area is not a stream |
| all, client with no codec capability | the server sends MJPEG streams anyway (the default codec). The viewer before this work ignored them: those bits would have frozen |

Why: QEMU's console reports changes as many small dirty rectangles (2600 draws a second, about 400 pixels each, 2.4 to 4 MB/s here), and the server's detector wants
successive drawables on one box. So **streaming-video does not help a VM console**; leave it off. (The guest here had no GPU and played at a low frame rate, so
the bytes are not the user's; the finding is about the shape of the draws.)

Two more findings: (1) QEMU's SPICE server **ended the whole QEMU process** when it received PREFERRED_VIDEO_CODEC_TYPE (with MULTI_CODEC advertised), sent before or after the
display init; without that message and with MJPEG advertised it works. The client does not send it. (2) Its capabilities were `1052`: no sized stream, no multi-codec,
no LZ4, so only MJPEG could ever come from this server.

## Our Desktop: sketch (nothing built)

The compositor knows what a client draws, which is better than the guess a SPICE server makes. What it would need:

1. **Detect**: per surface or window, damage rate and damage covering most of one rectangle for 15 of the last 20 frames (about 0.3 s) at 15 Hz or more, over 96x96
   pixels. Leave at a quiet second. (The `perfdesk` "animation" workload is the test.)
2. **Encode** the rectangle, in the `spiceserver` display channel as STREAM_CREATE / DATA_SIZED / CLIP / DESTROY, only if the viewer said the codec, and only for codecs the
   viewer's caps list. Fall back to LZ4 images when it did not.
3. **The encoder.** The daemon is static and has no cgo (`packaging.md`): that excludes x264 and libvpx linked in. Options:
   - pure Go VP8 *encoder*: none we can rely on (Go has the VP8 decoder only; one would be written: intra plus simple inter, a large piece of work for a bad rate);
   - MJPEG with `image/jpeg`: no dependency, every viewer supports it, quality 70 at 640x400 is about 40 KB a frame, 1.2 MB/s at 30 fps, **20 times less than now**,
     CPU about 5 to 8 ms a frame in Go (one core at 30 fps; it can be spread over cores by strips). Latency one frame. This is the cheap first step.
   - a helper process (ffmpeg or a GStreamer pipeline, or the GPU's encoder through VA-API) as an optional package like `wei-logs`: H.264/VP8 at 1 to 8 Mbit/s
     (0.12 to 1 MB/s). Pipe raw frames in, read Annex B out. The daemon stays static.
4. **Knobs**: a codec order, a quality or bitrate (default about 2 Mbit/s per 100 k pixels at 30 fps), a frame-rate cap (30), keyframes every 2 s and on a new viewer (the viewer drops
   frames until the first key frame), a switch in the desktop's settings; stream reports from the viewer to lower the quality when it falls behind.

Estimated bytes for the user's player area (about 250 k pixels, 30 fps): LZ4 now 25 to 29 MB/s; MJPEG q70 about 1.2 MB/s; VP8 or H.264 at 2 Mbit/s 0.25 MB/s, at 4 Mbit/s 0.5, at 8
Mbit/s 1.0.

## Recommendation

1. Keep what is built (the viewer shows streams from any SPICE server; it was a latent hole: a server that streamed would freeze that area). Leave `streaming-video` off for VMs.
2. Before writing an encoder, take the user's numbers: at 25 MB/s the wire was fine, decode 2 to 4 ms a message, 56 to 60 fps. If the real browser is not struggling with CPU or smoothness,
   video for the Desktop is a bandwidth saving (matters over a tunnel), and the first step is MJPEG from the compositor (pure Go, small), not H.264.
3. H.264 or VP8 only through an optional helper package, if the bytes over a slow link are a real complaint.

## To measure in a real browser

Performance panel, Chrome on Windows, the same video: "Copy the numbers" with 2D and WebGL2 (decode share, toPaint). Whether the browser reports hardware decoding for
`VideoDecoder` is `chrome://media-internals` (not in our numbers).
