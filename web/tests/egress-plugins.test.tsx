import { describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { EgressEnvironment, EgressPending, EgressPlugin, EgressRule, Plugin } from "../src/api/types";
import { EnvEgress } from "../src/components/EnvEgress";
import { PromptCard } from "../src/components/EgressPrompts";
import { PluginName } from "../src/components/PluginSource";
import {
  alwaysChoices,
  announcement,
  daemonRuleTip,
  decisionBody,
  isPluginQuestion,
  personRules,
  pluginMayAsk,
  pluginStateWords,
  ruleFor,
  ruleWhy,
  sentence,
  standingNote,
  whoAsked,
} from "../src/lib/egress";
import { renderApp, signIn, stubApi, sync, type Handler } from "./helpers";

// A plugin's way out (.agents/docs/design/plugin-egress.md): its question has two answers, once and the plugin, and no menu; its rules
// say they are for the plugin; the daemon's rules have no edit or delete; and a plugin that came from a package is never shown as one that shipped.

const question = (o: Partial<EgressPending> = {}): EgressPending => ({
  id: "q1",
  environment: "shop",
  machines: [],
  plugins: ["gossip"],
  destination: "github.com",
  port: 443,
  proto: "tcp",
  via: "proxy",
  kind: "connect",
  state: "waiting",
  attempts: 1,
  first_at: "2026-12-29T10:00:00Z",
  last_at: "2026-12-29T10:00:00Z",
  expires_at: "2026-12-29T10:02:00Z",
  suggestions: [{ host: "github.com", ports: [443], label: "github.com port 443" }],
  ...o,
});

const counters = { allowed: 7, denied: 1, refused: 2, limited: 0, failed: 0, restricted: 0, bytes_in: 0, bytes_out: 0 };
const gossip = (o: Partial<EgressPlugin> = {}): EgressPlugin => ({
  plugin: "gossip",
  environment: "shop",
  kind: "first_party",
  state: "ok",
  declared: ["github.com:443"],
  daemon_rules: true,
  connections: 1,
  muted: false,
  counters,
  ...o,
});
const rule = (o: Partial<EgressRule> = {}): EgressRule => ({
  id: "r1",
  environment: "shop",
  action: "allow",
  host: "github.com",
  proto: "tcp",
  ports: [443],
  source: "person",
  created_at: "2026-12-29T10:00:00Z",
  hits: 0,
  ...o,
});

describe("a plugin's question, as words and as an answer", () => {
  it("names the plugin, and is a plugin's question without machines", () => {
    const q = question();
    expect(isPluginQuestion(q)).toBe(true);
    expect(isPluginQuestion(question({ plugins: undefined, machines: ["web"] }))).toBe(false);
    expect(whoAsked(q)).toBe("gossip");
    expect(sentence(q)).toMatchObject({ who: "gossip", verb: "wants to reach", what: "github.com:443" });
    expect(sentence(question({ plugins: ["gossip", "pgbackup"] })).verb).toBe("want to reach");
    expect(announcement(q, 1)).toBe("Network request: gossip (plugin of shop) wants github.com port 443. 1 waiting.");
  });

  it("answers with once or plugin, and never the environment or a machine", () => {
    const q = question();
    expect(decisionBody(q, { kind: "once" })).toEqual({ decision: "allow", scope: "once" });
    expect(decisionBody(q, { kind: "always" })).toEqual({ decision: "allow", scope: "plugin" });
    expect(decisionBody(q, { kind: "deny" })).toEqual({ decision: "deny", scope: "once" });
    expect(decisionBody(q, { kind: "deny-always" })).toEqual({ decision: "deny", scope: "plugin" });
    // even a choice that only a machine's menu makes is the plugin's, and carries no rule or machine
    for (const c of [
      { kind: "suggestion", index: 0 },
      { kind: "machine", machine: "web" },
    ] as const) {
      const b = decisionBody(q, c);
      expect(b.scope).toBe("plugin");
      expect(b).not.toHaveProperty("rule");
      expect(b).not.toHaveProperty("machine");
    }
    // a machine's question is unchanged
    expect(decisionBody(question({ plugins: undefined, machines: ["web"] }), { kind: "always" })).toEqual({
      decision: "allow",
      scope: "environment",
    });
  });

  it("has no menu of wider choices", () => {
    expect(alwaysChoices(question())).toEqual([]);
    expect(alwaysChoices(question({ plugins: undefined, machines: ["web"] })).length).toBeGreaterThan(1);
  });

  it("says what was decided elsewhere, for the plugin", () => {
    expect(standingNote({ decision: "allow", scope: "plugin" })).toBe(
      "Already allowed always for the plugin in another window",
    );
    expect(standingNote({ decision: "deny", scope: "plugin" })).toBe(
      "Already denied always for the plugin in another window",
    );
  });
});

describe("the rules of a plugin", () => {
  it("says who a rule is for", () => {
    expect(ruleFor(rule())).toEqual({ kind: "environment" });
    expect(ruleFor(rule({ machine: "web" }))).toEqual({ kind: "machine", name: "web" });
    expect(ruleFor(rule({ plugin: "gossip" }))).toEqual({ kind: "plugin", name: "gossip" });
  });
  it("says why a rule is not in force when the plugin does not ask for it any more", () => {
    expect(ruleWhy({ state: "not_declared" })).toContain("not asked for by the plugin any more");
  });
  it("names the remote that made a rule of the daemon, from the words the daemon wrote", () => {
    expect(daemonRuleTip({ created_by: "gossip remote origin" })).toBe("made by the remote origin; remove the remote");
    expect(daemonRuleTip({ created_by: "gossip remote up‮stream" })).toContain("up�stream");
    expect(daemonRuleTip({ created_by: "daemon" })).toBe("made by the daemon; change what made it");
    expect(daemonRuleTip({})).toBe("made by the daemon; change what made it");
  });
  it("lists what a plugin may ask for, and the daemon's rules after it", () => {
    expect(pluginMayAsk(gossip())).toBe("github.com:443, the daemon's rules");
    expect(pluginMayAsk(gossip({ daemon_rules: false }))).toBe("github.com:443");
    expect(pluginMayAsk(gossip({ declared: [], daemon_rules: false }))).toBe("nothing");
    expect(pluginStateWords("ok")).toBe("Working");
    expect(pluginStateWords("stopped")).toBe("Machine stopped");
  });
  it("leaves the Vagrantfile's rules and the daemon's out of 'forget'", () => {
    expect(
      personRules([rule({ source: "spec" }), rule({ source: "person" }), rule({ source: "daemon" })]).map(
        (r) => r.source,
      ),
    ).toEqual(["person"]);
  });
});

const API = "/wei/1.0";
const overview = {
  enabled: true,
  helper: { state: "ok" },
  settings: { once_seconds: 300 },
  pending: [],
  authorities: [],
  upstream_requests: [],
  rules_revision: 1,
};
const envEgress = (o: Partial<EgressEnvironment> = {}): EgressEnvironment => ({
  environment: "shop",
  rules: [],
  pending: [],
  machines: [],
  plugins: [],
  inspection: { serve_cached_leaves: true },
  upstream_requests: [],
  ...o,
});
const pluginList = (...pl: Partial<Plugin>[]) => pl as Plugin[];
const handlers = (env: EgressEnvironment, plugins: Plugin[] = []): Handler[] => [
  (url) => (url === `${API}/egress` ? sync(overview) : undefined),
  (url) => (url === `${API}/environments/shop/egress` ? sync(env) : undefined),
  (url) => (url === `${API}/environments/shop/plugins` ? sync(plugins) : undefined),
  (url) => (url.startsWith(`${API}/environments/shop/egress/log`) ? sync({ entries: [] }) : undefined),
];
const packaged = {
  name: "pgbackup",
  source: { kind: "package", digest: "3f9a1c20" + "ab".repeat(28), publisher: "Acme Ltd", version: "1.2.0" },
} as unknown as Plugin;

describe("the card of a plugin's question", () => {
  const card = (q: EgressPending, env = envEgress({ plugins: [gossip()] }), pl: Plugin[] = []) => {
    const calls = stubApi(...handlers(env, pl), (url, init) =>
      url === `${API}/environments/shop/egress/pending/q1` && init.method === "POST"
        ? sync({ pending: { ...q, state: "decided" }, rules: [] })
        : undefined,
    );
    renderApp(() => <PromptCard pending={q} onceSeconds={300} />);
    return calls;
  };

  it("says which plugin of which environment wants what, with the plugin badge and four buttons", async () => {
    await signIn();
    card(question({ program: { name: "git", pid: 9 } }));
    const c = await screen.findByTestId("egress-card");
    expect(c.getAttribute("data-subject")).toBe("plugin");
    expect(c.textContent).toContain("gossip");
    expect(c.textContent).toContain("(plugin of shop)");
    expect(c.textContent).toContain("wants to reach");
    expect(c.textContent).toContain("github.com:443");
    expect(within(c).getByTestId("egress-plugin-badge").textContent).toBe("plugin");
    expect(within(c).queryByTestId("egress-third-party-badge")).toBeNull();
    expect(c.textContent).not.toContain("Program, as the machine reports it");
    expect(
      within(c)
        .getAllByRole("button")
        .map((b) => b.textContent),
    ).toEqual(["Allow once", "Allow always", "Deny", "Deny always"]);
    expect(within(c).queryByLabelText("Other ways to allow it always")).toBeNull();
    expect(c.getAttribute("aria-label")).toBe("gossip (plugin of shop) wants to reach github.com:443");
  });

  it("says third party for a plugin that is one, once the environment says so", async () => {
    await signIn();
    card(
      question({ plugins: ["pgbackup"] }),
      envEgress({ plugins: [gossip({ plugin: "pgbackup", kind: "third_party" })] }),
    );
    const c = await screen.findByTestId("egress-card");
    expect((await within(c).findByTestId("egress-third-party-badge")).textContent).toBe("third party");
  });

  it("shows the whole source of a plugin that is a package, as everywhere that names one", async () => {
    await signIn();
    card(
      question({ plugins: ["pgbackup"] }),
      envEgress({ plugins: [gossip({ plugin: "pgbackup", kind: "third_party" })] }),
      pluginList(packaged),
    );
    const c = await screen.findByTestId("egress-card");
    const src = await within(c).findByTestId("plugin-source");
    expect(src.textContent).toContain("Third-party");
    expect(src.textContent).toContain("Acme Ltd (claimed)");
    expect(src.textContent).toContain("sha256:3f9a1c20");
    expect(within(c).queryByTestId("egress-third-party-badge")).toBeNull();
  });

  it("is text, whatever the destination holds", async () => {
    await signIn();
    card(question({ destination: '<img src=x onerror="window.__pwned=1">.example‮' }));
    const c = await screen.findByTestId("egress-card");
    expect(c.querySelector("img, a, script")).toBeNull();
    expect(c.textContent).not.toContain("‮");
  });

  it("sends the plugin scope for Allow always and Deny always, and once for the others", async () => {
    await signIn();
    const user = userEvent.setup();
    const calls = card(question());
    const c = await screen.findByTestId("egress-card");
    const sent = () =>
      calls
        .filter((x) => x.init.method === "POST")
        .map((x) => JSON.parse(String(x.init.body)) as Record<string, unknown>);
    await user.click(within(c).getByRole("button", { name: "Allow always" }));
    await waitFor(() => expect(sent()).toEqual([{ decision: "allow", scope: "plugin" }]));
    await user.click(within(c).getByRole("button", { name: "Deny always" }));
    await waitFor(() => expect(sent().at(-1)).toEqual({ decision: "deny", scope: "plugin" }));
    await user.click(within(c).getByRole("button", { name: "Allow once" }));
    await waitFor(() => expect(sent().at(-1)).toEqual({ decision: "allow", scope: "once" }));
    for (const b of sent()) expect(["once", "plugin"]).toContain(b.scope);
  });
});

describe("the Plugins block and the rules of the Network section", () => {
  const section = async (env: EgressEnvironment, pl: Plugin[] = []) => {
    await signIn();
    stubApi(...handlers(env, pl));
    renderApp(() => <EnvEgress env="shop" />);
    return await screen.findByTestId("env-network");
  };
  const rules = [
    rule({ id: "r1", source: "daemon", plugin: "gossip", created_by: "gossip remote origin" }),
    rule({ id: "r2", source: "person", plugin: "gossip", host: "gist.github.com" }),
    rule({ id: "r3", source: "person", plugin: "gossip", host: "old.example", state: "not_declared" }),
    rule({ id: "r4", source: "person", host: "web-only.example", machine: "web" }),
    rule({ id: "r5", source: "person", host: "everyone.example" }),
  ];

  it("lists each plugin: state, via proxy, what it may ask for, counters", async () => {
    const s = await section(
      envEgress({
        plugins: [
          gossip(),
          gossip({
            plugin: "pgbackup",
            kind: "third_party",
            state: "down",
            reason: "Agent too old",
            declared: ["s3.example.org:443"],
            daemon_rules: false,
          }),
        ],
      }),
    );
    const g = await within(s).findByTestId("net-plugin-gossip");
    expect(g.textContent).toContain("via proxy");
    expect(within(g).getByTestId("net-plugin-state").textContent).toBe("Egress: Working");
    expect(within(g).getByTestId("net-plugin-declared").textContent).toContain("github.com:443, the daemon's rules");
    expect(within(g).getByTestId("net-plugin-counters").textContent).toContain("7 allowed, 1 denied, 2 refused");
    const p = within(s).getByTestId("net-plugin-pgbackup");
    expect(within(p).getByTestId("egress-third-party-badge").textContent).toBe("third party");
    expect(within(p).getByTestId("net-plugin-state").textContent).toBe("Egress: Not working");
    expect(within(p).getByTestId("net-plugin-reason").textContent).toBe("Agent too old");
    expect(within(p).getByTestId("net-plugin-declared").textContent).not.toContain("the daemon's rules");
  });

  it("has no Plugins block when no plugin has a way out", async () => {
    const s = await section(envEgress({ rules: [rule({ source: "person" })] }));
    await within(s).findByTestId("net-rules");
    expect(within(s).queryByTestId("net-plugins")).toBeNull();
  });

  it("has a For column: a machine, a plugin with its badge, or the environment", async () => {
    const s = await section(envEgress({ plugins: [gossip()], rules }));
    const table = await within(s).findByTestId("net-rules");
    expect(within(table).getByRole("columnheader", { name: "For" })).toBeTruthy();
    const forOf = (id: string) => {
      const row = [...table.querySelectorAll('[data-testid="net-rule"]')].find((r) => r.textContent?.includes(id))!;
      return row.querySelector('[data-testid="net-rule-for"]')!.textContent;
    };
    expect(forOf("everyone.example")).toBe("environment");
    expect(forOf("web-only.example")).toBe("web");
    expect(forOf("gist.github.com")).toBe("gossip plugin");
  });

  it("gives a rule of the daemon a badge and a tooltip, and neither edit nor delete", async () => {
    const s = await section(envEgress({ plugins: [gossip()], rules }));
    const table = await within(s).findByTestId("net-rules");
    const daemon = table.querySelector('tr[data-source="daemon"]') as HTMLElement;
    const badge = daemon.querySelector("td .badge")!;
    expect(badge.textContent).toBe("Daemon");
    expect(badge.getAttribute("title")).toBe("made by the remote origin; remove the remote");
    expect(within(daemon).queryAllByRole("button")).toHaveLength(0);
    expect(within(daemon).getByTestId("net-rule-daemon").getAttribute("title")).toBe(
      "made by the remote origin; remove the remote",
    );
    // a person's rule for the plugin has both, and one that is not asked for any more says so
    const mine = [...table.querySelectorAll('[data-source="person"]')].find((r) =>
      r.textContent?.includes("gist.github.com"),
    ) as HTMLElement;
    expect(within(mine).getByRole("button", { name: /^Edit the rule for gist/ })).toBeTruthy();
    expect(within(mine).getByRole("button", { name: /^Delete the rule for gist/ })).toBeTruthy();
    const old = [...table.querySelectorAll('[data-testid="net-rule"]')].find((r) =>
      r.textContent?.includes("old.example"),
    ) as HTMLElement;
    expect(within(old).getByTestId("net-rule-why").textContent).toContain("not asked for by the plugin any more");
  });

  it("deletes a plugin's rule by the plugin's route", async () => {
    await signIn();
    const calls = stubApi(
      (url, init) =>
        init.method === "DELETE" ? { body: { type: "sync", status_code: 200, metadata: {} } } : undefined,
      ...handlers(
        envEgress({ plugins: [gossip()], rules: [rule({ id: "r2", plugin: "gossip", host: "gist.github.com" })] }),
      ),
    );
    renderApp(() => <EnvEgress env="shop" />);
    const del = await screen.findByRole("button", { name: /^Delete the rule for gist/ });
    await userEvent.setup().click(del);
    await waitFor(() =>
      expect(calls.find((c) => c.init.method === "DELETE")?.url).toBe(
        `${API}/environments/shop/plugins/gossip/egress/rules/r2`,
      ),
    );
  });
});

describe("a plugin by its name on the egress pages", () => {
  it("carries where it comes from, as a package: Third-party, the claim, the digest", async () => {
    await signIn();
    stubApi(
      ...handlers(envEgress({ plugins: [gossip({ plugin: "pgbackup", kind: "third_party" })] }), pluginList(packaged)),
    );
    renderApp(() => <PluginName env="shop" name="pgbackup" />);
    await waitFor(() => expect(screen.getByTestId("plugin-source").getAttribute("data-source")).toBe("package"));
    expect(screen.getByTestId("plugin-source").textContent).toContain("Acme Ltd (claimed)");
  });
  it("says third party by the daemon's own word before the plugin list is read, and nothing for one that shipped", async () => {
    await signIn();
    stubApi(...handlers(envEgress({ plugins: [gossip(), gossip({ plugin: "pgbackup", kind: "third_party" })] })));
    renderApp(() => (
      <>
        <PluginName env="shop" name="gossip" />
        <PluginName env="shop" name="pgbackup" />
      </>
    ));
    await waitFor(() =>
      expect(document.querySelector('[data-plugin-ref="pgbackup"][data-source="package"]')).not.toBeNull(),
    );
    expect(document.querySelector('[data-plugin-ref="gossip"]')!.getAttribute("data-source")).toBe("builtin");
    expect(document.querySelectorAll('[data-testid="egress-third-party-badge"]')).toHaveLength(1);
  });
});
