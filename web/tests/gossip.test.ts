import { describe, expect, it } from "vitest";
import type { GossipPush, GossipPushRule, GossipRemote } from "../src/api/types";
import {
  credentialWords,
  draftOf,
  emptyRule,
  fetchWords,
  flagWords,
  multiline,
  policyWords,
  pushAnnouncement,
  pushOutcome,
  ruleLine,
  ruleOf,
  shortKey,
  signingWords,
  waitingPushes,
  waitsSpan,
} from "../src/lib/gossip";

const push = (o: Partial<GossipPush> = {}): GossipPush =>
  ({
    id: "p_0000000000000001",
    remote: "origin",
    machine: "web",
    ref: "refs/heads/feature",
    to: "wei/feature",
    state: "waiting",
    decision: { action: "ask", rule: -1, override: false, reason: "No rule matches.", protected: false },
    rule: "",
    preview: {
      kind: "commits",
      tip: "a".repeat(40),
      fast_forward: true,
      commits: 2,
      files: 3,
      bytes: 100,
      list: [],
      flags: [],
    },
    sign: "resign",
    override: false,
    by: "person (web)",
    created_at: "2026-12-30T10:00:00Z",
    expires_at: "2026-12-31T10:00:00Z",
    ...o,
  }) as GossipPush;

describe("the cards that wait", () => {
  it("are the waiting pushes, the oldest first", () => {
    const l = [
      push({ id: "b", created_at: "2026-12-30T11:00:00Z" }),
      push({ id: "c", state: "pushed" }),
      push({ id: "a", created_at: "2026-12-30T09:00:00Z" }),
    ];
    expect(waitingPushes(l).map((p) => p.id)).toEqual(["a", "b"]);
    expect(waitingPushes(undefined)).toEqual([]);
  });

  it("count down, and say when the wait is over", () => {
    const p = push({ expires_at: new Date(Date.now() + 3 * 3600_000).toISOString() });
    expect(waitsSpan(p, Date.now()).text).toBe("waits 3 h more");
    expect(waitsSpan(p, Date.now() + 4 * 3600_000)).toEqual({ text: "the wait is over", over: true });
    expect(waitsSpan(push({ expires_at: undefined }), Date.now()).text).toBe("");
  });

  it("are announced with the machine's words cleaned", () => {
    const line = pushAnnouncement("shop", push({ machine: "w‮eb", ref: "refs/heads/x\ny" }), 2);
    expect(line).not.toMatch(/[‮\n]/);
    expect(line).toContain("2 requests are waiting.");
  });
});

describe("what the preview found", () => {
  it("is told by file and kind, never by text", () => {
    expect(flagWords({ kind: "private-key", file: "deploy/id_ed25519" })).toBe("a private key in deploy/id_ed25519");
    expect(flagWords({ kind: "token" })).toBe("something that looks like a token");
    expect(flagWords({ kind: "secret-file", file: ".env‮" })).not.toMatch(/‮/);
  });
});

describe("how the commits go out", () => {
  const committer = { name: "Wei Bot", email: "bot@example.org" };
  it("says the committer and the key for a re-sign and a squash, and nothing for none", () => {
    expect(signingWords({ sign: "resign", committer, key: "SHA256:abcdefghijklmnopqrstuvwxyz0123456789" })).toContain(
      "Wei Bot <bot@example.org>",
    );
    expect(signingWords({ sign: "squash", committer, key: "SHA256:k" })).toContain("All the commits become one");
    expect(signingWords({ sign: "none" })).toBe("The commits go out as they are, unsigned.");
  });
  it("shortens a fingerprint in the middle", () => {
    expect(shortKey("SHA256:abcdefghijklmnopqrstuvwxyz0123456789")).toBe("SHA256:abcdefgh...6789");
    expect(shortKey(undefined)).toBe("");
  });
});

