import { describe, expect, it } from "vitest";
import type { EgressOverview } from "../src/api/types";
import {
  addedBox,
  addedToast,
  allowProblems,
  checkLaunch,
  defaultVia,
  effectiveVia,
  launchBlocker,
  launchBody,
  networkChoices,
  NO_NETWORK,
  OPEN_PEERS_WARNING,
  suggestName,
  type LaunchForm,
  type NetworkForm,
} from "../src/lib/launch";

const form = (o: Partial<LaunchForm> = {}): LaunchForm => ({
  name: "web",
  cpus: "",
  memory: "",
  disk: "",
  ports: [],
  ...o,
});
const NAME = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$/;

describe("suggestName", () => {
  it("drops the remote and joins the rest", () => {
    expect(suggestName("images:debian/13/cloud", [])).toBe("debian-13-cloud");
    expect(suggestName("team/static-site", [])).toBe("team-static-site");
  });
  it("counts up until the name is free", () => {
    expect(suggestName("images:alpine", ["alpine", "alpine-2"])).toBe("alpine-3");
  });
  it("always gives a valid name, whatever the box is called", () => {
    for (const box of [
      "x".repeat(255),
      "///",
      "@@@",
      "a b#c",
      "provision-tmp-x",
      "-lead",
      "images:" + "seg/".repeat(40),
    ]) {
      const n = suggestName(box, []);
      expect(n, box).toMatch(NAME);
    }
    expect(suggestName("x".repeat(255), ["x".repeat(50)])).toMatch(NAME);
  });
});

describe("checkLaunch", () => {
  it("accepts a plain name", () => {
    expect(checkLaunch(form(), [])).toEqual({});
  });
  it("checks the name against the contract and existing environments", () => {
    expect(checkLaunch(form({ name: "" }), [])["/name"]).toBeTruthy();
    expect(checkLaunch(form({ name: "a b" }), [])["/name"]).toBeTruthy();
    expect(checkLaunch(form({ name: "x".repeat(64) }), [])["/name"]).toBeTruthy();
    // The prefix is reserved for snapshots only; the daemon accepts it as an environment name.
    expect(checkLaunch(form({ name: "provision-tmp-a" }), [])["/name"]).toBeUndefined();
    expect(checkLaunch(form({ name: "web" }), [{ name: "web" }])["/name"]).toContain("already exists");
  });
  it("checks the sizes", () => {
    const e = checkLaunch(form({ cpus: "0", memory: "63", disk: "1.5" }), []);
    expect(Object.keys(e).sort()).toEqual(["/cpus", "/disk_gib", "/memory_mib"]);
    expect(checkLaunch(form({ cpus: "1", memory: "64", disk: "1" }), [])).toEqual({});
  });
  it("checks every port and repeated host ports", () => {
    const e = checkLaunch(
      form({
        ports: [
          { guest: "80", host: "8080", protocol: "tcp" },
          { guest: "0", host: "70000", protocol: "tcp" },
          { guest: "81", host: "8080", protocol: "tcp" },
          { guest: "53", host: "8080", protocol: "udp" },
        ],
      }),
      [],
    );
    expect(Object.keys(e).sort()).toEqual([
      "/forwarded_ports/1/guest",
      "/forwarded_ports/1/host",
      "/forwarded_ports/2/host",
    ]);
  });
});

describe("launchBody", () => {
  it("leaves out what wasn't set", () => {
    expect(launchBody(form({ name: " web " }), false)).toEqual({ name: "web" });
  });
  it("sends numbers and ports, with udp only for containers", () => {
    const f = form({
      cpus: "2",
      memory: "512",
      disk: "10",
      ports: [
        { guest: "80", host: "8080", protocol: "tcp" },
        { guest: "53", host: "5353", protocol: "udp" },
      ],
    });
    expect(launchBody(f, false)).toEqual({
      name: "web",
      cpus: 2,
      memory_mib: 512,
      disk_gib: 10,
      forwarded_ports: [
        { type: "forwarded_port", guest: 80, host: 8080 },
        { type: "forwarded_port", guest: 53, host: 5353, protocol: "udp" },
      ],
    });
    expect(launchBody(f, true).forwarded_ports![1]).toEqual({
      type: "forwarded_port",
      guest: 53,
      host: 5353,
    });
  });
  it("sends forward_agent only when it was asked for", () => {
    expect(launchBody(form(), false).forward_agent).toBeUndefined();
    expect(launchBody(form({ forwardAgent: false }), false)).not.toHaveProperty("forward_agent");
    expect(launchBody(form({ forwardAgent: true }), false).forward_agent).toBe(true);
  });
});

