import { describe, expect, it } from "vitest";
import type { IntrospectionGroup, IntrospectionOverview } from "../src/api/types";
import {
  actingWords,
  callWords,
  checkGrant,
  choicesOf,
  ENVIRONMENT_WARNING,
  endpointOrigin,
  endpointWords,
  grantName,
  grantRequest,
  groupOf,
  machinesWithProposals,
  pendingProposals,
  proposalAnnouncement,
  recentCalls,
  scopesOf,
  scopeWarning,
  scopeWords,
} from "../src/lib/introspection";

const groups: IntrospectionGroup[] = [
  { name: "observe", description: "", acting: false, max_scope: "environment", tools: ["logs_search", "usage_get"] },
  { name: "terminal", description: "", acting: true, max_scope: "self", tools: ["terminal_open", "terminal_send"] },
  { name: "screen-control", description: "", acting: true, max_scope: "self", tools: ["screen_input"] },
];

describe("the table of what can be granted", () => {
  it("lists the groups, then their tools, with the widest scope each allows", () => {
    const c = choicesOf({ groups });
    expect(c.map((x) => x.value)).toEqual([
      "observe",
      "terminal",
      "screen-control",
      "logs_search",
      "usage_get",
      "terminal_open",
      "terminal_send",
      "screen_input",
    ]);
    expect(c.find((x) => x.value === "observe")?.label).toBe("observe (all 2 tools)");
    expect(c.find((x) => x.value === "terminal_open")?.maxScope).toBe("self");
    expect(c.find((x) => x.value === "logs_search")?.maxScope).toBe("environment");
  });
  it("narrows by the daemon's max_scope and marks what allow_tools leaves out", () => {
    const c = choicesOf({ groups, max_scope: "self", allow_tools: ["observe"] });
    expect(c.find((x) => x.value === "observe")?.maxScope).toBe("self");
    expect(c.find((x) => x.value === "observe")?.capped).toBeUndefined();
    expect(c.find((x) => x.value === "logs_search")?.capped).toBeUndefined();
    expect(c.find((x) => x.value === "terminal")?.capped).toContain("allow_tools");
    expect(choicesOf(undefined)).toEqual([]);
  });
  it("offers the scopes up to the widest, narrowest first", () => {
    expect(scopesOf({ maxScope: "environment" })).toEqual(["self", "machines", "environment"]);
    expect(scopesOf({ maxScope: "self" })).toEqual(["self"]);
  });
  it("finds the group of a tool, and says what an acting group can do", () => {
    expect(groupOf("terminal_send", groups)?.name).toBe("terminal");
    expect(groupOf("observe", groups)?.name).toBe("observe");
    expect(groupOf("nope", groups)).toBeUndefined();
    expect(actingWords(groups[1]!)).toBe("It can type into a terminal of this machine, as the machine's user.");
    expect(actingWords(groups[2]!)).toContain("desktop");
    expect(actingWords(groups[0]!)).toBeUndefined();
  });
});

describe("the grant form", () => {
  const c = (v: string, o: Parameters<typeof choicesOf>[0] = { groups }) => choicesOf(o).find((x) => x.value === v);
  it("wants a choice, a scope the choice allows, and machines for the machines scope", () => {
    expect(checkGrant({ tool: "", scope: "self", machines: [] }, undefined)).toBeTruthy();
    expect(checkGrant({ tool: "observe", scope: "self", machines: [] }, c("observe"))).toBeUndefined();
    expect(checkGrant({ tool: "terminal", scope: "environment", machines: [] }, c("terminal"))).toContain("wider");
    expect(checkGrant({ tool: "observe", scope: "machines", machines: [] }, c("observe"))).toContain("at least one");
    expect(checkGrant({ tool: "observe", scope: "machines", machines: ["db"] }, c("observe"))).toBeUndefined();
    expect(
      checkGrant(
        { tool: "terminal", scope: "self", machines: [] },
        c("terminal", { groups, allow_tools: ["observe"] }),
      ),
    ).toContain("allow_tools");
  });
  it("sends machines only for the machines scope, sorted", () => {
    expect(grantRequest({ tool: "observe", scope: "self", machines: ["x"] })).toEqual({
      tool: "observe",
      scope: "self",
    });
    expect(grantRequest({ tool: "observe", scope: "machines", machines: ["web", "db"] })).toEqual({
      tool: "observe",
      scope: "machines",
      machines: ["db", "web"],
    });
  });
  it("names a group with the number of its tools", () => {
    expect(grantName({ tool: "observe" }, groups)).toBe("observe (group, 2 tools)");
    expect(grantName({ tool: "logs_search" }, groups)).toBe("logs_search");
    expect(grantName({ tool: "observe", tools: ["a", "b", "c"] })).toBe("observe (group, 3 tools)");
  });
});

