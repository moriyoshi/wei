# Guest 3D: carrying a guest's GL, GLES and Vulkan calls to the host (exploration, 2026-12-22)

Asked for on 2026-12-22 ("start exploring for the guest-to-host GL/EGL/Vulkan ops plumbing"). This is an exploration: nothing
here is built, there are no product changes, and the TODO item "Guest 3D rendering" stays open. Everything marked **measured**
was run on this machine on 2026-12-22 (inside podman containers; the harness and numbers are in JOURNAL.md, entry
"2026-12-22: guest 3D plumbing spikes"). Everything marked **read** comes from public documentation or upstream source and
was not run. Everything marked **not tried** is said to be so.

**The machine.** WSL2 (kernel 6.6.87.2-microsoft-standard-WSL2), 16 cores, 12 GB, an AMD Radeon 780M (integrated) behind
`/dev/dxg`; no `/dev/dri`, no `/dev/kvm` we may use, no `/dev/udmabuf`, no virtio-gpu in the kernel (`CONFIG_UDMABUF` is not
set). Containers: podman 4.9.3, Debian 13 images. Software, all from Debian 13 unless said: Mesa 25.0.7-2+deb13u1
(llvmpipe/lavapipe on LLVM 19.1.7, the d3d12 Gallium driver, Venus, zink), virglrenderer 1.1.0-2 (`virgl-server`), weston
14.0.2, cage 0.2.0, sway 1.10.1, QEMU 10.0.13, vulkan-tools 1.4.304, vkmark 2025.01. Dozen (Mesa's Vulkan over D3D12) is not
packaged by Debian or Ubuntu (checked Ubuntu 24.04's Mesa 25.2.8 too): it was **built from Mesa 25.0.7 source**
(`-Dvulkan-drivers=microsoft-experimental`, a few minutes) inside the throwaway container.

## What exists today

- **Containers.** A machine's Desktop is our own Wayland compositor (`internal/screen/compositor`, in the guest agent) and our
  SPICE server (`internal/screen/spiceserver`). It offers `wl_shm` and no `linux-dmabuf`, `wl_drm` or EGL (the globals are
  listed in `initGlobals`). A GL application in the container therefore renders in the container on the CPU (Mesa llvmpipe)
  and puts the picture in a `wl_shm` buffer. On commit the compositor copies the damaged rectangles into the surface's own
  `[]uint32` (`surface.go`), composes into its framebuffer (`render.go`), at most every 16 ms, and the SPICE server sends LZ4
  images. The viewer (the Go client built to wasm, or natively in the daemon for AI clients) decodes them. An AI client's
  screenshot is `Compositor.CaptureWindow` or `CaptureScreen` plus a PNG.
- **VMs.** No Desktop (`desktopRefusal`). The console is Incus's QEMU SPICE socket. Incus (read: `driver_qemu_templates.go` and
  `driver_qemu.go`, main branch) gives the VM a `virtio-gpu-pci` (2D only; `virtio-vga` if asked) and the SPICE section has
  `unix`, `disable-ticketing`, `addr` and no `gl=on`. Windows guests have the "Red Hat VirtIO GPU DOD" driver, which has no 3D.
- **Incus's GPU options** (read: the device reference, and the source above): `gputype` is `physical` (container and VM; for a
  VM this is VFIO passthrough of the whole card, the host loses it), `mdev` (VM, Intel GVT-g), `mig` (container, NVIDIA MIG),
  `sriov` (VM) and **`native-context`** (VM only, Incus 7.3 and later). `native-context` does not pass the GPU through: Incus
  switches the VM's GPU to `virtio-vga-gl` (or `virtio-gpu-gl-pci` off x86) with `blob=on,drm_native_context=on,hostmem=<blob.size,
  default 2GiB>` and the display to `-display egl-headless,gl=on[,rendernode=<node>]`. It needs QEMU 11.0.0 or later (Incus checks
  and refuses), a host virglrenderer with native-context support and a **host DRM render node**; Linux guests only, Windows stays
  unaccelerated. The TODO text is right. There is no Incus option for virgl GL or Venus on their own (that is `raw.qemu`).

## The ways to carry the calls, compared

"Carried" means the guest application's GL or Vulkan calls end up executed by a renderer on the host (a GPU driver, or a software
rasteriser on the host's CPU). API remoting (virgl, Venus, gfxstream) serialises calls; native context forwards the GPU driver's
own ioctl-level commands; device passthrough hands over the render node itself.

| # | Path | Guest side | Host side | Machine kinds | WSL2 host (this one) | Linux host, AMD/Intel/NVIDIA | API | Performance | Sandboxing / attack surface | Licences | Effort for us |
|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | **Direct d3d12 / dozen in the container** (no carrying at all: the container is the host's own kernel) | Mesa (d3d12 GL driver; dozen for Vulkan), `/dev/dxg` and the WSL libs from `/usr/lib/wsl` mapped in | none | containers | **works, measured**: GL 4.6 on the AMD GPU; Vulkan 1.2 through dozen (built from source) | not applicable (see 2) | GL 4.6, GLES, Vulkan 1.2 | native (see tables) | the container talks to the Windows GPU stack through `/dev/dxg`: the whole dxg ioctl surface is exposed to the guest | Mesa MIT | small: device and library mapping, env, a "WSL host" detection; the libs are Microsoft's and are the host's, not ours to ship |
| 2 | **Render node passthrough** (Incus `gputype=physical` to a container, or a `unix-char`/`disk` device) | the distribution's Mesa or the vendor driver, unchanged | none | containers | impossible (no DRM node) | works; real dmabuf, `linux-dmabuf`, Vulkan WSI, wlroots | everything the driver has | native | the container reaches the kernel GPU driver directly (ioctls, memory mappings): the largest surface, and it shares the GPU with the host | n/a | small; refuse by name where there is no render node |
| 3 | **vtest (virgl) to a host process**: Mesa's `virpipe` driver in the container talks to `virgl_test_server` over a Unix socket | `GALLIUM_DRIVER=virpipe`, `VTEST_SOCKET_NAME`; no device, no network | `virgl_test_server` (virglrenderer 1.1.0) on a host GL driver: d3d12 (WSL), llvmpipe, radeonsi/iris/nvidia | containers | **works, measured**, on llvmpipe and on the AMD GPU through d3d12; a container with no devices and `--network none` rendered through a socket mount | works (not run here) | GLES 3.2 (what the guest saw here), GL as the host driver offers (QEMU's docs: 4.3 without blobs) | about 60% of local fps for tiny frames (readback over the socket), equal when the shader dominates; see tables | the host parses guest command streams in virglrenderer (C, repeated CVEs) in a process we start; per-client fork; `--multi-clients` says "clients must trust each other" | virglrenderer MIT, Mesa MIT, libepoxy MIT | medium: a unit per machine, a socket mount, env in `ProgramEnv`, packaging, a settings field |
| 4 | **Venus over vtest** (`VN_DEBUG=vtest`, `virgl_test_server --venus`) | Mesa's Venus ICD (`virtio_icd.json`) | virglrenderer's Vulkan proxy (a separate `virgl_render_server` process) on a host Vulkan driver | containers | **does not work here, measured**: it lists a device, then every `VkDeviceMemory` fails (lavapipe: `/dev/udmabuf` missing; dozen: no exportable memory); no `VK_KHR_swapchain` over vtest | needs host-visible memory exportable as dma-buf (docs: ANV 21.1, RADV 21.1, NVIDIA 570.86, Turnip, PanVK, lavapipe 22.1); **not tried** (no such host here) | Vulkan 1.2 | not measured | as 3, plus the Vulkan driver in the host process | MIT | medium over 3 once a host qualifies; no WSI means off-screen only, so no Vulkan window on our compositor |
| 5 | **virtio-gpu + virgl** in a VM: QEMU `virtio-gpu-gl` and `-display egl-headless,gl=on` | guest kernel `virtio_gpu` and Mesa `virgl` | QEMU linked with virglrenderer; needs an EGL display with a **render node** | VMs | **blocked here, measured**: QEMU 10.0.13 `egl-headless` says "egl: no drm render node available", with Mesa's d3d12 or llvmpipe | works with a render node; frames reach SPICE (read the code below) | GL 4.3 (4.6 with host blobs, per QEMU's docs) | not measured | virglrenderer inside the QEMU process (no separate process, no seccomp of its own) | QEMU GPL-2.0+, virglrenderer MIT | medium: `raw.qemu` plus conf, Incus 7.7 does not template it |
| 6 | **virtio-gpu + Venus** in a VM (`virtio-gpu-gl,hostmem=..,blob=true,venus=true`) | guest `virtio_gpu`, kernel 5.16+, Mesa 24.2+ | virglrenderer in QEMU, host kernel 6.13+ for blobs | VMs | not possible here (needs a render node and host-visible export, see 4) | works on qualifying drivers; not tried | Vulkan 1.3 | not measured | as 5 plus the Vulkan driver | as 5 | medium |
| 7 | **DRM native context** (Incus `gputype=native-context`) | the real Mesa driver in the guest (radeonsi/RADV on amdgpu, freedreno, i915, Asahi, Panfrost) on `virtio_gpu` | virglrenderer forwards the driver's own command stream to the host kernel driver | VMs, Linux guests | blocked (no render node, no KVM we may use) | AMD: host kernel 6.13+, virglrenderer 1.1.0+, QEMU 11; guest kernel 6.14+, Mesa 25.0+. Intel i915: virglrenderer 1.3.0+, guest Mesa 26.1+. **NVIDIA: none.** Incus 7.3+ | what the real driver has: GL 4.6, Vulkan | near native (read: ~70 fps in Unigine Heaven on an AMD laptop, a single report) | the guest talks a driver-specific protocol to a host kernel GPU driver through virglrenderer; the largest remoting surface; QEMU's own docs: "enable only with trusted guests" | MIT | small if we offer Incus's device as it is: allow the device type, refuse it by name without a node or on QEMU older than 11 |
| 8 | **vhost-user-gpu** (a separate process runs the graphics stack, QEMU only moves virtqueues) | as 5/6 | Rust `vhost-device-gpu` (rust-vmm; virglrenderer and gfxstream backends; `--use-surfaceless` default; frames to QEMU as readback over its socket, no dmabuf), or QEMU's own contrib `vhost-user-gpu` | VMs | the one VM path that does not need a render node in QEMU. **Host side not run**: 0.3.0's virgl backend needs a virglrenderer newer than Debian 13's 1.1.0 (build failed on missing fence and dev-fd calls); no virglrenderer-backed VM could be booted (no KVM). Debian's QEMU ships no `vhost-user-gpu` helper | works; not tried | GL only; **no blob, so no Venus, no native context** (docs, read) | not measured | the best isolation of the VM paths: own process, own user, own seccomp, QEMU never sees GL | Apache-2.0 OR BSD-3-Clause (Cargo metadata, read from the 0.2.0 crate) | high: building and packaging a Rust helper that tracks virglrenderer releases, plus the Incus side (`raw.qemu`) |
| 9 | **rutabaga / gfxstream** (`virtio-gpu-rutabaga`) | gfxstream guest libs (Android-flavoured Vulkan/GLES encoder) or cross-domain Wayland | QEMU with rutabaga_gfx and gfxstream | VMs | blocked as 5 | works on Linux 6.13+; not tried | gfxstream-vulkan, cross-domain | not measured | gfxstream decoders are large C++ in the QEMU process | rutabaga BSD, gfxstream Apache-2.0 (read, partly) | high: not packaged by Debian, guests need special libs |
| 10 | **Software rendering in the guest** (llvmpipe, lavapipe, SwiftShader) | Mesa unchanged | none | both | what happens today | the same | GL 4.5/ES 3.2, Vulkan 1.3 | measured (see tables); costs the guest's CPUs | none (it is the guest's own code) | MIT | none |

Everything in 3 to 9 puts a parser of guest-controlled streams on the host. Nothing in this table needs the guest agent to carry
any 3D bytes: the agent stays out of the GPU path (a container's socket and a VM's virtio device are not the agent's channel).

### Facts behind the table that matter

- **vtest is a "no device" path.** The container needs a Unix socket and nothing else: no `/dev/dri`, no `/dev/dxg`, no network.
  Every dmabuf-style sharing is absent on it (below), so everything the guest shows goes through `wl_shm`.
- **WSL's d3d12 can serve virglrenderer** (3 on d3d12: measured) but **not Venus** (4). `libvirglrenderer` runs on any Mesa GL
  driver through surfaceless EGL, and the d3d12 driver is one. Venus needs the host Vulkan driver to export host-visible
  memory as a file descriptor that can be mapped (Mesa's Venus page, read); dozen's memory cannot be exported and lavapipe
  exports only through `/dev/udmabuf`, which the WSL2 kernel lacks. A WSL kernel built with `CONFIG_UDMABUF` could change the
  lavapipe half (not tried; `.wslconfig` kernel= is the owner's machine).
- **QEMU's egl-headless reads back into the console, so the VM frame path stays as it is.** `ui/egl-headless.c`
  (`egl_scanout_flush`) blits the guest's scanout and calls `egl_fb_read(edpy->ds, ...)` into the console's Pixman surface, then
  `qemu_console_update`; the non-GL SPICE listener Incus configures draws from that surface. A VM with `native-context` (or
  virgl or Venus) shows up in our viewer through the same SPICE console, with one GPU-to-CPU copy per update in QEMU.
- **Frames from API remoting always come back through the CPU for us.** Whichever path renders, the picture we show is
  `wl_shm` pixels (containers) or QEMU's console surface (VMs). A GPU texture is never shown to the browser as a texture.
- **On Linux hosts a container does not need remoting at all** (2): the render node in the container is the better and simpler
  answer, and the reason to prefer vtest there is isolation (no device node, no kernel driver ioctls in the guest) and the
  ability to throttle; a policy choice, not a technical need.

## Spike results (all measured, 2026-12-22)

Method. A small C program (`carry.c`, in the scratch directory) renders a full-window fragment-shader scene with GLES 3 into
an FBO on a surfaceless EGL display, `glFinish`es, reads the frame back with `glReadPixels` and, in the shm mode, writes it into a
`wl_shm` buffer and commits it to our compositor, timing every phase (`submit` = the CPU time of the draw calls, `finish` =
the time to the fence, `read` = readback, `commit` = copy into shm and a Wayland round trip). Shader loop 20 iterations unless
said. Windows from 640x360 to 3840x2160, the compositor's screen a little larger. The "pipeline" is the real
`compositor` plus `spiceserver` (LZ4) plus the Go SPICE client we use for AI clients and, built to wasm, in the browser,
in one process over loopback TCP (`hostcomp`, a throwaway driver that lived in the git-ignored `build/` and is gone). The
browser itself was **not** in the loop (no browser here); the wasm client's decode cost is the same code, so the decode column is
indicative. Every run is 5 to 10 s. They share the machine's 16 cores with whatever else the owner runs: read ratios, not
absolutes.

### A. vtest compared with the same renderer in-process (offscreen, no Wayland), llvmpipe

Total ms per frame (finish + readback), then fps. "local" is llvmpipe in the client process; "vtest" is virpipe to a
`virgl_test_server` on llvmpipe.

| size | local fps | local ms (read) | vtest fps | vtest ms (read) | CPU of the whole container, local / vtest |
|---|---|---|---|---|---|
| 640x360 | 1701 | 0.58 (0.02) | 934 | 1.05 (0.27) | 6.1 / 3.9 cores |
| 1280x720 | 784 | 1.25 (0.09) | 492 | 1.96 (0.59) | 9.8 / 6.2 |
| 1920x1080 | 394 | 2.48 (0.39) | 252 | 3.70 (1.13) | 10.7 / 7.5 |
| 3840x2160 | 93 | 10.7 (2.08) | 59 | 16.9 (8.83) | 11.0 / 6.4 |

The tax of carrying is the readback through the socket (about 3.7 GB/s: 33 MB in 8.8 ms at 4K) and is not the commands.
A heavier shader (1080p, 300 iterations): local 126 fps, vtest 137 fps: equal once the shader dominates.

**Command traffic** (720p, `strace` of the client, no readback). The guest writes about **4.2 KB per frame plus about 78 bytes per
draw call** (164 KB at 2048 draws), in **7.1 writes per frame whatever the draw count**: virgl batches draws into command
buffers and flushes at frame boundaries. The CPU time of the draw calls: 0.01, 0.02, 0.13 ms for 1, 256, 2048 draws on vtest,
against 0.02, 0.13, 1.06 locally. With the readback a frame costs about 15 writes and 9 reads on all file descriptors (the
last reads include other fds). That is the round-trip budget for any "remote renderer" idea: a few blocking exchanges per
frame, and the fence (`finish` 1.4 ms) is the long one.

### B. The hardware path on this host (AMD Radeon 780M through d3d12)

Mesa 25.0.7's d3d12 driver in the Debian container with `/dev/dxg` and `/usr/lib/wsl` mapped (`LD_LIBRARY_PATH=/usr/lib/wsl/lib`,
`GALLIUM_DRIVER=d3d12`): `eglinfo` says `D3D12 (AMD Radeon 780M Graphics)`, OpenGL 4.6 core. The mapping is two podman options:
`--device /dev/dxg -v /usr/lib/wsl:/usr/lib/wsl:ro`. Nothing was installed in any WSL distribution.

| size, shader | llvmpipe in the container: ms (fps) | d3d12 direct: ms (fps), finish / read | virgl vtest on a d3d12 server: ms (fps) |
|---|---|---|---|
| 1280x720, 20 it | 1.25 (784) | 1.27 (777): 0.55 / 0.71 | 1.79 (541) |
| 1920x1080, 20 it | 2.48 (394) | 1.92 (504): 0.76 / 1.15 | 2.69 (356) |
| 3840x2160, 20 it | 10.7 (93) | 10.6 (92): 2.1 / 8.5 | 14.6 (65) |
| 1920x1080, 300 it | 7.7 (126) | 3.78 (260): 2.4 / 1.3 | 4.85 (203) |
| 1280x720, 2048 draws | 12.5 (80) | 4.94 (197) | 5.73 (174) |

llvmpipe uses 10 to 13 cores for those numbers; the GPU leaves the CPU nearly idle (the server process 13 to 15% of one core in
the end-to-end runs below, against 109 to 187% on llvmpipe at 720p/1080p). The readback of a 4K frame (33 MB) is the cost either
way (8 to 12 ms): it is bandwidth, and it caps a carried 4K desktop at about 60 fps before any encoding.

**A container with no GPU device at all** (`--network none`, no `/dev/dxg`, a read-only mount holding the vtest socket of a
server in another container that has the GPU): `GL_RENDERER=virgl (D3D12 (AMD Radeon 780M Graphics))`, 1080p 300-iteration
shader at 211 fps (203 fps with the server in the same container). This is the shape of the proposal: the guest gets a
socket, the host process owns the device.

### C. Vulkan

- Dozen (built here) enumerates `Microsoft Direct3D12 (AMD Radeon 780M Graphics)`, Vulkan 1.2.305 (not conformant, as its
  own warning says). `vkmark --winsys headless` direct: vertex scene 3684 fps, shading 2697 fps (lavapipe: vertex 529 fps).
  `vkcube --wsi wayland` on dozen **presents to our compositor** (Mesa's software WSI copies to `wl_shm`): 60 fps (vsync),
  2.4 MB/s on the SPICE wire, the pipeline at 14% of a core.
- A clear plus copy-to-buffer plus fence loop (`vkclear.c`): lavapipe 720p/1080p/4K 2393/714/96 fps with readback; dozen
  4677 fps without readback at 720p, and **72/32/8 fps with it**, because a host-visible mapping on dozen is uncached
  (12.6 ms to copy 3.7 MB: 0.3 GB/s). Readback from dozen's memory has to go through a device-local copy and a staging buffer
  that is cached, which Vulkan clients do not do for us; this matters for any Vulkan frame we read back.
- **Venus over vtest, both hosts:** the guest lists the device (`Virtio-GPU Venus (llvmpipe)` or `(Microsoft Direct3D12 (AMD
  Radeon 780M))`, Vulkan 1.2), then the first `vkAllocateMemory` fails: lavapipe: `virgl_renderer_resource_export_blob ... failed
  (-22)` after the server tried to open `/dev/udmabuf` (strace, ENOENT); dozen: `resource_create_blob ... failed (-1)`. The
  client then spins at 100% CPU on the dead connection. Even without it, Venus over vtest has **no `VK_KHR_swapchain`**:
  `vkcube` and `vkmark` fail on it, so a Vulkan application cannot present to a window through it.

### D. Failure modes of vtest (measured)

- Server missing at start, or killed while a client renders: Mesa prints `lost connection to rendering server` and the client
  **aborts (SIGABRT, exit 134)**. There is no graceful degradation in the guest: the application dies.
- Fuzz: 40 connections each sending a valid hello and then random commands, lengths and bytes (including 4 GB lengths): the
  per-client child ends with `VTEST_CLIENT_ERROR_COMMAND_ID`/`DISPATCH`, the parent keeps accepting, and a normal client
  renders afterwards. This says nothing about memory-safety bugs a smarter stream could trigger (see Security). The finished
  children were left as zombies by `virgl_test_server`.
- `virgl_test_server --multi-clients` prints "clients must trust each other" for every client (what it does differently
  without the flag was not tested).

## Verdict 1: guest-side texture composition

**Question.** Can a compositor in the guest composite GPU textures from clients on the carried path, and read the composed frame
back for our viewer?

What was run, and what it showed:

| try | result |
|---|---|
| Our compositor, clients on virpipe (llvmpipe or d3d12 server) or d3d12 directly | **works**, as `wl_shm` clients (end-to-end table). The client's GPU frame is read back once and written into the shm buffer; our compositor copies it again on commit, composes into its framebuffer, and LZ4-encodes. 3 CPU copies and 1 GPU readback per frame. |
| Does the carried path offer dmabuf? | **No.** `eglinfo` shows `EGL_EXT_image_dma_buf_import` and `_modifiers` only for Mesa's in-process llvmpipe; the virpipe and d3d12 EGL displays have neither import nor export of dma-bufs, and there is no `EGL_ANDROID_native_fence_sync` (weston's own warning). With no DRM render node there is nothing to export (`gbm` has no device). `wl_drm` and `linux-dmabuf` are therefore unreachable from both carriers. The only buffer type is `wl_shm`. |
| weston 14 headless backend, `--renderer=gl`, with `GALLIUM_DRIVER=virpipe` | **works**: `GL renderer: virgl (LLVMPIPE ...)`, composition happens on the carried path. With `d3d12`: `GL renderer: D3D12 (AMD Radeon 780M Graphics)`, composition on the GPU. Weston logs `dmabuf support: no` on both and takes clients as `wl_shm` (it also logs `failed to initialize allocator`). `weston-screenshooter` returns the composed frame as a PNG in 133 to 150 ms (49 to 58 ms on the pixman renderer). `weston-simple-egl -f` clients ran at 38 to 39 fps on every renderer, which is the headless output's pacing and not a renderer comparison. |
| cage and sway (wlroots 0.18), `WLR_BACKENDS=headless`, `WLR_RENDERER=gles2` or `vulkan` | **fail**: `Cannot create GLES2 renderer: no DRM FD available` (and Vulkan likewise): wlroots cannot start a GPU renderer without a DRM node. `WLR_RENDERER=pixman` runs. |
| QEMU-side composition for VMs | the guest's own compositor composes on `virtio_gpu` (a real DRM node in the guest, so dmabuf, `linux-dmabuf` and Vulkan WSI exist there); the host sees the final scanout only. Not run (no VM). |

**Where the copies are.** Container, our compositor, any carrier: GPU (or host llvmpipe) to host memory (readback, through the
socket for vtest), into the client's shm buffer (one copy or two, depending on whether Mesa reads back straight into the shared buffer; not
checked), the compositor's surface store (damage rectangles only),
the framebuffer, the LZ4 encoder. Stock weston with a GL renderer adds an upload of each client buffer into a GPU texture and a
readback of the composed output, and for our purpose is the same or more copies, since our viewer needs CPU pixels anyway.

**What our compositor would need for a dmabuf path**, and why it is not worth it: `zwp_linux_dmabuf_v1` (about 500 to 700 lines
of Go on the existing protocol generator: feedback, modifiers, params), an EGL or Vulkan import of the dmabuf into a texture, a GL
or Vulkan renderer for composition and a readback (`glReadPixels`) into the existing framebuffer, and the damage and
fence/`wp_linux_drm_syncobj` handling. **The compositor runs in `wei-agent`, which must stay free of libc: no cgo, no
`dlopen`.** GL or Vulkan from it is out under that rule, so the GPU compositor would be a separate cgo helper process in the
guest (an optional package, like a stock weston or cage with a screen-copy bridge to our SPICE server). That is a new
architecture, for a gain that does not exist on the carriers we have: vtest and d3d12 hand out no dmabufs. It would matter
only for render-node containers (2), where the clients can already render in the container, and the readback and LZ4
encode are what we pay in any case.

**Verdict.** Guest-side texture composition is **possible with a stock compositor (weston's GL renderer) on both carriers,
but with shm client buffers only; dmabuf sharing is not available on vtest or d3d12; wlroots compositors refuse to start
without a DRM node. For our own compositor: keep it CPU and shm.** The carried renderer should be a client-side matter
(env per application), the composition stays in `wei-agent`'s compositor. For VMs the composition happens in the guest's
own desktop on the guest's virtio-gpu, and we need nothing.

## Verdict 2: end-to-end plumbing, traced and measured

The path, with the hop that would be new marked:

```
app GL call                                  [in the container, Mesa]
  -> Mesa virpipe encodes virgl commands     (4.2 KB/frame + 78 B/draw; 7 writes/frame)
  -> UNIX socket (bind-mounted file)         [NEW: per-machine socket]
  -> virgl_test_server (host helper, own uid) [NEW: wei-gpu, never in weid]
  -> host GL driver: d3d12 / radeonsi / iris / nvidia / llvmpipe
  <- fence signalled; transfer-from-host (glReadPixels) of the frame back through the socket
  -> Mesa writes the pixels into the app's wl_shm buffer; wl_surface.commit
  -> compositor: surface store -> framebuffer (frame interval 16 ms)     [unchanged]
  -> spiceserver: LZ4 images                                            [unchanged]
  -> daemon relays to the browser (wasm client) or screenwatch (Go client for AI clients)   [unchanged]
  -> painter: texSubImage2D / putImageData
