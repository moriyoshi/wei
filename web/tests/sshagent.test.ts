import { describe, expect, it } from "vitest";
import type { SSHAgentAsked, SSHAgentLogEntry } from "../src/api/types";
import {
  activeGrants,
  announcement,
  checkForm,
  decisionBody,
  defaultMinutes,
  entryErrors,
  formOf,
  agentReach,
  reachLabel,
  reachWords,
  terminalReachWords,
  grantable,
  hostText,
  lines,
  minuteChoices,
  minutesWords,
  notificationText,
  policyOf,
  purposeText,
  sameForm,
  standingNote,
  waitingSignatures,
  wideOpen,
} from "../src/lib/sshagent";

const KEY = `SHA256:${"a".repeat(43)}`;
const ask = (over: Partial<SSHAgentAsked> = {}): SSHAgentAsked =>
  ({
    id: "sa_1",
    environment: "shop",
    machine: "web",
    state: "waiting",
    key: { fingerprint: KEY, type: "ssh-ed25519", comment: "work" },
    purpose: { kind: "userauth", user: "git", host_names: ["github.com"], host_fingerprint: KEY },
    attempts: 1,
    created_at: "2026-01-01T00:00:00Z",
    last_at: "2026-01-01T00:00:00Z",
    expires_at: "2026-01-01T00:01:00Z",
    ...over,
  }) as SSHAgentAsked;

describe("what a signature request says", () => {
  it("keeps only the waiting ones: the daemon lists the answered ones too", () => {
    const l = [ask(), ask({ id: "2", state: "allowed" }), ask({ id: "3", state: "expired" })];
    expect(waitingSignatures(l).map((p) => p.id)).toEqual(["sa_1"]);
    expect(waitingSignatures(undefined)).toEqual([]);
  });
  it("says a login with the host and the user, and cuts what the machine made up", () => {
    expect(purposeText(ask().purpose)).toBe("log in to github.com as git");
    const long = purposeText(ask({ purpose: { kind: "userauth", user: "u".repeat(300) } as never }).purpose);
    expect(long.length).toBeLessThan(120);
    expect(purposeText({ kind: "sshsig", namespace: "git" })).toBe("sign a message for Git (a commit or a tag)");
    expect(purposeText({ kind: "sshsig", namespace: "file" })).toContain("namespace file");
    expect(purposeText({ kind: "other", digest: "abcdef0123456789" })).toContain("SHA-256 abcdef012345");
  });
  it("names the host key when it has no name, and many names briefly", () => {
    expect(hostText({ host_fingerprint: KEY })).toContain("a host with the key");
    expect(hostText({})).toBe("a host it does not name");
    expect(hostText({ host_names: ["a", "b", "c", "d"] })).toBe("a, b and 2 more");
  });
  it("only a login or a signed message can be allowed for a while", () => {
    expect(grantable(ask())).toBe(true);
    expect(grantable(ask({ purpose: { kind: "sshsig" } as never }))).toBe(true);
    expect(grantable(ask({ purpose: { kind: "other" } as never }))).toBe(false);
  });
  it("offers the usual lengths up to the daemon's longest, and the longest itself", () => {
    expect(minuteChoices(60)).toEqual([5, 15, 30, 60]);
    expect(minuteChoices(10)).toEqual([5, 10]);
    expect(minuteChoices(1440)).toEqual([5, 15, 30, 60, 240, 1440]);
    expect(minuteChoices(0)).toEqual([5, 15, 30, 60]);
    expect(defaultMinutes(10)).toBe(10);
    expect(defaultMinutes(60)).toBe(15);
    expect(minutesWords(90)).toBe("90 minutes");
    expect(minutesWords(60)).toBe("1 hour");
    expect(minutesWords(1440)).toBe("1 day");
  });
  it("sends the answers the API has", () => {
    expect(decisionBody({ kind: "once" })).toEqual({ decision: "allow", scope: "once" });
    expect(decisionBody({ kind: "minutes", minutes: 30 })).toEqual({
      decision: "allow",
      scope: "minutes",
      minutes: 30,
    });
    expect(decisionBody({ kind: "deny" })).toEqual({ decision: "deny", scope: "once" });
  });
  it("says the arrival once, and a notification names the machine and what it wants and nothing else", () => {
    expect(announcement(ask(), 2)).toBe("SSH signature request: web wants to log in to github.com as git. 2 waiting.");
    const n = notificationText(ask({ machine: "m".repeat(200) }));
    expect(n.body.length).toBeLessThan(160);
    expect(n.body).not.toContain(KEY);
  });
  it("tells the answer that stands, when the stream has it, else only that it was decided", () => {
    expect(standingNote(undefined)).toBe("Already decided in another window");
    expect(standingNote({ state: "allowed", scope: "minutes" })).toBe("Already allowed for a while in another window");
    expect(standingNote({ state: "denied", scope: "once" })).toBe("Already denied once in another window");
  });
});

