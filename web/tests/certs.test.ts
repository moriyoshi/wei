import { describe, expect, it } from "vitest";
import type { CertUpstreamRequest, EgressAuthority } from "../src/api/types";
import {
  authoritiesDown,
  authorityBanner,
  checkClientCertPem,
  checkCsrPem,
  grantProposalAnnouncement,
  grantProposalKey,
  grantWords,
  internalState,
  parseDays,
  parseGrantNames,
  proposalWords,
  checkClientKeyPem,
  CLIENT_CERT_NAME,
  clientCertRulesWords,
  checkPem,
  endingSoon,
  coverageWords,
  issuedKindWords,
  managerWords,
  parseHosts,
  parseSpki,
  trustExplanation,
  trustLabel,
  uncovered,
  uncoveredWords,
  upstreamAnnouncement,
  upstreamMachines,
  upstreamShown,
  upstreamTarget,
  waitingGrantProposals,
  waitingUpstream,
} from "../src/lib/certs";

const req = (over: Partial<CertUpstreamRequest> = {}): CertUpstreamRequest => ({
  id: "u1",
  environment: "shop",
  host: "registry.corp.example",
  port: 443,
  machines: ["web"],
  error: "x509: certificate signed by unknown authority",
  subject: "CN=Corp Root CA",
  issuer: "",
  self_signed: true,
  fingerprint: "ab".repeat(32),
  not_after: "2030-01-01T00:00:00Z",
  is_ca: true,
  certificate: "",
  attempts: 2,
  first_at: "2026-01-01T00:00:10Z",
  last_at: "2026-01-01T00:00:20Z",
  ...over,
});

describe("the certificate manager's state", () => {
  it("says each state in words, with a tone that is not colour alone", () => {
    expect(managerWords("running")).toEqual({ text: "Running", tone: "ok" });
    expect(managerWords("off").text).toBe("Off");
    expect(managerWords("stopped").text).toBe("Waiting for a running machine");
    expect(managerWords("error")).toEqual({ text: "Failed", tone: "bad" });
    expect(managerWords(undefined).text).toBe("Off");
  });

  it("says where inspection is refused, and keeps only the environments whose manager is not ready", () => {
    const a = (environment: string, state: EgressAuthority["state"], ready = false): EgressAuthority => ({
      environment,
      state,
      ready,
    });
    expect(authorityBanner(a("shop", "off"))).toBe(
      "HTTPS inspection is refused in shop: the certificate manager is off.",
    );
    expect(authorityBanner(a("shop", "stopped"))).toContain("waiting for a running machine");
    expect(authorityBanner(a("shop", "error"))).toContain("failed");
    // with the daemon serving what it holds, the banner says what still works, and that the others are refused
    const serving = authorityBanner({ ...a("shop", "error"), serving_cached: true });
    expect(serving).toContain("only for names the host already has a certificate for");
    expect(serving).toContain("the other names are refused");
    expect(authorityBanner({ ...a("shop", "error"), serving_cached: false })).toContain("is refused in shop");
    expect(
      authoritiesDown([a("b", "off"), a("a", "starting"), a("c", "running", true)]).map((x) => x.environment),
    ).toEqual(["a", "b"]);
    expect(authoritiesDown(undefined)).toEqual([]);
  });

  it("keeps a line of the issuance log in a kind that has a word", () => {
    expect(issuedKindWords("inspection").text).toBe("Leaf");
    expect(issuedKindWords("ca").text).toBe("Authority");
    expect(issuedKindWords("trust").text).toBe("Trust");
  });
});

describe("a request to trust a server's authority", () => {
  it("names the machines, the target and what the server showed", () => {
    expect(upstreamMachines(req({ machines: [] }))).toBe("A machine");
    expect(upstreamMachines(req({ machines: ["web", "db"] }))).toBe("web and db");
    expect(upstreamMachines(req({ machines: ["a", "b", "c", "d", "e"] }))).toBe("a, b and 3 more");
    expect(upstreamTarget(req())).toBe("registry.corp.example:443");
    expect(upstreamShown(req())).toBe("a self-signed authority");
    expect(upstreamShown(req({ is_ca: false }))).toBe("a self-signed certificate");
    expect(upstreamShown(req({ self_signed: false, issuer: "CN=Issuing CA" }))).toBe(
      "a certificate issued by CN=Issuing CA",
    );
  });

  it("makes the button name the one name that trust is for, and says trusting is for that name only", () => {
    expect(trustLabel(req())).toBe("Trust for registry.corp.example");
    expect(trustExplanation(req())).toContain("registry.corp.example only");
    expect(trustExplanation(req({ is_ca: false }))).toContain("this certificate");
  });

  it("does not let what a server wrote carry a control character into the page", () => {
    const r = req({ host: "evil‮.example", machines: ["w\u0007eb"] });
    expect(trustLabel(r)).not.toMatch(/[‮\u0007]/);
    expect(upstreamTarget(r)).not.toMatch(/[‮]/);
    expect(upstreamMachines(r)).not.toMatch(/\u0007/);
  });

  it("lists the oldest first, and announces with the number that waits", () => {
    const l = waitingUpstream([req({ id: "b", first_at: "2026-01-01T00:00:30Z" }), req({ id: "a" })]);
    expect(l.map((r) => r.id)).toEqual(["a", "b"]);
    expect(upstreamAnnouncement(req(), 2)).toBe(
      "Certificate request: web reached registry.corp.example:443, which showed a self-signed authority. 2 waiting.",
    );
  });
});

