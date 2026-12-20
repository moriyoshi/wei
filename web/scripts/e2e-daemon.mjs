// Runs the daemon end-to-end tests (e2e-daemon/) against the real Go daemon in
// --fake-engine mode, serving the og-built UI it has embedded.
//
//   npm run build:og     (the UI to embed)
//   npm run e2e:daemon
//
// With --podman (or E2E_DAEMON_PODMAN=1) the browser tests run in the Playwright image, for hosts
// without a browser. The daemon still runs here, outside it; the container shares the host network
// and sees the daemon's work directory, so it reaches both the UI address and the unix socket.
//
// The daemon is built from a scratch copy of the Go sources, so ../bin and
// ../internal/webui/dist are never touched. If that build fails (someone else
// is mid-change), set DAEMON_BIN to an existing binary and say so in the report.
import { spawn, spawnSync } from "node:child_process";
import { cpSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { connect, createServer } from "node:net";
import { createServer as createHttpServer, request as httpRequest } from "node:http";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { assertFreshBuild } from "./fresh.mjs";

const web = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const root = resolve(web, "..");
// Unix socket paths are limited to about 100 bytes, so keep the directory short.
const work = mkdtempSync(join(tmpdir(), "ipd-"));
let daemon;
let fwd = [];
const args = process.argv.slice(2);
const podman = args.includes("--podman") || process.env.E2E_DAEMON_PODMAN === "1";
const playwrightArgs = args.filter((a) => a !== "--podman");
const IMAGE = process.env.PW_IMAGE ?? "mcr.microsoft.com/playwright:v1.66.0-noble";

// The daemon writes its state while shutting down, so wait for it before deleting the directory.
async function cleanup() {
  if (daemon && daemon.exitCode === null) {
    const gone = new Promise((ok) => daemon.once("exit", ok));
    daemon.kill("SIGTERM");
    await Promise.race([gone, new Promise((ok) => setTimeout(ok, 5000))]);
    if (daemon.exitCode === null) daemon.kill("SIGKILL");
  }
  for (const f of fwd) f.close();
  rmSync(work, { recursive: true, force: true });
}
process.on("SIGINT", async () => {
  await cleanup();
  process.exit(130);
});
process.on("SIGTERM", async () => {
  await cleanup();
  process.exit(143);
});

function freePort() {
  return new Promise((ok, fail) => {
    const s = createServer();
    s.listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => ok(port));
    });
    s.on("error", fail);
  });
}

function build() {
  assertFreshBuild();
  const ui = join(web, ".og", "client");
  if (!existsSync(join(ui, "index.html"))) throw new Error("no UI build found. Run `npm run build:og` first.");
  const src = join(work, "src");
  mkdirSync(src);
  for (const f of ["go.mod", "go.sum"]) cpSync(join(root, f), join(src, f));
  // The Go packages at the top of the repo; the web UI, docs and tools aren't needed.
  for (const d of ["api", "client", "cmd", "internal"]) {
    if (existsSync(join(root, d))) cpSync(join(root, d), join(src, d), { recursive: true });
  }
  rmSync(join(src, "internal", "webui", "dist"), { recursive: true, force: true });
  cpSync(ui, join(src, "internal", "webui", "dist"), { recursive: true });
  const go = process.env.GO ?? join(root, ".tools", "go", "bin", "go");
  const out = join(work, "weid");
  const r = spawnSync(go, ["build", "-tags", "fakeengine", "-o", out, "./cmd/weid"], { cwd: src, stdio: "inherit" });
  if (r.status !== 0) throw new Error("go build failed");
  return out;
}

// A TCP forwarder in front of the UI listener, on another port: what `ssh -L FWD:127.0.0.1:PORT` is. The daemon is told the
// address in ui.public_urls, so the tests reach the UI through it with a Host and an Origin the loopback rule would refuse.
function forward(from, to) {
  const srv = createServer((c) => {
    const u = connect(to, "127.0.0.1");
    c.pipe(u).pipe(c);
    c.on("error", () => u.destroy());
    u.on("error", () => c.destroy());
  });
  return new Promise((ok) => srv.listen(from, "127.0.0.1", () => ok(srv)));
}