describe("the outcome of a push", () => {
  it("says what the remote has, or why it did not", () => {
    expect(pushOutcome(push({ state: "pushed", pushed: "0123456789abcdef", signed: 2 }))).toBe(
      "The remote's branch is at 01234567, 2 commits signed.",
    );
    expect(pushOutcome(push({ state: "failed", error: "the remote refused it" }))).toBe("the remote refused it");
    expect(pushOutcome(push({ state: "declined", decided_by: "person (web)" }))).toBe("Declined by person (web).");
    expect(pushOutcome(push({ state: "expired" }))).toContain("nothing was sent");
  });
});

describe("a remote's rules as a form", () => {
  it("a rule goes to a draft and back unchanged", () => {
    const r: GossipPushRule = {
      machine: "web*",
      to: "wei/*",
      kind: "commits",
      where: { commits: 10, files: 50, bytes: 1_000_000, ff: true },
      action: "allow",
      sign: "resign",
      protected: "ask",
      override: "allowed",
      rate: 5,
    };
    const back = ruleOf(draftOf(r));
    expect(back).toEqual({ rule: r });
  });

  it("a rule that lets a push go says how it is signed", () => {
    const d = { ...emptyRule(), action: "allow" as const };
    const r = ruleOf(d);
    expect("problem" in r && r.problem.field).toBe("sign");
  });

  it("refuses a number that is not one, naming the field", () => {
    for (const [field, value] of [
      ["commits", "ten"],
      ["files", "0"],
      ["bytes", "-1"],
      ["rate", "1001"],
    ] as const) {
      const r = ruleOf({ ...emptyRule(), [field]: value });
      expect("problem" in r && r.problem.field, field).toBe(field);
    }
  });

  it("an empty rule is a rule that asks", () => {
    expect(ruleOf(emptyRule())).toEqual({ rule: { action: "ask" } });
  });

  it("is told in a line, and the policy in a few words", () => {
    expect(
      ruleLine({ machine: "web", to: "wei/*", action: "allow", sign: "resign", where: { commits: 1, ff: true } }),
    ).toBe("machine web to wei/* (up to 1 commit, fast-forward only): lets it go, re-signed");
    expect(ruleLine({ action: "deny" })).toBe("Any push: refuses");
    expect(policyWords([])).toBe("Every push asks you");
    expect(policyWords([{ action: "ask" }, { action: "allow", sign: "none" }])).toBe(
      "2 rules, 1 lets a push go without asking",
    );
  });
});

describe("a remote's words", () => {
  const base: GossipRemote = {
    name: "origin",
    url: "https://git.example.org/x.git",
    host: "git.example.org",
    port: 443,
    credential: { kind: "none", set: false },
    fetch: { enabled: false },
    push: [],
    source: "person",
    created_at: "2026-12-30T10:00:00Z",
    namespace: "refs/gossip/upstream/refs/heads/origin/",
  };
  it("never says a credential's value, only its kind", () => {
    expect(credentialWords(base)).toBe("None: a push needs one");
    expect(credentialWords({ ...base, credential: { kind: "basic", user: "ci", set: true } })).toBe(
      "A token for the user ci",
    );
    expect(credentialWords({ ...base, credential: { kind: "bearer", set: true } })).toBe("A bearer token");
  });
  it("tells the last fetch", () => {
    const rel = (iso: string) => `at ${iso}`;
    expect(fetchWords(base, 0, rel)).toBe("Not fetched yet");
    expect(fetchWords({ ...base, last_fetch: { at: "T", ok: true, refs: 1, by: "daemon" } }, 0, rel)).toBe(
      "1 ref at T (daemon)",
    );
    expect(fetchWords({ ...base, last_fetch: { at: "T", ok: false, refs: 0, error: "no route" } }, 0, rel)).toBe(
      "Failed at T: no route",
    );
  });
});

describe("a diff", () => {
  it("keeps its lines and cleans each one", () => {
    expect(multiline("a\r\n\tb‮\nc")).toBe("a\n    b�\nc");
  });
});
