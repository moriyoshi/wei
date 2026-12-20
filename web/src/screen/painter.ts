// How the guest's framebuffer (in the WebAssembly memory) gets onto the page's canvas. Two painters behind one interface:
// `webgl2` uploads the damage into a texture and lets the GPU scale it into the box; `2d` is putImageData with the browser
// scaling the canvas in CSS. The worker picks one at the start (a canvas can hold one kind of context only).
// Video streams are drawn over the framebuffer after each paint (and on their own when only they changed).
import type { Picture, StreamGeometry } from "./video";

/** The damaged part of a frame that the client has, and where its pixels are in the memory. */
export interface Frame {
  ptr: number;
  w: number;
  h: number;
  x: number;
  y: number;
  dw: number;
  dh: number;
}

/** A video stream's latest picture and where it shows. The worker keeps these; a painter draws them over the framebuffer. */
export interface StreamView {
  geo: StreamGeometry;
  /** The newest decoded picture (the worker closes the one it replaces), or null before the first. */
  pic: Picture | null;
  /** Changes with each new picture: a painter that keeps a copy of it (a GPU texture) knows when to upload again. */
  gen: number;
}

/** "webgl2" and "2d" are the painters; "auto" prefers webgl2 where it is on real hardware. */
export type PainterChoice = "auto" | "webgl2" | "2d";

export interface Painter {
  readonly name: "webgl2" | "2d";
  readonly renderer: string;
  /** Time the last `present` spent putting pixels where the GPU or the canvas has them, and issuing the draw (ms). */
  upMs: number;
  drawMs: number;
  /** The guest's surface has this size now: what is painted next is the whole of it. */
  resize(w: number, h: number): void;
  /** The box the picture is shown in, in device pixels. */
  view(w: number, h: number): void;
  /** Paints the frame's damage. `buf` is the WebAssembly memory as it is now. */
  present(buf: ArrayBuffer, f: Frame): void;
  /** The video streams that are on show: drawn over the picture by `present` and `redraw`. */
  readonly streams: Map<number, StreamView>;
  /** Draws what is on show again, with the streams' newest pictures (a stream's picture changed, or a stream's place). */
  redraw(): void;
  /** Whether the canvas can't be painted now (the GPU's context is lost): the picture is kept and painted on restore. */
  readonly lost: boolean;
  dispose(): void;
}

export class Painter2D implements Painter {
  readonly name = "2d" as const;
  readonly renderer = "";
  readonly lost = false;
  readonly streams = new Map<number, StreamView>();
  upMs = 0;
  drawMs = 0;
  private image: ImageData | undefined;
  private key = "";
  private buf: ArrayBuffer | undefined;
  constructor(
    private canvas: OffscreenCanvas,
    private g: OffscreenCanvasRenderingContext2D,
  ) {}
  resize(w: number, h: number) {
    this.canvas.width = w;
    this.canvas.height = h;
    this.image = undefined;
  }
  view() {}
  present(buf: ArrayBuffer, f: Frame) {
    const key = `${f.ptr}:${f.w}x${f.h}`;
    if (!this.image || this.key !== key || this.buf !== buf) {
      // an ImageData over the Go framebuffer: no copy; rebuilt when Go moved it or memory grew
      this.image = new ImageData(new Uint8ClampedArray(buf, f.ptr, f.w * f.h * 4), f.w, f.h);
      this.key = key;
      this.buf = buf;
    }
    const t = performance.now();
    this.g.putImageData(this.image, 0, 0, f.x, f.y, f.dw, f.dh);
    this.upMs = performance.now() - t;
    this.drawMs = 0;
    this.drawStreams();
  }
  redraw() {
    this.drawStreams();
  }
  /** Over the framebuffer (the canvas is the guest's size: places are the guest's pixels), inside each stream's clip. */
  private drawStreams() {
    const g = this.g;
    for (const v of this.streams.values()) {
      if (!v.pic) continue;
      const c = v.geo;
      g.save();
      g.beginPath();
      if (c.clip) {
        for (let i = 0; i + 3 < c.clip.length; i += 4)
          g.rect(c.clip[i]!, c.clip[i + 1]!, c.clip[i + 2]! - c.clip[i]!, c.clip[i + 3]! - c.clip[i + 1]!);
      } else g.rect(c.x, c.y, c.dw, c.dh);
      g.clip();
      g.drawImage(v.pic, c.x, c.y, c.dw, c.dh);
      g.restore();
    }
  }
  dispose() {}
}

