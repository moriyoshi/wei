import { describe, expect, it } from "vitest";
import { applyStateEvent } from "../src/api/state";
import { QueryClient } from "@tanstack/solid-query";
import { keys } from "../src/api/keys";
import { dataDeletable, STATE_TEXT, STATE_TONE } from "../src/api/plugins";
import type { Plugin, PluginDisk, PluginHealth, PluginProposal } from "../src/api/types";
import {
  checkLine,
  checkValue,
  diskHeadline,
  diskWatchText,
  healthSummary,
  proposalAnnouncement,
  proposalCardWords,
  proposalKey,
} from "../src/lib/plugins";

describe("the plugins' state words", () => {
  it("has a word and a tone for every state the daemon says", () => {
    for (const s of ["off", "starting", "running", "stopped", "error"]) {
      expect(STATE_TEXT[s], s).toBeTruthy();
      expect(STATE_TONE[s], s).not.toBeUndefined();
    }
    expect(STATE_TONE.error).toBe("bad");
    expect(STATE_TONE.running).toBe("ok");
  });
});

describe("the plugins event", () => {
  it("makes the pages that list an environment's plugins ask again, and nothing else", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.pluginsEnv("shop"), []);
    qc.setQueryData(keys.environments, []);
    const r = applyStateEvent(qc, { kind: "plugins", plugins: { environments: [], proposals: [] } });
    expect(r).toEqual({});
    expect(qc.getQueryState(keys.pluginsEnv("shop"))?.isInvalidated).toBe(true);
    expect(qc.getQueryState(keys.environments)?.isInvalidated).toBe(false);
  });

  it("feeds the overview that the tray counts the proposals from, and keeps the object when nothing changed", () => {
    const qc = new QueryClient();
    const proposal: PluginProposal = { environment: "shop", plugin: "certs", title: "Certificate manager" };
    applyStateEvent(qc, { kind: "plugins", plugins: { environments: [], proposals: [proposal] } });
    const first = qc.getQueryData(keys.pluginsOverview);
    expect(first).toEqual({ environments: [], proposals: [proposal] });
    applyStateEvent(qc, { kind: "plugins", plugins: { environments: [], proposals: [{ ...proposal }] } });
    expect(qc.getQueryData(keys.pluginsOverview)).toBe(first);
  });
});

describe("a plugin's health in words", () => {
  const at = "2026-12-26T10:00:00Z";
  const health = (state: PluginHealth["state"], checks: PluginHealth["checks"], stale = false): PluginHealth => ({
    state,
    checked_at: at,
    duration_ms: 3,
    since: at,
    probes: 4,
    checks,
    history: [],
    ...(stale ? { stale } : {}),
  });
  it("says nothing was checked yet when there is no answer", () => {
    expect(healthSummary(undefined)).toBe("Not checked yet");
  });
  it("names the checks that are not well, and says when the answer is old", () => {
    const h = health("degraded", [
      { name: "root", state: "ok" },
      { name: "issuer", state: "degraded", detail: "expires soon", value: 5, unit: "days" },
    ]);
    expect(healthSummary(h)).toBe("Degraded: issuer");
    expect(healthSummary({ ...h, stale: true })).toContain("the plugin is not running");
    expect(healthSummary(health("ok", []))).toBe("Healthy");
  });
  it("writes a check's detail and number on one line, and takes a control character out of what the plugin said", () => {
    expect(checkValue({ name: "a", state: "ok", value: 12, unit: "days" })).toBe("12 days");
    expect(checkValue({ name: "a", state: "ok", value: 1.25 })).toBe("1.3");
    expect(checkValue({ name: "a", state: "ok" })).toBe("");
    expect(checkLine({ name: "a", state: "ok", detail: "fine", value: 3, unit: "MiB" })).toBe("fine - 3 MiB");
    expect(checkLine({ name: "a", state: "ok", detail: "a\u202eb" })).not.toContain("\u202e");
  });
});