describe("what a person types", () => {
  it("takes names separated by spaces or commas, and refuses *, an address and a range", () => {
    expect(parseHosts("Registry.Corp.Example, *.internal.example")).toEqual({
      ok: true,
      hosts: ["registry.corp.example", "*.internal.example"],
    });
    expect(parseHosts("").ok).toBe(false);
    expect(parseHosts("*").ok).toBe(false);
    expect(parseHosts("10.0.0.1").ok).toBe(false);
    expect(parseHosts("10.0.0.0/8").ok).toBe(false);
    expect(parseHosts("[::1]").ok).toBe(false);
    expect(parseHosts("a b c d e f g h i j k l m n o p q").ok).toBe(false);
    expect(parseHosts("bad name!").ok).toBe(false);
  });

  it("takes a key hash of 64 hex digits, with colons or spaces dropped", () => {
    const hex = "0123456789abcdef".repeat(4);
    expect(parseSpki(hex)).toEqual({ ok: true, hex });
    expect(parseSpki(hex.toUpperCase().replace(/(..)/g, "$1:").slice(0, -1))).toEqual({ ok: true, hex });
    expect(parseSpki("abc").ok).toBe(false);
    expect(parseSpki(`${hex}0`).ok).toBe(false);
  });

  it("checks a pasted certificate before it is sent, and refuses a private key", () => {
    const pem = "-----BEGIN CERTIFICATE-----\nTU9DSw==\n-----END CERTIFICATE-----";
    expect(checkPem(pem)).toBeUndefined();
    expect(checkPem("")).toContain("Paste a certificate");
    expect(checkPem("-----BEGIN PRIVATE KEY-----\nxx\n-----END PRIVATE KEY-----")).toContain("private key");
    expect(checkPem("hello")).toContain("not a certificate");
    expect(checkPem(`${pem}\n${pem}`)).toBe("Paste one certificate.");
    expect(checkPem(`-----BEGIN CERTIFICATE-----\n${"A".repeat(9000)}\n-----END CERTIFICATE-----`)).toContain("8192");
  });
});

describe("the agent's account of which programs trust the CA", () => {
  it("says each state in words and counts the programs that do not", () => {
    expect(coverageWords("covered").text).toBe("Trusts it");
    expect(coverageWords("not_covered").text).toBe("Does not trust it");
    expect(coverageWords("unknown").text).toBe("Not known");
    const list = [
      { target: "system", state: "covered" as const },
      { target: "Node.js", state: "not_covered" as const },
      { target: "Java", state: "not_covered" as const },
    ];
    expect(uncovered(list)).toBe(2);
    expect(uncovered(undefined)).toBe(0);
    expect(uncoveredWords(2)).toContain("2 kinds of program");
    expect(uncoveredWords(1)).toContain("1 kind of program");
    expect(uncoveredWords(0)).toBe("");
  });
});