describe("what the page says about reach", () => {
  it("warns for every scope wider than the machine, and for none else", () => {
    expect(scopeWarning("self")).toBeUndefined();
    expect(scopeWarning("environment")).toBe(ENVIRONMENT_WARNING);
    expect(ENVIRONMENT_WARNING).toBe(
      "Every machine of this environment: its AI agent can read what they show and log: screens, terminals' text, logs. Private data and secrets may be among it.",
    );
    expect(scopeWarning("machines")).toContain("Private data and secrets");
  });
  it("says the scope in words, without trusting the names", () => {
    expect(scopeWords({ scope: "self" })).toBe("this machine only");
    expect(scopeWords({ scope: "environment" })).toBe("every machine of this environment");
    expect(scopeWords({ scope: "machines", machines: ["db", "cache"] })).toBe("machines db, cache");
    expect(scopeWords({ scope: "machines" })).toBe("named machines");
  });
  it("says the states of the endpoint, and an unknown one as it is", () => {
    expect(endpointWords("connected").label).toBe("Connected");
    expect(endpointWords(undefined).label).toBe("Off");
    expect(endpointWords("odd<state>").label).toBe("odd<state>");
    expect(endpointOrigin({ origin: "vagrantfile" })).toBe("From the Vagrantfile");
    expect(endpointOrigin({ origin: "none" })).toBe("Not set by anyone");
  });
});

describe("the proposals and the calls", () => {
  it("counts the machines whose proposals wait, and none when the feature is off", () => {
    const ov = {
      enabled: true,
      machines: [
        {
          environment: "shop",
          machine: "web",
          proposals: 2,
          grants: 0,
          endpoint: { on: false, origin: "none", state: "off" },
        },
        {
          environment: "blog",
          machine: "app",
          proposals: 0,
          grants: 1,
          endpoint: { on: true, origin: "person", state: "connected" },
        },
        {
          environment: "alpha",
          machine: "x",
          proposals: 1,
          grants: 0,
          endpoint: { on: false, origin: "none", state: "off" },
        },
      ],
    } as unknown as IntrospectionOverview;
    expect(machinesWithProposals(ov)).toEqual([
      { env: "alpha", machine: "x", n: 1 },
      { env: "shop", machine: "web", n: 2 },
    ]);
    expect(machinesWithProposals({ ...ov, enabled: false })).toEqual([]);
    expect(machinesWithProposals(undefined)).toEqual([]);
  });
  it("keeps the pending ones", () => {
    const p = (state: string) => ({ id: state, tool: "t", scope: "self", state }) as never;
    expect(pendingProposals({ proposals: [p("pending"), p("declined"), p("adopted")] })).toHaveLength(1);
  });
  it("says the arrival once", () => {
    expect(proposalAnnouncement("web", 2, 3)).toBe(
      "Introspection request: the Vagrantfile of web asks for 2 tools. 3 waiting.",
    );
    expect(proposalAnnouncement("web", 1, 1)).toContain("1 tool.");
  });
  it("names a call by its tool, else its method, newest first", () => {
    expect(callWords({ method: "tools/call", tool: "logs_search" })).toBe("logs_search");
    expect(callWords({ method: "tools/list" })).toBe("tools/list");
    expect(recentCalls([{ a: 1 }, { a: 2 }, { a: 3 }] as never, 2)).toEqual([{ a: 3 }, { a: 2 }]);
  });
});