const VERT = `#version 300 es
precision highp float;
uniform vec4 uBox; // the rectangle to draw into, as fractions of the picture: left, top, right, bottom
out vec2 vUV;
void main() {
  // one triangle that covers the rectangle (and more, which the scissor takes off): (0,0) (2,0) (0,2) of it
  vec2 q = vec2(gl_VertexID == 1 ? 2.0 : 0.0, gl_VertexID == 2 ? 2.0 : 0.0);
  vec2 p = mix(uBox.xy, uBox.zw, q);
  vUV = q; // the first row of the texture is the top of the picture
  gl_Position = vec4(p.x * 2.0 - 1.0, 1.0 - p.y * 2.0, 0.0, 1.0);
}`;
// The guest's alpha byte is not meaningful (xRGB): the picture is opaque.
const FRAG = `#version 300 es
precision highp float;
in vec2 vUV;
uniform sampler2D tex0;
layout(location = 0) out vec4 fragColor;
void main() { fragColor = vec4(texture(tex0, vUV).rgb, 1.0); }`;

/** A renderer name that stands for the CPU: WebGL there is slower than the 2D canvas. */
export const SOFTWARE_RENDERER = /swiftshader|llvmpipe|softpipe|software|basic render|microsoft basic/i;

function rendererOf(gl: WebGL2RenderingContext): string {
  try {
    const ext = gl.getExtension("WEBGL_debug_renderer_info");
    const r = ext ? gl.getParameter(ext.UNMASKED_RENDERER_WEBGL) : gl.getParameter(gl.RENDERER);
    return String(r ?? "");
  } catch {
    return "";
  }
}

function build(gl: WebGL2RenderingContext): WebGLProgram {
  const sh = (type: number, src: string) => {
    const s = gl.createShader(type)!;
    gl.shaderSource(s, src);
    gl.compileShader(s);
    if (!gl.getShaderParameter(s, gl.COMPILE_STATUS)) throw new Error(`shader: ${gl.getShaderInfoLog(s)}`);
    return s;
  };
  const p = gl.createProgram()!;
  gl.attachShader(p, sh(gl.VERTEX_SHADER, VERT));
  gl.attachShader(p, sh(gl.FRAGMENT_SHADER, FRAG));
  gl.linkProgram(p);
  if (!gl.getProgramParameter(p, gl.LINK_STATUS)) throw new Error(`link: ${gl.getProgramInfoLog(p)}`);
  return p;
}

export const GL_OPTIONS: WebGLContextAttributes = {
  alpha: false,
  desynchronized: true,
  antialias: false,
  preserveDrawingBuffer: false,
  depth: false,
  stencil: false,
};

/**
 * Tries WebGL2 on a throwaway canvas (a canvas that has had one kind of context can't have the other): a context, the
 * shaders, a link, and the renderer. `force` skips the refusals of software and of a browser that says WebGL is slow here.
 */
export function probeWebGL2(force: boolean): {
  ok: boolean;
  renderer: string;
  why: string;
} {
  try {
    const c = new OffscreenCanvas(1, 1);
    const gl = c.getContext("webgl2", {
      ...GL_OPTIONS,
      failIfMajorPerformanceCaveat: !force,
    }) as WebGL2RenderingContext | null;
    if (!gl)
      return {
        ok: false,
        renderer: "",
        why: force ? "no WebGL2 context" : "no WebGL2 context, or the browser says it would be slow here",
      };
    const renderer = rendererOf(gl);
    let why = "";
    try {
      build(gl);
    } catch (e) {
      why = e instanceof Error ? e.message.slice(0, 120) : "shader failed";
    }
    gl.getExtension("WEBGL_lose_context")?.loseContext();
    if (why) return { ok: false, renderer, why };
    if (!force && SOFTWARE_RENDERER.test(renderer)) return { ok: false, renderer, why: "WebGL runs on the CPU here" };
    return { ok: true, renderer, why: "" };
  } catch (e) {
    return {
      ok: false,
      renderer: "",
      why: e instanceof Error ? e.message.slice(0, 120) : "WebGL2 failed",
    };
  }
}

export class PainterGL implements Painter {
  readonly name = "webgl2" as const;
  upMs = 0;
  drawMs = 0;
  private prog!: WebGLProgram;
  private vao!: WebGLVertexArrayObject;
  readonly streams = new Map<number, StreamView>();
  /** The texture of each stream's newest picture, and which picture (`gen`) is in it. */
  private vtex = new Map<number, { tex: WebGLTexture; gen: number }>();
  private uBox: WebGLUniformLocation | null = null;
  private tex: WebGLTexture | null = null;
  private tw = 0;
  private th = 0;
  private vw = 0;
  private vh = 0;
  private filter = 0;
  private needFull = true;
  /** A frame has been uploaded: there is something to draw again when the box changes size. */
  private shown = false;
  private isLost = false;
  /** Taken while the context is alive: a lost context gives no extensions. */
  private loseExt: WEBGL_lose_context | null = null;
  /** Set by the owner: told when the context is lost and when it is back. */
  onLost?: () => void;
  onRestored?: () => void;

