// Uploads in pieces, the inspection of a Windows ISO and the build of a Windows box, as docs/web-ui.md and api/openapi.yaml
// describe them. The mock reads no real ISO: a file that starts with FAKE-WINDOWS-ISO is a Windows ISO with two editions
// (1 is an evaluation, 2 needs a key); anything else is "not a Windows installation disc". Knobs (POST /__mock/config):
//   win_no_space      the next session is refused with 507
//   win_fail_stage    the build fails in this stage ("install")
//   win_stage_ms      how long each stage takes (default 600)
//   win_needs_drivers POST /boxes/:create asks for the drivers' download to be agreed to (400 naming /fetch_drivers)
//   win_docs          the ISO is a Windows Server 2025 evaluation disc with short sample terms (for the pictures of docs/)
//   win_piece_ms      every piece of an upload takes this long to be taken
//   win_hold_pieces   the piece after this many are in is held for two minutes (an upload caught half way)
//   win_hold_stage    the build stops half way through this stage and waits for a cancel (a build caught while it runs)
//   win_unavailable   POST /boxes/:create answers 501, as a daemon without the builder does
import { createHash, randomBytes } from "node:crypto";

const MAGIC = "FAKE-WINDOWS-ISO";
const PIECE_MAX = 16 * 1024 * 1024;
const STAGES = ["prepare", "install", "finish", "publish"];

const LICENCE = [
  "MICROSOFT SOFTWARE LICENSE TERMS (fake, for the mock)",
  "",
  ...Array.from(
    { length: 30 },
    (_, i) =>
      `${i + 1}. This is paragraph ${i + 1} of the test terms. They are long enough that the text has to scroll in its box.`,
  ),
  "",
  "By accepting you agree to the terms at https://aka.ms/useterms.",
].join("\n");
const DOCS_LICENCE = [
  "SAMPLE LICENCE TERMS",
  "",
  "These are placeholder terms for the pictures of the manuals. On a real disc this box shows the terms of the edition you chose, read from the disc itself.",
  "",
  "1. Using the software means accepting these terms.",
  "2. An evaluation edition may be used for a limited time only, and not in production.",
  "3. The full terms are at the address below.",
].join("\n");
const sha = (s) => createHash("sha256").update(s).digest("hex");
const LICENCE_SHA = sha(LICENCE);
const DOCS_SHA = sha(DOCS_LICENCE);

const DISC = {
  product: "Windows Server 2025 (mock)",
  version: "10.0.26100.1742",
  languages: ["en-US"],
  default_language: "en-US",
  editions: [
    {
      id: "1",
      name: "Windows Server 2025 Standard Evaluation (Desktop Experience)",
      edition_id: "ServerStandardEval",
      architecture: "x64",
      evaluation: true,
      licence_sha256: LICENCE_SHA,
    },
    {
      id: "2",
      name: "Windows Server 2025 Standard (Desktop Experience)",
      edition_id: "ServerStandard",
      architecture: "x64",
      evaluation: false,
      licence_sha256: LICENCE_SHA,
    },
  ],
  licences: [{ sha256: LICENCE_SHA, text: LICENCE }],
  terms_url: "https://aka.ms/useterms",
};

const DOCS_DISC = {
  product: "Windows Server 2025",
  version: "10.0.26100.1742",
  languages: ["en-US"],
  default_language: "en-US",
  editions: [
    {
      id: "1",
      name: "Windows Server 2025 Standard Evaluation (Desktop Experience)",
      edition_id: "ServerStandardEval",
      architecture: "x64",
      evaluation: true,
      licence_sha256: DOCS_SHA,
    },
    {
      id: "2",
      name: "Windows Server 2025 Standard (Desktop Experience)",
      edition_id: "ServerStandard",
      architecture: "x64",
      evaluation: false,
      licence_sha256: DOCS_SHA,
    },
  ],
  licences: [{ sha256: DOCS_SHA, text: DOCS_LICENCE }],
  terms_url: "https://aka.ms/useterms",
};

