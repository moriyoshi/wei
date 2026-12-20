import { describe, expect, it } from "vitest";
import type { EgressPending } from "../src/api/types";
import {
  alwaysChoices,
  announcement,
  attemptsText,
  caFileName,
  certCaFileName,
  checkCredentialDrafts,
  checkHeaderName,
  checkHeaderValue,
  checkRuleOptions,
  countdown,
  credentialsRequest,
  groupFingerprint,
  inspectionWords,
  isolatedMachines,
  resolverWords,
  displacedWords,
  isolationChips,
  personRules,
  rateWords,
  dnsGateWords,
  ruleDestination,
  ruleRequest,
  ruleRequests,
  splitList,
  decisionBody,
  hasUnicodeForm,
  logMatches,
  middleTruncate,
  notificationText,
  onceWords,
  parseAllowLines,
  parseDestination,
  plain,
  recentLog,
  rulePorts,
  ruleWhy,
  sentence,
  standingNote,
  stripCount,
  targetText,
  titleWithCount,
  trayCards,
  waiting,
  whoAsked,
  type RuleOptions,
} from "../src/lib/egress";

const pending = (o: Partial<EgressPending> = {}): EgressPending => ({
  id: "q1",
  environment: "shop",
  machines: ["web"],
  destination: "archive.ubuntu.com",
  port: 443,
  proto: "tcp",
  via: "proxy",
  state: "waiting",
  attempts: 1,
  first_at: "2026-12-22T10:00:00Z",
  last_at: "2026-12-22T10:00:00Z",
  expires_at: "2026-12-22T10:02:00Z",
  suggestions: [
    {
      host: "archive.ubuntu.com",
      ports: [443],
      label: "archive.ubuntu.com port 443",
    },
    {
      host: "archive.ubuntu.com",
      ports: [],
      label: "archive.ubuntu.com, any port",
    },
    { host: "**.ubuntu.com", ports: [], label: "Any name under ubuntu.com" },
  ],
  ...o,
});

describe("text from a machine", () => {
  it("takes out controls and the characters that reorder text", () => {
    expect(plain("a\u0000b\u001b[31mc")).toBe("a�b�[31mc");
    expect(plain("evil‮gpj.exe")).toBe("evil�gpj.exe");
    expect(plain("a b​c")).toBe("a�b�c");
    expect(plain(undefined)).toBe("");
    expect(plain("<img src=x onerror=alert(1)>")).toBe("<img src=x onerror=alert(1)>"); // it is text; the page does not read it as markup
  });
  it("shortens in the middle and keeps both ends", () => {
    const long = `${"a".repeat(30)}.middle.${"b".repeat(30)}.example.com`;
    const t = middleTruncate(long, 40);
    expect([...t]).toHaveLength(40);
    expect(t.startsWith("aaaa")).toBe(true);
    expect(t.endsWith("example.com")).toBe(true);
    expect(t).toContain("…");
    expect(middleTruncate("short.example", 40)).toBe("short.example");
  });
});

