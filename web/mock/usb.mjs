// What the daemon's USB API is to the web UI (api/openapi.yaml, tag `usb`; docs/usb.md), made up, with the daemon's own words for its refusals
// (internal/engine/incusengine/usb.go, internal/usbhost/usbhost.go).
//
//   GET    /usb                                       the host's devices, whether each may be attached, who holds it, and the daemon's settings
//   GET    /environments/E/machines/M/usb             what the machine has, with `present`
//   POST   /environments/E/machines/M/usb             {device, vendor_id?, product_id?}: attach
//   DELETE /environments/E/machines/M/usb/DEVICE      detach
//
// What a machine has is `usb` of the machine in the state stream (an `environment` event follows every change, as the daemon's does).
//
// Controls (not part of the contract):
//   POST /__mock/usb/scenario  {enabled, allow_isolated, allow, deny, spec}: what the daemon's configuration says
//   POST /__mock/usb/plug      {devices}: replaces the host's devices (a test plugs one in or out); omit `devices` to restore the first set
//   POST /__mock/usb/hold      {id, environment, machine, instance}: a device is held by another machine (or an instance), until the next reset
//   GET  /__mock/usb/calls     what was asked of the routes that change something, in order

const ago = (s) => new Date(Date.now() - s * 1000).toISOString();

const iface = (class_id, cls, driver, subclass_id = 0) => ({
  class_id,
  subclass_id,
  ...(cls ? { class: cls } : {}),
  ...(driver ? { driver } : {}),
});

/** The host's devices as Incus lists them (bus, address, ids, names, speed, interfaces); who holds each is worked out from the machines. */
const HOST = () => [
  {
    bus: 1,
    address: 2,
    vendor_id: "10c4",
    product_id: "ea60",
    vendor: "Silicon Labs",
    product: "CP210x UART Bridge",
    serial: "0001",
    speed_mbit: 12,
    interfaces: [iface(255, "Vendor Specific", "cp210x")],
  },
  {
    bus: 1,
    address: 3,
    vendor_id: "0483",
    product_id: "df11",
    vendor: "STMicroelectronics",
    product: "STM Device in DFU Mode",
    serial: "FFFFFFFEFFFF",
    speed_mbit: 12,
    interfaces: [iface(254, "Application Specific", "")],
  },
  {
    bus: 1,
    address: 4,
    vendor_id: "1050",
    product_id: "0407",
    vendor: "Yubico.com",
    product: "Yubikey 4 OTP+U2F+CCID",
    serial: "9023411",
    speed_mbit: 12,
    interfaces: [iface(3, "Human Interface Device", "usbhid"), iface(11, "Chip/SmartCard", "")],
  },
  {
    bus: 1,
    address: 5,
    vendor_id: "05e3",
    product_id: "0610",
    vendor: "Genesys Logic, Inc.",
    product: "Hub",
    speed_mbit: 480,
    interfaces: [iface(9, "Hub", "hub")],
  },
  {
    bus: 1,
    address: 6,
    vendor_id: "046d",
    product_id: "c31c",
    vendor: "Logitech, Inc.",
    product: "Keyboard K120",
    speed_mbit: 1.5,
    interfaces: [iface(3, "Human Interface Device", "usbhid", 1)],
  },
  {
    bus: 2,
    address: 1,
    vendor_id: "18d1",
    product_id: "4ee7",
    vendor: "Google Inc.",
    product: "Nexus/Pixel Device (charging + debug)",
    serial: "8A2X1BC4D5",
    speed_mbit: 480,
    interfaces: [iface(255, "Vendor Specific", "")],
  },
  {
    bus: 2,
    address: 2,
    vendor_id: "0403",
    product_id: "6001",
    vendor: "Future Technology Devices International, Ltd",
    product: "FT232 Serial (UART) IC",
    speed_mbit: 12,
    interfaces: [iface(255, "Vendor Specific", "ftdi_sio")],
  },
  {
    bus: 2,
    address: 3,
    vendor_id: "dead",
    product_id: "beef",
    product: "Lab instrument",
    speed_mbit: 480,
    interfaces: [iface(255, "Vendor Specific", "")],
  },
];

const hexOf = (s) => {
  let n = 0;
  for (const ch of s) n = (n * 31 + ch.charCodeAt(0)) >>> 0;
  return n.toString(16).padStart(8, "0").slice(0, 6);
};

