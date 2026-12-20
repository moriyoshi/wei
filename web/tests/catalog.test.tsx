import { beforeEach, describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { CatalogSection } from "../src/components/CatalogSection";
import { BoxesPage } from "../src/pages/Boxes";
import { applyStateEvent } from "../src/api/state";
import { keys } from "../src/api/keys";
import { QueryClient } from "@tanstack/solid-query";
import type { Box, CatalogBox, CatalogEntry, CatalogProblem, Parameter } from "../src/api/types";
import { buildState, catalogStage, destination, problemWords } from "../src/lib/catalog";
import { fail, renderApp, runningOps, serverReady, signIn, stubApi, sync } from "./helpers";

const T = "2026-01-01T00:00:00Z";
const H = "a".repeat(64);

const par = (name: string, o: Partial<Parameter> = {}): Parameter => ({
  name,
  when: "machine",
  required: false,
  max_length: 256,
  secret: false,
  multiline: false,
  apply: "refuse",
  ...o,
});

const cbox = (version: string, o: Partial<CatalogBox> = {}): CatalogBox => ({
  version,
  type: "container",
  built: false,
  recipe_hash: H,
  outdated: false,
  ...o,
});
const entry = (name: string, o: Partial<CatalogEntry> = {}): CatalogEntry => ({
  name,
  box: `wei/${name}`,
  title: `The ${name} entry`,
  description: `About ${name}.`,
  licence: "Apache License 2.0",
  upstream: "https://example.com/",
  origin: "built-in",
  types: ["container"],
  arch: ["amd64"],
  supported: true,
  egress: ["deb.debian.org:80,443"],
  versions: [{ version: "1", default: true }],
  boxes: [cbox("1")],
  ...o,
});

const base = entry("base", {
  types: ["container", "vm"],
  versions: [{ version: "13", default: true }],
  boxes: [cbox("13", { built: true, box_id: "b".repeat(64), built_at: T }), cbox("13", { type: "vm" })],
});
const postgres = entry("postgres", {
  egress: ["deb.debian.org:80,443", "apt.postgresql.org:443"],
  versions: [
    { version: "18", default: false },
    { version: "17", default: true },
  ],
  boxes: [
    cbox("18", { built: true, outdated: true, reason: "its recipe has changed", box_id: "c".repeat(64), built_at: T }),
    cbox("17"),
  ],
  parameters: [
    par("password", { secret: true, title: "Password" }),
    par("database", { description: "The database to make.", default: "app", pattern: "^x$" }),
    par("license_key", { title: "Licence key", required: true, description: "Needed to start." }),
  ],
  service: {
    ports: [{ name: "postgres", port: 5432 }],
    credentials_volume: "{{machine}}-credentials",
    credentials_keys: ["password"],
    connection: "postgres://x",
  },
});
const k3s = entry("k3s", { grants: ["nesting"], egress: ["github.com:443"], preview: true });
const team = entry("catalog/shop", { box: "catalog/shop", origin: "/etc/wei/catalogs" });
const foreign = entry("far", { supported: false, arch: ["arm64"] });
const ENTRIES = [base, postgres, k3s, team, foreign];

const PROBLEMS: CatalogProblem[] = [
  {
    origin: "/etc/wei/catalogs",
    path: "typo.yaml",
    entry: "typo",
    pointer: "/egres",
    reason: "unknown field\u0007 (known: arch, base)",
  },
  { origin: "/etc/wei/catalogs", reason: "not a directory" },
];

const op = { id: "op1", action: "box_create", status: "running", created_at: T };
const catalogHandlers = (o: { entries?: CatalogEntry[]; problems?: CatalogProblem[] | "missing" } = {}) => [
  serverReady,
  runningOps(),
  (u: string) => (u === "/wei/1.0/box-catalog" ? sync(o.entries ?? ENTRIES) : undefined),
  (u: string) =>
    u === "/wei/1.0/box-catalog/problems"
      ? o.problems === "missing"
        ? fail(404, "No such endpoint.")
        : sync(o.problems ?? PROBLEMS)
      : undefined,
];
const row = async (box: string) => (await screen.findByTestId(`catalog-${box}`)) as HTMLElement;

beforeEach(async () => {
  await signIn();
});

describe("the catalog on the Boxes page", () => {
  it("lists the entries with their source, versions, what they need and which are built", async () => {
    stubApi(...catalogHandlers());
    renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    const pg = await row("wei/postgres");
    expect(pg.textContent).toContain("Built in");
    expect(pg.textContent).toContain("Service");
    // the default version is marked, and what the build may reach is listed
    expect(within(pg).getByText("default").parentElement!.textContent).toContain("17");
    expect(within(pg).getByText("apt.postgresql.org")).toBeTruthy();
    // 18 is built from an older recipe; 17 is not built (it has no badge)
    expect(pg.textContent).toContain("18: out of date");
    expect(pg.textContent).not.toContain("17: built");
    // a team entry says where it came from
    const t = await row("catalog/shop");
    expect(t.textContent).toContain("Team");
    expect(t.textContent).toContain("/etc/wei/catalogs");
    // a grant is a named need, a young project is marked, a box with two types says which type is built
    expect((await row("wei/k3s")).textContent).toContain("Nesting");
    expect((await row("wei/k3s")).textContent).toContain("Preview");
    expect((await row("wei/base")).textContent).toContain("13 container: built");
    expect((await row("wei/base")).textContent).not.toContain("13 vm");
    expect(screen.getByRole("table", { name: "Catalog of ready-made boxes" })).toBeTruthy();
  });

  it("shows the refused entries with the file and the field, and cleans the text of the file", async () => {
    stubApi(...catalogHandlers());
    renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    const t = await screen.findByRole("table", { name: "Catalog entries that were left out" });
    const rows = within(t).getAllByRole("row");
    expect(rows).toHaveLength(3);
    expect(rows[1]!.textContent).toContain("typo.yaml");
    expect(rows[1]!.textContent).toContain("/egres");
    expect(rows[1]!.textContent).toContain("unknown field� (known: arch, base)");
    // a refusal of the directory as a whole has no field
    expect(rows[2]!.textContent).toContain("not a directory");
    expect(screen.getByText(/restart the daemon/)).toBeTruthy();
  });

  it("says nothing about refused entries when there are none, or when the daemon has no such route", async () => {
    stubApi(...catalogHandlers({ problems: [] }));
    const r = renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    await row("wei/base");
    expect(screen.queryByTestId("catalog-problems")).toBeNull();
    r.unmount();
    stubApi(...catalogHandlers({ problems: "missing" }));
    renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    await row("wei/base");
    expect(screen.queryByTestId("catalog-problems")).toBeNull();
  });

  it("keeps Build off for an entry that is not built for this computer, and says why", async () => {
    stubApi(...catalogHandlers());
    renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    const b = within(await row("wei/far")).getByRole("button", { name: "Build wei/far" });
    expect(b.getAttribute("aria-disabled")).toBe("true");
    expect(b.getAttribute("title")).toContain("arm64");
  });

  it("builds the chosen version and type, shows the stages, and offers a machine from the box", async () => {
    const built: Box = {
      id: "d".repeat(64),
      name: "wei/postgres",
      version: "18",
      type: "container",
      size_bytes: 1,
      added_at: T,
    };
    const calls = stubApi(
      ...catalogHandlers(),
      (u, i) => (u === "/wei/1.0/boxes/:create" && i.method === "POST" ? sync(op, 202) : undefined),
      (u) => (u.startsWith("/wei/1.0/operations/op1/events") ? { status: 200, body: "" } : undefined),
    );
    renderApp(() => <CatalogSection boxes={[built]} onLaunch={() => {}} />);
    await userEvent.click(within(await row("wei/postgres")).getByRole("button", { name: "Build wei/postgres" }));
    const d = await screen.findByRole("dialog", { name: "Build wei/postgres" });
    // the default version is chosen, and what the build may reach is in the dialog
    const v = within(d).getByLabelText("Version") as HTMLSelectElement;
    expect(v.value).toBe("17");
    expect(within(d).getByTestId("catalog-reach").textContent).toContain("apt.postgresql.org:443");
    expect(within(d).getByTestId("catalog-state").textContent).toContain("is not built here yet");
    // 18 is out of date: the daemon's reason is shown and building it again replaces it
    await userEvent.selectOptions(v, "18");
    expect(within(d).getByTestId("catalog-state").getAttribute("data-state")).toBe("outdated");
    expect(within(d).getByTestId("catalog-state").textContent).toContain("its recipe has changed");
    await userEvent.click(within(d).getByRole("button", { name: "Build" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/boxes/:create"))).toBe(true));
    const body = JSON.parse(calls.find((c) => c.url.endsWith("/boxes/:create"))!.init.body as string);
    expect(body).toEqual({ catalog: { name: "postgres", version: "18", type: "container" } });
    expect(await screen.findByRole("list", { name: "Stages" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
  });

  it("builds a box that is built from the current recipe again only with force, and says so on the button", async () => {
    const calls = stubApi(
      ...catalogHandlers(),
      (u, i) => (u === "/wei/1.0/boxes/:create" && i.method === "POST" ? sync(op, 202) : undefined),
      (u) => (u.startsWith("/wei/1.0/operations/op1/events") ? { status: 200, body: "" } : undefined),
    );
    renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    await userEvent.click(within(await row("wei/base")).getByRole("button", { name: "Build wei/base" }));
    const d = await screen.findByRole("dialog", { name: "Build wei/base" });
    // there is one version, so only the type is chosen (container is the entry's first)
    expect(within(d).queryByLabelText("Version")).toBeNull();
    expect((within(d).getByLabelText("Type") as HTMLSelectElement).value).toBe("container");
    expect(within(d).getByTestId("catalog-state").getAttribute("data-state")).toBe("built");
    await userEvent.click(within(d).getByRole("button", { name: "Build again" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/boxes/:create"))).toBe(true));
    expect(JSON.parse(calls.find((c) => c.url.endsWith("/boxes/:create"))!.init.body as string)).toEqual({
      catalog: { name: "base", version: "13", type: "container" },
      force: true,
    });
  });

  it("gives the type vm its own state, and a built box a Launch button that hands over the box", async () => {
    const launched: Box[] = [];
    const box: Box = {
      id: "b".repeat(64),
      name: "wei/base",
      version: "13",
      type: "container",
      size_bytes: 1,
      added_at: T,
    };
    stubApi(...catalogHandlers());
    renderApp(() => <CatalogSection boxes={[box]} onLaunch={(b) => launched.push(b)} />);
    await userEvent.click(within(await row("wei/base")).getByRole("button", { name: "Build wei/base" }));
    const d = await screen.findByRole("dialog", { name: "Build wei/base" });
    await userEvent.selectOptions(within(d).getByLabelText("Type"), "vm");
    expect(within(d).getByTestId("catalog-state").getAttribute("data-state")).toBe("missing");
    expect(within(d).queryByRole("button", { name: /Launch a machine/ })).toBeNull();
    await userEvent.selectOptions(within(d).getByLabelText("Type"), "container");
    await userEvent.click(within(d).getByRole("button", { name: "Launch a machine..." }));
    expect(launched).toEqual([box]);
  });

  it("shows what the daemon refuses with, inside the dialog", async () => {
    stubApi(...catalogHandlers(), (u, i) =>
      u === "/wei/1.0/boxes/:create" && i.method === "POST"
        ? fail(501, "this daemon has no egress feature to isolate the build with (egress.enabled)")
        : undefined,
    );
    renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    await userEvent.click(within(await row("wei/k3s")).getByRole("button", { name: "Build wei/k3s" }));
    const d = await screen.findByRole("dialog", { name: "Build wei/k3s" });
    await userEvent.click(within(d).getByRole("button", { name: "Build" }));
    expect((await within(d).findByRole("alert")).textContent).toContain("no egress feature");
    // the form stays, so the person can read it and close
    expect(within(d).getByRole("button", { name: "Build" })).toBeTruthy();
  });

  it("explains the entry in the dialog: nesting, the service and where it came from", async () => {
    stubApi(...catalogHandlers());
    renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    await userEvent.click(within(await row("wei/k3s")).getByRole("button", { name: "Build wei/k3s" }));
    const d = await screen.findByRole("dialog", { name: "Build wei/k3s" });
    expect(d.textContent).toContain("security.nesting");
    expect(
      within(d)
        .getByRole("link", { name: /example\.com/ })
        .getAttribute("rel"),
    ).toContain("noopener");
  });
});

describe("what an entry asks for", () => {
  it("lists the parameters in the entry's facts, with no secret value and no word of the old option", async () => {
    stubApi(...catalogHandlers());
    renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    await userEvent.click(within(await row("wei/postgres")).getByRole("button", { name: "Build wei/postgres" }));
    const d = await screen.findByRole("dialog", { name: "Build wei/postgres" });
    const list = within(d).getByTestId("catalog-parameters");
    const items = within(list).getAllByRole("listitem");
    expect(items.map((x) => x.textContent)).toEqual([
      "password (made by the daemon, never shown)",
      "database (default app)The database to make.",
      "license_key (required)Needed to start.",
    ]);
    expect(d.textContent).toContain('i.parameter "NAME", "VALUE"');
    expect(d.textContent).not.toContain("service_option");
    expect(d.textContent).not.toContain("Options");
  });

  it("shows no Parameters line for an entry that has none", async () => {
    stubApi(...catalogHandlers());
    renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    await userEvent.click(within(await row("wei/k3s")).getByRole("button", { name: "Build wei/k3s" }));
    const d = await screen.findByRole("dialog", { name: "Build wei/k3s" });
    expect(within(d).queryByTestId("catalog-parameters")).toBeNull();
  });
});

describe("the running operations of the Boxes page", () => {
  const ops = (o: object) => [serverReady, runningOps([{ ...op, ...o }])];
  it("calls a box_create without an environment a build of the catalog, with no Windows progress", async () => {
    stubApi(...ops({}), ...catalogHandlers().slice(2), (u) => (u === "/wei/1.0/boxes" ? sync([]) : undefined));
    renderApp(() => <BoxesPage />);
    expect(await screen.findByText(/Building a box of the catalog/)).toBeTruthy();
    expect(screen.queryByText(/Creating a Windows box/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Show progress" })).toBeNull();
  });

  it("keeps calling one made in an environment of its own a Windows box", async () => {
    stubApi(...ops({ environment: "winbuild" }), ...catalogHandlers().slice(2), (u) =>
      u === "/wei/1.0/boxes" ? sync([]) : undefined,
    );
    renderApp(() => <BoxesPage />);
    expect(await screen.findByText(/Creating a Windows box/)).toBeTruthy();
    expect(screen.getByRole("button", { name: "Show progress" })).toBeTruthy();
  });
});

describe("what the catalog needs of the page's data", () => {
  it("is asked again when the boxes change", () => {
    const qc = new QueryClient();
    qc.setQueryData(keys.boxCatalog, [base]);
    applyStateEvent(qc, { kind: "boxes" });
    expect(qc.getQueryState(keys.boxCatalog)?.isInvalidated).toBe(true);
  });

  it("works out how a box stands, from what the daemon says", () => {
    expect(buildState(cbox("1"))).toBe("missing");
    expect(buildState(cbox("1", { built: true }))).toBe("built");
    expect(buildState(cbox("1", { built: true, outdated: true }))).toBe("outdated");
    // an entry that can't be built here has no recipe hash
    expect(buildState(cbox("1", { recipe_hash: "" }))).toBe("cant");
    expect(buildState(undefined)).toBe("cant");
  });

  it("reads the stage from the steps, and the host and ports of a destination", () => {
    expect(catalogStage(["Stage: resolve", "Stage: build", "something else"])).toBe("build");
    expect(catalogStage(["Stage: nonsense"])).toBeUndefined();
    expect(destination("deb.debian.org:80,443")).toEqual({ host: "deb.debian.org", ports: "80,443" });
    expect(destination("example.com")).toEqual({ host: "example.com", ports: "" });
  });

  it("cleans a refusal's text", () => {
    const w = problemWords({ origin: "/d", path: "a‎b.yaml", pointer: "/x", reason: "bad\u0000" });
    expect(w.file).toBe("a�b.yaml");
    expect(w.reason).toBe("bad�");
  });
});