describe("a question", () => {
  it("lists only what waits, the oldest first", () => {
    const l = waiting([
      pending({ id: "b", first_at: "2026-12-22T10:00:05Z" }),
      pending({ id: "x", state: "expired" }),
      pending({ id: "a", first_at: "2026-12-22T10:00:01Z" }),
    ]);
    expect(l.map((p) => p.id)).toEqual(["a", "b"]);
    expect(waiting(undefined)).toEqual([]);
  });
  it("names who asked", () => {
    expect(whoAsked({ machines: ["web"] })).toBe("web");
    expect(whoAsked({ machines: ["web", "db"] })).toBe("web and db");
    expect(whoAsked({ machines: ["a", "b", "c"] })).toBe("a, b and c");
    expect(whoAsked({ machines: ["a", "b", "c", "d", "e"] })).toBe("a, b and 3 more");
  });
  it("says what was asked for, for a connection and for a lookup", () => {
    expect(targetText(pending())).toBe("archive.ubuntu.com:443");
    expect(targetText(pending({ destination: "2001:db8::1" }))).toBe("[2001:db8::1]:443");
    expect(targetText(pending({ kind: "dns", port: 0 }))).toBe("archive.ubuntu.com");
    expect(sentence(pending({ kind: "dns", port: 0 })).verb).toBe("wants to look up");
    expect(sentence(pending({ machines: ["a", "b"] })).verb).toBe("want to reach");
  });
  it("announces one line for a screen reader", () => {
    expect(announcement(pending(), 2)).toBe("Network request: web wants archive.ubuntu.com port 443. 2 waiting.");
    expect(announcement(pending({ kind: "dns", port: 0 }), 1)).toBe(
      "Network request: web wants to look up archive.ubuntu.com. 1 waiting.",
    );
  });
  it("counts down in text, and says when the wait is over", () => {
    const exp = "2026-12-22T10:02:00Z";
    expect(countdown(exp, Date.parse("2026-12-22T10:00:12Z"))).toEqual({
      text: "waits 1:48 more",
      over: false,
    });
    expect(countdown(exp, Date.parse("2026-12-22T10:01:59.2Z")).text).toBe("waits 0:01 more");
    expect(countdown(exp, Date.parse("2026-12-22T10:02:00Z"))).toEqual({
      text: "the wait is over",
      over: true,
    });
    expect(countdown("not a date", 0)).toEqual({ text: "", over: false });
  });
  it("counts attempts and how long ago the first was", () => {
    const now = Date.parse("2026-12-22T10:00:12Z");
    expect(attemptsText(pending({ attempts: 3 }), now)).toBe("3 attempts, first 12 s ago");
    expect(attemptsText(pending({ attempts: 1 }), now + 5 * 60_000)).toBe("1 attempt, first 5 min ago");
  });
  it("says how long allow once lasts", () => {
    expect(onceWords(300)).toBe("5 minutes");
    expect(onceWords(60)).toBe("1 minute");
    expect(onceWords(90)).toBe("90 seconds");
    expect(onceWords(3600)).toBe("1 hour");
    expect(onceWords(7200)).toBe("2 hours");
  });
  it("points out a name that has a Unicode form", () => {
    expect(hasUnicodeForm(pending({ destination: "xn--pypl-qpb.com", unicode: "pаypal.com" }))).toBe(true);
    expect(hasUnicodeForm(pending())).toBe(false);
  });
});

describe("the answers", () => {
  it("makes each button's request", () => {
    const p = pending();
    expect(decisionBody(p, { kind: "once" })).toEqual({
      decision: "allow",
      scope: "once",
    });
    expect(decisionBody(p, { kind: "always" })).toEqual({
      decision: "allow",
      scope: "environment",
    });
    expect(decisionBody(p, { kind: "machine" })).toEqual({
      decision: "allow",
      scope: "machine",
    });
    expect(decisionBody(p, { kind: "deny" })).toEqual({
      decision: "deny",
      scope: "once",
    });
    expect(decisionBody(p, { kind: "deny-always" })).toEqual({
      decision: "deny",
      scope: "environment",
    });
  });
  it("sends the suggestion as the rule, with the protocol only when it is not tcp", () => {
    expect(decisionBody(pending(), { kind: "suggestion", index: 2 })).toEqual({
      decision: "allow",
      scope: "environment",
      rule: { host: "**.ubuntu.com" },
    });
    expect(decisionBody(pending(), { kind: "suggestion", index: 0 }).rule).toEqual({
      host: "archive.ubuntu.com",
      ports: [443],
    });
    expect(decisionBody(pending({ proto: "udp" }), { kind: "suggestion", index: 0 }).rule).toEqual({
      host: "archive.ubuntu.com",
      ports: [443],
      proto: "udp",
    });
    // a suggestion that is not there falls back to the question's own destination
    expect(
      decisionBody(pending({ suggestions: [] }), {
        kind: "suggestion",
        index: 0,
      }),
    ).toEqual({
      decision: "allow",
      scope: "environment",
    });
  });
  it("offers the suggestions in the daemon's words, then one machine", () => {
    const c = alwaysChoices(pending());
    expect(c.map((x) => x.label)).toEqual([
      "archive.ubuntu.com port 443",
      "archive.ubuntu.com, any port",
      "Any name under ubuntu.com",
      "Only web",
    ]);
    expect(c.at(-1)?.disabled).toBeFalsy();
  });
  it("offers one 'Only <machine>' for each machine that asked, and names it in the request", () => {
    const two = pending({ machines: ["web", "db"] });
    const c = alwaysChoices(two);
    expect(c.slice(-2).map((x) => x.label)).toEqual(["Only web", "Only db"]);
    expect(c.some((x) => x.disabled)).toBe(false);
    expect(decisionBody(two, c.at(-1)!.choice)).toEqual({
      decision: "allow",
      scope: "machine",
      machine: "db",
    });
    // one machine asked: it needs no name
    expect(decisionBody(pending(), alwaysChoices(pending()).at(-1)!.choice)).toEqual({
      decision: "allow",
      scope: "machine",
    });
  });
  it("says what the other window decided", () => {
    expect(standingNote({ decision: "deny", scope: "environment" })).toBe("Already denied always in another window");
    expect(standingNote({ decision: "allow", scope: "once" })).toBe("Already allowed once in another window");
    expect(standingNote({ decision: "allow", scope: "machine" })).toBe(
      "Already allowed for one machine in another window",
    );
    expect(standingNote(undefined)).toBe("Already decided in another window");
    expect(standingNote({})).toBe("Already decided in another window");
  });
});

