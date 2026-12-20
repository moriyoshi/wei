import { execFile } from "node:child_process";
import { mkdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { request } from "node:http";
import { promisify } from "node:util";

const run = promisify(execFile);

export const SOCKET = process.env.DAEMON_SOCKET ?? "";
export const BIN = process.env.DAEMON_BIN ?? "";
export const UI_URL = process.env.DAEMON_URL ?? "";
/** The UI through a forwarder on another port, listed in ui.public_urls (the daemon's config file). */
export const FORWARD_URL = process.env.DAEMON_FORWARD_URL ?? "";
/** The same through another forwarder, not listed: a test adds it with `ui --public-url`. */
export const FORWARD_DYNAMIC_URL = process.env.DAEMON_FORWARD_DYNAMIC_URL ?? "";

/**
 * The UI behind a forwarder that authenticates the browser with its own cookie and answers `401 www-authenticate: tunnel`
 * without it, as a private Microsoft dev tunnel does; and behind one that answers `302` to an identity provider and
 * refuses an Authorization header it doesn't know, as Google IAP does. Both names are listed in ui.public_urls; the spec
 * maps them to 127.0.0.1 in the browser.
 */
export const TUNNEL_URL = process.env.DAEMON_TUNNEL_URL ?? "";
export const IAP_URL = process.env.DAEMON_IAP_URL ?? "";
/**
 * Behind forwarders that rewrite `Host` to `localhost:PORT` and keep `Origin`, as a dev tunnel does by default: one that also
 * wants its own cookie, and one that does not.
 */
export const REWRITE_URL = process.env.DAEMON_REWRITE_URL ?? "";
export const REWRITE_OPEN_URL = process.env.DAEMON_REWRITE_OPEN_URL ?? "";

/** `weid ui` with these arguments: what it printed on standard output, and on standard error. */
export async function uiCommand(...args: string[]): Promise<{ stdout: string; stderr: string }> {
  return run(BIN, ["ui", "--socket", SOCKET, ...args]);
}

export interface Reply {
  status: number;
  body: any;
}

/** Calls the daemon's API over its unix socket, the way the CLI does. */
export function api(method: string, path: string, body?: unknown): Promise<Reply> {
  return new Promise((resolve, reject) => {
    const data = body === undefined ? undefined : JSON.stringify(body);
    const req = request(
      {
        socketPath: SOCKET,
        path: `/wei/1.0${path}`,
        method,
        headers: data ? { "Content-Type": "application/json", "Content-Length": Buffer.byteLength(data) } : {},
      },
      (res) => {
        let text = "";
        res.on("data", (c) => (text += c));
        res.on("end", () => resolve({ status: res.statusCode ?? 0, body: text ? JSON.parse(text) : undefined }));
      },
    );
    req.on("error", reject);
    if (data) req.write(data);
    req.end();
  });
}

/** A fresh one-time login link at the loopback address, from `weid ui --url`. */
export async function loginLink(): Promise<string> {
  const { stdout } = await uiCommand("--url", UI_URL);
  const m = stdout.match(/https?:\/\/\S+#login=\S+/);
  if (!m) throw new Error(`no login link in: ${stdout}`);
  return m[0];
}

/**
 * A number nobody has had in this run of the suite: every call, in every worker, and in the workers that Playwright
 * starts again after a failure (a new process id, a counter at 0 again), claims the next free directory of one
 * folder that belongs to the runner. (A port computed from the process id and a counter collided after a restart:
 * "host port ... is already in use", seen once in 100 repeats.)
 */
function claim(): number {
  const dir = join(tmpdir(), `ipd-claims-${process.ppid}`);
  mkdirSync(dir, { recursive: true });
  for (let n = 1; ; n++) {
    try {
      mkdirSync(join(dir, String(n)));
      return n;
    } catch (e) {
      if ((e as NodeJS.ErrnoException).code !== "EEXIST") throw e;
    }
  }
}
/** Host ports must not repeat between environments, or the daemon refuses the second one. */
export const freshPort = () => 20000 + claim();
/** A unique environment name per call, so tests don't see each other's machines. */
export const uniqueName = (base: string) => `${base}-${claim()}`;

export interface SeedMachine {
  name: string;
  autostart?: boolean;
  ports?: [guest: number, host: number][];
  provisioners?: string[];
}

export async function seedEnvironment(name: string, machines: SeedMachine[]): Promise<void> {
  const r = await api("PUT", `/environments/${name}`, {
    project_path: process.env.DAEMON_PROJECT_DIR ?? "/tmp",
    owner: { uid: process.getuid?.() ?? 1000, gid: process.getgid?.() ?? 1000 },
    machines: machines.map((m) => ({
      name: m.name,
      box: "images:debian/13/cloud",
      ...(m.autostart === undefined ? {} : { autostart: m.autostart }),
      networks: (m.ports ?? []).map(([guest, host]) => ({ type: "forwarded_port", guest, host })),
      provisioners: (m.provisioners ?? []).map((p) => ({ type: "shell", name: p, run: "once", script: `echo ${p}` })),
    })),
  });
  if (r.status !== 200) throw new Error(`seed ${name}: ${r.status} ${JSON.stringify(r.body)}`);
}

export async function waitFor<T>(what: string, fn: () => Promise<T | undefined | false>, ms = 15_000): Promise<T> {
  const end = Date.now() + ms;
  for (;;) {
    const v = await fn();
    if (v) return v;
    if (Date.now() > end) throw new Error(`timed out waiting for ${what}`);
    await new Promise((r) => setTimeout(r, 150));
  }
}