describe("a Vagrantfile's proposal", () => {
  const p: PluginProposal = { environment: "shop", plugin: "certs", title: "Certificate manager" };
  it("has a key per environment and plugin, and an announcement that says it is off", () => {
    expect(proposalKey(p)).toBe("plugin-proposal:shop/certs");
    expect(proposalAnnouncement(p, 1)).toContain("It is off until you turn it on");
    expect(proposalAnnouncement(p, 3)).toContain("3 requests wait");
  });
  const pin = (state: "missing" | "ready" | "other_build"): PluginProposal => ({
    ...p,
    plugin: "pgbackup",
    package: { sha256: "a".repeat(64), state },
  });
  it("tells a proposal with no package as it was: off, and stays off until turned on", () => {
    const w = proposalCardWords(p);
    expect(w.says).toContain("It is off, and it stays off until you turn it on");
    expect(w.action).toBe("Review what it requires");
  });
  it("tells a package that is not installed: nothing is fetched, where to get it is the project's business, how to install it", () => {
    const w = proposalCardWords(pin("missing"));
    expect(w.says).toContain("not installed");
    expect(w.next).toContain("Nothing is fetched");
    expect(w.next).toContain("project's business");
    expect(w.next).toContain("wei plugin install");
    expect(w.next).toContain("Add plugin");
    expect(w.action).not.toContain("Review");
    expect(proposalAnnouncement(pin("missing"), 1)).toContain("not installed");
    expect(proposalAnnouncement(pin("missing"), 1)).not.toContain("It is off until");
  });
  it("tells a package that is installed: it can be reviewed and turned on", () => {
    const w = proposalCardWords(pin("ready"));
    expect(w.says).toContain("is installed");
    expect(w.says).toContain("off");
    expect(w.next).toContain("turn it on");
    expect(w.action).toBe("Review what it requires");
  });
  it("tells another build: not off, nothing changes by itself, turning on needs the pinned digest", () => {
    const w = proposalCardWords(pin("other_build"));
    expect(w.says).toContain("another build");
    expect(w.says).not.toContain("It is off");
    expect(w.says).toContain("Nothing changes by itself");
    expect(w.next).toContain("pinned digest");
    expect(w.action).not.toContain("Review");
    expect(proposalAnnouncement(pin("other_build"), 1)).toContain("another build");
  });
});

describe("when a plugin's data can be deleted from the Volumes tab", () => {
  const list = [
    { name: "certs", enabled: false },
    { name: "other", enabled: true },
  ] as Plugin[];
  it("is when the plugin is in the list and off", () => {
    expect(dataDeletable(list, "certs")).toBe(true);
  });
  it("is not while the plugin is on", () => {
    expect(dataDeletable(list, "other")).toBe(false);
  });
  it("is not when the list is not known, or does not have the plugin", () => {
    expect(dataDeletable(undefined, "certs")).toBe(false);
    expect(dataDeletable([], "certs")).toBe(false);
    expect(dataDeletable(list, "gone")).toBe(false);
  });
});

describe("the soft disk limit in words", () => {
  const base = { watch: "watching", limit_bytes: 553648128, folders: [] } as unknown as PluginDisk;
  it("says what was counted against the limit, or that the first count is not done", () => {
    expect(diskHeadline({ ...base, used_bytes: 6291456, counted_at: "2026-12-28T09:30:00Z" })).toBe(
      "6.0 MiB of 528 MiB at the last count",
    );
    expect(diskHeadline(base)).toBe("Soft limit of 528 MiB; the first count has not finished.");
  });
  it("says that no limit is kept when the daemon can't see the pool's folders, and cleans the note", () => {
    const line = diskHeadline({ ...base, watch: "unavailable", note: "gone\u202e\u001b[31m" });
    expect(line).toMatch(/^The limit is not kept: gone/);
    expect(line).not.toMatch(/[\u202e\u001b]/);
    expect(diskHeadline({ ...base, watch: "unavailable" })).toContain("can't see the pool's folders");
  });
  it("says how the daemon watches", () => {
    expect(diskWatchText({ ...base, watches: 12 })).toBe(
      "Watching changes (12 directories): a count reads only what changed.",
    );
    expect(diskWatchText({ ...base, watch: "unwatched", note: "no room for watches" })).toBe(
      "Not watching changes: no room for watches. Every count reads everything.",
    );
    expect(diskWatchText({ ...base, watch: "unavailable" })).toBe("");
  });
});
