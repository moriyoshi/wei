import { describe, expect, it } from "vitest";
import { portLink } from "../src/lib/ports";
import type { MachinePort } from "../src/api/types";

const p = (o: Partial<MachinePort>): MachinePort => ({
  guest: 80,
  host: 8080,
  host_ip: "127.0.0.1",
  protocol: "tcp",
  requested_host: 8080,
  corrected: false,
  ...o,
});

describe("portLink", () => {
  it("links tcp ports to the reported host over http", () => {
    expect(portLink(p({}))).toBe("http://127.0.0.1:8080/");
  });
  it("uses https for 443 and 8443", () => {
    expect(portLink(p({ guest: 443, host: 9443 }))).toBe("https://127.0.0.1:9443/");
    expect(portLink(p({ host: 8443 }))).toBe("https://127.0.0.1:8443/");
  });
  it("does not link udp", () => {
    expect(portLink(p({ protocol: "udp" }))).toBeUndefined();
  });
  it("uses the page host for wildcard addresses", () => {
    expect(portLink(p({ host_ip: "0.0.0.0" }), "localhost")).toBe("http://localhost:8080/");
  });
  it("brackets IPv6", () => {
    expect(portLink(p({ host_ip: "::1" }))).toBe("http://[::1]:8080/");
  });
  it("refuses anything that isn't a plain host", () => {
    for (const bad of ["javascript:alert(1)//", "evil.example/../x", "a b", "x@y", "http://x", "-x", "x#y", "[::1]"]) {
      expect(portLink(p({ host_ip: bad })), bad).toBeUndefined();
    }
  });
});

describe("well-known non-HTTP ports", () => {
  it.each([22, 3306, 5432, 6379, 27017, 25, 1433, 11211])("gives guest port %i no browser link", (guest) => {
    expect(portLink(p({ guest, host: 18000 }))).toBeUndefined();
  });
  it("also checks the host port, since a forward can move a service", () => {
    expect(portLink(p({ guest: 8080, host: 5432 }))).toBeUndefined();
  });
  it("keeps links for web-like ports", () => {
    expect(portLink(p({ guest: 8080, host: 18080 }))).toBe("http://127.0.0.1:18080/");
    expect(portLink(p({ guest: 9200, host: 9200 }))).toBe("http://127.0.0.1:9200/");
  });
});