// HTTP forwarders that behave like what stands in front of the UI in the cloud, on their own ports, listed in the daemon's
// ui.public_urls and reached by the browser as http://NAME.test:PORT (the spec maps the names to 127.0.0.1). They keep Host
// and Origin and add X-Forwarded-*, as a VS Code / Microsoft dev tunnel and the identity-aware proxies do (the daemon
// ignores the latter), and they authenticate the browser with a cookie of their own:
//  - style "tunnel": a request without the cookie that asks for a page gets one (the sign-in a person does once);
//    any other is `401` with `www-authenticate: tunnel` and no body, and that is what the dev tunnel relay answers.
//  - style "open": no cookie is wanted (an anonymous tunnel).
//  - style "iap": the same, but the others are `302` to an identity provider, and a request with an Authorization header
//    that the proxy doesn't know is refused (`401`), as Google IAP does with a bearer token that is not its own.
// With rewriteHost the forwarder also rewrites Host to `localhost:PORT` and keeps Origin, which is what a dev tunnel does by
// default. `GET /__proxy/expire` ends every sign-in the proxy has granted, as an expired proxy session does.
function proxy(from, to, name, style, rewriteHost = false) {
  const valid = new Set();
  let n = 0;
  const cookieOf = (req) => /(?:^|; )proxy_auth=([^;]+)/.exec(req.headers.cookie ?? "")?.[1];
  // rewriteHost: what a dev tunnel does by default, the daemon sees `Host: localhost:PORT` and the browser's Origin.
  const headersFor = (req) => ({
    ...req.headers,
    host: rewriteHost ? `localhost:${to}` : req.headers.host,
    "x-forwarded-host": req.headers.host,
    "x-forwarded-proto": "https",
    "x-goog-authenticated-user-email": "accounts.google.com:someone@example.com",
    "x-forwarded-user": "someone",
  });
  // The decision for one request: null to let it through, or what to answer instead.
  const gate = (req) => {
    if (style === "open") return null;
    if (style === "iap" && req.headers.authorization)
      return { status: 401, headers: { "www-authenticate": 'Bearer realm="proxy"' } };
    if (valid.has(cookieOf(req))) return null;
    if (req.method === "GET" && !req.headers.upgrade && (req.headers.accept ?? "").includes("text/html")) {
      const c = `c${++n}`;
      valid.add(c);
      req.headers.cookie = `proxy_auth=${c}`;
      return { grant: c };
    }
    return style === "iap"
      ? { status: 302, headers: { location: "http://idp.test/login?rd=" + encodeURIComponent(req.url) } }
      : { status: 401, headers: { "www-authenticate": "tunnel", "content-length": "0" } };
  };
  const srv = createHttpServer((req, res) => {
    if (req.url === "/__proxy/expire") {
      valid.clear();
      res.writeHead(204).end();
      return;
    }
    const g = gate(req);
    if (g?.status) {
      res.writeHead(g.status, g.headers).end();
      return;
    }
    const u = httpRequest(
      { host: "127.0.0.1", port: to, path: req.url, method: req.method, headers: headersFor(req) },
      (r) => {
        res.writeHead(
          r.statusCode,
          g?.grant
            ? { ...r.headers, "set-cookie": `proxy_auth=${g.grant}; Path=/; HttpOnly; SameSite=Lax` }
            : r.headers,
        );
        r.pipe(res);
      },
    );
    u.on("error", () => res.destroy());
    req.pipe(u);
  });
  srv.on("upgrade", (req, sock, head) => {
    const g = gate(req);
    if (g?.status || g?.grant) {
      sock.end(
        `HTTP/1.1 ${g.status ?? 401} Refused\r\ncontent-length: 0\r\n${Object.entries(g.headers ?? {})
          .map(([k, v]) => `${k}: ${v}\r\n`)
          .join("")}\r\n`,
      );
      return;
    }
    const u = connect(to, "127.0.0.1", () => {
      u.write(
        `${req.method} ${req.url} HTTP/1.1\r\n` +
          Object.entries(headersFor(req))
            .map(([k, v]) => `${k}: ${v}\r\n`)
            .join("") +
          "\r\n",
      );
      u.write(head);
      sock.pipe(u).pipe(sock);
    });
    u.on("error", () => sock.destroy());
    sock.on("error", () => u.destroy());
  });
  return new Promise((ok) => srv.listen(from, "127.0.0.1", () => ok(srv)));
}