describe("the tray's cards", () => {
  it("drops what this window answered, and keeps what is saying why it went", () => {
    const a = pending({ id: "a", first_at: "2026-12-22T10:00:01Z" });
    const b = pending({ id: "b", first_at: "2026-12-22T10:00:02Z" });
    const c = pending({ id: "c", first_at: "2026-12-22T10:00:03Z" });
    expect(trayCards([a, b, c], new Set(["b"]), []).map((x) => x.pending.id)).toEqual(["a", "c"]);
    const cards = trayCards([a, c], new Set(), [{ pending: b, note: "Already decided in another window" }]);
    expect(cards.map((x) => x.pending.id)).toEqual(["a", "b", "c"]);
    expect(cards[1]!.note).toBe("Already decided in another window");
    // a card that lingers is not shown twice when the list still has it
    expect(trayCards([a, b], new Set(), [{ pending: b, note: "x" }]).filter((x) => x.pending.id === "b")).toHaveLength(
      1,
    );
  });
});

describe("the page's title", () => {
  it("puts the count in front and takes it off", () => {
    expect(titleWithCount("Overview - wei", 2)).toBe("(2) Overview - wei");
    expect(titleWithCount("(2) Overview - wei", 3)).toBe("(3) Overview - wei");
    expect(titleWithCount("(2) Overview - wei", 0)).toBe("Overview - wei");
    expect(stripCount("(12) x")).toBe("x");
    expect(stripCount("(a) x")).toBe("(a) x");
  });
});

describe("notifications", () => {
  it("name the machine and the destination as short plain text, and nothing else", () => {
    const n = notificationText(
      pending({
        destination: `${"x".repeat(200)}.example`,
        program: { name: "<b>curl</b>" },
        machines: ["web"],
      }),
    );
    expect(n.body.length).toBeLessThan(140);
    expect(n.body).not.toContain("curl");
    expect(n.body.startsWith("web wants to reach ")).toBe(true);
  });
});