export function createWindows(h) {
  const disc = () => (h.cfg().win_docs ? DOCS_DISC : DISC);
  let sessions = new Map(); // id -> { id, size, name, chunks, received, last }
  let uploads = new Map(); // upload id -> head (first bytes as text)

  const view = (s) => ({
    id: s.id,
    size: s.size,
    received: s.received,
    piece_max: PIECE_MAX,
    ...(s.name ? { name: s.name } : {}),
    expires_at: new Date(s.last + 24 * 3600_000).toISOString(),
  });

  async function readRaw(req) {
    const chunks = [];
    for await (const c of req) chunks.push(c);
    return Buffer.concat(chunks);
  }

  async function handleUploads(req, res, seg, url) {
    const method = req.method;
    if (seg[1] === "sessions") {
      if (seg.length === 2 && method === "POST") {
        const body = await h.readBody(req);
        if (!body) return h.apiError(res, 400, "The request body isn't valid JSON.");
        const fields = [];
        for (const k of Object.keys(body))
          if (!["size", "name"].includes(k)) fields.push({ pointer: `/${k}`, reason: "unknown field" });
        if (!Number.isInteger(body.size) || body.size < 1)
          fields.push({ pointer: "/size", reason: "must be at least 1" });
        if (fields.length) return h.apiError(res, 400, "invalid request", { fields });
        if (h.cfg().win_no_space)
          return h.apiError(
            res,
            507,
            "not enough free disk space for this upload: about 7.0 GiB needed, 1.0 GiB free",
            { code: "no_space" },
          );
        if (sessions.size >= 3)
          return h.apiError(res, 429, "too many uploads in progress (3); finish or delete one first", {
            code: "upload_limit",
          });
        const id = randomBytes(16).toString("hex");
        const s = { id, size: body.size, name: body.name ?? "", chunks: [], received: 0, last: Date.now() };
        sessions.set(id, s);
        return h.sync(res, view(s));
      }
      const s = sessions.get(seg[2]);
      if (seg.length === 3 && method === "GET")
        return s ? h.sync(res, view(s)) : h.apiError(res, 404, "no such upload session");
      if (seg.length === 3 && method === "DELETE") {
        if (!s) return h.apiError(res, 404, "no such upload session");
        sessions.delete(s.id);
        return h.sync(res, null);
      }
      if (seg.length === 3 && method === "PATCH") {
        const data = await readRaw(req);
        if (!s) return h.apiError(res, 404, "no such upload session");
        const cfg = h.cfg();
        if (typeof cfg.win_hold_pieces === "number" && s.chunks.length >= cfg.win_hold_pieces)
          await new Promise((r) => setTimeout(r, 120_000));
        else if (cfg.win_piece_ms) await new Promise((r) => setTimeout(r, cfg.win_piece_ms));
        const offset = Number(url.searchParams.get("offset"));
        if (!Number.isInteger(offset) || offset < 0)
          return h.apiError(res, 400, "bad offset", {
            fields: [{ pointer: "/offset", reason: "must be a number of bytes" }],
          });
        if (data.length === 0 || data.length > PIECE_MAX)
          return h.apiError(res, data.length ? 413 : 400, "a piece has at least 1 and at most 16 MiB");
        if (offset + data.length <= s.received) {
          const have = Buffer.concat(s.chunks).subarray(offset, offset + data.length);
          if (!have.equals(data)) return h.apiError(res, 409, "bytes were received already, with other content");
        } else if (offset !== s.received) {
          return h.apiError(res, 409, `the next piece starts at byte ${s.received}, not ${offset}`, {
            code: "upload_offset",
            received: s.received,
          });
        } else if (offset + data.length > s.size) {
          return h.apiError(res, 400, "the piece runs past the declared size");
        } else {
          s.chunks.push(data);
          s.received += data.length;
        }
        s.last = Date.now();
        return h.sync(res, view(s));
      }
      if (seg.length === 4 && seg[3] === ":finish" && method === "POST") {
        if (!s) return h.apiError(res, 404, "no such upload session");
        if (s.received !== s.size)
          return h.apiError(res, 409, `${s.received} of ${s.size} bytes were received`, { received: s.received });
        const all = Buffer.concat(s.chunks);
        const id = createHash("sha256").update(all).digest("hex");
        uploads.set(id, all.subarray(0, 64).toString("latin1"));
        sessions.delete(s.id);
        return h.sync(res, { id, size: s.size });
      }
      return h.apiError(res, 405, "method not allowed");
    }
    if (seg.length === 3 && seg[2] === "windows" && method === "GET") {
      const head = uploads.get(seg[1]);
      if (head === undefined) return h.apiError(res, 404, "no such upload");
      if (!head.startsWith(MAGIC))
        return h.apiError(res, 422, "not a Windows installation disc", { code: "iso_refused" });
      return h.sync(res, disc());
    }
    return h.apiError(res, 404, "No such endpoint.");
  }

  async function create(req, res, read) {
    const body = read === undefined ? await h.readBody(req) : read;
    if (!body) return h.apiError(res, 400, "The request body isn't valid JSON.");
    if (h.cfg().win_unavailable)
      return h.apiError(res, 501, "building Windows boxes from an ISO is not available yet in this version");
    const fields = [];
    for (const k of Object.keys(body))
      if (
        ![
          "upload",
          "edition",
          "name",
          "product_key",
          "disk_gib",
          "accept_licence",
          "licence_sha256",
          "keep_iso",
          "fetch_drivers",
        ].includes(k)
      )
        fields.push({ pointer: `/${k}`, reason: "unknown field" });
    for (const k of ["upload", "edition", "name"]) if (!body[k]) fields.push({ pointer: `/${k}`, reason: "required" });
    if (h.cfg().win_needs_drivers && !body.fetch_drivers)
      fields.push({
        pointer: "/fetch_drivers",
        reason: "the Windows drivers aren't on this computer yet; tick the box to download them (about 790 MB)",
      });
    if (body.disk_gib !== undefined && !(body.disk_gib >= 32))
      fields.push({ pointer: "/disk_gib", reason: "must be at least 32" });
    if (!body.accept_licence)
      fields.push({ pointer: "/accept_licence", reason: "the licence terms must be accepted (true)" });
    if (fields.length) return h.apiError(res, 400, "invalid request", { fields });
    if (!uploads.has(body.upload))
      return h.apiError(res, 400, "no such upload", {
        fields: [{ pointer: "/upload", reason: "no such upload; send it first" }],
      });
    if (!uploads.get(body.upload).startsWith(MAGIC))
      return h.apiError(res, 422, "not a Windows installation disc", { code: "iso_refused" });
    const ed = disc().editions.find((e) => e.id === body.edition);
    if (!ed)
      return h.apiError(res, 400, "no such edition on this ISO", {
        fields: [{ pointer: "/edition", reason: "no such edition on this ISO" }],
      });
    if (body.licence_sha256 !== ed.licence_sha256)
      return h.apiError(res, 400, "this is not the hash of the licence text of that edition", {
        code: "licence_not_accepted",
        fields: [{ pointer: "/licence_sha256", reason: "this is not the hash of the licence text of that edition" }],
      });
    if (ed.evaluation && body.product_key)
      return h.apiError(res, 400, "an evaluation edition takes no product key", {
        fields: [{ pointer: "/product_key", reason: "an evaluation edition takes no product key" }],
      });
    if (!ed.evaluation && !body.product_key)
      return h.apiError(res, 400, "this edition needs a product key", {
        fields: [{ pointer: "/product_key", reason: "this edition needs a product key" }],
      });
    if (h.state().boxes.some((b) => b.name === body.name))
      return h.apiError(res, 409, `box "${body.name}" exists already`);
    if ([...h.ops().values()].some((o) => o.op.action === "box_create" && o.op.status === "running"))
      return h.apiError(res, 409, "another Windows box is being made; wait for it or cancel it");
    const ms = h.cfg().win_stage_ms ?? 600;
    // The machine that installs Windows, as an environment of its own for as long as the build runs, so that the page has a console to watch.
    const envName = "win-install";
    const env = {
      name: envName,
      spec_updated_at: new Date().toISOString(),
      host_steps: false,
      machines: [h.makeMachine("installer", { env: envName, type: "vm", box: "windows-install" })],
    };
    h.state().environments.push(env);
    h.broadcast({ kind: "environment", environment: h.publicEnv(env) });
    const op = h.startOperation("box_create", envName, [], async (ctx) => {
      try {
        await build(ctx);
      } finally {
        if (h.state().environments.includes(env)) {
          h.state().environments = h.state().environments.filter((e) => e !== env);
          h.broadcast({ kind: "environment_removed", name: envName });
        }
      }
    });
    async function build(ctx) {
      for (const st of STAGES) {
        ctx.step(st === "install" ? "installer" : undefined, `Stage: ${st}`);
        for (const pct of [25, 50, 75, 100]) {
          await ctx.sleep(ms / 4);
          if (ctx.cancelled) throw new Error("cancelled");
          ctx.progress(undefined, st, pct);
          if (h.cfg().win_hold_stage === st && pct === 50)
            while (!ctx.cancelled && h.cfg().win_hold_stage === st) await ctx.sleep(200);
        }
        if (h.cfg().win_fail_stage === st) throw new Error(`${st}: Windows Setup stopped (mock)`);
      }
      if (!ctx.live) return;
      const box = {
        id: randomBytes(32).toString("hex"),
        name: body.name,
        type: "vm",
        description: ed.name,
        size_bytes: 14_500_000_000,
        added_at: new Date().toISOString(),
      };
      if (ed.evaluation) box.evaluation_until = new Date(Date.now() + 180 * 24 * 3600_000).toISOString();
      h.state().boxes.push(box);
      h.broadcast({ kind: "boxes" });
    }
    return h.sync(res, op, 202);
  }

  return {
    handleUploads,
    create,
    reset() {
      sessions = new Map();
      uploads = new Map();
    },
    /** For tests: the hash and text of the licence the mock shows. */
    licence: { sha256: LICENCE_SHA, text: LICENCE },
  };
}
