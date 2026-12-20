import type { ScreenFit } from "./types";

/** The CSS size of the picture inside a box. `none` shows it 1:1, the others fit it in (never enlarging past the box). */
export function displaySize(
  guestW: number,
  guestH: number,
  boxW: number,
  boxH: number,
  fit: ScreenFit,
): { w: number; h: number } {
  if (guestW <= 0 || guestH <= 0) return { w: 0, h: 0 };
  if (fit === "none" || boxW <= 0 || boxH <= 0) return { w: guestW, h: guestH };
  // A guest that has the size of the box, to the pixel or the one pixel that making it even took off: shown 1:1 (centred), not
  // scaled by 0.999, which would blur every line of it.
  if (fit === "resize" && guestW <= boxW && guestH <= boxH && boxW - guestW < 2 && boxH - guestH < 2)
    return { w: guestW, h: guestH };
  const s = Math.min(boxW / guestW, boxH / guestH);
  return {
    w: Math.max(1, Math.floor(guestW * s)),
    h: Math.max(1, Math.floor(guestH * s)),
  };
}

/** A pointer position in guest pixels, clamped to the picture. */
export function toGuest(
  clientX: number,
  clientY: number,
  rect: { left: number; top: number; width: number; height: number },
  guestW: number,
  guestH: number,
): [number, number] {
  if (rect.width <= 0 || rect.height <= 0) return [0, 0];
  const x = Math.round(((clientX - rect.left) * guestW) / rect.width);
  const y = Math.round(((clientY - rect.top) * guestH) / rect.height);
  return [Math.min(Math.max(x, 0), guestW - 1), Math.min(Math.max(y, 0), guestH - 1)];
}

/**
 * The smallest size a guest is asked for: what the guest's SPICE server (spiceserver/main_chan.go), the viewer's Resize
 * (client/agent.go) and the API (`width` 320, `height` 200) take. One rule for every box: a box is asked for as it is, and a
 * dimension under the minimum is asked for at the minimum, and the picture is scaled into the box. Never "nothing at all": a
 * laptop's window is often under 480 high once the controls are taken off. minsize_test.go keeps the three in step.
 */
export const MIN_GUEST_W = 320;
export const MIN_GUEST_H = 200;

/** The size to ask the guest for: the box in CSS pixels, even (an odd size does not suit every guest), at least the minimum in each dimension. */
export function wantedGuestSize(boxW: number, boxH: number): { w: number; h: number } {
  return {
    w: Math.max(MIN_GUEST_W, Math.floor(boxW) & ~1),
    h: Math.max(MIN_GUEST_H, Math.floor(boxH) & ~1),
  };
}

/** SPICE mouse button numbers for MouseEvent.button. */
export function spiceButton(button: number): number {
  return ({ 0: 1, 1: 2, 2: 3 } as Record<number, number>)[button] ?? 0;
}

/** Wheel steps (positive is down) for a wheel event, one step per 100 pixels or per line. */
export function wheelSteps(deltaY: number, deltaMode: number): number {
  if (deltaY === 0) return 0;
  const unit = deltaMode === 0 ? 100 : 1; // pixels, else lines or pages
  return Math.sign(deltaY) * Math.max(1, Math.round(Math.abs(deltaY) / unit));
}

/** The number of UTF-8 bytes of the first `utf16Index` UTF-16 units of s. */
export function utf8Offset(s: string, utf16Index: number): number {
  return new TextEncoder().encode(s.slice(0, utf16Index)).length;
}

/** The most bytes of text the guest takes in one text-input message. */
export const MAX_TEXT_BYTES = 4000;

/** s cut to at most MAX_TEXT_BYTES of UTF-8, at a character boundary. */
export function clipText(s: string): string {
  const enc = new TextEncoder();
  if (enc.encode(s).length <= MAX_TEXT_BYTES) return s;
  let out = "";
  let n = 0;
  for (const ch of s) {
    const b = enc.encode(ch).length;
    if (n + b > MAX_TEXT_BYTES) break;
    out += ch;
    n += b;
  }
  return out;
}

/** Clipboard text is at most this many bytes of UTF-8. */
export const MAX_CLIPBOARD_BYTES = 1 << 20;