describe("a destination", () => {
  it("takes apart the Vagrantfile's grammar", () => {
    expect(parseDestination("archive.ubuntu.com")).toEqual({
      ok: true,
      rule: { host: "archive.ubuntu.com" },
    });
    expect(parseDestination("archive.ubuntu.com:80,443")).toEqual({
      ok: true,
      rule: { host: "archive.ubuntu.com", ports: [80, 443] },
    });
    expect(parseDestination("udp://pool.ntp.org:123")).toEqual({
      ok: true,
      rule: { host: "pool.ntp.org", proto: "udp", ports: [123] },
    });
    expect(parseDestination("*.ubuntu.com:443")).toEqual({
      ok: true,
      rule: { host: "*.ubuntu.com", ports: [443] },
    });
    expect(parseDestination("104.16.0.0/13:443")).toEqual({
      ok: true,
      rule: { host: "104.16.0.0/13", ports: [443] },
    });
    expect(parseDestination("[2001:db8::1]:443")).toEqual({
      ok: true,
      rule: { host: "2001:db8::1", ports: [443] },
    });
    expect(parseDestination("2001:db8::/32")).toEqual({
      ok: true,
      rule: { host: "2001:db8::/32" },
    });
    expect(parseDestination("*")).toEqual({ ok: true, rule: { host: "*" } });
  });
  it("takes `:*` as any port, and `*.` as one label and `**.` as any depth", () => {
    // any port is no port: the rule has `ports: []`, which is what the API means by every port
    expect(parseDestination("archive.ubuntu.com:*")).toEqual({
      ok: true,
      rule: { host: "archive.ubuntu.com" },
    });
    expect(parseDestination("*:*")).toEqual({ ok: true, rule: { host: "*" } });
    expect(parseDestination("**.ubuntu.com:*")).toEqual({
      ok: true,
      rule: { host: "**.ubuntu.com" },
    });
    expect(parseDestination("*.ubuntu.com:443")).toEqual({
      ok: true,
      rule: { host: "*.ubuntu.com", ports: [443] },
    });
    expect(parseDestination("**.ubuntu.com:443,80")).toEqual({
      ok: true,
      rule: { host: "**.ubuntu.com", ports: [443, 80] },
    });
    expect(parseDestination("udp://**.ntp.example:*")).toEqual({
      ok: true,
      rule: { host: "**.ntp.example", proto: "udp" },
    });
    expect(parseDestination("[2001:db8::1]:*")).toEqual({
      ok: true,
      rule: { host: "2001:db8::1" },
    });
    expect(parseDestination("10.0.0.0/8:*")).toEqual({
      ok: true,
      rule: { host: "10.0.0.0/8" },
    });
    // `*` among ports, or anywhere in a host but the whole of it and the first label, is plainly wrong
    for (const bad of [
      "host:*,80",
      "host:80,*",
      "host:**",
      "a*.example.com",
      "*x.example.com",
      "x.*.example.com",
      "***.example.com",
      "**",
      "**.",
      "*.",
      "**.*.example.com",
      "**x.example.com",
    ])
      expect(parseDestination(bad).ok, JSON.stringify(bad)).toBe(false);
    expect(parseDestination("a*.example.com")).toMatchObject({
      ok: false,
      error: expect.stringContaining("**.name"),
    });
  });
  it("says what is plainly wrong", () => {
    for (const bad of [
      "",
      "   ",
      "a b",
      "host:",
      "host:0",
      "host:70000",
      "host:80,,81",
      "host:eighty",
      "[::1",
      "https://x",
      ":443",
    ])
      expect(parseDestination(bad).ok, JSON.stringify(bad)).toBe(false);
    expect(parseDestination(`${"a".repeat(301)}.com`).ok).toBe(false);
  });
  it("reads a list, a line at a time, with the line of each", () => {
    const r = parseAllowLines("# the OS\narchive.ubuntu.com:80\n\n  *.npmjs.org:443  \nbad host\nhost:99999\n");
    expect(r.rules).toEqual([
      { host: "archive.ubuntu.com", ports: [80] },
      { host: "*.npmjs.org", ports: [443] },
    ]);
    expect(r.lines).toEqual([2, 4]);
    expect(r.errors.map((e) => e.line)).toEqual([5, 6]);
    expect(parseAllowLines("")).toEqual({ rules: [], lines: [], errors: [] });
  });
});

describe("rules and the log", () => {
  it("writes protocol and ports", () => {
    expect(rulePorts({ proto: "tcp", ports: [80, 443] })).toBe("tcp 80, 443");
    expect(rulePorts({ proto: "udp", ports: [] })).toBe("udp, any port");
  });
  it("says why a rule is not in force", () => {
    expect(ruleWhy({ state: "capped" })).toMatch(/Capped/);
    expect(ruleWhy({ state: "proposed" })).toMatch(/Proposed/);
    expect(ruleWhy({ state: undefined })).toBeUndefined();
  });
  it("filters the log and shows the newest first", () => {
    const e = (kind: string, at: string) => ({ kind, at });
    const log = [e("allow", "1"), e("deny", "2"), e("refuse", "3"), e("ask", "4"), e("allow", "5")];
    expect(logMatches(e("restrict", "x"), "denied")).toBe(true);
    expect(recentLog(log, "allowed").map((x) => x.at)).toEqual(["5", "1"]);
    expect(recentLog(log, "refused").map((x) => x.at)).toEqual(["3"]);
    expect(recentLog(log, "all", 2).map((x) => x.at)).toEqual(["5", "4"]);
  });
});

