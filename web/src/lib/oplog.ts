import type { Operation, OperationEvent } from "../api/types";
import { newSgrState, sanitizeLine, stripAnsi, type SgrState } from "./sanitize";

export interface LogEntry {
  seq: number;
  kind: "step" | "progress" | "output" | "done";
  machine?: string;
  stream?: "stdout" | "stderr";
  /** Safe to write to a terminal: text plus colour codes only. */
  text: string;
  /** The same without colour codes. */
  plain: string;
}

export interface ProgressState {
  message: string;
  percent?: number;
}

export const MAX_ENTRIES = 200_000;
const MAX_PARTIAL = 64 * 1024;

interface Pending {
  decoder: TextDecoder;
  partial: string;
  sgr: SgrState;
  machine: string;
  stream: "stdout" | "stderr";
}

export function decodeBase64(data: string): Uint8Array {
  const bin = atob(data);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

/** Lines in a terminal overwrite themselves on CR; keep what would be visible. */
function visibleAfterCR(line: string): string {
  if (!line.includes("\r")) return line;
  const parts = line.split("\r");
  for (let i = parts.length - 1; i >= 0; i--) if (parts[i] !== "") return parts[i]!;
  return "";
}

const clean = (s: string) => sanitizeLine(s);

/**
 * Turns operation events into display lines. Output is reassembled per
 * machine, provisioner and stream, so a UTF-8 character split across events
 * and lines split across events both come out whole.
 */
export class OperationLog {
  entries: LogEntry[] = [];
  /** Entries dropped from the front because the log is very long. */
  dropped = 0;
  machines = new Set<string>();
  progress = new Map<string, ProgressState>();
  done?: Operation;
  private seq = 0;
  private pending = new Map<string, Pending>();
  private lastProgress = new Map<string, string>();

  ingest(ev: OperationEvent): LogEntry[] {
    const added: LogEntry[] = [];
    const push = (e: Omit<LogEntry, "seq">) => {
      const entry = { ...e, seq: this.seq++ };
      this.entries.push(entry);
      added.push(entry);
    };
    switch (ev.kind) {
      case "step": {
        if (ev.machine) this.machines.add(ev.machine);
        this.flushMachine(ev.machine, push);
        const msg = clean(ev.message);
        push({
          kind: "step",
          machine: ev.machine,
          text: `\x1b[1;36m>\x1b[0m \x1b[1m${msg}\x1b[0m`,
          plain: `> ${stripAnsi(msg)}`,
        });
        break;
      }
      case "progress": {
        const key = ev.machine ?? "";
        if (ev.machine) this.machines.add(ev.machine);
        const msg = clean(ev.message);
        this.progress.set(key, { message: msg, percent: ev.percent });
        const last = this.lastProgress.get(key);
        if (last !== msg || ev.percent === 100) {
          this.lastProgress.set(key, msg);
          const pct = ev.percent === undefined ? "" : ` ${ev.percent}%`;
          push({
            kind: "progress",
            machine: ev.machine,
            text: `\x1b[36m~\x1b[0m ${msg}${pct}`,
            plain: `~ ${stripAnsi(msg)}${pct}`,
          });
        }
        break;
      }
      case "output": {
        this.machines.add(ev.machine);
        const key = `${ev.machine}\0${ev.provisioner}\0${ev.stream}`;
        let p = this.pending.get(key);
        if (!p) {
          p = {
            decoder: new TextDecoder("utf-8"),
            partial: "",
            sgr: newSgrState(),
            machine: ev.machine,
            stream: ev.stream,
          };
          this.pending.set(key, p);
        }
        let bytes: Uint8Array;
        try {
          bytes = decodeBase64(ev.data);
        } catch {
          break; // not base64: ignore rather than guess
        }
        p.partial += p.decoder.decode(bytes, { stream: true });
        this.drain(p, push, false);
        break;
      }
      case "done": {
        this.flushAll(push);
        this.done = ev.operation;
        this.progress.clear();
        const op = ev.operation;
        const word = op.status === "succeeded" ? "succeeded" : op.status === "cancelled" ? "was cancelled" : "failed";
        const tail = op.error ? `: ${clean(op.error)}` : "";
        const colour = op.status === "succeeded" ? "32" : op.status === "cancelled" ? "33" : "31";
        const mark = op.status === "succeeded" ? "OK" : op.status === "cancelled" ? "--" : "!!";
        push({
          kind: "done",
          text: `\x1b[1;${colour}m${mark} ${op.action.replaceAll("_", " ")} ${word}${tail}\x1b[0m`,
          plain: `${mark} ${op.action.replaceAll("_", " ")} ${word}${stripAnsi(tail)}`,
        });
        break;
      }
    }
    if (this.entries.length > MAX_ENTRIES) {
      const cut = Math.floor(MAX_ENTRIES / 10) + (this.entries.length - MAX_ENTRIES);
      this.entries.splice(0, cut);
      this.dropped += cut;
    }
    return added;
  }

  private drain(p: Pending, push: (e: Omit<LogEntry, "seq">) => void, final: boolean) {
    let nl: number;
    while ((nl = p.partial.indexOf("\n")) >= 0) {
      const line = p.partial.slice(0, nl);
      p.partial = p.partial.slice(nl + 1);
      this.emitLine(p, line, push);
    }
    if (p.partial.length > MAX_PARTIAL || (final && p.partial !== "")) {
      const line = p.partial;
      p.partial = "";
      this.emitLine(p, line, push);
    }
  }

  private emitLine(p: Pending, raw: string, push: (e: Omit<LogEntry, "seq">) => void) {
    const text = sanitizeLine(visibleAfterCR(raw), p.sgr);
    push({
      kind: "output",
      machine: p.machine,
      stream: p.stream,
      text,
      plain: stripAnsi(text),
    });
  }

  private flushMachine(machine: string | undefined, push: (e: Omit<LogEntry, "seq">) => void) {
    for (const p of this.pending.values()) {
      if (machine !== undefined && p.machine !== machine) continue;
      p.partial += p.decoder.decode();
      this.drain(p, push, true);
    }
  }

  private flushAll(push: (e: Omit<LogEntry, "seq">) => void) {
    this.flushMachine(undefined, push);
  }
}

const LABEL_COLOURS = [36, 35, 33, 34, 32, 31];

function hash(s: string): number {
  let h = 0;
  for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) | 0;
  return Math.abs(h);
}

export interface RenderOptions {
  /** Show machine labels at the start of each line. */
  labels: boolean;
  /** Only this machine (and lines with no machine). */
  only?: string;
  labelWidth: number;
}

export function visible(e: LogEntry, o: RenderOptions): boolean {
  return o.only === undefined || e.machine === undefined || e.machine === o.only;
}

export function renderEntry(e: LogEntry, o: RenderOptions): { text: string; plain: string } {
  if (!o.labels || !e.machine) return { text: e.text, plain: e.plain };
  const name = clean(e.machine).slice(0, 24);
  const label = name.padEnd(o.labelWidth);
  const gutter = e.stream === "stderr" ? "!" : "|";
  const colour = LABEL_COLOURS[hash(e.machine) % LABEL_COLOURS.length];
  return {
    text: `\x1b[${colour}m${label}\x1b[0m \x1b[2m${gutter}\x1b[0m ${e.text}`,
    plain: `${label} ${gutter} ${e.plain}`,
  };
}

export function labelWidth(machines: Iterable<string>): number {
  let w = 0;
  for (const m of machines) w = Math.max(w, Math.min(24, m.length));
  return w;
}