  constructor(
    private canvas: OffscreenCanvas,
    private gl: WebGL2RenderingContext,
    readonly renderer: string,
  ) {
    canvas.addEventListener("webglcontextlost", (e) => {
      e.preventDefault(); // without this the context is never restored
      this.isLost = true;
      this.onLost?.();
    });
    canvas.addEventListener("webglcontextrestored", () => {
      this.isLost = false;
      this.setup();
      this.onRestored?.();
    });
    this.setup();
  }

  static create(canvas: OffscreenCanvas, force: boolean): PainterGL | undefined {
    const gl = canvas.getContext("webgl2", {
      ...GL_OPTIONS,
      failIfMajorPerformanceCaveat: !force,
    }) as WebGL2RenderingContext | null;
    if (!gl) return undefined;
    return new PainterGL(canvas, gl, rendererOf(gl));
  }

  get lost() {
    return this.isLost;
  }

  /** (Re)creates everything that lives in the context: after the start and after a restore. */
  private setup() {
    const gl = this.gl;
    this.loseExt = gl.getExtension("WEBGL_lose_context");
    this.prog = build(gl);
    this.vao = gl.createVertexArray()!;
    gl.useProgram(this.prog);
    gl.uniform1i(gl.getUniformLocation(this.prog, "tex0"), 0);
    this.uBox = gl.getUniformLocation(this.prog, "uBox");
    this.vtex.clear(); // the textures went with the context
    gl.disable(gl.DEPTH_TEST);
    gl.disable(gl.BLEND);
    this.tex = null;
    this.tw = this.th = 0;
    this.filter = 0;
    this.needFull = true; // the next frame, which the owner makes on `onRestored`, is uploaded whole
  }

  private alloc(w: number, h: number) {
    const gl = this.gl;
    if (this.tex) gl.deleteTexture(this.tex);
    this.tex = gl.createTexture();
    gl.activeTexture(gl.TEXTURE0);
    gl.bindTexture(gl.TEXTURE_2D, this.tex);
    gl.texStorage2D(gl.TEXTURE_2D, 1, gl.RGBA8, w, h);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
    gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
    this.filter = 0;
    this.tw = w;
    this.th = h;
    this.needFull = true;
  }

  resize(w: number, h: number) {
    this.shown = false;
    this.needFull = true;
    if (!this.vw) this.setCanvas(w, h);
    if (w !== this.tw || h !== this.th) this.tw = this.th = 0; // reallocated at the next frame
  }

  view(w: number, h: number) {
    if (w === this.vw && h === this.vh) return;
    this.vw = Math.max(1, w);
    this.vh = Math.max(1, h);
    this.setCanvas(this.vw, this.vh);
    // setting the size clears the buffer: what is on show is drawn again at once
    if (this.shown && !this.isLost) this.drawNow();
  }

  private setCanvas(w: number, h: number) {
    if (this.canvas.width !== w) this.canvas.width = w;
    if (this.canvas.height !== h) this.canvas.height = h;
  }

  present(buf: ArrayBuffer, f: Frame) {
    if (this.isLost || this.gl.isContextLost()) {
      this.needFull = true; // the picture is in the client's memory: it is painted whole when the context is back
      return;
    }
    this.presentFrame(buf, f);
  }

  private presentFrame(buf: ArrayBuffer, f: Frame) {
    const gl = this.gl;
    if (!this.vw) this.setCanvas(f.w, f.h); // no box yet: one pixel of the buffer to one of the picture
    this.shown = true;
    const t0 = performance.now();
    if (!this.tex || f.w !== this.tw || f.h !== this.th) this.alloc(f.w, f.h);
    gl.bindTexture(gl.TEXTURE_2D, this.tex);
    let x = f.x;
    let y = f.y;
    let w = f.dw;
    let h = f.dh;
    if (this.needFull) {
      x = y = 0;
      w = f.w;
      h = f.h;
      this.needFull = false;
    }
    // Read from the Go framebuffer where it is: the row length says how wide it is, the skips where the rectangle starts.
    gl.pixelStorei(gl.UNPACK_ALIGNMENT, 1);
    gl.pixelStorei(gl.UNPACK_ROW_LENGTH, f.w);
    gl.pixelStorei(gl.UNPACK_SKIP_PIXELS, x);
    gl.pixelStorei(gl.UNPACK_SKIP_ROWS, y);
    gl.texSubImage2D(
      gl.TEXTURE_2D,
      0,
      x,
      y,
      w,
      h,
      gl.RGBA,
      gl.UNSIGNED_BYTE,
      new Uint8Array(buf, f.ptr, f.w * f.h * 4),
    );
    gl.pixelStorei(gl.UNPACK_ROW_LENGTH, 0);
    gl.pixelStorei(gl.UNPACK_SKIP_PIXELS, 0);
    gl.pixelStorei(gl.UNPACK_SKIP_ROWS, 0);
    const t1 = performance.now();
    this.drawNow();
    this.upMs = t1 - t0;
    this.drawMs = performance.now() - t1;
  }

