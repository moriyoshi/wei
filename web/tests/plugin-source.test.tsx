import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { createSignal } from "solid-js";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type {
  ChangeEntry,
  Environment,
  Plugin,
  PluginPackage,
  PluginPolicy,
  PluginProposal,
  Volume,
} from "../src/api/types";
import { ChangeTable } from "../src/components/ChangeTable";
import { EnvPlugins } from "../src/components/EnvPlugins";
import { EnvVolumes } from "../src/components/EnvVolumes";
import { PluginProposalCard } from "../src/components/MachineRequests";
import { PackagesList, PluginReviewDialog, reviewOfPackage } from "../src/components/PluginPackages";
import { DestroyDetails } from "../src/components/ActionBar";
import { RemoveEnvironmentDialog } from "../src/components/RemoveEnvironment";
import { fail, renderApp, signIn, stubApi, sync, type Handler } from "./helpers";

// Every place that shows a plugin by its name says where it comes from, in the name's own place: a "Third-party" badge, the publisher as a claim
// and the first 8 digits of the digest. This file walks the places: it renders each with a third-party package and fails when one leaves the
// badge out. A place that is added later and lists plugins must either use `PluginRef`/`SourceBadge` (and be walked here) or say why not.

const DIGEST = "3f9a1c20" + "ab".repeat(28);
const MIB = 1024 * 1024;

const manifest = (hash: string) => ({
  hash,
  memory_mib: 128,
  cpus: 1,
  image: { kind: "embedded", needs_programs: [] },
  volumes: [],
  egress: [],
  callbacks: [],
  permissions: [
    { id: "volume:data", kind: "volume", summary: "Keeps its data in a volume.", class: "standard" },
    { id: "serves-machines:status", kind: "serves-machines", summary: "Machines can call status.", class: "standard" },
  ],
  endpoints: [],
});
const review = {
  statements: ["It runs in a container with no network card."],
  not_allowed: "A third party may not ask for loopback listeners.",
  disk_limit: "enforced",
  elevated: false,
  limits: { memory_mib: 128, cpus: 1, processes: 64, volume_bytes: 64 * MIB, root_disk_mib: 256 },
  serves_machines: true,
};
const pkg = (over: Partial<PluginPackage> = {}): PluginPackage => ({
  digest: DIGEST,
  size: 12345,
  local_name: "pgbackup",
  name: "pgbackup",
  version: "1.2.0",
  publisher: "Acme Ltd",
  title: "Postgres backup",
  description: "Dumps databases.",
  architecture: "amd64",
  staged_at: "2026-12-28T10:00:00Z",
  manifest: manifest("h-pg") as unknown as PluginPackage["manifest"],
  review: review as PluginPackage["review"],
  enabled_in: [],
  signature: { state: "none" },
  ...over,
});
const builtin = {
  name: "certs",
  environment: "shop",
  title: "Certificate manager",
  description: "Issues certificates.",
  enabled: false,
  state: "off",
  manifest: manifest("h-certs"),
  links: [],
  counters: { calls: 0, refused: 0, errors: 0 },
  restarts: 0,
  source: { kind: "builtin" },
} as unknown as Plugin;
const third = {
  ...builtin,
  name: "pgbackup",
  title: "Postgres backup",
  description: "Dumps databases.",
  manifest: manifest("h-pg"),
  source: { kind: "package", digest: DIGEST, version: "1.2.0", publisher: "Acme Ltd" },
  review,
} as unknown as Plugin;
const policy: PluginPolicy = {
  mode: "any",
  sources: ["file"],
  require_signature: false,
  url_allow: [],
  allow: [],
  max_per_environment: 8,
  max_memory_mib: 512,
  max_cpus: 2,
  max_volume_mib: 1024,
  max_package_mib: 64,
  max_image_mib: 512,
  max_image_entries: 20000,
  require_disk_quota: false,
  disk_limit: "enforced",
  forbid: [],
};

const API = "/wei/1.0";
const handlers = (o: { policy?: PluginPolicy } = {}): Handler[] => [
  (url, init) =>
    url === `${API}/environments/shop/plugins` && (init.method ?? "GET") === "GET" ? sync([builtin, third]) : undefined,
  (url) => (url === `${API}/plugin-packages` ? sync([pkg()]) : undefined),
  (url) => (url === `${API}/config/plugins` ? sync(o.policy ?? policy) : undefined),
];

