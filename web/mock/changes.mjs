// The change log of the mock daemon (internal/changelog): one list of what changed, newest first.
//
//   GET /changes?environment=&kind=&by=&since=&until=&cursor=&limit=   the list, as the daemon's
//   POST /__mock/changes  {entries: [...]}                             adds entries (a test seeds the log)
//
// The mock's other parts add to it through `add`: the volumes and the egress rules, and the operations (in server.mjs).
const byClass = (by) =>
  by === "vagrantfile" || by?.startsWith("plugin:")
    ? "vagrantfile"
    : by === "guest" || by === "machine" || by?.startsWith("machine:")
      ? "machine"
      : by === "daemon"
        ? "daemon"
        : "person";

export function createChanges(h) {
  let entries; // oldest first
  let seq;
  const reset = () => {
    entries = [];
    seq = 0;
  };
  const push = () => h.broadcast({ kind: "changes", latest: seq ? String(seq) : "" });
  /** One entry; the id and the class are the daemon's to give. A text of a guest is not cleaned here: the mock has none. */
  const add = (e, quiet = false) => {
    const by = e.by ?? "daemon";
    entries.push({
      id: String(++seq),
      time: e.time ?? new Date().toISOString(),
      kind: e.kind,
      action: e.action,
      by,
      by_class: byClass(by),
      outcome: e.outcome ?? "ok",
      ...(e.environment ? { environment: e.environment } : {}),
      ...(e.subject ? { subject: e.subject } : {}),
      ...(e.machines?.length ? { machines: e.machines } : {}),
      ...(e.detail ? { detail: e.detail } : {}),
      ...(e.operation ? { operation: e.operation } : {}),
    });
    if (entries.length > 2000) entries.shift();
    if (!quiet) push();
  };
  const first = () => ({ kind: "changes", latest: seq ? String(seq) : "" });

  function list(url, res) {
    const q = url.searchParams;
    const kinds = q.getAll("kind");
    const limit = Number(q.get("limit") ?? 50);
    if (!Number.isInteger(limit) || limit < 1 || limit > 500)
      return h.apiError(res, 400, "invalid request: /limit: must be an integer from 1 to 500", {
        fields: [{ pointer: "/limit", reason: "must be an integer from 1 to 500" }],
      });
    for (const k of kinds)
      if (
        ![
          "operation",
          "volume",
          "egress-rule",
          "ssh-server",
          "service",
          "usb",
          "lifecycle",
          "plugin",
          "incus-config",
          "funnel",
        ].includes(k)
      )
        return h.apiError(
          res,
          400,
          "invalid request: /kind: not one of operation, volume, egress-rule, ssh-server, service, usb, lifecycle, plugin, incus-config, funnel",
          {
            fields: [
              {
                pointer: "/kind",
                reason:
                  "not one of operation, volume, egress-rule, ssh-server, service, usb, lifecycle, plugin, incus-config, funnel",
              },
            ],
          },
        );
    const by = q.get("by");
    if (by && !["person", "vagrantfile", "machine", "daemon"].includes(by))
      return h.apiError(res, 400, "invalid request: /by: not one of person, vagrantfile, machine, daemon", {
        fields: [{ pointer: "/by", reason: "not one of person, vagrantfile, machine, daemon" }],
      });
    const env = q.get("environment");
    const cursor = q.get("cursor");
    const since = q.get("since") ? Date.parse(q.get("since")) : undefined;
    const until = q.get("until") ? Date.parse(q.get("until")) : undefined;
    const out = [];
    let next;
    for (let i = entries.length - 1; i >= 0; i--) {
      const e = entries[i];
      if (cursor && Number(e.id) >= Number(cursor)) continue;
      if (env && e.environment !== env) continue;
      if (kinds.length && !kinds.includes(e.kind)) continue;
      if (by && e.by_class !== by) continue;
      const t = Date.parse(e.time);
      if (since !== undefined && t < since) break;
      if (until !== undefined && t >= until) continue;
      if (out.length === limit) {
        next = out[out.length - 1].id;
        break;
      }
      out.push(e);
    }
    return h.sync(res, { entries: out, ...(next ? { next_cursor: next } : {}) });
  }

  function handle(req, res, path, method, url) {
    if (path === "/changes" && method === "GET") return (list(url, res), true);
    return false;
  }

  async function control(req, res, url, body) {
    if (url.pathname === "/__mock/changes") {
      for (const e of body?.entries ?? []) add(e, true);
      push();
      return h.json(res, 200, { ok: true });
    }
    return h.json(res, 404, { error: "no such control" });
  }

  reset();
  return { add, handle, control, reset, first, list: () => entries };
}