  redraw() {
    if (!this.isLost && !this.gl.isContextLost()) this.drawNow();
  }

  private drawNow() {
    const gl = this.gl;
    if (!this.tex || !this.shown) return;
    // Whole-number enlargement and 1:1 stay sharp; anything else is smoothed.
    const sx = gl.drawingBufferWidth / this.tw;
    const sy = gl.drawingBufferHeight / this.th;
    const crisp = sx >= 1 && sy >= 1 && Math.abs(sx - Math.round(sx)) < 1e-3 && Math.abs(sy - Math.round(sy)) < 1e-3;
    const filter = crisp ? gl.NEAREST : gl.LINEAR;
    if (filter !== this.filter) {
      gl.bindTexture(gl.TEXTURE_2D, this.tex);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, filter);
      gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, filter);
      this.filter = filter;
    }
    gl.viewport(0, 0, gl.drawingBufferWidth, gl.drawingBufferHeight);
    gl.bindVertexArray(this.vao);
    gl.bindTexture(gl.TEXTURE_2D, this.tex);
    gl.uniform4f(this.uBox, 0, 0, 1, 1);
    gl.drawArrays(gl.TRIANGLES, 0, 3);
    if (this.streams.size || this.vtex.size) this.drawStreams(sx, sy);
  }

  /** Each stream's newest picture over the framebuffer, once for each rectangle of its clip. */
  private drawStreams(sx: number, sy: number) {
    const gl = this.gl;
    for (const [id, t] of this.vtex) {
      if (!this.streams.has(id)) {
        gl.deleteTexture(t.tex);
        this.vtex.delete(id);
      }
    }
    const dbw = gl.drawingBufferWidth;
    const dbh = gl.drawingBufferHeight;
    let on = false;
    for (const [id, v] of this.streams) {
      if (!v.pic) continue;
      let t = this.vtex.get(id);
      if (!t) {
        t = { tex: gl.createTexture()!, gen: -1 };
        this.vtex.set(id, t);
      }
      gl.bindTexture(gl.TEXTURE_2D, t.tex);
      if (t.gen !== v.gen) {
        gl.pixelStorei(gl.UNPACK_ALIGNMENT, 4);
        gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, v.pic);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_S, gl.CLAMP_TO_EDGE);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_WRAP_T, gl.CLAMP_TO_EDGE);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MIN_FILTER, gl.LINEAR);
        gl.texParameteri(gl.TEXTURE_2D, gl.TEXTURE_MAG_FILTER, gl.LINEAR);
        t.gen = v.gen;
      }
      const c = v.geo;
      gl.uniform4f(this.uBox, c.x / this.tw, c.y / this.th, (c.x + c.dw) / this.tw, (c.y + c.dh) / this.th);
      if (!on) {
        gl.enable(gl.SCISSOR_TEST);
        on = true;
      }
      const rects = c.clip ?? new Int32Array([c.x, c.y, c.x + c.dw, c.y + c.dh]);
      for (let i = 0; i + 3 < rects.length; i += 4) {
        // the rectangle of the clip that is inside the stream's own, in buffer pixels with the origin at the bottom
        const x0 = Math.max(rects[i]!, c.x);
        const y0 = Math.max(rects[i + 1]!, c.y);
        const x1 = Math.min(rects[i + 2]!, c.x + c.dw);
        const y1 = Math.min(rects[i + 3]!, c.y + c.dh);
        if (x1 <= x0 || y1 <= y0) continue;
        const sxl = Math.max(0, Math.floor(x0 * sx));
        const sxr = Math.min(dbw, Math.ceil(x1 * sx));
        const syt = Math.max(0, Math.floor(y0 * sy));
        const syb = Math.min(dbh, Math.ceil(y1 * sy));
        if (sxr <= sxl || syb <= syt) continue;
        gl.scissor(sxl, dbh - syb, sxr - sxl, syb - syt);
        gl.drawArrays(gl.TRIANGLES, 0, 3);
      }
    }
    if (on) gl.disable(gl.SCISSOR_TEST);
    gl.bindTexture(gl.TEXTURE_2D, this.tex);
  }

  /** For the tests: loses the context, or restores it. */
  loseContext(lose: boolean) {
    if (lose) this.loseExt?.loseContext();
    else this.loseExt?.restoreContext();
  }

  dispose() {
    this.loseExt?.loseContext();
  }
}