describe("the policy form", () => {
  it("round-trips a policy, and sends nothing for what is not restricted", () => {
    const p = { keys: [KEY], hosts: ["github.com"], confirm: "never" as const, source: "cli" as const };
    expect(policyOf(formOf(p), true)).toEqual({ enabled: true, ...p });
    expect(policyOf(formOf(undefined), false)).toEqual({ enabled: false, confirm: "each", source: "any" });
  });
  it("reads lines as a person writes them", () => {
    expect(lines(` a \n\n# note\nb\r\na\n`)).toEqual(["a", "b"]);
  });
  it("ignores order and blanks when it compares", () => {
    const a = formOf({ hosts: ["x", "y"], confirm: "each", source: "any" });
    const b = { ...a, hosts: "y\n\nx\n" };
    expect(sameForm(a, b)).toBe(true);
    expect(sameForm(a, { ...a, confirm: "never" })).toBe(false);
  });
  it("checks fingerprints before asking, naming the entry", () => {
    const f = { ...formOf(undefined), keysMode: "some" as const, keys: `${KEY}\nSHA256:short` };
    const e = checkForm(f);
    expect(Object.keys(e)).toEqual(["/keys/1"]);
    expect(entryErrors(e, "keys")).toEqual([{ entry: 2, text: expect.stringContaining("SHA256") }]);
    expect(checkForm({ ...f, keys: "" })["/keys"]).toBeTruthy();
    expect(checkForm({ ...formOf(undefined), hostsMode: "some", hosts: "" })["/hosts"]).toBeTruthy();
    expect(checkForm({ ...formOf(undefined), hostsMode: "some", hosts: "github.com" })).toEqual({});
  });
  it("calls never asking with no restriction wide open, and nothing else", () => {
    expect(wideOpen({ confirm: "never" })).toBe(true);
    expect(wideOpen({ confirm: "never", hosts: ["github.com"] })).toBe(false);
    expect(wideOpen({ confirm: "each" })).toBe(false);
  });
  it("works out what a web terminal gets of the agent, and says why when it is nothing", () => {
    const m = (over: Partial<Parameters<typeof agentReach>[0] & object> = {}) => ({
      enabled: true,
      policy: { enabled: true, source: "any" as const },
      global: "ok" as const,
      ...over,
    });
    expect(agentReach(m({ enabled: false }))).toBeUndefined();
    expect(agentReach(m())).toEqual({ state: "ok" });
    expect(reachWords(agentReach(m()))).toBe("");
    // no agent of the daemon's own: the case that left SSH_AUTH_SOCK unset and silent
    const none = agentReach(m({ global: "absent" }));
    expect(none).toEqual({ state: "none", why: "no_agent" });
    expect(reachWords(none)).toContain("Web terminals and provisioners get no agent: the daemon has none");
    expect(reachWords(none)).toContain("ssh_agent.socket or ssh_agent.command");
    expect(reachWords(none)).toContain("wei ssh");
    expect(reachLabel(none)).toBe("No agent for web terminals");
    expect(terminalReachWords(none)).toContain("this terminal has no SSH_AUTH_SOCK");
    // the machine's own source decides what can be had
    expect(agentReach(m({ policy: { enabled: true, source: "cli" } }))).toEqual({ state: "none", why: "no_lease" });
    expect(agentReach(m({ policy: { enabled: true, source: "daemon" }, global: "absent" }))).toEqual({
      state: "none",
      why: "no_daemon_agent",
    });
    expect(agentReach(m({ policy: { enabled: true, source: "daemon" } }))).toEqual({ state: "ok" });
    // the daemon's agent is there and does not answer; the text is the daemon's and is shown as plain text
    const down = agentReach(m({ global: "down" }), "<b>exit 1</b>\nrelay: service not running");
    expect(down).toEqual({ state: "down", message: "<b>exit 1</b>\nrelay: service not running" });
    expect(reachWords(down)).toContain("does not answer");
    expect(reachWords(down)).not.toContain("\n");
    expect(reachLabel(down)).toBe("Agent not answering");
    // what the daemon found at the last session wins over the policy's arithmetic
    const failed = agentReach(
      m({ last_session: { at: "2026-01-01T00:00:00Z", socket: false, why: "machine_failed", message: "too old" } }),
    );
    expect(failed).toEqual({ state: "failed", message: "too old" });
    expect(reachWords(failed)).toContain("too old");
    expect(agentReach(m({ global: "absent", last_session: { at: "2026-01-01T00:00:00Z", socket: true } }))).toEqual({
      state: "ok",
    });
  });
});

describe("the grants in force, from the log", () => {
  const T = (min: number) => new Date(Date.UTC(2026, 0, 1, 12, min)).toISOString();
  const grant = (over: Partial<SSHAgentLogEntry>): SSHAgentLogEntry =>
    ({
      time: T(0),
      machine: "web",
      kind: "grant",
      outcome: "allowed",
      reason: T(15),
      key: KEY,
      purpose: { kind: "userauth", host_fingerprint: KEY },
      ...over,
    }) as SSHAgentLogEntry;
  const now = Date.parse(T(5));
  it("lists the ones that have not ended, of this machine", () => {
    expect(activeGrants([grant({}), grant({ machine: "db" })], "web", now)).toHaveLength(1);
    expect(activeGrants([grant({ reason: T(1) })], "web", now)).toEqual([]);
    expect(activeGrants([grant({ reason: "not a time" })], "web", now)).toEqual([]);
  });
  it("drops what a later policy ended, and keeps one grant for the same key and host", () => {
    expect(activeGrants([grant({}), grant({ time: T(2), kind: "policy", reason: "" })], "web", now)).toEqual([]);
    expect(activeGrants([grant({ reason: T(10) }), grant({ time: T(1), reason: T(20) })], "web", now)).toHaveLength(1);
  });
});