describe("isolation, from the environments' own answer", () => {
  const env = (name: string, ms: Record<string, string | undefined>) => ({
    name,
    host_steps: false,
    spec_updated_at: "2026-12-22T10:00:00Z",
    machines: Object.entries(ms).map(([n, isolation]) => ({
      name: n,
      state: "running",
      type: "container",
      box: "b",
      autostart: true,
      orphaned: false,
      spec_pending: false,
      ...(isolation
        ? {
            isolation,
            egress_via: isolation === "peers" ? "transparent" : "proxy",
          }
        : {}),
    })),
  });
  it("lists the isolated machines, and none when nothing is", () => {
    const envs = [
      env("shop", { web: "peers", plain: undefined, lab: "alone" }),
      env("blog", { site: "none" }),
    ] as never;
    expect(isolatedMachines(envs).map((x) => `${x.env}/${x.machine.name}`)).toEqual(["shop/web", "shop/lab"]);
    expect(isolatedMachines([env("blog", { site: undefined })] as never)).toEqual([]);
    expect(isolatedMachines(undefined)).toEqual([]);
  });
  it("words the chips of an isolated machine, and none for one that is not", () => {
    expect(isolationChips({ isolation: "peers", egress_via: "transparent" })).toEqual({
      label: "Isolated, with peers",
      via: "via transparent",
      tone: "info",
    });
    expect(isolationChips({ isolation: "peers", egress_via: "transparent", peer_network: "filtered" })).toEqual({
      label: "Isolated, with peers",
      via: "via transparent",
      tone: "info",
    });
    // open peers can spoof and redirect each other: the chip says so, in the warning tone
    expect(isolationChips({ isolation: "peers", egress_via: "transparent", peer_network: "open" })).toEqual({
      label: "Isolated, with open peers",
      via: "via transparent",
      tone: "warn",
    });
    // routed peers are held to what filtered holds them to, and not warned about
    expect(isolationChips({ isolation: "peers", egress_via: "transparent", peer_network: "routed" })).toEqual({
      label: "Isolated, with routed peers",
      via: "via transparent",
      tone: "info",
    });
    expect(isolationChips({ isolation: "alone", egress_via: "none" })).toEqual({
      label: "Isolated, alone",
      via: "no way out",
      tone: "info",
    });
    expect(isolationChips({})).toBeUndefined();
    expect(isolationChips({ isolation: "none" })).toBeUndefined();
  });
});

