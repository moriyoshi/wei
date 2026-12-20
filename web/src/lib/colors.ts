// xterm.js draws true-colour text (SGR 38;2 and 48;2) with an inline style attribute, which the
// page's CSP forbids. The 256-colour palette is drawn with CSS classes, so true colour is
// mapped to the nearest palette entry before it reaches the terminal.

const cube = (v: number) => Math.round((Math.max(0, Math.min(255, v)) / 255) * 5);

export function nearest256(r: number, g: number, b: number): number {
  // Close to grey: use the 24-step grey ramp, which is finer than the cube there.
  if (Math.abs(r - g) < 10 && Math.abs(g - b) < 10) {
    const avg = (r + g + b) / 3;
    if (avg < 4) return 16;
    if (avg > 246) return 231;
    return 232 + Math.min(23, Math.round((avg - 8) / 10));
  }
  return 16 + 36 * cube(r) + 6 * cube(g) + cube(b);
}

/**
 * Rewrites the parameters of one SGR sequence. Returns undefined when the
 * sequence should be dropped (colon sub-parameters, which are rare and
 * ambiguous).
 */
export function downgradeSgrParams(params: string): string | undefined {
  if (params.includes(":")) return undefined;
  if (!/(^|;)(38|48|58);2(;|$)/.test(params)) return params;
  const p = params.split(";");
  const out: string[] = [];
  for (let i = 0; i < p.length; i++) {
    const v = p[i]!;
    if ((v === "38" || v === "48" || v === "58") && p[i + 1] === "2") {
      const [r, g, b] = [p[i + 2], p[i + 3], p[i + 4]].map((x) => Number(x || 0));
      if (v !== "58") out.push(v, "5", String(nearest256(r!, g!, b!)));
      i += 4;
    } else if ((v === "38" || v === "48" || v === "58") && p[i + 1] === "5") {
      out.push(v, "5", p[i + 2] ?? "0");
      i += 2;
    } else {
      out.push(v);
    }
  }
  // An empty list would mean "reset", which the guest didn't ask for.
  return out.length === 0 ? undefined : out.join(";");
}

const MAX_HELD = 80;

/**
 * Byte-stream version for the interactive terminal: rewrites true-colour SGR
 * sequences and leaves every other byte alone. A sequence cut by the end of a
 * chunk is held until the next one.
 */
export class TrueColorFilter {
  private held = "";

  push(chunk: Uint8Array): Uint8Array {
    // latin1 maps bytes to code points one to one, so UTF-8 passes through unchanged.
    let s = this.held + latin1(chunk);
    this.held = "";
    const esc = s.lastIndexOf("\x1b");
    if (esc >= 0 && s.length - esc < MAX_HELD && /^\x1b(\[[0-9;:]*)?$/.test(s.slice(esc))) {
      this.held = s.slice(esc);
      s = s.slice(0, esc);
    }
    if (!s.includes("\x1b[")) return fromLatin1(s);
    s = s.replace(/\x1b\[([0-9;:]*)m/g, (m, params: string) => {
      const r = downgradeSgrParams(params);
      return r === undefined ? "" : `\x1b[${r}m`;
    });
    return fromLatin1(s);
  }
}

function latin1(b: Uint8Array): string {
  let s = "";
  for (let i = 0; i < b.length; i += 8192) s += String.fromCharCode(...b.subarray(i, i + 8192));
  return s;
}
function fromLatin1(s: string): Uint8Array {
  const out = new Uint8Array(s.length);
  for (let i = 0; i < s.length; i++) out[i] = s.charCodeAt(i);
  return out;
}