AI screenshot: Compositor.CaptureWindow/CaptureScreen -> PNG              [unchanged]
```

Nothing after the commit changes: a carried frame is an ordinary `wl_shm` frame, so the browser viewer, the watch sessions and
the AI client's screenshots work without a viewer or a GPU in the browser, as the TODO asks. Per-hop latency and throughput,
1280x720 to 3840x2160, shader 20 iterations, the app capped at 60 fps (the compositor's frame interval is 16 ms; the
app may commit more often and the compositor sends at most about 60 frames a second):

| configuration | window | app: finish / read / commit ms p50 | commit to pixel in the SPICE client ms p50 / p95 | wire MB/s | pipeline CPU (compositor + LZ4 + Go client, one process) | renderer CPU (server) | app CPU | screenshot (capture + PNG) |
|---|---|---|---|---|---|---|---|---|
| local llvmpipe in the guest (today) | 1280x720 | 1.7 / 0.3 / 0.8 | 5.4 / 7.6 | 8.0 | 45% | 0 | 106% | 29 ms (75 KB) |
| local llvmpipe | 1920x1080 | 2.8 / 0.7 / 2.0 | 9.1 / 16.6 | 14.3 | 93% | 0 | 197% | 60 ms (133 KB) |
| virgl, server on llvmpipe | 640x360 | 1.5 / 0.4 / 0.4 | 1.6 / 11.1 | 3.0 | 21% | 43% | 4% | 8 ms |
| virgl, server on llvmpipe | 1280x720 | 2.4 / 0.7 / 0.7 | 5.5 / 7.3 | 8.0 | 47% | 109% | 7% | 29 ms |
| virgl, server on llvmpipe | 1920x1080 | 3.2 / 1.7 / 1.6 | 11.1 / 16.7 | 14.2 | 99% | 187% | 13% | 65 ms |
| virgl, server on llvmpipe | 3840x2160 (reaches 30 fps) | 8.7 / 7.2 / 13.1 | 35.8 / 62.4 | 19.3 | 175% | 326% | 23% | 274 ms (407 KB) |
| virgl, server on d3d12 (AMD) | 1920x1080 | 1.5 / 3.1 / 1.7 | 19.3 / 26.0 | 14.4 | 105% | 13% | 12% | 67 ms |
| d3d12 directly in the container | 1920x1080 | 1.3 / 1.9 / 1.8 | 10.7 / 21.9 | 14.2 | 99% | 0 | 16% | 67 ms |
| virgl, server on d3d12 | 3840x2160 (30 fps) | 2.3 / 11.2 / 11.7 to 17.8 | 32.5 / 53.1 | 17 to 21 | 172% | 15% | 29% | 247 ms |
| d3d12 directly | 3840x2160 (33 fps) | 2.1 / 7.7 / 12.8 | 34.8 / 49.0 | 20 to 22 | 180% | 0 | 33 to 37% | 235 ms |

Reading it:

- **The renderer's cost moves off the guest and, with a GPU, off the CPU.** Today's way (llvmpipe in the container) costs the
  guest 106% (720p) and 197% (1080p) of a core for a trivial shader at 60 fps; the carried GPU path costs the app 12 to 16%
  and the server 13 to 15% at 1080p. With llvmpipe on the host instead, the CPU moves to the host process (109 to 187%): carrying a
  software renderer buys isolation and throttling, not savings.
- **The viewer pipeline is the new bottleneck at high resolution, and it is ours already.** At 1080p full-window damage the
  compositor, the LZ4 encoder and the Go client take about one core (the client's decode alone 210 ms per second), at 4K one and
  three-quarters; wire 14 to 22 MB/s. This is the cost the video study (`screen-video.md`) measured for a video: carrying
  does not add to it, GPU rendering of a moving full window just makes it reachable. The daemon's share (compositor, encode,
  relay) is less than the figure, which includes the client that the browser runs; the encode is the part that
  `screen-video.md`'s MJPEG idea would cut.
- **Latency.** commit to the pixel in the client is 5 to 11 ms (720p, 1080p) with the machine otherwise idle, dominated by the
  compositor's 16 ms frame alignment, the LZ4 encode and the decode; 32 to 36 ms at 4K. The app's own call to fence (`finish`)
  is 1.3 to 3 ms on any renderer: the GPU does not make a tiny frame faster, it makes a heavy one affordable.
- **Frame rate.** All configurations hold 60 fps through 1080p; at 4K the readback (7 to 12 ms) plus the shm copy and
  round trip (12 to 18 ms) cap the app at about 30 fps.
- **Screenshots** cost 8 ms (360p) to 274 ms (4K), nearly all PNG encoding; nothing to do with the renderer.
- **Not measured:** a real browser (painter, `texSubImage2D` upload): the wasm client's decode is the same Go code as here; and
  the wire between the daemon and the browser. A run with the daemon, `scripts/pw.sh` and a Chromium would add the browser's
  own cost; it was left out because the owner's constraint was podman-only spikes, and the existing painter study
  (journal 2026-12-19) measures that half.

**Verdict.** The plumbing is **one new hop on the host** (the vtest server and its socket) **plus an environment variable
set per application**; everything from the commit on is today's pipeline, unchanged, and a carried frame is
indistinguishable from a CPU frame to the viewer, to `screenwatch` and to the AI client's screenshots.

## Verdict 3: hybrid scenarios

| scenario | feasible? | where the data moves and the copies | sync | when the host renderer dies or is missing | what the guest sees |
|---|---|---|---|---|---|
| **(a) apps render on the host renderer, composition in the guest** | yes, **this is what was measured** | host GPU to host memory (readback, through the socket) to the app's shm buffer to the compositor (1 GPU-to-CPU copy, then CPU copies as in the table) | virgl is explicit: `glFinish`/fence round trip once or twice per frame; `wl_shm` is implicit (the compositor reads the buffer at commit, the app waits for `release` or the frame callback) | the app **aborts** (SIGABRT) on a lost vtest connection; its window disappears; other apps are untouched. Missing at start: the same abort on first EGL use. The desktop and agent survive | an application that crashes with "lost connection to rendering server". We must not hand an environment that points at a dead socket to an application: the launcher checks the socket, falls back (d), and the supervisor restarts the helper |
| **(b) composition on the host** (the guest sends surfaces, the host composites) | possible only as an architecture change: Wayland forwarding (crosvm and rutabaga's cross-domain context, `sommelier`) lets a guest Wayland client's buffers appear on a *host* compositor as host windows; that host compositor would be our own, which today lives in the guest agent. QEMU-side compositing of separate guest surfaces does not exist (virtio-gpu has a scanout, not windows) | surface shares as dmabuf or blob (needs the virtio-gpu 6.13+ path) | explicit sync across the boundary | per-window loss on a dead helper | not tried; Linux VMs only; high effort; it solves a problem we do not have, since the guest's composition is cheap |
| **(c) host renders, the browser composites or presents (WebGL2, WebGPU)** | not with our current protocol. SPICE carries one primary surface; a browser that composites would need each window as a separate surface or stream, then a compositing pass in the painter. Study 2's other form, a browser as the virgl renderer, needs a **remote renderer that answers fences and readbacks locally** and mirrors GL state (donpositor's `internal/virgl` is not in this repository). The traffic is small (4.2 KB a frame plus 78 B a draw, measured) but the guest blocks on about 3 round trips a frame without readback and about 9 with it, so at a 20 ms network round trip an app that reads back would be held to roughly 15 to 25 fps | commands to the browser; textures and uploads dominate real traffic and were not in the test | the hard part: fences and `glReadPixels` need answers; guest sync stalls on the network RTT | the viewer closes: the app loses its renderer, as in (a) | not tried. Needs path (a) as the fallback when nobody watches (the TODO's own note). Not recommended before the host path exists |
| **(d) software fallback (llvmpipe or lavapipe in the guest) when there is no host GPU, per machine or per app** | yes, **it is today's path** and costs nothing to keep | CPU to shm to compositor | none (implicit) | n/a | the choice is an environment per application (`GALLIUM_DRIVER`, `LIBGL_ALWAYS_SOFTWARE`, `MESA_LOADER_DRIVER_OVERRIDE`, `VK_DRIVER_FILES`), set where `ProgramEnv` builds the program's environment; per machine is a setting that picks the default. A hybrid where the host renderer is software (virgl on llvmpipe) is also fine and measured (109% host CPU at 720p/60) |
| **(e) mixed apps on one desktop** (one GPU app, others shm) | yes, **measured** | all of them are `wl_shm` clients of one compositor | each client is independent | per-app | three clients at once on the compositor, each with a different renderer: d3d12 direct (960x540, 60 fps), llvmpipe in the guest (640x360, 30 fps), virgl on llvmpipe (640x360, 30 fps), all at their rates, pipeline 33% of a core. No compositor change is involved: a renderer is a property of the client process, which is exactly why the env-per-app design is the cheap one |

## Security and sandboxing

- **What gets parsed on the host.** For vtest (3), virglrenderer's decoder of the virgl command stream and the shader
  translator (TGSI to GLSL), then a host GL driver. For Venus (4, 6), a Vulkan command-stream decoder in a **separate
  process** (`virgl_render_server`; its log lines carried the process name in the Venus runs). For native context (7), a
  driver-specific protocol into a host kernel driver. virglrenderer's record is not good: CVE-2019-18389 (heap overflow in
  transfer-write, guest-to-host escape in QEMU), CVE-2022-0135 (out-of-bounds write, code execution), CVE-2022-0175 (host
  memory disclosure), and, in search results from Red Hat's and Amazon's trackers dated 2026 (not verified by me, so the
  identifiers should be looked up before anyone quotes them), a Venus out-of-bounds read/write through host-image-copy, an
  out-of-bounds write in shader translation and one in GBM transfers. QEMU's own documentation warns that 3D acceleration
  "gives the guest fairly complete access to a bus-master processing unit in the host GPU" and to enable it only with trusted
  guests, naming a separate vhost-user process as the mitigation. **Our guests are untrusted (AGENTS.md); a machine with the
  GPU on is a machine we trust more than the others, and the user has to say so.**
- **Where it runs: never in `weid`.** The renderer is a separate helper (the proposal calls it `wei-gpu`; not a decision), one
  per machine, started and supervised by the daemon through a hardened systemd template unit: its own user (not `weid`'s),
  no network (`PrivateNetwork`), no capabilities, `NoNewPrivileges`, a seccomp allow-list (virglrenderer itself needs a
  GPU's ioctls, so the list is the GPU stack's, wider than a normal service's), only the device it needs (the render node
  or `/dev/dxg`), a private `/tmp`, resource limits (`LP_NUM_THREADS` and a cgroup CPU quota for llvmpipe; GPU memory is
  not limited by anything we have), a socket 0660 in a per-machine directory, which is the only thing bind-mounted into the
  guest (read-only for the directory, the socket writable). The helper shares nothing with other machines: one helper per
  machine, so a compromised one is one machine's GPU session and not the host's other renderings (the price: one GL context set
  and one llvmpipe thread pool per machine). The fuzz result above (a hostile client ends only its own child) says
  the process model is right; it does not say the decoder is safe.
- **Fail closed.** Without a qualifying host (no render node, no `/dev/dxg`, no helper binary) the setting is refused by name; it
  never silently falls back to a path with a different trust level.
- **The guest agent is not on the path.** The container reaches the socket through a mount, the VM through QEMU. No path or
  address from a guest is used on the host: the socket's host-side directory is ours, derived from the machine's name by
  us.
- **Incus objects.** The per-machine socket mount is a device on a machine we created; it must be added and removed with the
  machine, and nothing here touches objects we did not create. A `native-context` VM is Incus's own device: we only allow
  it through.
- **Zombies and fds.** `virgl_test_server` does not reap its per-client children (seen in the runs); the helper's supervisor
  must (a `Type=simple` unit with a small reaper, or a purpose-written server linking libvirglrenderer).

## Licences

Everything we would depend on at run time is already in the distribution that has the guest and the host: Mesa (MIT),
virglrenderer 1.1.0 (MIT; Debian's copyright file lists MIT for the project and Boost for parts), libepoxy (MIT), libdrm (MIT),
weston (MIT) for the experiments; QEMU is GPL-2.0-or-later, used only as Incus's own process. If we wrote a small helper that
links libvirglrenderer, it is MIT-compatible (a separate, optional package; the static no-cgo `weid` is untouched, and the
helper would be C or Rust and go in its own package like `wei-logs`). The Rust `vhost-device-gpu` is `Apache-2.0 OR BSD-3-Clause`;
rutabaga_gfx BSD-3-Clause-style and gfxstream Apache-2.0 per the sources I could read (verify before shipping); crosvm BSD-3-Clause.
The WSL libraries (`libd3d12.so`, `libdxcore.so`) are Microsoft's and come with Windows: we map them from the host and do not
redistribute them. Dozen is MIT (part of Mesa) but is not packaged by Debian; shipping it means building Mesa ourselves.

## Recommendation: the first prototype

**Prototype A: "GPU for container desktops through a per-machine vtest helper", Linux and WSL hosts, containers only,
off by default.** It is the only path that works on this host for GL and that has the smallest new surface; it reuses the whole
frame pipeline unchanged. Vulkan, VMs and the browser-side renderer follow, in that order, as separate studies.

Steps:

1. **Detect the host's renderer** (small, in the daemon, reading but never changing anything): a render node (`/dev/dri/renderD*`,
   via Incus or the sysfs), or `/dev/dxg` plus `/usr/lib/wsl/lib/libd3d12.so`, or neither (llvmpipe only). Report it in the
   machine's info; `api/openapi.yaml` first.
2. **A machine setting `gpu`**: `none` (default), `software` (guest-local llvmpipe/lavapipe, today's behaviour, no helper),
   `host` (the carried path). Refuse `host` on VMs and on hosts without a renderer, naming the field. Vagrantfile and web form
   follow the egress pattern.
3. **The helper**: a package (`wei-gpu`) with a hardened template unit that runs Debian's `virgl_test_server --use-egl-surfaceless`
   (or a small purpose-built server) with `GALLIUM_DRIVER` chosen from step 1 (`d3d12` on WSL with `LD_LIBRARY_PATH` set;
   the system driver on Linux), a socket per machine in `/run/wei/gpu/<machine>/`. Reap children. Limit the thread pool.
4. **The mount**: add a disk device (directory of the socket) to the machine when we create it, remove it with the machine; the
   container's Mesa needs `virpipe` (Debian's `libgl1-mesa-dri` has it; check Ubuntu, Fedora, Arch, Alpine and distro Mesa
   builds that omit it, and have `InstallDesktopDeps` add what is missing).
5. **The environment per program** in `ProgramEnv`: `GALLIUM_DRIVER=virpipe`, `VTEST_SOCKET_NAME=/run/wei-gpu/gpu.sock`,
   `EGL_PLATFORM` as needed; and a launcher check that the socket answers before the program starts, with the fall back to
   `software` and a notice in the Desktop's notice area.
6. **Tests** as AGENTS.md asks: a fake that behaves like the helper dying (it aborts clients: tested here), a podman e2e scenario
   that runs a GL client in a container on llvmpipe-through-vtest (the CI has no GPU) and checks `GL_RENDERER` says `virgl` and
   that the frame appears in the screen hash. The hardware case is a WSL-only manual check.
7. **Measure on a Linux host with a real GPU**, which nothing here could do (no `/dev/dri`): render-node server, radeonsi and iris
   under virglrenderer, the container with a render node (path 2) as the comparison.

Then, in order: **Prototype B** (Linux VMs with Incus's `native-context`, offered through the existing device passthrough, refused by
name without a render node or QEMU 11); **Prototype C** (Venus for containers, when a host qualifies, with a dmabuf-exporting Vulkan driver such as
RADV or ANV or lavapipe with `/dev/udmabuf`; no Vulkan window through it, so off-screen and compute, and Zink GL on top is
a candidate); **later**: vhost-user-gpu for VMs when blob and Venus are in `vhost-device-gpu`; the browser-side renderer
(Study 2) only as a research item, after (a).

## Open questions for the owner

1. **Trust.** Is "GPU on" an explicit per-machine opt-in (my assumption), or may an environment-wide default turn it on? Is a
   shared helper per environment (cheaper, a larger blast radius) acceptable instead of one per machine?
2. **Where the helper lives.** An optional package `wei-gpu`, depending on Debian's `virgl-server` (simplest, a stock server with
   its zombies and its `--multi-clients` caveat), or a purpose-written small server linking libvirglrenderer (more work, ours to
   harden and to track CVEs)? Either way, who owns tracking virglrenderer's security releases?
3. **WSL's `/dev/dxg` mapped into containers.** It works and is the one acceleration this host has. Is exposing `/dev/dxg` and
   `/usr/lib/wsl` to a machine acceptable (the whole dxg ioctl surface, as in the table), or should WSL only ever use the socket
   (helper on `/dev/dxg`, containers without the device)? The socket form measured within a few percent of direct.
4. **Vulkan on WSL.** There is no way to carry Vulkan to the Windows GPU through Venus here (nothing exports memory). Direct
   dozen in the container works but is not packaged: do we build and ship it, or tell users to use GL only, or wait for a
   packaged dozen? A kernel with `CONFIG_UDMABUF` would make lavapipe-Venus work for tests only.
5. **Linux hosts.** Do we want render-node passthrough (path 2) as the default there, since it is the simplest and the fastest, and
   offer the socket only where isolation matters? That decision changes whether the helper is the main feature or a WSL feature.
6. **VM scope.** VMs have no Desktop today. Is a GPU for VMs wanted for their console (a Linux VM running its own desktop on
   `native-context`), which mostly needs us to allow Incus's device and pick QEMU 11? Windows VMs have no 3D at all.
7. **Study 2** (the browser renders): worth a spike for its own sake, or dropped given verdict 3(c)? It needs the host path first
   either way.
8. **Hardware on the owner's machines.** The only GPU measured is an AMD 780M behind WSL. Numbers for NVIDIA (no native context,
   Venus supported by the proprietary driver 570.86+, virgl through EGL) and Intel would need a Linux host.
9. **VMs over vsock.** The stream spike (below) says GL for a Linux VM can reach the same per-machine helper through vsock with no
   render node, QEMU 11 or blobs, at the price of Mesa `virpipe` in the guest and the readback tax, GL only. Worth building as a
   second transport of `wei-gpu` before or instead of offering Incus's `native-context`, given that this host has neither a render node
   nor usable KVM? Real virtio-vsock throughput and latency still have to be measured on a machine with KVM.

## Spike: vtest over a stream without fd passing (vsock stand-in)

Asked for on 2026-12-22 after the table above: can a VM reach a host renderer with Mesa's vtest carried over a byte stream that
cannot pass file descriptors (vsock between a VM and the host), instead of a Unix socket? Podman containers only, no VM, no KVM.
What follows is **measured** unless marked **read** (upstream source, not run). Nothing is built; no product code changed.

**Answer.** **Yes, inline works, with no Mesa or virglrenderer patch**: force vtest protocol version 0 and every pixel travels
on the stream. A relay that cannot pass fds ran `eglinfo`, `glxinfo`, `glxgears` and the offscreen GLES 3 program (720p, 1080p, 4K)
against a host llvmpipe server and against the d3d12 (AMD Radeon 780M) server, with the right `GL_RENDERER` each time.
**The price is the readback, not the round trips**: the carried path runs at 1.9x to 4.3x lower fps than today's shared-memory path on frames that
are read back (8 MB per 1080p frame all through the stream, a naive relay in the middle), and still only **4 round trips per read-back frame, 1 without
readback**, so up to about 100 us of added round-trip time is invisible and 2 ms costs half the frame rate.

### What was read (licences: virglrenderer 1.1.0 and Mesa 25.0.7, MIT; the files below carry Red Hat MIT headers)

Sources: virglrenderer 1.1.0 `vtest/vtest_protocol.h`, `vtest_server.c`, `vtest_renderer.c`, `vtest_shm.c`, `src/virglrenderer.h`
(the tarball's `COPYING`: MIT) and Mesa 25.0.7 `src/gallium/winsys/virgl/vtest/` (`virgl_vtest_socket.c`, `virgl_vtest_winsys.c`).

**The protocol.** Every message is two 32-bit words, `{length, command}` (length in dwords, except `VCMD_CREATE_RENDERER`, whose
length is in bytes), then the payload; 24 commands. Replies are not framed uniformly: some have a header (`PING_PROTOCOL_VERSION`,
`PROTOCOL_VERSION`, `BUSY_WAIT`, protocol 3's `RESOURCE_CREATE2`), `GET_CAPS` has one, and a v0 `TRANSFER_GET` is raw pixels with
no header at all. The stream is strictly request and reply, the server single-threaded per client.

**Every use of SCM_RIGHTS is in the server's replies** (the client never sends a descriptor). The server sends one byte (`\0`)
with the fd attached, right after the reply header:

| where (virglrenderer `vtest_renderer.c`) | when | what the fd is | Mesa side |
|---|---|---|---|
| `vtest_create_resource_internal` (`vtest_send_fd`, line 1085) | `VCMD_RESOURCE_CREATE2` with `data_size > 0`: protocol 2 and 3, every resource with a backing store | a `memfd_create` shared-memory file; the client mmaps it and all `TRANSFER_GET2/PUT2` data goes through it, never on the socket | `virgl_vtest_receive_fd`; failure prints `No headers available`, `failed to get fd`, `Unable to get a valid fd` |
| `vtest_resource_create_blob` (line 1218) | protocol 3, `VCMD_RESOURCE_CREATE_BLOB` (Mesa uses it for persistent or coherent mapped buffers; Venus for all device memory) | a shm file, or the host blob's exported fd (dma-buf or opaque) | `virgl_vtest_send_create_blob` |
| sync wait (line 1996) | protocol 3, `VCMD_SYNC_WAIT` (Venus fences) | a pollable eventfd | Venus renderer code (**not read**) |

So protocol 2 and 3 cannot cross a stream at all; **version 0 never passes an fd**, and neither does 1 (see below). Venus needs 3,
and its blob memory has to be mapped into the guest: **it cannot be carried by any stream**, vsock included; it needs a shared-memory
device (virtio-gpu host memory), which is Incus's `native-context` or a QEMU Venus device, not this.

**How the version is negotiated, and the ways to force inline.** The client's first move is `CREATE_RENDERER`, then
`PING_PROTOCOL_VERSION` plus a dummy `BUSY_WAIT` (an old server answers only the busy wait: that is the probe), then
`PROTOCOL_VERSION` with its own maximum (3 in Mesa 25.0.7, 2 without `VIRGL_RENDERER_UNSTABLE_APIS`). The server answers
`MIN2(client, 3)` (`vtest_protocol_version`), with these overrides: version 1 becomes 0 ("deprecated"); **`vtest_shm_check()`
(`memfd_create` fails) forces 0** with the message `Shared memory not supported, fallbacking to protocol version 0`; and
`--multi-clients` refuses anything under 3. After `GET_CAPS` the client drops to 2 when the host's `host_feature_check_version`
is below 23. There is **no flag, no environment variable and no server option** for a version cap: the three ways are
(a) **a relay rewrites the version word** of the client's `PROTOCOL_VERSION` message (one byte, used here, `-proto 0`);
(b) **the server runs with `memfd_create` denied** (a seccomp rule: used here, it says the line above and works with the stock
Debian `virgl_test_server`, no relay involved); (c) a Mesa patch. (b) is a host-side invariant a hostile guest cannot undo and is
the one a product would use; (a) is for a guest-side shim and cannot be trusted alone, because a guest can send the real version
itself. Even so a hostile guest can still send protocol-3 commands such as `RESOURCE_CREATE_BLOB` to a v0 server (the dispatcher
indexes its table by command id and does not look at the version; the individual handlers were not all read): the server then tries to send an fd, the host-side relay receives the SCM_RIGHTS and **must
close it** (my relay does, and counts it), otherwise it is a descriptor leak per message.

What v0 does differently in Mesa (`virgl_vtest_winsys.c`): resources get a malloc'd copy (`align_malloc`) instead of the mmap;
`TRANSFER_GET` sends the box and the server writes `stride x height` bytes straight onto the socket (that is the whole frame
on a readback); `TRANSFER_PUT` carries the data in the command (the length field includes it); resources are created with
`RESOURCE_CREATE` (no reply, no fd). The cost is paid in copies (server: GL readback into a `malloc`, then write; client: read
into a line buffer, `memcpy` into the resource), which is visible below as the direct v3 to direct v0 drop.

### Method

Debian 13 podman containers (podman 4.9.3 rootless on WSL2, Mesa 25.0.7-2+deb13u1, virglrenderer 1.1.0-2 with `virgl-server`,
libepoxy, mesa-utils 9.0.0, Xvfb for `glxinfo` and `glxgears`), the offscreen GLES 3 program of the earlier spikes without its
Wayland part, 5 s per run, 16 cores shared with nothing else our agents ran (the harness held the repository's
`build/heavy.lock`; the direct and zero-delay cells repeat within about 10% between the two clean full runs). Topology:

```
client container (no GPU, no /dev/dxg)          server container (llvmpipe, and /dev/dxg + /usr/lib/wsl for d3d12)
  carry / glxgears / eglinfo                      virgl_test_server --use-egl-surfaceless --socket-path /sock/...
   VTEST_SOCKET_NAME=/run/v/x.sock                       ^ unix socket (the server's own)
        |                                                |
  relay (client role)  ---- TCP over a podman bridge ---- relay (server role)
```

The relay (about 400 lines of pure Go, standard library only, a throwaway) listens on a Unix
socket in the client container, forwards bytes unchanged over TCP (or to another Unix socket, for the "same container, no
network" variant) to the peer relay, which connects to the server's socket. It reads both Unix sockets with `recvmsg`: **any
SCM_RIGHTS in either direction is logged with the vtest command that preceded it, its descriptors are closed, and the one-byte
payload is forwarded without them**, so the receiver sees a message with no fd and the failure is visible. It parses the client's
stream (the two-word header, then skips the payload), counts messages and bytes per command and per direction, attributes the
server's reply bytes to the last reply-expecting command (large chunks go to `TRANSFER_GET`), and counts a **round trip** every
time server-to-client data arrives after client-to-server data. `-proto N` rewrites the version word; `-delay` holds every chunk
for a fixed time in both directions. **Check on the delay line:** Go's `time.Sleep(50 us .. 1 ms)` took 1.08 to 1.11 ms on average on this
WSL2 (measured: 200 samples each), so the first full run, which slept, was **discarded** (the 200 us and 1 ms rows were wrong);
the relay now spins for waits under 3 ms. As an independent check, `tc netem` (a `delay` qdisc on the eth0 of both containers, run
with `CAP_NET_ADMIN`: it works under rootless podman here) gave the same figures within a few percent. All delays below are
**one-way, per direction**: the round-trip time added is twice that.

### Does inline work? What happens without it

| run | result |
|---|---|
| relay, protocol 3 left alone | `eglinfo -p surfaceless` **works** (handshake, caps and the three profiles use no backing store); anything that creates a resource with a backing store fails at its first one: `No headers available / failed to get fd / Unable to get a valid fd`, then `fbo incomplete` (the offscreen program) or an abort (`glxgears`: `lost connection to rendering server`). The server relay logs `SCM_RIGHTS DROPPED: server->client fds=1 after client command RESOURCE_CREATE2`. A synthetic client that sent an fd to the relay got `SCM_RIGHTS DROPPED: client->server`. |
| relay, `-proto 0` | **everything works**: `eglinfo` (llvmpipe: GL 4.3 core, GLES 3.2; d3d12 host: GL 4.2 core, GLES 3.2), `glxinfo` under Xvfb (`virgl (LLVMPIPE ...)`, `direct rendering: Yes`, about 400 GL extension names), `glxgears`, the offscreen program, all at three resolutions, on both host drivers |
| direct, server without `memfd_create` (seccomp), no relay | the server logs the fallback line; same results; the client needs no change |
| direct v3, same `glxinfo` | Xvfb fails with an X protocol error and the server logs `vrend_renderer_get_meminfo: ... Illegal resource` (an upstream quirk of the memory-info query on v3, not investigated; v0 does not hit it) |

Per frame, inline, the client sends about 275 bytes (the commands: a 20 KB `SUBMIT_CMD` with 256 draws) and **the server sends the frame**:
3.69 MB at 720p, 8.29 MB at 1080p, 33.2 MB at 4K (4 bytes a pixel, exactly). The steady-state readback frame is
`SUBMIT_CMD`, `RESOURCE_CREATE` (a staging resource, no reply), `BUSY_WAIT` (the `glFinish` fence), `BUSY_WAIT`, `TRANSFER_GET`
(the pixels), `BUSY_WAIT`: **four turnarounds** (verbose trace of 640x360 frames). Without readback it is `SUBMIT_CMD` and one
`BUSY_WAIT`: one. `glxgears` (which presents through the X11 front buffer) needs **2 round trips a frame** (6528 for 3262 frames) with 9.3 MB
of commands and 1.19 GB of pixels in 10 s. With protocol 3 a readback frame sends **one fd** (454 `recvmsg` with SCM_RIGHTS in 453
frames, `strace`): there is no way to batch it away.

### Numbers

fps (ms per frame, median of the last full second), 5 s per cell, one run each. "v3 shm" is today's direct path (Unix socket,
shared memory); "v0 direct" is inline with no relay (server without memfd); "relay unix" is inline through the relay but with no
network (the relay's own cost); "tcp" adds the container network; "+50 us" and so on is the **one-way** delay added on top.

llvmpipe on the host:

| workload | v3 shm direct | v0 direct | relay unix | tcp | tcp +50 us | tcp +200 us | tcp +1 ms | RT/frame | MB/frame |
|---|---|---|---|---|---|---|---|---|---|
| 720p, light shader | 507 (1.95) | 256 (3.83) | 171 (5.74) | 145 (6.81) | 141 (7.04) | 120 (8.28) | 67 (14.8) | 4 | 3.7 |
| 1080p, light | 267 (3.72) | 133 (7.47) | 92 (10.8) | 84 (11.9) | 83 (12.0) | 76 (13.1) | 51 (19.1) | 4 | 8.3 |
| 4K, light | 60 (16.3) | 34 (28.3) | 27 (38.1) | 26 (37.8) | 26 (36.8) | 23 (42.5) | 23 (42.7) | 4 | 33.2 |
| 1080p, heavy shader (300 it) | 114 (8.52) | 83 (11.9) | 64 (15.1) | 61 (16.0) | 60 (16.3) | 56 (17.3) | 42 (23.6) | 4 | 8.3 |
| 1080p, no readback | 437 (2.26) | 443 (2.22) | 410 (2.41) | 375 (2.62) | 370 (2.67) | 332 (2.98) | 206 (4.80) | 1 | 0 |
| 720p, 256 draws | 352 (2.83) | 205 (4.82) | 144 (6.98) | 125 (7.85) | 122 (8.12) | 106 (9.27) | 62 (15.9) | 4 | 3.7 |

d3d12 (AMD Radeon 780M) on the host:

| workload | v3 shm direct | v0 direct | relay unix | tcp | tcp +50 us | tcp +200 us | tcp +1 ms | RT/frame | MB/frame |
|---|---|---|---|---|---|---|---|---|---|
| 720p, light | 529 (1.88) | 284 (3.54) | 145 (6.69) | 123 (7.97) | 121 (7.99) | 108 (8.88) | 63 (15.2) | 4 | 3.7 |
| 1080p, light | 352 (2.75) | 135 (6.83) | 89 (11.2) | 81 (11.9) | 79 (12.0) | 73 (12.9) | 49 (20.1) | 4 | 8.3 |
| 4K, light | 68 (12.8) | 41 (22.8) | 31 (30.2) | 28 (35.6) | 27 (35.6) | 28 (33.6) | 24 (40.9) | 4 | 33.2 |
| 1080p, heavy (300 it) | 219 (4.51) | 121 (8.03) | 76 (13.0) | 69 (13.8) | 67 (14.2) | 64 (14.9) | 45 (21.5) | 4 | 8.3 |
| 1080p, no readback | 1135 (0.87) | 1160 (0.85) | 978 (1.00) | 823 (1.19) | 783 (1.26) | 639 (1.55) | 306 (3.22) | 1 | 0 |
| 720p, 256 draws | 438 (2.23) | 244 (3.95) | 117 (8.47) | 102 (9.75) | 99 (9.93) | 88 (11.2) | 55 (18.0) | 4 | 3.7 |

Independent check of the delay with `tc netem` on both containers' eth0 (relay delay 0), fps: llvmpipe 720p readback 144 /
131 / 112 / 63 at none / 50 us / 200 us / 1 ms one-way (the in-relay line says 145 / 141 / 120 / 67); llvmpipe 1080p no readback
394 / 372 / 330 / 199; d3d12 720p readback 122 / 114 / 102 / 61; d3d12 1080p no readback 811 / 746 / 603 / 296. `glxgears`
(llvmpipe, Xvfb 1280x720): v3 shm direct 914 fps, v0 direct 720, v0 relay unix 534, tcp 405, tcp +200 us 291, tcp +1 ms 143.

How to read it:

- **Inline costs 40 to 60% of the shared-memory path** on frames that are read back, before any relay or network (v3 shm to
  v0 direct: 507 to 256 at 720p, 352 to 135 at 1080p on d3d12, 68 to 41 at 4K; 27% when a heavy shader dominates on llvmpipe). The pixels are copied twice more and the
  server's `write` and the client's `read` are on the critical path. With no readback there is no loss (437 to 443, 1135
  to 1160): the command stream is not the problem.
- **The relay hop and TCP cost another 25 to 55%** (relay unix, then tcp). That is my relay (Go, 256 KB chunks, an extra
  copy and a goroutine hand-off per chunk) plus a bridge, not a property of vsock. At 4K the relayed rate is 23 to 31 fps, about
  0.75 to 1.0 GB/s of pixels; the direct v0 path moves 1.1 to 1.4 GB/s. Read it as: **a stream at 1 GB/s caps a read-back 4K
  desktop near 25 to 30 fps and 1080p at about 80 to 90**, with a relay no smarter than mine.
- **Latency matters only past about 100 us.** Added time per frame is `round trips x 2 x one-way`: +50 us (100 us RTT) costs 1 to 3% on
  read-back frames, +200 us costs 10 to 17% at 720p/1080p, **+1 ms (2 ms RTT) costs 8 ms a frame** (7.97 to 15.2 ms, 4 round trips)
  and halves 720p; without readback one round trip a frame at 2 ms RTT cut d3d12 1080p from 823 to 306 fps. At 4K and for the heavy
  shader the frame time is dominated by the transfer and the shader, and the delay barely shows.
- **Against a 60 fps target**: 720p with the light shader stays above 100 fps up to +200 us one-way on both hosts and above 60 at +1 ms; 1080p stays
  above 60 through +200 us (73 to 76 fps, light shader) and drops under it at +1 ms (49 to 51); **4K never reaches 60 once it is
  inline** (23 to 41).

### What a real vsock version needs

All **read**, not tried (no VM, no KVM):

1. **Host side, per machine, in the `wei-gpu` helper the design already proposes** (not in `weid`): an `AF_VSOCK` listener on the
   host CID (Go has it without cgo through `x/sys/unix`'s `SockaddrVM`); for each connection dial the server's Unix socket and
   copy bytes, **closing every fd that comes back on the Unix side**. The peer CID of the accepted connection identifies the VM (the
   vhost-vsock device stamps it; a guest cannot choose it, to be checked on Incus), so the helper can map a connection to a
   machine and refuse others, with no guest-supplied name or path.
2. **Pin the protocol on the host**: run the stock `virgl_test_server` with `memfd_create` denied by seccomp (or a purpose-built
   server that ignores the client's version), and treat any protocol-3 command from a guest as hostile (close the connection on
   `RESOURCE_CREATE_BLOB`, `SYNC_*`, `SUBMIT_CMD2`, which a v0 server still dispatches).
3. **Guest side**: a tiny forwarder that listens on a Unix socket (the `VTEST_SOCKET_NAME` Mesa connects to) and dials vsock CID 2
   (a libc-free Go program; **inside the agent** it is allowed by the no-cgo rule but then the agent carries 3D bytes, which the
   design above avoids: a separate static binary is cleaner). Mesa with `virpipe` in the guest (Debian ships it; other
   distributions not checked). Windows guests have neither Mesa nor a vtest client: **no path**.
4. **Incus**: VMs get a vsock device for the agent already (from memory of the VM driver; verify the CID and that nothing but our
   helper listens on the port). Nothing here touches an Incus object we did not create.
5. **Measure real vsock**: throughput of virtio-vsock on the owner's hardware and the real round trip. This spike modelled the
   latency (50 us to 1 ms, one-way) and had no bandwidth limit other than the relay's own; **I did not measure vsock** (the WSL2
   kernel has `CONFIG_VSOCKETS=y`, `VIRTIO_VSOCKETS=m`, `VHOST_VSOCK=m`, but loading is not ours to do and there is no VM).
6. **The wins that need Mesa or protocol changes**, in order of size: skip the per-frame staging `RESOURCE_CREATE`/`UNREF`;
   merge the three `BUSY_WAIT`s of a readback frame (4 round trips to 2, the `glxgears` front-buffer path already needs 2); make
   `TRANSFER_GET` carry the fence so `glFinish` and the transfer are one request (1 round trip); optionally compress the pixel stream
   (LZ4 on a stream of mostly flat frames would cut the 8 to 33 MB). A protocol 4 with inline transfers and these merges is a Mesa
   patch and a virglrenderer patch; it is the only thing here that needs either. Not prototyped.

Findings that are not about vsock: `virgl_test_server` leaves **one zombie per finished client** and a podman container's default
`pids-limit` (2048) was exhausted after a few hundred connections (`Cannot fork`), after which the next client **hangs forever**
(no timeout in Mesa's `virgl_block_read`); a supervisor must reap (or restart the server), as the Security section says. A client
whose relay died aborts with `lost connection to rendering server`, as before.

### Sketch: could the host compose, and keep the frame on the host? (not built, not tried)

**What identifies the displayed surface: nothing, in vtest.** `vtest_protocol.h` has no scanout, no `set_scanout`, no
present or window command, and `vtest_renderer.c` never calls `virgl_renderer_resource_get_info` (grep: no reference to scanout or
get_info in `vtest/`). In the QEMU path the *device model* tells virglrenderer which resource is the scanout; vtest has no device.
The only traces of "this is a display" are on Mesa's side: when the state tracker asks for a window-system drawable (the X11 or
Wayland software winsys, `PIPE_BIND_DISPLAY_TARGET`) Mesa creates the resource with `VIRGL_BIND_DISPLAY_TARGET | SCANOUT`, and
**presents with `flush_frontbuffer`, which is a `TRANSFER_GET` plus `BUSY_WAIT` on that resource**, after which the guest copies
the pixels into the XImage or `wl_shm`. A surfaceless FBO program (our test) has none of that: its "present" is an ordinary
`glReadPixels`, indistinguishable from a texture download.

What the host side already has: the server knows the resource id, its bind flags and its GL texture in its own context, and
`virgl_renderer_resource_get_info_ext` (header, **read**) returns `tex_id`, a dma-buf `fd` where EGL can export one,
`has_dmabuf_export`, and, for a Windows-style host, `d3d_tex2d`, a field the header carries for QEMU's D3D scanout path. Neither
was exercised here. Keeping the frame on the host would take:

1. **A per-window present signal that names a Wayland surface of our guest compositor**: either a Mesa EGL platform of our own
   (a patch: `eglSwapBuffers` sends `{vtest connection, resource, size, damage}` to the compositor instead of copying into
   `wl_shm`, and tells the server not to send pixels), or the host helper treating a `TRANSFER_GET` on a SCANOUT-bound
   resource as the present and holding the texture, with the guest compositor learning it through a side channel; both
   need to tie one vtest connection to one Wayland client, which nothing carries today (Mesa sends only the process name in
   `CREATE_RENDERER`, a guest-controlled string).
2. **The composition must move or split.** Today the compositor and SPICE encoder are in the guest agent (verdict 1). The
   tractable shape is an **overlay**: the guest compositor composes everything it can see, leaves a hole (rectangle, z-order,
   damage) where a host-rendered window sits, and publishes the rectangles; the host stage then draws each held texture into its
   hole and encodes (or the browser draws a second stream into the hole: verdict 3(c)). That needs a host-side compositing and
   encoding stage that `weid` does not have (it relays SPICE bytes today), and it breaks the AI client's screenshots unless the
   host stage does the final capture.
3. **What it would save**: the per-frame readback through the stream (3.7, 8.3 or 33 MB) and the two shm copies in the guest; the
   cost moves to a host-side readback of the *composed screen* once, or a GPU video encode. For a single full-screen GPU
   window that is the whole table's penalty (inline halves fps; the stream caps 4K at about 25 fps). For many small windows it
   buys little.

Verdict on the sketch: the data to do it exists on the host, the **identity of the surface does not**, and the guest-side half is
a Mesa platform plus a compositor protocol, i.e. it is the "(b) composition on the host" row of verdict 3 with a better reason
to exist than before (the stream's bandwidth), still a large change. Do the inline carry first and keep this as a later
optimisation for full-screen GPU applications.

### Verdict and next steps

1. **Carrying vtest over vsock without fd passing is viable for GL**: inline (protocol 0) works unchanged, enforceable on the host
   (seccomp `memfd_create`), 4 round trips per read-back frame and 1 without, tolerant of up to about 100 us RTT; the bandwidth of
   the stream (about 1 GB/s with a naive relay) is what limits resolution. It is **GL only**: Venus (Vulkan) cannot use it.
2. **For VMs it is an alternative to `native-context`** that needs no render node on the host, no QEMU 11 and no blobs, at the cost
   of Mesa `virpipe` in a Linux guest, a Linux-guest-only reach, and the readback tax; it fits hosts like this one (WSL: d3d12
   server, no `/dev/dri`, no usable KVM) where nothing else exists. It would be a second backend of the same `wei-gpu` helper:
   the unit, the machine setting and the refuse-by-name rules of the first prototype carry over; only the transport differs.
3. **Next**: (a) measure real virtio-vsock (throughput and round trip) on a machine with KVM; (b) a Go helper that terminates vsock
   and the unix socket with fd-closing and protocol-3 command filtering, the server under seccomp, one per machine; (c) decide on
   the Mesa/virglrenderer round-trip patch only after (a), since below 100 us it is not needed; (d) the host-composes overlay as a
   separate study.

**Not done:** a real vsock, a VM, any bandwidth-limited link, multi-client or multi-machine fan-out, Venus on this transport,
Ubuntu/Fedora/Alpine Mesa, a comparison of the GL extension lists between v0 and v3 (the direct v3 `glxinfo` fails), and a longer
soak (the longest run is 10 s).

## Levers from upstream and prior art (surveyed 2026-12-22)

All **read** from public sources, nothing run. Several freedesktop GitLab pages refuse automated fetches; what comes from them is marked "summary only". Baseline: per read-back frame 4 round
trips and the whole frame inline (3.7 / 8.3 / 33 MB at 720p / 1080p / 4K), about 1 GB/s through a naive relay.

**What upstream has, and has not.**
- vtest protocol is at **version 4** (38 commands). v2 adds shm resources, v3 `GET_PARAM`, blobs, `SYNC_*` and `SUBMIT_CMD2`, v4 `DRM_SYNC_*` and
  `RESOURCE_EXPORT_FD` (native context). Every addition since v2 uses an fd. **No upstream work on inline transfers, vsock, TCP, compression or damage.**
  The server opens only `PF_UNIX`; `--multi-clients` is experimental ("clients must trust each other") and in 1.1.0 refuses protocol under 3, so it
  cannot be used inline. An inline protocol needs a v5 or a capability bit (virglrenderer `vtest/vtest_protocol.h`, ChromiumOS mirror of main).
- Mesa's vtest winsys reads **no environment variable** (only `VTEST_SOCKET_NAME` in the socket file); `VIRGL_DEBUG` has `verbose`, `tgsi`, `sync`,
  `xfer`, `nocoherent`: debugging switches, none cuts round trips or bytes. It caches staging resources for 1 s. Mesa MRs 666, 895, 14408, 13689 and
  1295 (summary only) are about fewer flushes and waits per transfer; none is damage-aware.
- The v0 `TRANSFER_GET` in the server mallocs a temporary buffer, reads into it, writes it, frees it: one extra copy per frame by construction.
- gfxstream (Apache-2.0): transports virtio-gpu, goldfish, test and "network sockets"; **no vsock transport found**; the Mesa guest driver is
  **Vulkan only** for Linux (GLES capsets are Android-only in QEMU); it rides virtio-gpu host memory. Not a lever for this transport.
- crosvm cross-domain, sommelier, wayland-proxy-virtwl, DRM native context: all need virtio-gpu (and blobs); out without it. The one Wayland proxy with
  vsock is **waypipe** (MIT): `--vsock`, lz4/zstd, threads, `--video` for dmabufs. It proves "ship shm surfaces over vsock with compression" but
  matters only if composition moves to the host.

**Transport facts.**
- vsock throughput (2019 series): about 25 Gbit/s (about 3 GB/s) both ways at 256 KB writes, 0.1 Gbit/s at 64-byte messages. The 1 GB/s of the spike was the
  relay, not the transport. No absolute vsock latency figure found; **measure it**.
- **MSG_ZEROCOPY on AF_VSOCK arrives in Linux 6.7** (kernel docs 6.6 vs 6.7). Cover-letter numbers (sender cost only): H2G 256 KB 44 -> 299 Gbit/s
  (nested i7), 11 -> 62 (Atom); a loss at 4 KB. The pixel send is host-to-guest, on the host kernel: **this WSL2 host runs 6.6.87, so no**.
- Incus: vsock is `vhost-vsock-pci` with the CID from `volatile.vsock_id`; Incus's own endpoint listens on a kernel-chosen vsock port and tells agents
  host CID 2 (so nesting works; read in the Incus 7.7.0 source). A helper listens on its own port. `raw.qemu` can add `ivshmem-plain`, but the Incus
  documentation says to avoid `raw.*` keys.
- Windows: `/dev/dxg` is VMBus to the host; it exists in the WSL distro and its containers, **not in a QEMU VM nested inside it**. So on a WSL host the
  streamed path is the only GPU route for VMs. Upstream dxgkrnl was posted again in March 2026 (v4, 55 patches); GPU-PV for ordinary Hyper-V Linux
  VMs is a community recipe called unstable. No native Windows vtest server exists (virglrenderer on Windows is ANGLE/D3D11 work for QEMU).

**Levers**, ranked (gain, effort, licence, fit):

| # | Lever | Expected gain | Effort | Licence | Fit |
|---|---|---|---|---|---|
| 1 | Thin relay: 256 KB+ writes, one copy, no per-chunk hand-off, replies flushed at once | the relay cost 25-55% on top of v0 direct; up to 1.3-1.8x on read-back frames | low | ours | do first; VMs (vsock) and any relay |
| 2 | Purpose-built host server on libvirglrenderer: v0 only (no memfd trick), readback into a reused buffer, `writev` to the socket, reaps children, drops v3 commands | removes one 8-33 MB copy per frame; closes the zombie and `--multi-clients` caveats | medium | MIT | strong; fits the helper plan |
| 3 | `MSG_ZEROCOPY` on the host-to-guest pixel send | sender cost 5-20x lower for 256 KB+ sends; end-to-end maybe 10-30% at 1080p/4K | low after 2 | kernel | needs host kernel >= 6.7; **not this WSL host** |
| 4 | Lossless compression of the pixel stream (LZ4 or zstd level 1, raw escape), as waypipe does | 8-33 MB to often 1-5 MB for desktop content; wins only when the stream or a core is the cap (near 3 GB/s it may not at 1080p) | medium | BSD | VMs; test against the later SPICE LZ4 (double work) |
| 5 | Damage-box readback (`TRANSFER_GET` has a box; `flush_frontbuffer` takes a `sub_box`) | proportional to damage | medium (Mesa path unverified) | MIT | after 1-2; needs apps that report damage |
| 6 | Merge round trips (4 -> 1), fd-less `SYNC_WAIT` to pipeline frames (v5/capability) | at 100 us RTT 1-3%; at 200 us 10-17%; at 2 ms up to 2-3x at 720p | high (Mesa and virglrenderer patches) | MIT | only if real RTT is above ~200 us (nested virt!): **measure first** |
| 7 | VirtualGL's PBO ping-pong readback and frame spoiling, inside our server | hides the 0.3-8.8 ms GPU readback behind the send; no queue build-up | medium | ideas only | 4K and heavy shaders; after 2 |
| 8 | ivshmem region as fd-less shared buffer (`raw.qemu`, Looking Glass style) | memory-copy speed; Looking Glass users see copies degrade above ~4 MB | high | QEMU GPL, Mesa MIT | Linux VMs only; relies on `raw.*`: research item |
| 9 | virtio-fs DAX window as shared buffer | like 8 | very high | n/a | no |
| 10 | gfxstream, rutabaga, cross-domain, native context | n/a | n/a | Apache/BSD/MIT | ruled out here (need virtio-gpu) |

Sources: virglrenderer `vtest/vtest_protocol.h` and `vtest_server.c` (https://chromium.googlesource.com/chromiumos/third_party/virglrenderer/+/refs/heads/main/vtest/),
kernel docs https://kernel.org/doc/html/v6.7/networking/msg_zerocopy.html and cover letter https://lwn.net/Articles/932577/, vsock numbers
https://mid.mail-archive.com/qemu-devel@nongnu.org/msg608833.html, waypipe https://man.archlinux.org/man/waypipe.1.en, VirtualGL guide
https://cdn.jsdelivr.net/gh/VirtualGL/virtualgl@2.6.3/doc/index.html, QEMU virtio-gpu and ivshmem docs on qemu.org, gfxstream https://github.com/google/gfxstream,
Incus instance options https://linuxcontainers.org/incus/docs/main/reference/instance_options/, dxgkrnl series https://lkml.iu.edu/2603.2/09609.html.

Order: 1 and 2 together, then measure real vsock throughput and round trip on a KVM machine, then 3 where the kernel allows, 4 if the stream is still the cap,
7 for 4K, 5 and 6 only on evidence. Unverified: MR contents from gitlab.freedesktop.org, that vhost-vsock stamps the guest CID (kernel source, from memory),
VirtualGL's licence (from memory), and whether Mesa's window-system path can pass a damage box.

## Levers for the stream path (measured 2026-12-22)

Asked for after the spike above: which levers cut the cost of carrying vtest over a stream without fd passing, and by how much. Same
method as the spike (podman, Debian 13, Mesa 25.0.7, virglrenderer 1.1.0, the offscreen GLES 3 program, `virgl_test_server` on d3d12 of the
AMD Radeon 780M, protocol 0 inline, 6 s a run, the first 2 s dropped), with a new pair of forwarders in Go that parse the stream (about 800
lines, throwaway, **not kept in the repository**). Everything below is **measured** unless marked **read**. Limits: the "link" is loopback TCP
inside one container, not vsock (the kernel has `CONFIG_VIRTIO_VSOCKETS=m`, `VSOCKETS_LOOPBACK=m`, none loaded: `socket(AF_VSOCK)` works, no
transport, `SO_ZEROCOPY` says `EOPNOTSUPP`); a link of N MB/s is modelled by delaying each frame until its bytes have "left"; delay is spun, as
in the spike; the scenes are synthetic (a Windows desktop screenshot and a UI screenshot, scaled to 1080p, with a 128 px box moving, scrolled,
frozen, with noise; the smooth Mandelbrot of the spike). Key cases repeat 3 times within about 5%; the rest is one run, trust it to about 5%, the 4K rows to 15%. Every lossless variant was checked bit-exact against the direct path (hash of frame 50).

**Baseline, 1080p, light shader, read back** (fps, n=3): direct protocol 3 over shared memory (today) **337**; direct protocol 0 inline **131**;
a dumb byte-copy relay in the middle **105**; the spike's relay (parses, re-frames) **80**. Added round trips: 4 per frame, all blocking.

### Table

| lever | measured gain | cost | change size | verdict |
|---|---|---|---|---|
| **Cache-sized blocks** (64 KB, not 256 KB) in the compress pipeline | lz4+xor+ack: 77 -> **111 fps** (n=3); 16 KB 94, 32 KB 105, 128 KB 111, 256 KB 78, 1 MB 76 | none | one constant | **do** |
| **Compression** (lz4, per 64 KB block, skip when it does not shrink) | link-limited, 1080p: 250 MB/s **22 -> 109 fps**, 1 GB/s 53 -> 111, 4K at 1 GB/s 14.7 -> 34.7; link unlimited: 105 -> 117 (smooth scene); noise: 2.4x only, and **-25%** (79 vs 105) when the link is not the limit | host 1.2 to 2.8 cores, guest 0.7; lz4 encodes 3 to 6 GB/s a core (0.63 on noise), decodes 4 to 19 | about 250 lines in the two forwarders, no Mesa, no protocol change | **do**, adaptive |
| **XOR with the previous frame** before lz4 | static desktop: 0.63 -> **0.05 MB/frame**; scroll and smooth content: **worse** (0.50 -> 0.65, 0.19 -> 0.25) | +1 frame buffer each side | 30 lines | do, chosen per frame (try on the first block) |
| **Answer `BUSY_WAIT` locally**, drop the real reply later | blocking replies 4 -> **1** a frame; 0 delay 89.6 -> 100.9 fps (+13%); **+1 ms one way: 47.6 -> 76.3 (1.6x)**, 720p 61 -> 114 (1.9x); stack at +1 ms 52 -> 91 | **unbounded it removes back pressure** (no-readback frames ran at 5600 fps, the queue grows); bounded to N unanswered waits: depth 1/2/4/8 gives 492/615/769/926 fps at +1 ms (306 without; 845 at 0 delay) | about 40 lines in the guest forwarder, **no Mesa** | **do**, depth 4 |
| **Lean relay** (pooled buffers, read into the outgoing frame, no per-chunk allocation) | 79 -> **89.6 fps** (+13%); relay cpu 90 -> 53% a side | none | about 30 lines | **do** |
| **Damage box** (`TRANSFER_GET` of a part) | already in Mesa for the window-system present: 64x64 damage **8.29 -> 0.49 MB/frame**, relay 52 -> **104 fps**, direct 65 -> 134 | needs a client that passes one damage rectangle; more than one rectangle reads back the whole frame (**read**: `nboxes == 1`) | free; 5 lines in Mesa to union rectangles; 15 to send only the box's columns | **free where used**; patch two small things |
| **Pace TRANSFER_GET** to the viewer rate | 60 Hz: app 79 -> 60 fps, relay cpu 100 -> 74 / 72% a side, stream 650 -> 500 MB/s; 30 Hz: 249 MB/s, cpu 38% | none | about 15 lines (hold the request) | **do** (Wayland frame callbacks do it for clients that wait; X11 and GLX games do not) |
| Drop the unused byte (`rgb24`) | -25% bytes, but -22% fps unlimited (naive Go, 78 -> 62); link-limited 250 MB/s 22 -> 29 | cpu | 20 lines | **no**, lz4 subsumes it (the byte is all 0xff) |
| `rgb565` | -50% bytes | **lossy**, visible banding | 20 lines | **no** |
| Downscaled copy for the viewer | not measured | the compositor needs what the app drew | n/a | **no**: scaling belongs after composition, in the encoder |
| Socket buffers, chunk size, `TCP_NODELAY`, unix vs tcp | flat: chunks 16 KB to 4 MB 99 to 104 (dumb) and 76 to 80 (relay); 1 MB to 8 MB buffers 79; 64 KB buffers **63**; unix link 69 vs tcp 79 | | | **leave** defaults, 1 MB+ buffers |
| `MSG_ZEROCOPY` | not measurable: vsock rejects it on 6.6; **read**: AF_VSOCK from 6.7, helps the sender only | | | **later**, only if the sender shows in a profile |
| `VIRGL_DEBUG` (`xfer`, `nocoherent`, `sync`) | none: 79.4, 80.8, 79.3 fps vs 80; still 4 round trips | | | **no** |
| Server reads back into a reused buffer, `writev` | **at most 0.06 ms of 7.3 (1080p), 0.3 of 26 (4K)**: the malloc is cheap; the copies are GL to buffer and `write`, both inherent | | needs a virglrenderer API change to avoid | **no** |
| Keep the frame on the host (compose there) | no readback: 845 fps at 1080p through the relay (80 with); not built | host compositor and encoder | large (see the sketch above) | **later**, for full-screen GPU windows |

### The stack

The levers add up. 1080p, light shader, read back, d3d12, n=3 each unless noted:

| | fps | stream MB/frame | relay cpu guest / host |
|---|---|---|---|
| direct protocol 3, shared memory (today) | 337 | none | none |
| direct protocol 0, no relay | 131 | none | none |
| byte-copy relay | 105 | 8.3 | none |
| spike relay (256 KB blocks, a copy and an allocation per chunk) | 79 | 8.3 | 88 / 92% |
| + lean relay | 89.6 | 8.3 | 54 / 52% |
| + local `BUSY_WAIT` | 100.9 | 8.3 | 59 / 56% |
| + 64 KB blocks | 104.5 | 8.3 | 66 / 64% |
| + lz4 | 116.6 | 0.20 | 62 / 119% |
| lz4 + XOR instead (desktop scene) | **117.2** (mandelbrot 111.1) | **0.05** (0.28) | 69 / 133% |
| the same stack, link of 1 GB/s / 250 MB/s | 110.6 / 108.6 (plain at the same link 53.3 / 22.1) | 0.28 | 69 / 144%, 71 / 152% |
| the same at +1 ms one way (2 ms round trip) | 91 (plain 52) | 0.28 | 88 / 119% |
| 4K, link of 1 GB/s (n=1, noise about 15%) | 34.7 (plain 14.7); direct protocol 0 38.4, protocol 3 70 | 0.83 vs 33 | 71 / 144% |
| 720p, no link limit | 181 (direct protocol 0 287, protocol 3 534) | 0.14 | 61 / 129% |
| llvmpipe, 1080p (n=2) | 110.7 (direct protocol 0 136; spike relay 82, protocol 3 264) | 0.28 | 64 / 132% |

So **the stack gets within 16% of the direct inline path and 3x short of today's shared-memory path** (337 vs 111; at 4K 35 vs 70): what remains is
the two extra unix-socket hops of 8 MB and Mesa's read-by-line loop, which no forwarder removes. On a link under about 2 GB/s the compression is not
optional.

### Notes by lever

**Blocks.** The frame is read from the server in blocks, each converted, XORed, compressed by a worker and sent in order. With 256 KB blocks the
working set per block (raw, previous, XOR, output, destination: 5 x 256 KB) is past this CPU's 1 MB L2 and lz4+xor loses a third of its speed:
77 fps, against 111 at 64 KB or 128 KB; below 32 KB the per-block cost shows (94 at 16 KB). Worker count does not matter (2 / 4 / 8 workers: 76.8 /
76.7 / 76.1 at 256 KB). The cliff is a hypothesis about the cache; the measurement is solid (three runs at 64 KB: 111.1 each).

**Compression, measured offline on 30 dumped 1080p frames** (single thread, 256 KB blocks, bytes a frame; `rgba`):

| scene | lz4 | lz4 + xor | s2 + xor | zstd (fastest) | zstd + xor |
|---|---|---|---|---|---|
| desktop (screenshot, box moving) | 629 KB (13x) | **47 KB (175x)** | 15 KB | 484 KB | 14 KB |
| UI screenshot, box moving | 500 KB (17x) | 43 KB (193x) | 11 KB | 367 KB | 10 KB |
| frozen | 635 KB (13x) | 33 KB (250x) | 0.4 KB | 489 KB | 1.8 KB |
| scrolling UI | 504 KB (16x) | 647 KB (13x) | 637 KB | 369 KB | 476 KB |
| smooth Mandelbrot | 183 KB (45x) | 245 KB (34x) | 232 KB | 109 KB | 171 KB |
| screenshot with camera-like noise | 3.39 MB (2.4x) | 3.73 MB (2.2x) | 3.5 MB | 2.25 MB (3.7x) | 2.5 MB |

lz4 is the right codec here. Its 1-in-255 ceiling on zero runs is the floor in the table (33 KB for 8 MB); **s2 decodes long runs at only 0.7 GB/s** (the
XORed static scenes: 35 to 38 fps end to end, against 71 for lz4); zstd's fastest level is about 2x smaller than lz4 on photographic data but encodes at
0.4 to 3 GB/s a core, and on the loopback it is slower than lz4 end to end (45 vs 61 fps on noise). Deltas lose on scrolling and smooth content,
so the XOR must be decided per frame (compress the first block both ways, or keep a one-bit history of which won last frame). Noise is the cost
case: lz4 gets 2.4x at 630 MB/s, which on an unlimited link is slower than not compressing (79 vs 105) and on a 250 MB/s link still wins (40 vs 22
fps): compress only when the link is slow, or when the first block shrinks by half. **Whether real desktops look like the screenshot scenes is the
open point**; they are web-UI and Windows desktop screenshots, flat colour and text, which compress better than photographs and video.

**Local `BUSY_WAIT`.** The 4 blocking replies of a read-back frame are, as I read it, three waits of Mesa's `virgl_resource_transfer_prepare` and the flush (before the
transfer, after it because "transfer_get puts the resource into a maybe_busy state", and the fence of the flush) and the `TRANSFER_GET`
itself (**read**, Mesa 25.0.7 `virgl_resource.c`, `virgl_vtest_winsys.c`). The server ignores the handle of `BUSY_WAIT` (it compares one
global implicit-fence counter; **read**, `vtest_resource_busy_wait`), and a v0 `TRANSFER_GET` is an ordered GL readback on the same context,
so a forwarder that answers "not busy" at once and drops the real reply later cannot break the order of data: the pixels in every lossless verification run were bit-exact. It breaks only *timing* semantics (`glFinish` returns early) and, unbounded, the back pressure that stops a
client from queueing seconds of frames (no-readback frames: 5600 fps, a queue that grows without limit). Bounded to N unanswered waits it keeps
the gain (no-readback at +1 ms: 306 -> 769 fps at depth 4) and the read-back case does not notice the bound (87.6 vs 86.6 fps). After it only the
`TRANSFER_GET` blocks, so **a Mesa patch that merges the waits has nothing left to win** (a protocol 5 carrying the fence in `TRANSFER_GET` would touch Mesa and
virglrenderer, a hundred lines or more, to reach the same single round trip) and is not worth carrying; the forwarder does it without touching Mesa.

**Damage.** Read in Mesa 25.0.7: `drisw_swap_buffers_with_damage` turns the rectangles of `eglSwapBuffersWithDamageEXT` into boxes and
`virgl_flush_frontbuffer` passes the box to the winsys only when there is exactly one (`nboxes == 1 ? sub_box : NULL`), which the vtest winsys
sends as the box of `TRANSFER_GET`; the Wayland swrast platform calls the same function. Measured with an EGL window on Xvfb, 1080p, one rectangle:
full frame 8.29 MB (52 fps relayed), 256x256 **1.97 MB** (81), 64x64 **0.49 MB** (104), a 1920x64 band 0.49 MB (100), 960x540 4.15 MB (68).
**The bytes are rows x the full stride, not the box**: `vtest_get_transfer_size` uses the resource stride for any box taller than one
row, so 64x64 costs 64 x 7680 B = 0.49 MB where 16 KB would do (30x), and the server leaves the rest of each row unwritten (zeros in these runs, which lz4 turns into nothing: 0.00 MB measured; uninitialised heap bytes of the per-client server process in general, which a
forwarder that strips the padding also keeps from the guest). Fixes: lz4 (free), strip the padding in the host forwarder and respread it in the guest
(about 40 lines, needs the resource format from `RESOURCE_CREATE`), or 15 lines in Mesa's `virgl_vtest_recv_transfer_get_data`. The unmeasured part is
how many guest applications pass one rectangle: toolkits that track damage (GTK 4, Qt Quick, Chromium's compositor, a compositor drawing its own
client surfaces) do; `glxgears`, games and anything calling `eglSwapBuffers` do not, and then the frame is the whole window.

**Pacing.** Holding the request at the forwarder gives the same result as a cap in the application (60.0 and 30.0 fps both ways) and spends
less: at 60 Hz the stream falls from 650 to 500 MB/s and each forwarder from 100% of a core to 74%; with the stack on top 60 fps costs 49 / 87%
(app 29%). The cap belongs where the viewer's rate is known (the SPICE or WebRTC encoder), not in the forwarder alone; the forwarder needs an
input from the compositor.

**Formats.** `rgb24` is lossless when the fourth byte is 0xff (GL RGBA8 with alpha 1; Mesa's X11 and Wayland BGRX paths ignore it) and saves a
quarter of the bytes, but lz4 already does and the conversion costs fps in plain Go; `rgb565` visibly bands gradients and the compositor of the
guest cannot ask for it. Not worth carrying.

**Transport.** Nothing to tune: the "1 GB/s" cap of the spike is the relay (byte-copy relay 105 fps = 0.87 GB/s through two sockets; the spike's
relay 80; the lean one 90). Chunk and buffer sizes are flat except a 64 KB buffer (63 fps); Go sets `TCP_NODELAY` already. **A real vsock may
differ** (the host copy is vhost's, the latency is not loopback's): none of the transport numbers is a vsock number.

**Server copy.** `cpy.c` (8.3 MB): `malloc` + touch + `free` 0.055 ms, `memcpy` 0.30 ms (27.7 GB/s, in cache), `write` to a unix socket with a reader
1.47 ms (5.65 GB/s); at 33 MB `memcpy` is 6.0 ms (5.5 GB/s, memory bound). The stock server's per-frame `malloc` is therefore noise at 1080p; the
copy that matters at 4K (about a quarter of the frame) is GL-to-iov, which only a change to virglrenderer's read-back API removes. Estimate, not
built.

### Ranked recommendation

1. **Compression in the two forwarders: lz4, 64 KB blocks, optional XOR with the previous frame, adaptive** (skip when the first block does not
   halve). The biggest win and the only one that matters on a slow link (22 -> 109 fps at 250 MB/s, 4K 14.7 -> 34.7 at 1 GB/s). About 250 lines of Go, no
   Mesa, no protocol change. Build with the first transport, not after it.
2. **Answer `BUSY_WAIT` in the guest forwarder, bounded to 4 unanswered**: 4 blocking round trips to 1; +13% with no latency, 1.6x at a 2 ms round trip.
   About 40 lines. Decide whether early `glFinish` is acceptable (it is for pixels, not for timing).
3. **Write the forwarders lean** (pooled buffers, reads into the outgoing frame): +13% and half the cpu. It costs nothing if done from the start.
4. **Pace to the viewer's rate**, from the encoder: 25% of the cpu at 60 Hz, half the bytes at 30.
5. **Damage**: nothing to build for Mesa's own path, but check that the guest toolkits pass one rectangle (a measurement, not code), and send only the
   box's columns (lz4 hides it).
6. **Later: compose on the host** (the sketch above); it is the only lever that removes the read-back instead of making it cheaper, 845 fps vs 80.

Dropped with numbers: transport tuning, `MSG_ZEROCOPY`, Mesa debug flags, `rgb24` and `rgb565`, a Mesa patch for the round trips, a reused
read-back buffer in the server.

**Not done:** real vsock (no transport on this kernel, no VM), a link with its own latency model beyond a fixed delay, many clients at once, real
application content (browsers, toolkits with damage, video), CPU accounting on the guest's single vCPU (the guest forwarder would share it with
the application; here it has a core of its own: 0.7 of one), the Mesa patches (read only), Wayland (the swrast path was read, not run), a
Windows guest (no Mesa). Raw numbers: the scratch directory of the session (`gpu-levers/out/batch*.tsv`), not kept.

### A range coder in place of lz4 (measured 2026-12-23)

Asked for: write a simple range coder and use it where lz4 is, in the throwaway relay of the section above, and measure it. Same harness, scenes, link
models and bit-exact check as above (1080p d3d12, 6 s runs, first 2 s dropped, 64 KB blocks, relay `-workers 4` on the host, `-ack`, key cases n=3, links
modelled by delaying frames; 4K only for the smooth scene because the screenshot textures are 1080p). lz4+xor was re-measured in the same session (109 fps
smooth, 111 desktop: the same as yesterday's 110 and 117). **The coder is written from scratch, Go standard library only, about 600 lines with the models,
a throwaway like the relays, not kept in the repository.** Scenes are synthetic (screenshots scaled to 1080p with a box moving, scrolled, frozen,
with noise, and the smooth Mandelbrot); there is no separate glxgears scene, the smooth one stands for it.

**The coder.** LZMA style: binary adaptive decisions, 32-bit range, 64-bit `low` with a cache byte for carry propagation, 16-bit probabilities
(`range>>16 * p`, shift-5 update, so a certain bit costs about 0.0007 bit and an all-0xFF lane costs 168 bytes a 64 KB block, 0.02 bit a byte, 21 KB a
1080p frame: the learning of a fresh block, not the floor), the always-zero first byte and the trailing zero bytes dropped. Chosen over a Subbotin
byte coder because the carry is solved, a zero flag and a per-lane context are one line each, and there are no frequency tables to rescale or search; the price is
**8 binary decisions per byte, about 21 ns, 46 MB/s a core on data that is not zero**, which is the whole story below. Every block starts from p = 1/2 (independent, so
they go to the workers), and the raw escape stays (a block that does not shrink is sent as it is). The guest forwarder decoded in one goroutine, which is fine for
lz4 (19 GB/s) and was the bottleneck for this coder (5 fps with 99% of a core), so I added `-dworkers`: blocks of a frame decode on N goroutines, the frame is a barrier,
output stays in order. Results are given for **dw1 (one core in the guest, what a small VM has) and dw4**.

Models (each keeps the block structure and flags of the lz4 version; the codec id is in the block header):

- **rc0**: adaptive order 0, one 256-leaf bit tree per byte lane (B, G, R, X), no prediction.
- **rcz**: the relay's XOR with the previous frame, then zero handling: a flag per 64 bytes, a flag per 8 bytes (implied when the other seven are zero), a zero flag per byte
  (context: lane, were the bytes 1 and 4 back zero), then the non-zero byte through the lane tree with the class (zero, small, large) of the residual of the pixel to the left as context.
  A long run of zeros costs one decision per 64 bytes. No dense mode.
- **rcp**: per 64 KB block choose the predictor (left pixel delta, XOR with the previous frame, Paeth with the stride in the block header, or none) from a cost estimate over every
  8th group of 64 bytes (exact shortcut: XOR when under 1/16 of the words changed; "none" when the order-0 entropy of the raw sample beats the residual's), then the rcz coder; a block with
  60% or more non-zero residual skips the zero structure ("dense").
- **hyb16**: lz4 of the XOR residual first; keep it when it shrinks the block 16 times or more, otherwise rcp. (A threshold of 2 never fires: lz4 halves nearly every block, so it
  equals lz4+xor.)

**Tests (before measuring, under a 2 GB cap).** Round trip of every model on random, all zero, all 0xFF, sparse, pixel-like and low-entropy data at 0, 1, 2, 3, 4, 5, 7, 8, 9, 63, 64, 65, 127, 128, 1023, 4096,
8195, 65535, 65536, 65537 and 131072 bytes, with and without a previous frame, strides 0 to 7680, each predictor and the dense flag forced; carry stress (long 0xFF runs with a few flipped bytes); truncated, flipped and random input
does not panic or hang (the decoder does not detect corruption, the caller checks lengths); a 60 s native fuzz of the final code (1.25 million inputs; 3.6 million on an earlier version) found nothing. Through the relays, frame 50 of five scenes (smooth, desktop, scroll, noise, static) at 640x360
on llvmpipe hashed equal to the direct path for lz4+xor, rc0, rcz, rcp, hyb at dw1 and dw4 (55 configs). One earlier pass gave all relays an identical hash different from the direct one
for the smooth and noise scenes (right after I had killed a running batch mid-run); two re-runs matched, so I put it down to the server's state and did not find a cause.

**Bytes a frame and speed, offline, one core, 29 frames of each scene** (bytes include the relay's 22 bytes of header a block; MB/s of raw pixels, XOR time included in the xor variants, best of 2):

| scene | lz4 | lz4+xor | rc0 | rcz | rcp | hyb16 |
|---|---|---|---|---|---|---|
| frozen | 661 KB | 38 KB | 931 KB | **2.8 KB** | 2.9 KB | 38 KB |
| desktop, box moving | 655 KB | 53 KB | 936 KB | **24 KB** | 25 KB | 52 KB |
| UI, box moving | 525 KB | 48 KB | 827 KB | **22 KB** | 23 KB | 48 KB |
| scrolling | 529 KB | 663 KB | 820 KB | 479 KB | **355 KB** | 423 KB |
| smooth | 194 KB | 270 KB | 609 KB | 669 KB | **148 KB** | 244 KB |
| noise | 3.50 MB | 3.93 MB | 3.24 MB | **3.22 MB** | 3.36 MB | 3.36 MB |

| encode / decode MB/s a core | lz4 | lz4+xor | rc0 | rcz | rcp | hyb16 |
|---|---|---|---|---|---|---|
| frozen | 3385 / 18823 | 4190 / 5439 | 46 / 44 | 2565 / 5181 | 1018 / 2725 | 4663 / 7658 |
| desktop | 3535 / 18767 | 4105 / 5411 | 46 / 44 | 1357 / 1841 | 673 / 1322 | 3891 / 6263 |
| scrolling | 3822 / 19048 | 2203 / 4531 | 48 / 46 | 209 / 210 | 179 / 217 | 237 / 302 |
| smooth | 6700 / 19797 | 2896 / 4682 | 50 / 48 | 50 / 51 | 242 / 345 | 1171 / 1836 |
| noise | 697 / 3958 | 517 / 2617 | 39 / 37 | 38 / 36 | 34 / 36 | 32 / 36 |

**End to end, fps** (1080p d3d12, bit-exact; n=3 where the number in brackets says so, the rest are single runs good to about 10%; an outlier I could not trust was re-run, three single
runs of a cell were repeated and replaced it; direct protocol 0 in the same session: 126 fps; dw1/dw4 = decode goroutines in the guest relay; "wire" is MB a frame on the link; cpu is % of one core, guest / host, on loopback):

| scene | model | wire | loopback | 1 GB/s | 250 MB/s | 50 MB/s | 25 MB/s | 10 MB/s | cpu guest / host |
|---|---|---|---|---|---|---|---|---|---|
| smooth | lz4+xor | 0.28 | 109 (3) | 107 (3) | 107 (3) | 74 | 51 (2) | 26 | 76 / 155% |
| smooth | rcz dw4 | 0.68 | 13 (3) | 13 (3) | 13 (3) | 13 | 13 |  | 273 / 347% |
| smooth | rcp dw1 | 0.15 | 29 | 28 | 28 |  | 29 | 29 | 96 / 168% |
| smooth | rcp dw4 | 0.15 | 50 (3) | 48 (3) | 48 (3) | 50 | 50 (2) | 39 | 212 / 324% |
| smooth | hyb16 dw1 | 0.25 | 77 | 76 | 75 |  | 53 | 29 | 85 / 169% |
| smooth | hyb16 dw4 | 0.25 | 94 | 90 | 92 | 75 | 54 (2) | 29 | 137 / 210% |
| desktop | lz4+xor | 0.05 | 111 (3) | 114 (3) | 107 (3) | 115 | 110 |  | 70 / 132% |
| desktop | rcz dw4 | 0.02 | 96 (3) | 96 (3) | 95 (3) | 98 | 96 |  | 136 / 187% |
| desktop | rcp dw1 | 0.02 | 57 | 58 | 58 |  |  |  | 88 / 163% |
| desktop | rcp dw4 | 0.02 | 81 (3) | 83 (3) | 81 (3) | 84 | 83 |  | 166 / 239% |
| desktop | hyb16 dw1 | 0.05 | 112 (3) | 114 | 111 (3) |  |  |  | 65 / 124% |
| desktop | hyb16 dw4 | 0.05 | 102 | 101 | 105 | 105 | 102 |  | 107 / 139% |
| scrolling | lz4+xor | 0.66 | 105 (3) | 105 (3) | 94 (3) | 46 | 28 (2) | 13 | 74 / 172% |
| scrolling | rcz dw4 | 0.48 | 44 (3) | 44 (3) | 44 (3) | 42 | 34 |  | 242 / 307% |
| scrolling | rcp dw1 | 0.35 | 19 | 20 | 20 |  | 20 | 19 | 90 / 136% |
| scrolling | rcp dw4 | 0.36 | 40 (3) | 39 (3) | 40 (3) | 39 | 39 (2) | 21 | 222 / 312% |
| scrolling | hyb16 dw1 | 0.42 | 26 | 25 | 26 |  | 25 | 18 | 87 / 143% |
| scrolling | hyb16 dw4 | 0.42 | 50 | 48 | 50 | 48 | 36 (2) | 18 | 212 / 310% |
| frozen | lz4+xor | 0.04 | 115 | 108 | 110 | 113 | 112 |  | 75 / 142% |
| frozen | rcz dw4 | <0.005 | 85 | 95 | 101 | 102 | 103 |  | 81 / 115% |
| frozen | rcp dw1 | <0.005 | 74 (3) | 74 (3) | 75 |  |  |  | 75 / 145% |
| frozen | rcp dw4 | <0.005 | 87 | 94 | 95 | 99 | 96 |  | 142 / 205% |
| frozen | hyb16 dw4 | 0.04 | 100 | 101 | 104 | 105 | 107 |  | 101 / 132% |
| noise | lz4+xor | 3.91 | 77 (3) | 72 (3) | 39 (3) | 11 | 6 (2) | 2 | 85 / 280% |
| noise | rcz dw4 | 3.25 | 11 (3) | 11 (3) | 11 (3) | 11 | 7 |  | 285 / 339% |
| noise | rcp dw1 | 3.43 | 4 | 4 | 4 |  | 4 | 3 | 95 / 111% |
| noise | rcp dw4 | 3.40 | 10 (3) | 10 (3) | 9 (3) | 10 | 7 (2) | 3 | 266 / 343% |

Not in the table: rc0 at dw4 is 10 to 13 fps in every scene (46 MB/s a core, 0.6 to 0.9 MB a frame on the screenshot scenes, 3.3 MB on noise); rcz at dw1 is 5 fps (smooth), 19 (scrolling),
72 (desktop), 105 (frozen); hyb16 dw1 on noise is the same 4 fps. **4K at 1 GB/s, smooth scene (n=1, 15%)**: lz4+xor 35 fps, hyb16 dw4 38, rcp dw4 15, rcz dw4 3.3
(0.83 / 0.80 / 0.38 / 2.3 MB a frame; direct protocol 0 is 46).

**What it shows.**

- **Bytes: the range coder wins everywhere the screen is flat, and by a lot only where lz4 was already tiny.** Against lz4+xor: 13 times smaller on a frozen screen (2.8 KB against 38 KB),
  2.2 times on a desktop with a moving box, 1.9 on scrolling (and 1.5 against plain lz4, which beat xor there), 1.8 on the smooth scene (1.3 against plain lz4), 1.1 to 1.2 on noise (which neither
  coder is near the bound of: the shader adds one value to R, G and B, so the true cost is about 4.4 bits a pixel, 1.1 MB, and no model here uses the correlation between lanes; a lane-difference predictor would, not tried). The zero flags at 64 and 8 bytes do what the brief asked: a frozen frame costs one decision per 64 bytes
  and codes at 2.6 GB/s. The per-block predictor is worth it only on scrolling and smooth content (rcp against rcz: 479 to 355 KB and 669 to 148 KB; it costs half the speed on the static scenes).
- **Speed: 20 to 400 times slower than lz4 on anything that is not zero.** 46 MB/s a core on dense data (rc0, the smooth scene under rcz, noise), 180 to 350 MB/s with a predictor on scrolling and smooth, 1.4 to 2.7 GB/s only where
  the residual is almost all zero. lz4 decodes at 19 GB/s; the decode of the coder is as slow as its encode (it is the same 8 decisions), so **the guest pays what the host pays** (guest 272% of a core at dw4 on the smooth scene with
  rcz, against 76% for lz4+xor), and on a one-core guest (dw1) the decoder is the limit: rcz 5 fps, rcp 29, the host sits idle.
- **Links of 250 MB/s and up: it loses or ties everywhere.** lz4+xor is already at the ceiling of the pipeline (about 110 fps, 84% of direct protocol 0) on every scene but noise, so fewer bytes buy nothing, and the coder's cost
  shows: smooth 109 against 50 (rcp, dw4) and 29 (dw1), scrolling 105 against 40 and 19, desktop 111 against 96 (rcz) and 81 (rcp), frozen 115 against 85 to 101 (within the noise of single runs, but never better). On noise the coder
  is 8 times slower, 10 against 77.
- **Slow links: it wins by 1.3 to 1.9 times, only on moving content, only with cores to decode, and only below about 30 MB/s.** At 25 MB/s scrolling runs at 28 fps with lz4+xor and 39 with rcp (dw4, 1.4x; hyb16 36);
  at 10 MB/s scrolling 13 against 21 (rcp, dw4) and 19 (dw1, 1.5x), smooth 26 against 39 (dw4, 1.5x) and 29 (dw1), noise 2 against 3 (1.15x: 3.4 MB against 3.9 MB). At 25 MB/s the smooth scene is a tie (51 against 50) and a
  one-core guest loses (rcp dw1: scrolling 20 against 28, smooth 29 against 51): on these scenes the break-even sits near 25 to 30 MB/s.
  The screenshot scenes never need it: lz4+xor puts 4 to 5 MB/s on the link at 100 fps (0.04 to 0.05 MB a frame), so a 25 MB/s link already runs at the ceiling (110 and 112 fps measured).
- **The hybrid does not earn its keep.** hyb16 recovers lz4's speed where lz4 is good (desktop 102 to 112, frozen 100 to 113, 4K smooth 38 against 35) and picks up some of the slow-link gain (scrolling 36 at 25 MB/s, smooth 54), but where blocks
  are poor it pays the full coder price on a fast link: smooth 94 against 109, scrolling 50 against 105, and 43% of the 64 KB blocks of a scrolling frame go to the slow coder. A fixed ratio threshold cannot know the link;
  a hybrid that helps would be chosen by the measured link rate (coder only under about 30 MB/s), which is a policy for a wide-area link, and nobody asked for one.
- **CPU.** On loopback rcp costs the host 324% and the guest 212% of a core on the smooth scene (4 workers each), lz4+xor 155% and 76%. The guest is the problem: it shares its vCPUs
  with the application, and the stack above was sized for 0.7 of a core there.

**Verdict.** Not a replacement for lz4 on the stream path. On a vsock-class link (hundreds of MB/s to GB/s, which is what the design assumes) lz4+xor already fills the pipeline and the coder only makes the relays 20 to 400 times
slower on moving content; keep lz4, 64 KB blocks, xor chosen per frame. The range coder is a real win in bytes (2 to 13 times on flat content, 1.3 to 1.9 on scrolling and smooth, nothing on noise), so it would be the right second
codec **if the same relay ever carries a slow remote link (under about 30 MB/s) with cores free to decode**, selected by the measured link rate, never by a fixed block ratio; the 600 lines and the decode workers are the
price. Things that would move the numbers, not tried: a faster coder (two bytes a decision with a 4-ary tree, interleaved streams for the CPU's parallelism, an assembly bit loop), which could plausibly double or triple the 46 MB/s and still
would not reach lz4; contexts from the row above (cost: a stride-aware block layout); a real desktop (browser, video) instead of synthetic scenes. Raw numbers and code: the scratch directory of the session
(`gpu-rangecoder/`: `rc/`, `relay4/`, `bench/`, `scripts/`, `out/batch*.tsv`), not kept.

### Relaxed range coding (measured 2026-12-23)

Asked for: the predictors, the XOR and the zero flags were what bought the bytes and the binary coder what cost the time (8 decisions a byte, 46 MB/s a core), so try coders
that trade a little ratio for a lot of speed, with the same front end. Same harness, scenes, link models, 64 KB blocks, `-ack`, relay `-workers 4` (host) and
`-dworkers 1` or `4` (guest), bit-exact check, 1080p d3d12. lz4+xor and the best previous model (rcp) were re-measured in the same session (lz4+xor 108 / 115 / 108 / 79 fps on
smooth / desktop / scrolling / noise, n=3, the same as yesterday's 109 / 111 / 105 / 77). **Written from scratch in Go, standard library only (the lz4 match finder of the hybrid is the one
exception), about 2950 lines with the tests; a throwaway like the relays, not kept in the repository.**

**What was built** (one package, one block = 64 KB, every block independent except for the carried tables):

- **Front end.** A predictor per block: none, left, up, average, Paeth, XOR with the previous frame, subtract the previous frame, chosen by a sampled order-0 entropy of every 16th group of 64 bytes
  (every predictor, with and without the colour transform; the best two are then run over the whole block and scored on their real histograms). An optional **colour transform** (B-G, G, R-G; exact, mod 256) before the
  predictor. A **bitmap of non-zero 16-byte groups**: only those are coded (the zero runs of the old coder, in one line) when that is cheaper. **One table or one per lane** (B, G, R, X),
  by estimated cost. Left, up, XOR, subtract and both colour transforms are SWAR on 64-bit words (4 to 10 GB/s); Paeth and average are per byte (0.4 and 0.7 GB/s) and optional (`fast` below = without them).
- **Tables.** Static, 12-bit, counted per block, quantised (largest remainder), sent compactly (symbol list, 32-byte bitmap or runs, whichever is smallest; frequencies as nibbles with escapes; 30 to 280 bytes
  a block). **Carried tables** (item 3): the block may use the table of the same position in the previous frame, as it was or *floored* (16 F + 1 for every symbol, so any symbol is covered), at zero cost, when
  the estimate says it is cheaper; both ends keep the tables in a per-position slot and update it only when a block is sent coded (a block dropped as "raw" must not touch the slot: the first version did, and desynchronised).
- **Coders on the same tables.** (1) a **byte-wise range coder**: carry by cache byte, 32-bit range, one lookup and one 32-bit division a symbol on decode, none on encode; (2) **rANS**, 32-bit state, 16-bit words,
  **4 or 8 interleaved states** in one stream, a 4096-entry decode table (symbol, frequency, bias in one word); (4) **canonical Huffman**, 12 bits at most, 4 streams, one 4096-entry table; (5) the **hybrid**:
  lz4 (of the block or of its XOR, whichever is smaller) with its **literals rANS coded** and its token and offset bytes too when that is smaller (what zstd does). `auto` runs the hybrid and the front end and keeps the smaller.
  tANS/FSE was not built (rANS has the same table-driven decode); Huffman is the speed ceiling asked for and was not faster in Go.
- **Tests (before measuring, under a 2 GB cap).** Round trip of every coder and of the hybrid and `auto` over random, all zero, all 0xFF, one symbol, two symbols, sparse, pixel-like, low-entropy and one-symbol-in-5000 data at
  32, 33 ... 65535, 65536, 65537, 131072 bytes (block boundaries, tables of one symbol, a frequency of 4095), with and without a previous frame, every predictor forced, colour, bitmap, one or four tables, reuse on and off (13 configurations);
  a table round trip over random tables; a sequence of frames through one slot (tables carried and floored, a random frame in the middle); truncated, flipped and random input does not panic or hang (rANS checks that the states
  return to their start); 40 s of native fuzz on the decoder (990 000 inputs) and 40 s on the round trip (375 000), nothing found. The tests found two bugs: the reciprocal multiplication of the encoder (ryg's 32-bit form) is inexact for states
  above 2^31, which a 16-bit renormalisation reaches (fixed with a 64-bit reciprocal); and the word-wise inverse of "up" overlaps itself when the stride is 4. Through the relays, frame 50 (640x360, llvmpipe, 3 scenes
  and the desktop) hashed equal to the direct path for lz4+xor, rcp and 13 entropy configurations (all coders, `fast`, `auto`, `hyb`, no reuse; guest decode on 1 and 4 workers); offline every block of 29 frames of 6 scenes, for every model, decoded bit-exact.

**Bytes a frame and speed, offline, one core, 29 frames of each scene** (bytes include the relay's 22-byte header a block; MB/s of raw pixels, best of 3; `fast` = no Paeth, no average; `auto` skips the front end when the
hybrid already shrinks the block 32 times):

| scene | lz4+xor | rcp (before) | rANS fast | range coder fast | Huffman fast | hybrid | auto fast | rANS (Paeth) |
|---|---|---|---|---|---|---|---|---|
| frozen | 38.1 KB | 2.9 KB | 2.9 KB | 2.9 KB | 2.9 KB | 2.9 KB | 2.9 KB | 2.9 KB |
| desktop, box moving | 52.7 KB | 24.9 KB | 31.0 KB | 30.8 KB | 36.8 KB | **18.9 KB** | **18.4 KB** | 30.5 KB |
| UI, box moving | 48.3 KB | 22.9 KB | 27.6 KB | 27.4 KB | 32.6 KB | 15.2 KB | **14.8 KB** | 26.6 KB |
| scrolling | 663 KB | 355 KB | 362 KB | 360 KB | 389 KB | 422 KB | 360 KB | **337 KB** |
| smooth | 270 KB | **148 KB** | 184 KB | 183 KB | 215 KB | 162 KB | 162 KB | 179 KB |
| noise | 3.93 MB | 3.36 MB | 1.31 MB | 1.30 MB | 2.02 MB | 2.51 MB | 1.31 MB | 1.31 MB |

| encode / decode MB/s | lz4+xor | rcp | rANS fast | range coder fast | Huffman fast | hybrid | auto fast |
|---|---|---|---|---|---|---|---|
| desktop | 4339 / 5408 | 692 / 1145 | 2215 / 6317 | 2181 / 4737 | 1936 / 5166 | 5735 / 7930 | 4342 / 7668 |
| scrolling | 2188 / 4495 | 178 / 225 | 458 / 983 | 435 / 647 | 383 / 808 | 849 / 1730 | 356 / 1161 |
| smooth | 2867 / 4631 | 239 / 357 | 388 / 1171 | 376 / 890 | 332 / 938 | 1283 / 2517 | 820 / 2463 |
| noise | 518 / 2626 | 33 / 36 | 235 / 476 | 204 / 147 | 204 / 400 | 188 / 524 | 103 / 470 |

Ablation (rANS with Paeth, bytes a frame, desktop / scrolling / smooth / noise): all on 30.5 KB / 337 KB / 179 KB / 1.31 MB; **no colour transform 32.0 KB / 407 KB / 175 KB / 3.48 MB** (it is the whole gain on noise, where the shader adds
one value to the three lanes: 3.5 to 1.31 MB, the bound being about 1.1 MB; it costs 2% on smooth); no bitmap 66 KB / 476 KB / 223 KB / 1.30 MB; one table instead of four 44.5 KB / 365 KB / 225 KB / 1.88 MB; no carried tables 31.7 KB / 344 KB / 179 KB / 1.31 MB
(reuse is 1 to 4%; the carried table is used by most scrolling blocks and by few smooth ones). **The tables are the weak point on smooth content**: 280 + 100 bytes a block, 26% of the frame (a table a lane of a gradient is a Laplacian that a parametric table of one byte would
describe; not tried). One predictor for every block: smooth left 177 KB at 1.0 / 1.2 GB/s against Paeth 177 KB at 0.43 / 0.48 (the same bytes at 2.5 times the time); scrolling left 527 KB, up 526 KB, Paeth 396 KB, chosen per block 337 KB.

**End to end, fps** (1080p d3d12, bit-exact; n=3 where the number in brackets says so, else one run good to about 5%: the three runs of every repeated cell agreed within 4%; direct protocol 0 in the same session: 131 / 131 / 129 / 125 / 127 fps; guest decode
workers dw1 / dw4, host workers 4; "wire" is MB a frame on the link; cpu is % of one core, guest / host, on loopback):

| scene | model | wire | loopback | 1 GB/s | 250 MB/s | 25 MB/s | 10 MB/s | cpu guest / host |
|---|---|---|---|---|---|---|---|---|
| smooth | lz4+xor | 0.28 | **108** (3) | 107 | 108 | 50 | 27 | 74 / 156 |
| smooth | rcp dw4 | 0.15 | 52 |  |  | 48 | 40 | 225 / 349 |
| smooth | rANS fast dw1 | 0.19 | 54 |  |  | 51 | 35 | 96 / 241 |
| smooth | rANS fast dw4 | 0.19 | 71 (3) | 72 | 70 | 60 | 36 | 157 / 308 |
| smooth | hybrid dw1 | 0.17 | 82 (3) | 82 | 80 | 63 | **40** | 81 / 166 |
| smooth | hybrid dw4 | 0.17 | 99 |  |  |  |  | 143 / 216 |
| smooth | auto fast dw4 | 0.17 | 92 (3) | 92 | 92 | **65** | 40 | 126 / 235 |
| desktop | lz4+xor | 0.05 | **115** (3) | 114 | 115 | 110 | 78 | 73 / 142 |
| desktop | rANS fast dw4 | 0.03 | 104 (3) | 103 | 104 | 99 | 85 | 108 / 156 |
| desktop | hybrid dw1 | 0.02 | 100 (3) | 98 | 97 | 98 | 94 | 69 / 114 |
| desktop | auto fast dw4 | 0.02 | 106 (3) | 104 | 102 | 105 | **98** | 103 / 131 |
| scrolling | lz4+xor | 0.66 | **108** (3) | 101 | 95 | 28 | 13 | 75 / 177 |
| scrolling | rcp dw4 | 0.36 | 42 |  |  | 38 | 21 | 242 / 343 |
| scrolling | rANS fast dw4 | 0.36 | 78 (3) | 77 | 75 | **43** | 21 | 174 / 295 |
| scrolling | hybrid dw1 | 0.42 | 70 (3) | 68 | 66 | 38 | 19 | 84 / 169 |
| scrolling | hybrid dw4 | 0.42 | 98 |  |  |  |  | 156 / 253 |
| scrolling | auto fast dw4 | 0.36 | 70 (3) | 68 | 67 | 42 | **22** | 141 / 299 |
| frozen | lz4+xor | 0.04 | 116 | 115 | 111 | 111 | 87 | 77 / 150 |
| frozen | hybrid dw1 | 0.00 | 117 | 115 | 109 | 115 | **118** | 67 / 117 |
| noise | lz4+xor | 3.90 | **79** (3) | 73 | 38 | 6 | 2 | 84 / 277 |
| noise | rcp dw4 | 3.39 | 10 |  |  | 7 | 3 | 285 / 361 |
| noise | rANS fast dw4 | 1.31 | 54 (3) | 52 | **51** | **16** | **7** | 189 / 324 |
| noise | hybrid dw1 | 2.51 | 36 (3) | 34 | 33 | 9 | 4 | 88 / 233 |
| noise | auto fast dw4 | 1.31 | 32 (3) | 30 | 30 | 16 | 7 | 118 / 339 |

Not in the table (single runs, loopback, dw4): smooth with Paeth 53 fps, range coder 70, Huffman 66, rANS 8-way 72 (all within the noise of rANS 4-way except Paeth, whose decode is 0.45 GB/s); desktop 95 to 103; scrolling Paeth 57, range coder 76,
Huffman 71; noise Paeth 46, range coder 42 (its decode divides), Huffman 48. **Host workers** (smooth / scrolling / noise): 1 worker and dw1: lz4+xor 90 / 85 / 39, rANS fast 31 / 36 / 21, hybrid 68 / 55 / 18; **8 workers**: lz4+xor 107 / 107 / 82, rANS fast dw4 82 / 85 / 72,
auto fast dw4 93 / 83 / 44. **4K smooth at 1 GB/s** (n=1, 15%): lz4+xor 34.8 fps (0.83 MB a frame), **hybrid dw4 36.2** (0.49 MB), auto fast dw4 34.8, rANS fast dw4 20.7, rcp dw4 15.2; direct protocol 0 is 47.

**What it shows.**

- **The coder was never the problem; the front end and the encoder's search are.** rANS decodes at 1.0 to 6.3 GB/s (the coder alone is 4% of the decode profile of the smooth scene; the rest is the predictor, Paeth above all), 3 to 13 times
  faster than the binary coder (1.2 against 0.36 GB/s on smooth, 0.48 against 0.04 on noise), and all of the rANS, range-coder and Huffman variants are within 15% of one another in bytes (Huffman is 17% bigger on smooth, 1 bit a symbol at least). The range coder's decode divides (147 MB/s on noise, a serial chain; 4.7 GB/s on sparse data);
  rANS 4 and 8 states are the same speed in Go (8 does not help: registers). Where the speed is not enough it is the **host's encoder**: 4 workers saturate at 300 to 340% on smooth, scrolling and noise (230 to 460 MB/s a core: every candidate
  predictor is sampled, two are run, the histograms, the tables), and the guest is not the limit unless it has one core (rANS fast: smooth 54 on dw1 against 71 on dw4). Eight host workers get 82 / 85 / 72 fps, still under lz4+xor's 107 / 107 / 82.
- **No variant beats lz4+xor on a fast link.** Loopback, 1 GB/s and 250 MB/s: lz4+xor 108 / 115 / 108 fps on smooth / desktop / scrolling, the best entropy variant 99 / 106 / 98 (hybrid dw4 or auto): 5 to 9% behind, the lz4 stage being what the hybrid keeps. Plain rANS is 10 to 34% behind on moving
  content (host-bound), the previous binary coder 50 to 60%. **The one exception is content lz4 cannot compress**: noise at 250 MB/s, 51 fps (rANS fast dw4) against 38; at 1 GB/s lz4+xor is back ahead (73 against 52, the encoder-bound case).
  At 4K the hybrid ties (36.2 against 34.8, inside the 15%).
- **On a slow link they win, by what the bytes say.** At 25 MB/s smooth 50 -> 60 to 65 fps (1.2 to 1.3x; hybrid 63, auto 65), scrolling 28 -> 43 (1.5x, rANS fast), noise 6 -> 16 (2.7x); at 10 MB/s smooth 27 -> 40, desktop 78 -> 94 to 98,
  scrolling 13 -> 21 to 22, frozen 87 -> 118, noise 2 -> 7 (3.5x). A one-core guest keeps most of it (dw1: smooth 51 and 35, scrolling 41 and 21, noise 16 and 7 at 25 and 10 MB/s); the old binary coder gets 48 / 40, 38 / 21, 7 / 3 on the same cells.
  The break-even is where `link / bytes of lz4+xor` falls under the entropy variant's cpu-bound fps: **between 25 and 250 MB/s for smooth and scrolling** (lz4+xor wins at 250, loses at 25; not measured between), **above 250 for noise-like frames** (3.9 MB a frame: ahead at 250, behind at 1 GB/s),
  and under 1 MB a frame (desktop, frozen) a 10 MB/s link is the first where it shows (lz4+xor needs about 6 MB/s on the link at 115 fps).
- **The hybrid is the cheap middle.** lz4's match finder keeps screen content at lz4's speed (desktop 5.7 / 7.9 GB/s, 2.8 times fewer bytes than lz4+xor, 24% fewer than rcp) and entropy coding the literals (what the plain lz4 leaves raw) takes smooth 270 -> 162 KB and
  noise 3.93 -> 2.51 MB; it is within 5 to 9% of lz4+xor's fps where the link is fast and it has the best fps of every variant at 10 to 25 MB/s on frozen, desktop and smooth content. It loses to the front end only where the content is a
  gradient or a photograph (scrolling 422 against 337 KB, noise 2.51 against 1.31 MB: lz4 finds no matches, the literals are the whole block, and the colour decorrelation is what pays).
- **Carried tables and bitmaps matter less than the predictor and the colour transform**: 1 to 4% (on smooth content the tables stay at 26% of the frame, see the ablation).

**Verdict.** Keep lz4+xor (xor decided per frame) as the default codec of the relay for a vsock-class link (250 MB/s and up): nothing in this round beats it there on smooth, desktop or scrolling content, and the hybrid comes within 5 to 9% (noise-like content at 250 MB/s is the one exception). Add the entropy
codecs as a **second and third choice selected by the measured link rate and the bytes a frame**, not by a block ratio: **somewhere under 250 MB/s (the crossover with lz4+xor is between 25 and 250 and was not located)** use the **hybrid** (no front-end cost, decode 1.7 to 8 GB/s, so a one-core guest is fine) for desktop, UI and smooth content;
**under about 25 MB/s, or when lz4+xor's frames are over 1 MB (photographs, noise, video)**, use the **rANS front end** (fast predictors, colour transform, bitmap, carried tables), decoded on as many guest cores as there are, and `auto` when the
guest has cores to spare and the host a worker or two more than four; **at 10 to 25 MB/s everything entropy-coded wins by 1.2 to 3.5 times**. Rule of thumb for the policy: pick the codec with the highest `min(its cpu-bound fps, link / its bytes a frame)`,
with the bytes taken from the last frames (all the codecs are decoded by the same relay, the block says which one it is). The range coder is a fair second to rANS in bytes and loses in speed; Huffman loses in bytes and does not win in speed; neither is worth carrying.
Not tried, and the likely next gains: parametric tables for smooth blocks (the table is 26% of them), a **vertical-shift predictor for scrolling** (the previous frame at an offset of some rows: the scrolling frames are still 337 KB), a sample-cheaper encoder (reuse the last frame's winner for a few frames) to let the host keep up, and real content (a browser, video) instead of the synthetic scenes.

**The unexplained hash mismatch of the earlier round, explained.** Killing the host side of `podman exec` does not stop the harness script inside the container: after the kill there were 2 to 3 copies of `verify.sh`, many relays and a `carry` left, running on in step with the next batch
(seen three times in the repro; the next batch's hashes were still right, so that alone is harmless). The cause is the **port**: a relay host started by a killed *performance* batch (it connects to the **d3d12** server, the GPU) keeps tcp 7000; the next *verification* batch (llvmpipe) starts its own host, which fails with "address already in use", and its guest connects to the stray
one: every relay then renders on the GPU. **The GPU and llvmpipe give different frame-50 hashes for the float-heavy shaders and the same ones for texture copies**: smooth 39644761... on llvmpipe against b1792c39... on d3d12, noise 67c2236b... against b9f3a4f2...,
scrolling and desktop equal in both. Reproduced: a stray d3d12 host on 7000 gave every relay the d3d12 hash for smooth and noise (and the llvmpipe one for scrolling and desktop), a single wrong hash that is the same for every relay of a batch, as in the earlier round. The earlier log was not kept, so that it was exactly this stray is likely, not proven. Not the cause (tested): killing
mid-run and verifying at once (3 rounds), and all cores busy (load 13): the llvmpipe hash was the same 8 of 8 times. Fix for the harness: kill in the container (`pkill -x`, by name, not `-f`), check that port 7000 is free and the log of the host before a run, and verify against the same driver as the direct hash.

**Raw numbers and code**: the scratch directory of the session (`gpu-relaxed/`: `ent/` the package and its tests, `bench/`, `relay5/` the relay with `-codec ent`, `scripts/`, `out/run*.tsv`, `out/bench-*.txt`), not kept. **Unproven**: real vsock, a guest with one slow vCPU running the application as well, content other than the synthetic
scenes (the scrolling scene is a vertical scroll of a screenshot; the noise scene one value added to every lane, which is the best case for the colour transform), a link with latency of its own, n=1 for the link rows of the 25 and 10 MB/s columns.

## What was not done, and why

No VM was run (no usable `/dev/kvm`; TCG could not show anything about GPUs). QEMU was only asked to start its display (it refuses
without a render node). `vhost-device-gpu` was built with its null backend only (Rust 1.85 and 1.100 toolchains tried; the
virgl backend needs a newer virglrenderer than Debian 13's). The browser was not in the loop. Venus has no measured numbers on
this host; its only result is the failure above. No Windows guest or Windows host path was looked at (WSL's GPU is the Windows GPU, so
a native Windows host with Incus-in-WSL is the same case; Hyper-V GPU-P is not).