export function createUsb(h) {
  let host, cfg, calls, holds;
  const reset = (scenario) => {
    host = HOST();
    cfg = { enabled: true, spec: "refuse", allow_isolated: false, allow: [], deny: ["dead:beef"] };
    calls = [];
    holds = [];
    // The docs picture: the web machine of `shop` has a serial adapter, and the db machine the phone (the machines of `shop` are isolated
    // from their peers, which a daemon allows a device for only when `usb.allow_isolated` is on).
    if (scenario === "docs") {
      cfg.allow_isolated = true;
      const e = h.envByName("shop");
      const web = e?.machines.find((m) => m.name === "web");
      const db = e?.machines.find((m) => m.name === "db");
      if (web) web.usb = [attachment(host[0], "person", 3600 * 3)];
      if (db) db.usb = [attachment(host[5], "person", 3600 * 26)];
    }
  };
  const id = (d) => `${d.bus}-${d.address}`;
  const attachment = (d, by, age = 0) => ({
    id: `${d.vendor_id}-${d.product_id}-${hexOf(d.serial ?? id(d))}`,
    vendor_id: d.vendor_id,
    product_id: d.product_id,
    ...(d.vendor ? { vendor: d.vendor } : {}),
    ...(d.product ? { product: d.product } : {}),
    ...(d.serial ? { serial: d.serial } : {}),
    by,
    at: ago(age),
  });
  const matches = (a, d) =>
    a.vendor_id === d.vendor_id && a.product_id === d.product_id && (!a.serial || a.serial === d.serial);

  /** Every machine that has a device matching `d`, and the instances that were told to hold it. */
  const holders = (d) => {
    const out = [];
    for (const e of h.state().environments)
      for (const m of e.machines)
        if ((m.usb ?? []).some((a) => matches(a, d))) out.push({ environment: e.name, machine: m.name });
    for (const x of holds)
      if (x.id === id(d))
        out.push(x.instance ? { instance: x.instance } : { environment: x.environment, machine: x.machine });
    return out;
  };
  const refusal = (d) => {
    if (d.interfaces.some((i) => i.class_id === 9)) return "a USB hub";
    if (d.vendor_id === "1d6b") return "a root hub of the host (Linux Foundation)";
    if (d.interfaces.some((i) => i.class_id === 3 && i.subclass_id === 1))
      return "a keyboard or mouse (a boot interface of class HID): the host's own input devices can't be told from a spare one";
    if (cfg.deny.some((p) => p === `${d.vendor_id}:${d.product_id}`))
      return "listed in usb.deny of the daemon's configuration";
    if (cfg.allow.length && !cfg.allow.some((p) => p === `${d.vendor_id}:${d.product_id}`))
      return "not listed in usb.allow of the daemon's configuration";
    return "";
  };
  const view = (d) => {
    const reason = refusal(d);
    return {
      id: id(d),
      bus: d.bus,
      address: d.address,
      vendor_id: d.vendor_id,
      product_id: d.product_id,
      ...(d.vendor ? { vendor: d.vendor } : {}),
      ...(d.product ? { product: d.product } : {}),
      ...(d.serial ? { serial: d.serial } : {}),
      speed_mbit: d.speed_mbit,
      interfaces: d.interfaces,
      attachable: !reason,
      ...(reason ? { reason } : {}),
      held_by: holders(d),
    };
  };
  const off = (res) =>
    h.apiError(res, 409, "USB devices are turned off in this daemon's configuration (usb.enabled)", {
      code: "usb_off",
    });
  const conflict = (res, code, text) => h.apiError(res, 409, text, { code });
  const note = (env, m, action, d, outcome, detail, by = "person") =>
    h.changes?.add({
      environment: env,
      kind: "usb",
      action,
      subject: [d.vendor, d.product].filter(Boolean).join(" ") || `${d.vendor_id}:${d.product_id}`,
      machines: [m],
      by,
      outcome,
      detail,
    });

  /** The state stream carries `usb` of the machine, as it carries the other things a machine has. */
  const push = (e) => h.pushEnv(e);

  async function attach(req, res, e, m) {
    const body = await h.readBody(req);
    if (!body) return h.apiError(res, 400, "The request body isn't valid JSON.");
    const fields = [];
    for (const k of Object.keys(body))
      if (!["device", "vendor_id", "product_id"].includes(k))
        fields.push({ pointer: `/${k}`, reason: "unknown field" });
    if (!/^(\d+-\d+|[0-9a-f]{4}:[0-9a-f]{4})$/.test(body.device ?? ""))
      fields.push({
        pointer: "/device",
        reason: "a bus and address such as 1-3 (as `wei usb list` shows) or ids such as 0557:2221",
      });
    for (const k of ["vendor_id", "product_id"])
      if (body[k] !== undefined && !/^[0-9a-f]{4}$/.test(body[k]))
        fields.push({ pointer: `/${k}`, reason: "four lower-case hexadecimal digits" });
    if (fields.length)
      return h.apiError(
        res,
        400,
        `invalid request: ${fields.length === 1 ? `${fields[0].pointer}: ${fields[0].reason}` : `${fields.length} problems`}`,
        { fields },
      );
    calls.push({ method: "POST", env: e.name, machine: m.name, body });
    if (!cfg.enabled) return off(res);
    if (m.state === "not_created")
      return conflict(res, "machine_not_created", `machine "${m.name}" is not created yet: run up first`);
    const byIds = body.device.includes(":");
    const found = host.filter((d) =>
      byIds ? `${d.vendor_id}:${d.product_id}` === body.device : id(d) === body.device,
    );
    if (!found.length) return h.apiError(res, 404, `the host has no USB device ${body.device}`);
    if (found.length > 1)
      return conflict(
        res,
        "usb_ambiguous",
        `${found.length} devices of the host have the ids ${body.device} (${found.map(id).join(", ")}): name one by its bus and address`,
      );
    const d = found[0];
    const subject = [d.vendor, d.product].filter(Boolean).join(" ") || `${d.vendor_id}:${d.product_id}`;
    const refuse = (code, text) => {
      note(e.name, m.name, "refused", d, "refused", text);
      return conflict(res, code, text);
    };
    if ((body.vendor_id && body.vendor_id !== d.vendor_id) || (body.product_id && body.product_id !== d.product_id))
      return conflict(
        res,
        "usb_device_changed",
        `the device at ${id(d)} is ${subject} now, not ${body.vendor_id}:${body.product_id}: it was plugged in again; look at the list again`,
      );
    const why = refusal(d);
    if (why) return refuse("usb_refused", `the device ${id(d)} (${subject}) is not attached: ${why}`);
    const iso = h.decorate(e.name, m).isolation ?? "none";
    if (iso !== "none" && !cfg.allow_isolated)
      return refuse(
        "usb_isolated",
        `machine "${m.name}" is isolated (isolation: ${iso}): a USB network adapter would give it a way out that egress does not see, so USB devices are not attached to it. Turn isolation off for this machine, or set usb.allow_isolated in the daemon's configuration`,
      );
    for (const x of holders(d)) {
      if (x.machine === m.name && x.environment === e.name)
        return refuse("usb_device_in_use", `the device ${id(d)} is already attached to machine "${m.name}"`);
      if (x.instance)
        return refuse(
          "usb_device_in_use",
          `the device ${id(d)} is passed to the Incus instance "${x.instance}", which is not a machine of wei's, and is not changed here`,
        );
      return refuse(
        "usb_device_in_use",
        `the device ${id(d)} is attached to machine "${x.machine}" of environment "${x.environment}": detach it there first (\`wei usb detach\`)`,
      );
    }
    if ((m.usb ?? []).length >= 8)
      return refuse("usb_refused", `machine "${m.name}" has 8 USB devices already, the most a machine may have`);
    const a = attachment(d, "person");
    m.usb = [...(m.usb ?? []), a];
    note(e.name, m.name, "attach", d, "ok", `${d.vendor_id}:${d.product_id}`);
    push(e);
    return h.sync(res, { ...a, present: true }, 201);
  }

  function detach(res, e, m, device) {
    calls.push({ method: "DELETE", env: e.name, machine: m.name, device });
    const found = (m.usb ?? []).filter((a) => a.id === device || `${a.vendor_id}:${a.product_id}` === device);
    if (!found.length) return h.apiError(res, 404, `machine "${m.name}" has no USB device ${device}`);
    if (found.length > 1)
      return conflict(
        res,
        "usb_ambiguous",
        `machine "${m.name}" has ${found.length} devices that match ${device}: name one by its id`,
      );
    const a = found[0];
    m.usb = m.usb.filter((x) => x !== a);
    if (!m.usb.length) delete m.usb;
    note(e.name, m.name, "detach", a, "ok", `${a.vendor_id}:${a.product_id}`);
    push(e);
    return h.sync(res, {});
  }

  async function handle(req, res, path, method) {
    if (path === "/usb" && method === "GET") {
      if (!cfg.enabled) return (off(res), true);
      return (h.sync(res, { devices: host.map(view), settings: { ...cfg, spec: cfg.spec } }), true);
    }
    const seg = path.split("/").filter(Boolean).map(decodeURIComponent);
    if (seg[0] !== "environments" || seg[2] !== "machines" || seg[4] !== "usb") return false;
    const e = h.envByName(seg[1]);
    if (!e) return (h.apiError(res, 404, `no environment "${seg[1]}"`), true);
    const m = e.machines.find((x) => x.name === seg[3]);
    if (!m) return (h.apiError(res, 404, `no machine "${seg[3]}"`), true);
    if (seg.length === 5 && method === "GET")
      return (
        h.sync(
          res,
          (m.usb ?? []).map((a) => ({ ...a, present: host.some((d) => matches(a, d)) })),
        ),
        true
      );
    if (seg.length === 5 && method === "POST") return (await attach(req, res, e, m), true);
    if (seg.length === 6 && method === "DELETE") return (detach(res, e, m, seg[5]), true);
    return false;
  }

  function control(req, res, url, body) {
    const p = url.pathname.replace("/__mock/usb", "");
    if (p === "/calls") return h.json(res, 200, { calls });
    if (p === "/scenario") {
      Object.assign(cfg, body ?? {});
      return h.json(res, 200, { ok: true });
    }
    if (p === "/plug") {
      host = body?.devices ?? HOST();
      // A device that was plugged out leaves the host; the machines keep their records, which then say it is not plugged in.
      return h.json(res, 200, { ok: true });
    }
    if (p === "/hold") {
      holds.push({ id: body.id, environment: body.environment, machine: body.machine, instance: body.instance });
      return h.json(res, 200, { ok: true });
    }
    return h.json(res, 404, { error: "no such control" });
  }

  reset();
  return { handle, control, reset };
}
