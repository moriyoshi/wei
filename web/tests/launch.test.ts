import { describe, expect, it } from "vitest";
import { checkLaunch, launchBlocker, launchBody, suggestName, type LaunchForm } from "../src/lib/launch";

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
    expect(launchBody(f, true).forwarded_ports![1]).toEqual({ type: "forwarded_port", guest: 53, host: 5353 });
  });
});

describe("launchBlocker", () => {
  const server = (vm: boolean, ready = true) =>
    ({ features: { vm, incusos_api: false }, host: { incus_ready: ready } }) as never;
  it("blocks a VM box on a host without VMs, with the reason", () => {
    expect(launchBlocker({ type: "vm" }, server(false))).toContain("virtual machines");
    expect(launchBlocker({ type: "container" }, server(false))).toBeUndefined();
    expect(launchBlocker({ type: "vm" }, server(true))).toBeUndefined();
  });
  it("waits for Incus", () => {
    expect(launchBlocker({ type: "container" }, server(true, false))).toContain("Incus");
  });
});