/** The badge of a third-party package in `root`: all of it (word, publisher as a claim, digest), and no link made of it. */
function expectThirdParty(root: HTMLElement | Document, count = 1) {
  const sel = '[data-plugin-ref="pgbackup"], [data-testid="plugin-pgbackup"]';
  const refs = [...(root instanceof HTMLElement && root.matches(sel) ? [root] : []), ...root.querySelectorAll(sel)];
  expect(refs.length, "a place that shows pgbackup by its name").toBeGreaterThanOrEqual(count);
  for (const r of refs) {
    const src = r.querySelector('[data-testid="plugin-source"]');
    expect(src, `a ${r.tagName} that names pgbackup has the source next to it`).not.toBeNull();
    expect(src!.getAttribute("data-source")).toBe("package");
    expect(src!.textContent).toContain("Third-party");
    expect(src!.textContent).toContain("Acme Ltd (claimed)");
    expect(src!.textContent).toContain("sha256:3f9a1c20");
    expect(src!.querySelector("a")).toBeNull();
  }
}

describe("the plugins of an environment", () => {
  it("shows Built in on the card of a plugin that ships and Third-party, the claim and the digest on a package's", async () => {
    await signIn();
    stubApi(...handlers());
    const r = renderApp(() => <EnvPlugins env="shop" />);
    const card = await screen.findByTestId("plugin-pgbackup");
    expectThirdParty(card);
    expect(card.getAttribute("data-source")).toBe("package");
    // the card is called by the local name; the publisher's title is in the frame that says whose words they are
    expect(within(card).getByRole("heading", { name: "pgbackup" })).toBeTruthy();
    expect(within(card).getByTestId("plugin-publisher-text").textContent).toContain("Written by the publisher");
    expect(within(card).getByTestId("plugin-publisher-text").textContent).toContain("Postgres backup");
    const certs = await screen.findByTestId("plugin-certs");
    expect(certs.getAttribute("data-source")).toBe("builtin");
    expect(within(certs).getByTestId("plugin-source").textContent).toBe("Built in");
    expect(within(certs).queryByTestId("plugin-third-party")).toBeNull();
    r.unmount();
  });
});

describe("every place that names a plugin carries where it comes from", () => {
  it("the Plugins tab: the card and the list of packages that are on nowhere", async () => {
    await signIn();
    stubApi(...handlers());
    renderApp(() => <EnvPlugins env="shop" />);
    const list = await screen.findByTestId("plugin-packages");
    expectThirdParty(list);
    expectThirdParty(await screen.findByTestId("plugin-pgbackup"));
  });

  it("the change log", async () => {
    await signIn();
    stubApi(...handlers());
    const e = (subject: string): ChangeEntry => ({
      id: "1",
      time: "2026-12-28T10:00:00Z",
      environment: "shop",
      kind: "plugin",
      action: "enable",
      subject,
      by: "person",
      by_class: "person",
      outcome: "ok",
    });
    renderApp(() => <ChangeTable entries={[e("pgbackup"), e("certs")]} caption="Changes" showEnv />);
    const rows = await screen.findAllByTestId("change");
    await waitFor(() => expectThirdParty(rows[0]!));
    // the plugin that ships is its name alone
    expect(rows[1]!.querySelector('[data-testid="plugin-source"]')).toBeNull();
    expect(rows[1]!.textContent).toContain("certs");
  });

  it("a volume that holds a plugin's data", async () => {
    await signIn();
    stubApi(...handlers(), (url) =>
      url === `${API}/environments/shop/volumes`
        ? sync([
            {
              name: "wei-plugin-pgbackup",
              environment: "shop",
              kind: "shared",
              source: "plugin:pgbackup",
              size_bytes: 2 * MIB,
              members: [],
              attachments: [],
            } as unknown as Volume,
          ])
        : undefined,
    );
    renderApp(() => <EnvVolumes env={{ name: "shop", machines: [] } as unknown as Environment} />);
    const card = await screen.findByTestId("volume-wei-plugin-pgbackup");
    await waitFor(() => expectThirdParty(card));
  });

  it("the question about removing an environment, which says whose data goes with it", async () => {
    await signIn();
    stubApi(...handlers(), (url) =>
      url === `${API}/environments/shop/volumes`
        ? sync([
            {
              name: "wei-plugin-pgbackup",
              environment: "shop",
              kind: "shared",
              source: "plugin:pgbackup",
              size_bytes: 2 * MIB,
              members: [],
              attachments: [],
            } as unknown as Volume,
          ])
        : undefined,
    );
    function Harness() {
      const [open, setOpen] = createSignal(true);
      return (
        <RemoveEnvironmentDialog
          env={{ name: "shop", machines: [] } as unknown as Environment}
          open={open()}
          onClose={() => setOpen(false)}
        />
      );
    }
    renderApp(() => <Harness />);
    const note = await screen.findByTestId("remove-env-plugins");
    await waitFor(() => expectThirdParty(note));
  });

  it("the Destroy dialog's word that a launched environment stays with its plugin", async () => {
    await signIn();
    stubApi(...handlers(), (url) =>
      url === `${API}/environments/shop/volumes`
        ? sync([
            {
              name: "wei-plugin-pgbackup",
              environment: "shop",
              kind: "shared",
              source: "plugin:pgbackup",
              size_bytes: 2 * MIB,
              members: [],
              attachments: [],
            } as unknown as Volume,
          ])
        : undefined,
    );
    const env = {
      name: "shop",
      launched_from: "team/web",
      machines: [{ name: "shop", state: "running", type: "container" }],
    } as unknown as Environment;
    renderApp(() => <DestroyDetails env={env} all={env} names={["shop"]} />);
    const note = await screen.findByTestId("destroy-stays");
    expect(note.textContent).toContain("The environment stays");
    await waitFor(() => expectThirdParty(note));
  });

  it("the card in the tray of requests for a plugin that a Vagrantfile lists", async () => {
    await signIn();
    stubApi(...handlers());
    const proposal: PluginProposal = { environment: "shop", plugin: "pgbackup", title: "Postgres backup" };
    renderApp(() => <PluginProposalCard proposal={proposal} />);
    const card = await screen.findByTestId("plugin-proposal-card");
    await waitFor(() => expectThirdParty(card));
  });

  it("the review dialog", async () => {
    await signIn();
    stubApi(...handlers());
    renderApp(() => <PluginReviewDialog env="shop" data={reviewOfPackage(pkg())} open onClose={() => {}} />);
    const origin = await screen.findByTestId("review-origin");
    expectThirdParty(origin);
  });
});