describe("launchBlocker", () => {
  const server = (vm: boolean, ready = true) =>
    ({
      features: { vm, incusos_api: false },
      host: { incus_ready: ready },
    }) as never;
  it("blocks a VM box on a host without VMs, with the reason", () => {
    expect(launchBlocker({ type: "vm" }, server(false))).toContain("virtual machines");
    expect(launchBlocker({ type: "container" }, server(false))).toBeUndefined();
    expect(launchBlocker({ type: "vm" }, server(true))).toBeUndefined();
  });
  it("waits for Incus", () => {
    expect(launchBlocker({ type: "container" }, server(true, false))).toContain("Incus");
  });
  it("refuses the image of a plugin, naming the plugin, and no other box", () => {
    const images = new Map([["gossip-image", "gossip"]]);
    const box = (entry: string) => ({
      type: "container" as const,
      catalog: { entry },
    });
    expect(launchBlocker(box("gossip-image"), server(true), images)).toContain("plugin gossip");
    expect(launchBlocker(box("postgres"), server(true), images)).toBeUndefined();
    expect(launchBlocker({ type: "container" }, server(true), images)).toBeUndefined();
    expect(launchBlocker(box("gossip-image"), server(true))).toBeUndefined();
  });
});

describe("the network of a launch", () => {
  const net = (o: Partial<NetworkForm> = {}): NetworkForm => ({
    ...NO_NETWORK,
    ...o,
  });
  const overview = (
    o: Partial<EgressOverview["settings"]> = {},
    rest: Partial<EgressOverview> = {},
  ): EgressOverview => ({
    enabled: true,
    helper: { state: "ok" },
    settings: {
      force_isolation: "none",
      allow_open_peers: true,
      allow_via: ["proxy", "transparent"],
      ask: true,
      hold_seconds: 120,
      once_seconds: 300,
      inspect_wait_seconds: 30,
      spec_rules: "honor",
      cap_set: false,
      ...o,
    },
    pending: [],
    authorities: [],
    upstream_requests: [],
    rules_revision: 0,
    ...rest,
  });

  it("sends nothing about the network for a machine that is not isolated", () => {
    expect(launchBody(form({ network: net() }), false).egress).toBeUndefined();
    expect(launchBody(form({ network: net({ via: "proxy", allow: "a.example" }) }), false).egress).toBeUndefined();
    expect(launchBody(form(), false).egress).toBeUndefined();
  });
  it("sends the peers' network only when it is not the default, and only for peers", () => {
    const egress = (n: Partial<NetworkForm>) => launchBody(form({ network: net(n) }), false).egress;
    expect(egress({ isolation: "peers" })).toEqual({ isolation: "peers" });
    expect(egress({ isolation: "peers", peerNetwork: "filtered" })).toEqual({
      isolation: "peers",
    });
    expect(egress({ isolation: "peers", peerNetwork: "open" })).toEqual({
      isolation: "peers",
      peer_network: "open",
    });
    expect(egress({ isolation: "peers", peerNetwork: "routed" })).toEqual({
      isolation: "peers",
      peer_network: "routed",
    });
    expect(egress({ isolation: "alone", peerNetwork: "routed" })).toEqual({
      isolation: "alone",
    });
    // alone has no network of peers: what was chosen under peers is not carried over
    expect(egress({ isolation: "alone", peerNetwork: "open" })).toEqual({
      isolation: "alone",
    });
    expect(launchBody(form({ network: net({ peerNetwork: "open" }) }), false).egress).toBeUndefined();
  });
  it("offers open peers unless the daemon forbids them (egress.allow_open_peers), and says why", () => {
    expect(networkChoices(overview(), "peers").open).toBeUndefined();
    expect(networkChoices(undefined, "peers").open).toBeUndefined();
    expect(networkChoices(overview({ allow_open_peers: false }), "peers").open).toContain("egress.allow_open_peers");
  });
  it("the warning of open peers names the redirection of traffic, not only of names", () => {
    expect(OPEN_PEERS_WARNING).toContain("redirect the other machines' network traffic, not only their DNS");
    expect(OPEN_PEERS_WARNING).toContain("DHCP");
  });
  it("sends the speed limit in bytes, and refuses what the contract refuses, naming the field", () => {
    expect(launchBody(form({ network: net({ isolation: "alone", rate: "256" }) }), false).egress).toEqual({
      isolation: "alone",
      bytes_per_second: 262144,
    });
    expect(launchBody(form({ network: net({ isolation: "alone" }) }), false).egress).toEqual({ isolation: "alone" });
    const bad = (n: Partial<NetworkForm>) =>
      checkLaunch(form({ network: net({ isolation: "peers", ...n }) }), [])["/egress/bytes_per_second"];
    expect(bad({ rate: "256" })).toBeUndefined();
    expect(bad({ rate: "0" })).toMatch(/whole number of KiB/);
    expect(bad({ rate: "1.5" })).toMatch(/whole number of KiB/);
    expect(bad({ rate: "fast" })).toMatch(/whole number of KiB/);
    expect(bad({ rate: "1073741825" })).toMatch(/1,073,741,824/);
    expect(bad({ rate: "5", via: "none" })).toMatch(/nothing to limit/);
  });
  it("sends the isolation, and leaves the default way out to the daemon", () => {
    expect(launchBody(form({ network: net({ isolation: "peers" }) }), false).egress).toEqual({ isolation: "peers" });
    expect(launchBody(form({ network: net({ isolation: "peers", via: "transparent" }) }), false).egress).toEqual({
      isolation: "peers",
    });
    expect(launchBody(form({ network: net({ isolation: "alone", via: "proxy" }) }), false).egress).toEqual({
      isolation: "alone",
    });
    expect(launchBody(form({ network: net({ isolation: "peers", via: "proxy" }) }), false).egress).toEqual({
      isolation: "peers",
      via: "proxy",
    });
    expect(launchBody(form({ network: net({ isolation: "alone", via: "none" }) }), false).egress).toEqual({
      isolation: "alone",
      via: "none",
    });
  });
  it("sends the destinations, one rule on each line, and ask only when it is off", () => {
    const body = launchBody(
      form({
        network: net({
          isolation: "alone",
          allow: "archive.ubuntu.com:80,443\n\n# no\nudp://pool.ntp.org:123",
          ask: false,
        }),
      }),
      false,
    );
    expect(body.egress).toEqual({
      isolation: "alone",
      ask: false,
      allow: [
        { host: "archive.ubuntu.com", ports: [80, 443] },
        { host: "pool.ntp.org", proto: "udp", ports: [123] },
      ],
    });
  });
  it("follows the isolation for the way out until a person chooses", () => {
    expect(effectiveVia(net({ isolation: "peers" }))).toBe("transparent");
    expect(effectiveVia(net({ isolation: "alone" }))).toBe("proxy");
    expect(effectiveVia(net({ isolation: "alone", via: "none" }))).toBe("none");
    expect(effectiveVia(net())).toBeUndefined();
    expect(defaultVia("none")).toBeUndefined();
  });
  it("points at the destinations that are wrong, and at the choices that can't go together", () => {
    const e = checkLaunch(
      form({
        network: net({ isolation: "peers", allow: "ok.example\nbad host" }),
      }),
      [],
    );
    expect(e["/egress/allow"]).toMatch(/Line 2/);
    expect(
      checkLaunch(form({ network: net({ isolation: "alone", via: "transparent" }) }), [])["/egress/via"],
    ).toBeTruthy();
    expect(
      checkLaunch(
        form({
          network: net({ isolation: "alone", via: "none", allow: "a.example" }),
        }),
        [],
      )["/egress/allow"],
    ).toBeTruthy();
    // a machine that is not isolated has nothing to check
    expect(checkLaunch(form({ network: net({ allow: "bad host", via: "transparent" }) }), [])).toEqual({});
  });
  it("turns off what the daemon does not allow, with its reason", () => {
    const c = networkChoices(overview({ force_isolation: "peers" }), "peers");
    expect(c.isolation.none).toMatch(/at least as peers/);
    expect(c.isolation.peers).toBeUndefined();
    expect(c.isolation.alone).toBeUndefined();
    expect(c.forced).toBe("peers");
    expect(networkChoices(overview({ allow_via: ["proxy"] }), "peers").via.transparent).toMatch(/allow_via/);
    expect(
      networkChoices(overview({}, { helper: { state: "absent", message: "nft_nat is missing" } }), "peers").via
        .transparent,
    ).toMatch(/nft_nat is missing/);
    expect(networkChoices(overview(), "alone").via.transparent).toMatch(/network card/);
    expect(networkChoices(overview(), "alone").via.proxy).toBeUndefined();
    const off = networkChoices(overview({}, { enabled: false }), "peers");
    expect(off.via.proxy).toMatch(/turned off/);
    expect(off.via.none).toBeUndefined();
    // before the overview arrives nothing is turned off
    expect(networkChoices(undefined, "peers").via).toEqual({
      proxy: undefined,
      transparent: undefined,
      none: undefined,
    });
  });
  it("puts the daemon's errors on the lines of the text", () => {
    const fields = [
      { pointer: "/egress/allow/1/host", reason: "10.0.0.1 is private" },
      { pointer: "/egress/allow", reason: "at most 200 rules" },
      { pointer: "/name", reason: "required" },
    ];
    expect(allowProblems(fields, [2, 5])).toEqual(["Line 5: 10.0.0.1 is private", "at most 200 rules"]);
  });
});