let bin = process.env.DAEMON_BIN;
if (bin) {
  console.log(`using the existing daemon binary ${bin} (DAEMON_BIN)`);
} else {
  try {
    bin = build();
  } catch (e) {
    console.error(String(e.message ?? e));
    console.error("Set DAEMON_BIN to a built weid to test against that instead.");
    await cleanup();
    process.exit(1);
  }
}

const socket = join(work, "api.sock");
const port = await freePort();
const url = `http://127.0.0.1:${port}`;
const fwdPort = await freePort();
const fwdDynPort = await freePort();
const tunnelPort = await freePort();
const iapPort = await freePort();
const rwPort = await freePort();
const rwOpenPort = await freePort();
fwd = [
  await forward(fwdPort, port),
  await forward(fwdDynPort, port),
  await proxy(tunnelPort, port, "tunnel.test", "tunnel"),
  await proxy(iapPort, port, "iap.test", "iap"),
  await proxy(rwPort, port, "rw.test", "tunnel", true),
  await proxy(rwOpenPort, port, "rwopen.test", "open", true),
];
const config = join(work, "config.yaml");
writeFileSync(
  config,
  `ui:\n  public_urls:\n    - http://localhost:${fwdPort}\n    - http://tunnel.test:${tunnelPort}\n    - http://iap.test:${iapPort}\n    - http://rw.test:${rwPort}\n    - http://rwopen.test:${rwOpenPort}\n`,
);
mkdirSync(join(work, "state"));
mkdirSync(join(work, "project"));
daemon = spawn(
  bin,
  [
    "serve",
    "--fake-engine",
    "--fake-delay",
    "100ms",
    "--socket",
    socket,
    "--state-dir",
    join(work, "state"),
    "--socket-group",
    "",
    "--config",
    config,
    "--ui-listen",
    `127.0.0.1:${port}`,
  ],
  { stdio: ["ignore", "pipe", "pipe"] },
);
let log = "";
daemon.stdout.on("data", (d) => (log += d));
daemon.stderr.on("data", (d) => (log += d));

for (let i = 0; i < 100 && !existsSync(socket); i++) await new Promise((r) => setTimeout(r, 100));
if (!existsSync(socket)) {
  console.error("the daemon did not start:\n" + log);
  await cleanup();
  process.exit(1);
}

const testEnv = {
  DAEMON_BIN: bin,
  DAEMON_SOCKET: socket,
  DAEMON_URL: url,
  DAEMON_FORWARD_URL: `http://localhost:${fwdPort}`,
  DAEMON_FORWARD_DYNAMIC_URL: `http://127.0.0.1:${fwdDynPort}`,
  DAEMON_TUNNEL_URL: `http://tunnel.test:${tunnelPort}`,
  DAEMON_IAP_URL: `http://iap.test:${iapPort}`,
  DAEMON_REWRITE_URL: `http://rw.test:${rwPort}`,
  DAEMON_REWRITE_OPEN_URL: `http://rwopen.test:${rwOpenPort}`,
  DAEMON_PROJECT_DIR: join(work, "project"),
};
const pwArgs = ["playwright", "test", "-c", "playwright.daemon.config.ts", ...playwrightArgs];
const pw = podman
  ? spawn(
      "podman",
      [
        "run",
        "--rm",
        "--name",
        `ipw-daemon-${process.pid}`,
        "--init",
        "--ipc=host",
        "--userns=keep-id",
        "--network",
        "host",
        "-v",
        `${web}:/work`,
        "-v",
        `${work}:${work}`,
        "-w",
        "/work",
        "-e",
        "HOME=/tmp",
        ...Object.entries(testEnv).flatMap(([k, v]) => ["-e", `${k}=${v}`]),
        IMAGE,
        "npx",
        ...pwArgs,
      ],
      { stdio: "inherit" },
    )
  : spawn("npx", pwArgs, { cwd: web, stdio: "inherit", env: { ...process.env, ...testEnv } });
pw.on("exit", async (code) => {
  if (code) console.error("\ndaemon log:\n" + log.split("\n").slice(-15).join("\n"));
  await cleanup();
  process.exit(code ?? 1);
});