describe("the options of a rule", () => {
  it("splits lists the way a person writes them", () => {
    expect(splitList("GET, head  POST,,")).toEqual(["GET", "head", "POST"]);
    expect(splitList("")).toEqual([]);
  });
  it("refuses what is plainly wrong, naming the field", () => {
    const ok: RuleOptions = {
      action: "allow",
      inspect: true,
      methods: ["GET"],
      paths: ["/v2/"],
    };
    expect(checkRuleOptions(ok)).toBeUndefined();
    expect(checkRuleOptions({ ...ok, action: "deny" })?.field).toBe("inspect");
    expect(checkRuleOptions({ ...ok, action: "deny", inspect: false })?.field).toBe("methods");
    expect(checkRuleOptions({ ...ok, methods: ["get"] })?.field).toBe("methods");
    expect(checkRuleOptions({ ...ok, paths: ["v2"] })?.field).toBe("paths");
    expect(checkRuleOptions({ ...ok, paths: ["/" + "a".repeat(600)] })?.field).toBe("paths");
  });
  it("says what a rule lets through", () => {
    expect(ruleRequests({ methods: ["GET", "HEAD"], path_prefixes: ["/v2/"] })).toBe("GET, HEAD paths /v2/");
    expect(ruleRequests({})).toBe("");
  });
  it("starts an edit from what the rule says", () => {
    expect(ruleDestination({ host: "pool.ntp.org", proto: "udp", ports: [123] })).toBe("udp://pool.ntp.org:123");
    expect(ruleDestination({ host: "*.npmjs.org", proto: "tcp", ports: [] })).toBe("*.npmjs.org");
    expect(ruleDestination({ host: "**.npmjs.org", proto: "tcp", ports: [443] })).toBe("**.npmjs.org:443");
    expect(ruleDestination({ host: "2001:db8::/32", proto: "tcp", ports: [443] })).toBe("[2001:db8::/32]:443");
  });
  it("sends a rule back as it is, for a PATCH that only changes some of it", () => {
    const r = {
      id: "r1",
      environment: "shop",
      action: "allow",
      host: "api.example.com",
      proto: "tcp",
      ports: [443],
      inspect: true,
      methods: ["GET"],
      path_prefixes: ["/v2/"],
      protocol: "tls",
      ech: "refuse",
      until_stop: true,
      machine: "web",
      source: "person",
      hits: 3,
      created_at: "x",
      credentials: [{ header: "Authorization", set: true }],
    } as never;
    expect(ruleRequest(r)).toEqual({
      action: "allow",
      host: "api.example.com",
      proto: "tcp",
      ports: [443],
      protocol: "tls",
      ech: "refuse",
      methods: ["GET"],
      path_prefixes: ["/v2/"],
      inspect: true,
      until_stop: true,
      machine: "web",
    });
    expect(ruleRequest(r, { ports: [80] }).ports).toEqual([80]);
    // a rule that presents a client certificate keeps it when the form has no box for it
    expect(ruleRequest({ ...(r as object), client_cert: "corp" } as never).client_cert).toBe("corp");
    expect(ruleRequest(r)).not.toHaveProperty("client_cert");
  });
  it("forgets nothing of the Vagrantfile or the daemon, and everything else", () => {
    const rs = [{ source: "spec" }, { source: "person" }, { source: "daemon" }] as never;
    expect(personRules(rs).map((x) => x.source)).toEqual(["person"]);
  });
});

describe("the headers a rule adds", () => {
  const d = (header: string, o: Partial<{ existing: boolean; value: string; clear: boolean }> = {}) => ({
    header,
    existing: false,
    value: "",
    clear: false,
    ...o,
  });
  it("judges a header's name as the daemon does", () => {
    expect(checkHeaderName("Authorization")).toBeUndefined();
    expect(checkHeaderName("X-Api-Key")).toBeUndefined();
    expect(checkHeaderName("")).toBeDefined();
    expect(checkHeaderName("Host")).toMatch(/does not add Host/);
    expect(checkHeaderName("Proxy-Authorization")).toMatch(/does not add/);
    expect(checkHeaderName("a b")).toMatch(/letters, digits/);
  });
  it("judges a value without repeating it", () => {
    expect(checkHeaderValue("Bearer abc")).toBeUndefined();
    const bad = checkHeaderValue("secret-sentinel\nsecond line");
    expect(bad).toMatch(/no line break/);
    expect(bad).not.toContain("sentinel");
    expect(checkHeaderValue("x".repeat(5000))).toMatch(/4096/);
  });
  it("sends nothing when nothing was touched, and keeps a header with no value", () => {
    expect(credentialsRequest([])).toBeUndefined();
    expect(credentialsRequest([d("Authorization", { existing: true })])).toBeUndefined();
    // replace one, keep another: the one with no value keeps what the daemon holds
    expect(
      credentialsRequest([d("Authorization", { existing: true, value: "Bearer new" }), d("X-Key", { existing: true })]),
    ).toEqual([{ header: "Authorization", value: "Bearer new" }, { header: "X-Key" }]);
    // clear one: the list that stays
    expect(
      credentialsRequest([d("Authorization", { existing: true, clear: true }), d("X-Key", { existing: true })]),
    ).toEqual([{ header: "X-Key" }]);
    // clear all: an empty list removes them
    expect(credentialsRequest([d("Authorization", { existing: true, clear: true })])).toEqual([]);
    // a new header
    expect(credentialsRequest([d(" X-New ", { value: "v" })])).toEqual([{ header: "X-New", value: "v" }]);
  });
  it("points at the header that is wrong before anything is sent", () => {
    expect(checkCredentialDrafts([d("Authorization", { value: "v" })])).toBeUndefined();
    expect(checkCredentialDrafts([d("Authorization")])).toMatchObject({
      index: 0,
      field: "value",
    });
    expect(checkCredentialDrafts([d("Host", { value: "v" })])).toMatchObject({
      index: 0,
      field: "header",
    });
    expect(checkCredentialDrafts([d("A", { value: "v" }), d("a", { value: "w" })])).toMatchObject({
      index: 1,
      reason: "This header is listed twice.",
    });
    // a header that is being cleared is not judged
    expect(checkCredentialDrafts([d("Host", { existing: true, clear: true })])).toBeUndefined();
  });
});