describe("client certificates", () => {
  const cert = "-----BEGIN CERTIFICATE-----\nTU9DSw==\n-----END CERTIFICATE-----";
  const key = "-----BEGIN PRIVATE KEY-----\nTU9DSw==\n-----END PRIVATE KEY-----";
  it("takes a chain of certificates and refuses what plainly is not one, saying which", () => {
    expect(checkClientCertPem(cert)).toBeUndefined();
    expect(checkClientCertPem(`${cert}\n${cert}\n`)).toBeUndefined();
    expect(checkClientCertPem("")).toMatch(/PEM/);
    expect(checkClientCertPem(key)).toMatch(/private key/);
    expect(checkClientCertPem("PK\u0003\u0004 binary")).toMatch(/PKCS#12/);
    expect(checkClientCertPem(Array(9).fill(cert).join("\n"))).toMatch(/At most 8/);
  });
  it("takes an unencrypted key of the three PEM kinds and refuses an encrypted one or a certificate", () => {
    expect(checkClientKeyPem(key)).toBeUndefined();
    expect(checkClientKeyPem(key.replaceAll("PRIVATE", "RSA PRIVATE"))).toBeUndefined();
    expect(checkClientKeyPem(key.replaceAll("PRIVATE", "EC PRIVATE"))).toBeUndefined();
    expect(checkClientKeyPem("")).toMatch(/PEM/);
    expect(checkClientKeyPem(key.replaceAll("PRIVATE", "ENCRYPTED PRIVATE"))).toMatch(/encrypted/);
    expect(
      checkClientKeyPem(`-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nx\n-----END RSA PRIVATE KEY-----`),
    ).toMatch(/encrypted/);
    expect(checkClientKeyPem(cert)).toMatch(/certificate/);
  });
  it("names are the daemon's names", () => {
    expect(CLIENT_CERT_NAME.test("corp-api.v2")).toBe(true);
    for (const bad of ["", "../x", "-x", "a b", "x".repeat(64)]) expect(CLIENT_CERT_NAME.test(bad)).toBe(false);
  });
  it("lists what ends soon and the rules that name a certificate", () => {
    expect(endingSoon([{ expires_soon: true }, { expires_soon: false }])).toHaveLength(1);
    expect(endingSoon(undefined)).toEqual([]);
    expect(clientCertRulesWords([{ host: "a.example" }, { host: "b.example", machine: "web" }])).toBe(
      "a.example, b.example (web)",
    );
  });
});

describe("the machines' own certificates", () => {
  it("reads the names of a grant: labels and names, never a wildcard", () => {
    expect(parseGrantNames("")).toEqual({ ok: true, names: [] });
    expect(parseGrantNames("API, admin.shop.wei.internal api")).toEqual({
      ok: true,
      names: ["api", "admin.shop.wei.internal"],
    });
    expect(parseGrantNames("*.shop.wei.internal")).toMatchObject({ ok: false });
    expect(parseGrantNames("bad name!")).toMatchObject({ ok: false });
    expect(parseGrantNames(Array.from({ length: 17 }, (_, i) => `n${i}`).join(" "))).toMatchObject({ ok: false });
  });

  it("says what a grant covers, with the machine's own name first", () => {
    expect(
      grantWords({
        own: "web.shop.wei.internal",
        names: ["api.shop.wei.internal"],
      }),
    ).toBe("web.shop.wei.internal, api.shop.wei.internal");
    expect(grantWords({ names: [] })).toContain("not a plain DNS label");
  });

  it("words a proposal and the state of a certificate", () => {
    expect(proposalWords({ names: [] })).toBe("certificates for its own names");
    expect(proposalWords({ names: ["api"] })).toBe("certificates for its own names and api");
    const now = Date.parse("2026-12-27T00:00:00Z");
    const c = { revoked: false, not_after: "2026-12-30T00:00:00Z" };
    expect(internalState(c, now)).toEqual({ text: "Live", tone: "ok" });
    expect(internalState({ ...c, not_after: "2026-12-27T20:00:00Z" }, now).text).toBe("Ends soon");
    expect(internalState({ ...c, not_after: "2026-12-26T00:00:00Z" }, now).text).toBe("Ended");
    expect(internalState({ ...c, revoked: true }, now)).toEqual({
      text: "Revoked",
      tone: "bad",
    });
    expect(issuedKindWords("internal").text).toBe("Machine");
    expect(issuedKindWords("grant").text).toBe("Grant");
  });

  it("reads the days of the policy: a whole number from 1 to 90", () => {
    expect(parseDays("7")).toEqual({ ok: true, days: 7 });
    for (const bad of ["0", "91", "1.5", "", "-2", "abc"]) expect(parseDays(bad)).toMatchObject({ ok: false });
  });

  it("refuses a key where a certificate request goes, and takes no request at all", () => {
    expect(checkCsrPem("")).toBeUndefined();
    expect(checkCsrPem("-----BEGIN PRIVATE KEY-----\nAA\n-----END PRIVATE KEY-----")).toContain("private key");
    expect(checkCsrPem("-----BEGIN CERTIFICATE-----\nAA\n-----END CERTIFICATE-----")).toContain(
      "not a certificate request",
    );
    expect(checkCsrPem("-----BEGIN CERTIFICATE REQUEST-----\nAA\n-----END CERTIFICATE REQUEST-----")).toBeUndefined();
  });

  it("keeps the requests that wait for the tray: not the declined ones, and says what was asked", () => {
    const l = [
      { machine: "web", names: ["api"], state: "pending" as const },
      { machine: "db", names: [], state: "declined" as const },
    ];
    expect(waitingGrantProposals(l).map((x) => x.machine)).toEqual(["web"]);
    expect(waitingGrantProposals(undefined)).toEqual([]);
    expect(grantProposalKey("shop", "web")).toBe("cert-grant:shop/web");
    expect(grantProposalAnnouncement("shop", l[0]!, 1)).toBe(
      "The Vagrantfile of web in shop asks for certificates for its own names and api, and waits for you.",
    );
    expect(grantProposalAnnouncement("shop", l[0]!, 3)).toContain("3 requests are waiting.");
  });
});