describe("a place that lists plugins is walked here", () => {
  // The source files that read a list of plugins, or a plugin's data, or the log's plugin entries. Each is walked above (the `it`s) or is on the
  // short list of files that can only ever name a plugin that ships with the daemon, with the reason.
  const WALKED = new Set([
    "components/EnvPlugins.tsx",
    "components/PluginPackages.tsx",
    "components/PluginSource.tsx",
    "components/ChangeTable.tsx",
    "components/EnvVolumes.tsx",
    "components/RemoveEnvironment.tsx",
    "components/ActionBar.tsx",
    "components/AddMachineDialog.tsx",
    "components/MachineRequests.tsx",
  ]);
  const SHIPPED_ONLY: Record<string, string> = {
    "components/EnvEgress.tsx":
      "offers the certificate manager (certs) by name; a plugin of the Plugins block and the For column goes through PluginName (PluginSource.tsx), walked in egress-plugins.test.tsx",
    "components/PluginUpdate.tsx":
      "parts of a plugin's card (update, rollback, settings, proposals): the card's own header shows where it comes from",
    "components/PluginSkills.tsx":
      "the skills list of a plugin's card, manifest view and review dialog: it is given the plugin's name, and where the plugin comes from is shown by the card's header and the dialog's origin; walked in plugin-skills.test.tsx",
    "components/PluginTrust.tsx": "the publishers' keys (the trust list): it names keys, and no plugin",
    "api/plugins.ts": "the queries themselves",
    "api/gossip.ts":
      "asks which environments have Gossip, which ships with the daemon, on: it names that one plugin and no other",
    "api/certs.ts":
      "asks which environments have the certificate manager (certs), which ships with the daemon, on: it names that one plugin and no other",
    "components/logs/StorePrompt.tsx":
      "offers to turn on the log store plugin (imbh), which ships with the daemon, by name: it names that one plugin and no other",
    "pages/Environments.tsx":
      "the Gossip tab is there while the plugin gossip, which ships with the daemon, is on: it names no other plugin",
    "api/types.ts": "types",
    "api/state.ts": "the state stream's cache handling",
    "api/keys.ts": "query keys",
    "api/volumes.ts": "the queries of volumes",
    "lib/plugins.ts": "helpers",
    "lib/volumes.ts": "helpers (pluginDataOf)",
    "lib/changes.ts": "the words of an entry; ChangeTable shows the name",
    "lib/launch.ts": "the catalog's plugin images: boxes, not plugins",
    "api/catalog.ts": "the catalog's plugin images: boxes, not plugins",
  };
  const MARKERS =
    /useEnvPlugins|usePluginPackages|usePluginSources|usePluginsOverview|pluginDataOf|PluginProposal\b|kind === "plugin"|plugin:\$\{|"plugin-/;
  function walk(dir: string, out: string[] = []): string[] {
    for (const f of readdirSync(dir)) {
      const p = join(dir, f);
      if (statSync(p).isDirectory()) walk(p, out);
      else if (/\.(ts|tsx)$/.test(f) && f !== "schema.d.ts") out.push(p);
    }
    return out;
  }
  it("is listed, or says why it can't show a third party's plugin", () => {
    const root = join(__dirname, "..", "src");
    const unknown: string[] = [];
    for (const file of walk(root)) {
      const rel = file.slice(root.length + 1);
      if (WALKED.has(rel) || SHIPPED_ONLY[rel]) continue;
      if (MARKERS.test(readFileSync(file, "utf8"))) unknown.push(rel);
    }
    expect(unknown, "files that read plugins and are neither walked in this file nor listed with a reason").toEqual([]);
  });

  it("uses the shared badge in every file that is walked", () => {
    const root = join(__dirname, "..", "src");
    for (const rel of WALKED) {
      if (rel === "components/PluginSource.tsx") continue;
      const text = readFileSync(join(root, rel), "utf8");
      expect(text, rel).toMatch(/PluginRef|SourceBadge/);
    }
  });
});

describe("the review dialog", () => {
  const open = async (over: Partial<PluginPackage> = {}, calls?: { url: string; init: RequestInit }[]) => {
    await signIn();
    const c = stubApi(
      (url, init) =>
        url === `${API}/environments/shop/plugins/pgbackup` && init.method === "PUT" ? sync({ ...third }) : undefined,
      (url) =>
        url === `${API}/environments`
          ? sync([{ name: "shop", machines: [{ name: "web" }, { name: "db" }] }])
          : undefined,
      ...handlers(),
    );
    calls?.push(...c);
    renderApp(() => <PluginReviewDialog env="shop" data={reviewOfPackage(pkg(over))} open onClose={() => {}} />);
    return { calls: c, dialog: await screen.findByRole("dialog", { name: "Review pgbackup" }) };
  };
  const puts = (calls: { url: string; init: RequestInit }[]) =>
    calls.filter((c) => c.init.method === "PUT").map((c) => ({ url: c.url, body: JSON.parse(String(c.init.body)) }));

  it("has the sections in order and keeps the Accept button off until the machines are chosen", async () => {
    const { calls, dialog } = await open();
    const heads = within(dialog)
      .getAllByRole("heading", { level: 3 })
      .map((h) => h.textContent);
    expect(heads).toEqual(["Where it comes from", "What it is", "What it may do", "Limits", "What the daemon says"]);
    expect(within(dialog).getByTestId("review-machines")).toBeTruthy();
    const accept = within(dialog).getByRole("button", { name: "Accept and turn on" }) as HTMLButtonElement;
    expect(accept.disabled).toBe(true);
    // nothing is chosen for the person
    expect((within(dialog).getByTestId("machines-all") as HTMLInputElement).checked).toBe(false);
    expect((within(dialog).getByTestId("machines-only") as HTMLInputElement).checked).toBe(false);
    await userEvent.click(within(dialog).getByTestId("machines-all"));
    expect(accept.disabled).toBe(false);
    await userEvent.click(accept);
    await waitFor(() => expect(puts(calls)).toHaveLength(1));
    expect(puts(calls)[0]).toEqual({
      url: `${API}/environments/shop/plugins/pgbackup`,
      body: { enabled: true, accept: "h-pg", package: DIGEST, machines: { all: true, names: [] } },
    });
  });

  it("sends the machines that were ticked, and none is not an answer", async () => {
    const { calls, dialog } = await open();
    await userEvent.click(within(dialog).getByTestId("machines-only"));
    const accept = within(dialog).getByRole("button", { name: "Accept and turn on" }) as HTMLButtonElement;
    expect(accept.disabled).toBe(true);
    await userEvent.click(await within(dialog).findByTestId("machine-db"));
    expect(accept.disabled).toBe(false);
    await userEvent.click(accept);
    await waitFor(() => expect(puts(calls)).toHaveLength(1));
    expect(puts(calls)[0]!.body.machines).toEqual({ all: false, names: ["db"] });
  });

  it("has no machines part, and sends no machines, for a plugin that serves none", async () => {
    const { calls, dialog } = await open({ review: { ...review, serves_machines: false } as PluginPackage["review"] });
    expect(within(dialog).queryByTestId("review-machines")).toBeNull();
    const accept = within(dialog).getByRole("button", { name: "Accept and turn on" }) as HTMLButtonElement;
    expect(accept.disabled).toBe(false);
    await userEvent.click(accept);
    await waitFor(() => expect(puts(calls)).toHaveLength(1));
    expect(puts(calls)[0]!.body).toEqual({ enabled: true, accept: "h-pg", package: DIGEST });
  });

  it("asks for a box that names the plugin when the review is elevated, and lists the elevated permission first", async () => {
    const m = manifest("h-pg") as unknown as PluginPackage["manifest"];
    m.permissions = [
      { id: "volume:data", kind: "volume", summary: "Keeps its data.", class: "standard" },
      { id: "callback:machines.list", kind: "callback", summary: "Asks which machines exist.", class: "elevated" },
    ];
    const { dialog } = await open({
      manifest: m,
      review: { ...review, elevated: true, serves_machines: false } as PluginPackage["review"],
    });
    const items = within(dialog).getAllByTestId("review-permission");
    expect(items[0]!.getAttribute("data-class")).toBe("elevated");
    expect(items[0]!.textContent).toContain("elevated");
    const accept = within(dialog).getByRole("button", { name: "Accept and turn on" }) as HTMLButtonElement;
    expect(accept.disabled).toBe(true);
    const box = within(dialog).getByRole("checkbox", {
      name: "I understand that pgbackup is elevated: it can ask the daemon about this environment.",
    });
    await userEvent.click(box);
    expect(accept.disabled).toBe(false);
    await userEvent.click(box);
    expect(accept.disabled).toBe(true);
  });

  it("shows the publisher's words as text in a frame that says whose they are, and makes no element of them", async () => {
    const { dialog } = await open({
      title: '<img src=x onerror="window.__x=1">Evil',
      description: "<script>window.__x=2</script>‮ reversed",
      publisher: "<b>Acme</b>",
      version: "1<svg onload=1>",
      readme: "# Title\n<iframe src=//evil>",
    });
    const frame = within(dialog).getByTestId("review-publisher-text");
    expect(frame.textContent).toContain("Written by the publisher");
    expect(frame.textContent).toContain('<img src=x onerror="window.__x=1">Evil');
    expect(frame.textContent).toContain("<script>window.__x=2</script>� reversed");
    expect(dialog.querySelector("img, script, iframe, svg, b")).toBeNull();
    expect(within(dialog).getByTestId("review-publisher").textContent).toBe("<b>Acme</b> (claimed)");
    expect(within(dialog).getByTestId("review-readme-text").textContent).toContain("<iframe src=//evil>");
    expect(document.querySelectorAll("img, script, iframe, svg").length).toBe(0);
  });

  it("shows the daemon's refusal of the accept with its field", async () => {
    await signIn();
    stubApi(
      (url, init) =>
        url === `${API}/environments/shop/plugins/pgbackup` && init.method === "PUT"
          ? fail(400, "invalid request: /machines: names at least one machine", {
              fields: [{ pointer: "/machines/names", reason: "names at least one machine" }],
            })
          : undefined,
      ...handlers(),
    );
    renderApp(() => (
      <PluginReviewDialog
        env="shop"
        data={reviewOfPackage(pkg({ review: { ...review, serves_machines: false } as PluginPackage["review"] }))}
        open
        onClose={() => {}}
      />
    ));
    const dialog = await screen.findByRole("dialog", { name: "Review pgbackup" });
    await userEvent.click(within(dialog).getByRole("button", { name: "Accept and turn on" }));
    const alert = await within(dialog).findByRole("alert");
    expect(alert.textContent).toContain("/machines/names");
  });
});

describe("the list of packages", () => {
  it("lists only those that no environment has on, with Review and Uninstall", async () => {
    await signIn();
    stubApi((url) =>
      url === `${API}/plugin-packages`
        ? sync([pkg(), pkg({ digest: "9".repeat(64), local_name: "busy", enabled_in: ["shop"] })])
        : undefined,
    );
    renderApp(() => <PackagesList env="shop" />);
    const rows = await screen.findAllByTestId("package-row");
    expect(rows.map((r) => r.getAttribute("data-package"))).toEqual(["pgbackup"]);
    expect(within(rows[0]!).getByRole("button", { name: /Review and turn on/ })).toBeTruthy();
    expect(within(rows[0]!).getByRole("button", { name: /Uninstall/ })).toBeTruthy();
  });
});
