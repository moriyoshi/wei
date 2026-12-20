// Messages between the page and the worker that runs the screen client.
import type { PainterChoice } from "./painter";
import type { ScreenPerf } from "./perf";

export interface ConnectOptions {
  url: string;
  password: string;
  clipboard: boolean;
  textInput: boolean;
  /** false: the client does not say it can show video streams (tests; the codecs are otherwise those the browser can decode). */
  video?: boolean;
  /** false: the client does not offer to play the machine's sound (the playback channel is never asked for). */
  audio?: boolean;
  /** The viewer draws JPEG (a desktop's server then sends it for video) and the Picture setting: 0 sharp, 1 balanced, 2 fast. */
  lossy?: boolean;
  picture?: number;
  /** Where large JPEG pictures are decoded: the browser (default) or the screen client itself. */
  jpeg?: "browser" | "wasm";
}

/** The machine's sound as the worker hands it to the page: decoded, interleaved Float32 at the stream's rate. */
export type AudioMsg =
  | {
      op: "start";
      channels: number;
      rate: number;
      /** The machine sends Opus (decoded in the worker) and not raw PCM. */ opus?: boolean;
    }
  | { op: "pcm"; samples: Float32Array }
  | { op: "stop" }
  /** The machine's own volume (0..1) and mute switch. */
  | { op: "level"; gain: number }
  | { op: "mute"; mute: boolean };

export interface AgentState {
  connected: boolean;
  resize: boolean;
  clipboard: boolean;
  textInput: boolean;
  /** The agent has announced what it can do: until then `resize` and `clipboard` are not yet known to be false. */
  announced: boolean;
}

export type ToWorker =
  | { op: "init"; canvas: OffscreenCanvas; painter?: PainterChoice }
  | { op: "connect"; opts: ConnectOptions }
  | { op: "key"; code: string; down: boolean }
  | { op: "mouseAbs"; x: number; y: number }
  | { op: "mouseRel"; dx: number; dy: number }
  | { op: "mouseButton"; button: number; down: boolean }
  | { op: "mouseMode"; mode: number }
  | { op: "wheel"; steps: number }
  | { op: "releaseAll" }
  | { op: "ctrlAltDel" }
  | { op: "resize"; w: number; h: number }
  | { op: "setClipboard"; on: boolean }
  /** The Picture setting: 0 sharp, 1 balanced, 2 fast. */
  | { op: "setPicture"; mode: number }
  /** The person's Sound switch: the machine's playback channel is open while it is on. */
  | { op: "setAudio"; on: boolean }
  | { op: "clipboardSend"; text: string }
  | { op: "textPreedit"; begin: number; end: number; text: string }
  | { op: "textCommit"; text: string }
  /** The box the picture is shown in, in device pixels (what a GPU painter makes its drawing buffer). */
  | { op: "view"; w: number; h: number }
  /** Tests only: loses the GPU context (`lose`) or gives it back. */
  | { op: "testLoseContext"; lose: boolean }
  | { op: "perfReset" }
  | { op: "stats"; id: number; timing?: boolean }
  | { op: "screenshot"; id: number }
  | { op: "close" };

export interface Cursor {
  visible: boolean;
  x: number;
  y: number;
  hotX: number;
  hotY: number;
  width: number;
  height: number;
  /** RGBA pixels when the shape changed. */
  rgba: ArrayBuffer | null;
}

export type FromWorker =
  | { type: "loaded" }
  | { type: "progress"; loaded: number; total: number; done: boolean }
  | { type: "connected" }
  | { type: "resize"; w: number; h: number }
  | { type: "cursor"; cursor: Cursor }
  | { type: "mouseMode"; mode: number }
  | { type: "agent"; agent: AgentState }
  | { type: "clipboard"; text: string }
  | {
      type: "cursorRect";
      enabled: boolean;
      x: number;
      y: number;
      w: number;
      h: number;
    }
  | { type: "notice"; message: string }
  | { type: "audioAvailable"; available: boolean }
  | { type: "audio"; audio: AudioMsg }
  | { type: "audioEnd"; message: string }
  | { type: "log"; message: string }
  | { type: "end"; code: string; message: string }
  | {
      type: "stats";
      id: number;
      stats: Record<string, number>;
      perf?: ScreenPerf;
    }
  | { type: "screenshot"; id: number; blob: Blob | null; error?: string }
  | { type: "error"; code: string; message: string };