describe("the environment's CA", () => {
  it("writes a fingerprint in pairs", () => {
    expect(groupFingerprint("ab12cd")).toBe("AB:12:CD");
    expect(groupFingerprint(undefined)).toBe("");
  });
  it("names the file for the environment, safely", () => {
    expect(caFileName("shop")).toBe("wei-egress-ca-shop.pem");
    expect(caFileName("a/b c")).toBe("wei-egress-ca-a_b_c.pem");
  });
  it("names the file of each of the two roots for the environment, safely", () => {
    expect(certCaFileName("shop", "inspection")).toBe("wei-egress-ca-shop.pem");
    expect(certCaFileName("shop", "environment")).toBe("wei-environment-ca-shop.pem");
    expect(certCaFileName("a/b c", "environment")).toBe("wei-environment-ca-a_b_c.pem");
  });
  it("says what the machine's trust is, and nothing when no rule inspects", () => {
    expect(inspectionWords({ state: "ok" })?.tone).toBe("ok");
    expect(inspectionWords({ state: "pending" })?.tone).toBe("info");
    expect(inspectionWords({ state: "unsupported" })?.tone).toBe("bad");
    expect(inspectionWords({ state: "off" })).toBeUndefined();
    expect(inspectionWords(undefined)).toBeUndefined();
  });
});

describe("the machine's resolver in words", () => {
  it("says how the machine gets its names, and nothing when the resolver is not used", () => {
    expect(resolverWords({ state: "ok" })?.tone).toBe("ok");
    expect(resolverWords({ state: "fallback" })?.tone).toBe("warn");
    expect(resolverWords({ state: "pending" })?.tone).toBe("info");
    expect(resolverWords({ state: "away" })?.tone).toBe("warn");
    expect(resolverWords({ state: "down" })?.tone).toBe("bad");
    expect(resolverWords({ state: "unsupported" })?.tone).toBe("warn");
    expect(resolverWords({ state: "off" })).toBeUndefined();
    expect(resolverWords({ state: "stopped" })).toBeUndefined();
    expect(resolverWords(undefined)).toBeUndefined();
  });
});

describe("a displaced resolver file in words", () => {
  const counters = (displaced: number) => ({
    state: "ok" as const,
    counters: {
      zone_answered: 0,
      outward: 0,
      dropped_rate: 0,
      malformed: 0,
      refused_type: 0,
      foreign_source: 0,
      forwarded: 0,
      coalesced: 0,
      daemon_away: 0,
      held: 0,
      ptr_answered: 0,
      displaced,
    },
  });
  it("says nothing until something changed the files, then how often", () => {
    expect(displacedWords(undefined)).toBeUndefined();
    expect(displacedWords({ state: "ok" })).toBeUndefined();
    expect(displacedWords(counters(0))).toBeUndefined();
    expect(displacedWords(counters(1))).toContain("once");
    expect(displacedWords(counters(7))).toContain("7 times");
  });
});

describe("rates and the lookup gate in words", () => {
  it("says a byte rate in the unit that reads best", () => {
    expect(rateWords(512)).toBe("512 bytes a second");
    expect(rateWords(1024)).toBe("1 KiB a second");
    expect(rateWords(524288)).toBe("512 KiB a second");
    expect(rateWords(1536)).toBe("1.5 KiB a second");
    expect(rateWords(1048576)).toBe("1 MiB a second");
    expect(rateWords(10 * 1048576)).toBe("10 MiB a second");
  });
  it("says the gate, strict when the daemon says nothing", () => {
    expect(dnsGateWords(undefined)).toContain("strict");
    expect(dnsGateWords("strict")).toContain("asks you");
    expect(dnsGateWords("connect")).toContain("comes with the connection");
  });
});
