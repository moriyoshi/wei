// Guest output is untrusted bytes. Before it reaches the log terminal it is
// reduced to text, tabs and colour codes (SGR). Everything else is dropped:
// cursor movement and screen clearing (which could overwrite earlier lines),
// OSC (clipboard writes, titles, hyperlinks), DCS/APC/PM/SOS, C1 controls and
// bidirectional overrides.

import { downgradeSgrParams } from "./colors";

const ESC = 0x1b;
const MAX_SGR_PARAMS = 64;

export interface SgrState {
  /** SGR sequences in effect, oldest first. */
  active: string[];
}

export function newSgrState(): SgrState {
  return { active: [] };
}

function isBidi(c: number): boolean {
  return (c >= 0x202a && c <= 0x202e) || (c >= 0x2066 && c <= 0x2069) || c === 0x200e || c === 0x200f || c === 0x061c;
}

/**
 * Clean one line (no newline in it). `state` carries colours across lines and
 * is updated. The result starts with the colours in effect and ends with a
 * reset, so lines never leak style into each other.
 */
export function sanitizeLine(input: string, state: SgrState = newSgrState()): string {
  const prefix = state.active.join("");
  let out = "";
  const n = input.length;
  let i = 0;
  while (i < n) {
    const c = input.charCodeAt(i);
    if (c === ESC) {
      i = skipEscape(input, i, state, (s) => (out += s));
      continue;
    }
    if (c === 9) {
      out += "\t";
    } else if (c < 0x20 || c === 0x7f || (c >= 0x80 && c <= 0x9f) || isBidi(c)) {
      // dropped
    } else {
      out += input[i];
    }
    i++;
  }
  const touched = prefix !== "" || out.includes("\x1b[") || state.active.length > 0;
  return touched ? `${prefix}${out}\x1b[0m` : out;
}

function skipEscape(s: string, i: number, state: SgrState, emit: (x: string) => void): number {
  const next = s.charCodeAt(i + 1);
  if (Number.isNaN(next)) return i + 1;
  if (next === 0x5b) {
    // CSI: parameters 0x30-0x3f, intermediates 0x20-0x2f, final 0x40-0x7e
    let j = i + 2;
    while (j < s.length && s.charCodeAt(j) >= 0x30 && s.charCodeAt(j) <= 0x3f) j++;
    const paramsEnd = j;
    while (j < s.length && s.charCodeAt(j) >= 0x20 && s.charCodeAt(j) <= 0x2f) j++;
    const fin = s.charCodeAt(j);
    if (Number.isNaN(fin) || fin < 0x40 || fin > 0x7e) return j; // malformed: drop what we read
    if (fin === 0x6d && j === paramsEnd) {
      let params = s.slice(i + 2, paramsEnd);
      const safe =
        params.length <= MAX_SGR_PARAMS && /^[0-9;:]*$/.test(params) ? downgradeSgrParams(params) : undefined;
      if (safe !== undefined) {
        params = safe;
        const seq = `\x1b[${params}m`;
        emit(seq);
        if (/^[0;]*$/.test(params)) state.active = [];
        else state.active = [...state.active.slice(-19), seq];
      }
    }
    return j + 1;
  }
  if (next === 0x5d || next === 0x50 || next === 0x5f || next === 0x5e || next === 0x58) {
    // OSC, DCS, APC, PM, SOS: ends at BEL or ST (ESC \); otherwise at end of line.
    let j = i + 2;
    while (j < s.length) {
      const c = s.charCodeAt(j);
      if (c === 7) return j + 1;
      if (c === ESC && s.charCodeAt(j + 1) === 0x5c) return j + 2;
      j++;
    }
    return j;
  }
  // Other escapes: ESC, intermediates, one final byte.
  let j = i + 1;
  while (j < s.length && s.charCodeAt(j) >= 0x20 && s.charCodeAt(j) <= 0x2f) j++;
  return j + 1;
}

/** The text without colour codes, for copy and download. */
export function stripAnsi(s: string): string {
  return s.replace(/\x1b\[[0-9;:]*m/g, "");
}