describe("addedBox", () => {
  const box = (id: string, name: string, added_at: string, type = "container", version?: string) =>
    ({ id, name, type, version, added_at, size_bytes: 1 }) as never;
  const list = [
    box("a", "images:alpine/3.20", "2026-12-01T10:00:00Z"),
    box("b", "images:debian/13", "2026-12-02T10:00:00Z", "container", "13"),
    box("c", "images:alpine/3.20", "2026-12-03T10:00:00Z", "vm"),
  ];
  it("finds the box of the name that was asked for, not the newest", () => {
    expect(addedBox(list, { name: "images:alpine/3.20" })?.id).toBe("a");
    expect(addedBox(list, { name: "images:alpine/3.20", type: "vm" })?.id).toBe("c");
    expect(addedBox(list, { name: "images:debian/13", version: "13" })?.id).toBe("b");
  });
  it("falls back to the newest box when nothing says which was added", () => {
    expect(addedBox(list)?.id).toBe("c");
    expect(addedBox(list, { name: "images:other" })?.id).toBe("c");
    expect(addedBox([])).toBeUndefined();
  });
});

describe("addedToast", () => {
  const b = { id: "abc" } as never;
  it("offers a machine from an ordinary box", () => {
    expect(addedToast(b, undefined)).toMatchObject({
      href: "/boxes/abc",
      linkLabel: "Launch a machine",
    });
    expect(addedToast(undefined, undefined).href).toBe("/boxes");
  });
  it("names the plugin and offers the box, not a machine, for the image of a plugin", () => {
    const t = addedToast(b, "it is the image of the plugin gossip, not a box for machines.", "gossip");
    expect(t.linkLabel).toBe("View the box");
    expect(t.text).toContain("plugin gossip");
    expect(t.href).toBe("/boxes/abc");
  });
  it("offers the box, not a machine, where Launch is blocked for another reason", () => {
    expect(addedToast(b, "Incus isn't ready yet.").linkLabel).toBe("View the box");
  });
});
