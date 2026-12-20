import { beforeEach, describe, expect, it, vi } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { createSignal } from "solid-js";
import { CatalogSection } from "../src/components/CatalogSection";
import { LaunchDialog } from "../src/components/LaunchDialog";
import type { Box, CatalogBox, CatalogEntry, Parameter } from "../src/api/types";
import { checkParameter, launchBody } from "../src/lib/launch";
import { fail, renderApp, runningOps, serverReady, signIn, stubApi, sync } from "./helpers";

// The build's operation is watched through a stream that a test can't open: the dialogs get the events from here.
const watched = vi.hoisted(() => ({ w: undefined as undefined | { onEvent: (e: unknown) => void } }));
vi.mock("../src/api/opstream", () => ({
  watchOperation: (_id: string, w: { onEvent: (e: unknown) => void }) => {
    watched.w = w;
    return () => {};
  },
}));

const T = "2026-01-01T00:00:00Z";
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
const PARAMS = [
  par("password", { secret: true, title: "Password" }),
  par("license_key", {
    title: "Licence key",
    description: "From your licence e-mail.",
    required: true,
    pattern: "^[A-Z]{4}(-[A-Z]{4}){3}$",
    max_length: 19,
  }),
  par("team", { title: "Team", description: "Who pays.", default: "platform", pattern: "^[a-z]+$" }),
  par("ca_bundle", {
    title: "CA certificates",
    description: "In PEM.",
    default: "",
    multiline: true,
    max_length: 4096,
  }),
];
const box = (o: Partial<Box> = {}): Box => ({
  id: "a".repeat(64),
  name: "catalog/licensed",
  type: "container",
  version: "3",
  size_bytes: 1048576,
  added_at: T,
  parameters: PARAMS,
  ...o,
});
const opReply = sync({ id: "op1", action: "up", status: "running", created_at: T }, 202);
const listing = [
  (u: string) => (u === "/wei/1.0/environments" ? sync([]) : undefined),
  (u: string) => (u === "/wei/1.0/boxes" ? sync([box()]) : undefined),
];
const launchCall = (calls: { url: string; init: RequestInit }[]) => calls.find((c) => c.url.endsWith("/:launch"));
const KEY = "ABCD-EFGH-IJKL-MNOP";
const launchButton = () => screen.getByRole("button", { name: "Launch" }) as HTMLButtonElement;

beforeEach(async () => {
  await signIn();
});

describe("the Parameters group of the launch dialog", () => {
  it("has a field for each declared parameter, in order, and none for the secret one", async () => {
    stubApi(serverReady, runningOps(), ...listing);
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    const g = await screen.findByTestId("launch-parameters");
    expect((g as HTMLDetailsElement).open).toBe(true); // a parameter is required
    const labels = within(g)
      .getAllByRole("textbox")
      .map((x) => x.id);
    expect(labels).toEqual(["launch-param-license_key", "launch-param-team", "launch-param-ca_bundle"]);
    expect(within(g).queryByLabelText(/Password/)).toBeNull();
    expect(within(g).getByLabelText(/Licence key/).textContent).toBe("");
    expect(within(g).getByText("required")).toBeTruthy();
    expect(g.textContent).toContain("From your licence e-mail.");
    // the default is the placeholder, and the help says what an empty field means
    expect((within(g).getByLabelText(/Team/) as HTMLInputElement).placeholder).toBe("platform");
    expect(g.textContent).toContain("Left empty, it is platform.");
    // the Parameters come before More options
    const order = [...document.querySelectorAll(".launch-form details > summary")].map((x) => x.textContent);
    expect(order.slice(0, 2)).toEqual(["Parameters", "More options"]);
  });

  it("has a single-line input unless the parameter says multiline", async () => {
    stubApi(serverReady, runningOps(), ...listing);
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    const g = await screen.findByTestId("launch-parameters");
    expect(within(g).getByLabelText(/Licence key/).tagName).toBe("INPUT");
    expect(within(g).getByLabelText(/Team/).tagName).toBe("INPUT");
    expect(within(g).getByLabelText(/CA certificates/).tagName).toBe("TEXTAREA");
  });

  it("is closed, and not in the way, when nothing is required; and absent when the box declares none", async () => {
    stubApi(serverReady, runningOps(), ...listing);
    const r = renderApp(() => <LaunchDialog box={box({ parameters: [PARAMS[0]!, PARAMS[2]!] })} onClose={() => {}} />);
    expect(((await screen.findByTestId("launch-parameters")) as HTMLDetailsElement).open).toBe(false);
    expect(launchButton().disabled).toBe(false);
    r.unmount();
    renderApp(() => <LaunchDialog box={box({ parameters: undefined })} onClose={() => {}} />);
    await screen.findByLabelText("Name");
    expect(screen.queryByTestId("launch-parameters")).toBeNull();
    // a box whose only parameter is the daemon's password has nothing to ask either
  });

  it("keeps Launch off until the required answers are given and good, and says which are wanting", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing, (u, i) => (i.method === "POST" ? opReply : undefined));
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    const g = await screen.findByTestId("launch-parameters");
    await waitFor(() => expect(launchButton().disabled).toBe(true));
    expect(within(g).getByTestId("launch-parameters-wait").textContent).toContain("Licence key");
    await userEvent.type(within(g).getByLabelText(/Licence key/), "abcd");
    expect(launchButton().disabled).toBe(true); // given, but not good
    await userEvent.clear(within(g).getByLabelText(/Licence key/));
    await userEvent.type(within(g).getByLabelText(/Licence key/), KEY);
    expect(launchButton().disabled).toBe(false);
    expect(within(g).queryByTestId("launch-parameters-wait")).toBeNull();
    await userEvent.click(launchButton());
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(JSON.parse(launchCall(calls)!.init.body as string)).toEqual({
      name: "catalog-licensed",
      parameters: { license_key: KEY },
    });
  });

  it("sends what was answered and leaves a blank optional out, so that its default applies", async () => {
    const calls = stubApi(serverReady, runningOps(), ...listing, (u, i) => (i.method === "POST" ? opReply : undefined));
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    const g = await screen.findByTestId("launch-parameters");
    await userEvent.type(within(g).getByLabelText(/Licence key/), KEY);
    await userEvent.type(within(g).getByLabelText(/Team/), "data");
    await userEvent.type(within(g).getByLabelText(/CA certificates/), "line one{Enter}line two");
    await userEvent.click(launchButton());
    await waitFor(() => expect(launchCall(calls)).toBeTruthy());
    expect(JSON.parse(launchCall(calls)!.init.body as string).parameters).toEqual({
      license_key: KEY,
      team: "data",
      ca_bundle: "line one\nline two",
    });
  });

  it("checks a value when the field is left, without repeating it", async () => {
    stubApi(serverReady, runningOps(), ...listing);
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    const g = await screen.findByTestId("launch-parameters");
    const team = within(g).getByLabelText(/Team/);
    await userEvent.type(team, "NotLower1");
    expect(within(g).queryByText(/doesn't match/)).toBeNull(); // not until it is left
    await userEvent.tab();
    const m = await within(g).findByText(/doesn't match/);
    expect(m.textContent).toBe("This doesn't match ^[a-z]+$.");
    expect(m.textContent).not.toContain("NotLower1");
    expect(team.getAttribute("aria-invalid")).toBe("true");
    expect(team.getAttribute("aria-describedby")).toBe(m.id);
    // a long value is told by its count
    await userEvent.clear(team);
    await userEvent.type(within(g).getByLabelText(/Licence key/), `${KEY}XX`);
    await userEvent.tab();
    expect(await within(g).findByText("At most 19 characters; this has 21.")).toBeTruthy();
  });

  it("shows the daemon's refusal at the field and not as a second message", async () => {
    stubApi(serverReady, runningOps(), ...listing, (u, i) =>
      i.method === "POST"
        ? fail(400, "invalid request", {
            fields: [{ pointer: "/parameters/license_key", reason: "the value does not match ^[A-Z]{4}$" }],
          })
        : undefined,
    );
    renderApp(() => <LaunchDialog box={box()} onClose={() => {}} />);
    const g = await screen.findByTestId("launch-parameters");
    await userEvent.type(within(g).getByLabelText(/Licence key/), KEY);
    await userEvent.click(launchButton());
    const m = await within(g).findByText("the value does not match ^[A-Z]{4}$");
    expect(m.classList.contains("field-error")).toBe(true);
    expect(
      within(g)
        .getByLabelText(/Licence key/)
        .getAttribute("aria-invalid"),
    ).toBe("true");
    expect(screen.getByText("Some fields need another value. They are marked above.")).toBeTruthy();
  });

  it("shows what the box's author wrote as text, and cleans it", async () => {
    const hostile = par("x", {
      title: `<img src=x onerror="window.__pwned=1"> ‮evil`,
      description: "<script>window.__pwned=1</script>\u0007",
      default: "<b>d</b>",
    });
    stubApi(serverReady, runningOps(), ...listing);
    renderApp(() => <LaunchDialog box={box({ parameters: [hostile] })} onClose={() => {}} />);
    const g = await screen.findByTestId("launch-parameters");
    expect(g.querySelector("img, script, b")).toBeNull();
    expect(g.textContent).toContain('<img src=x onerror="window.__pwned=1"> �evil');
    expect(g.textContent).not.toContain("‮");
    expect((window as unknown as { __pwned?: number }).__pwned).toBeUndefined();
  });

  it("starts the answers over when another box is opened", async () => {
    stubApi(serverReady, runningOps(), ...listing);
    const [b, setB] = createSignal<Box>(box());
    renderApp(() => <LaunchDialog box={b()} onClose={() => {}} />);
    const g = await screen.findByTestId("launch-parameters");
    await userEvent.type(within(g).getByLabelText(/Licence key/), KEY);
    setB(box({ id: "c".repeat(64) }));
    await waitFor(() => expect((screen.getByLabelText(/Licence key/) as HTMLInputElement).value).toBe(""));
  });
});

describe("checking one answer", () => {
  const p = par("x", { pattern: "^[a-z]+$", max_length: 5 });
  it("takes a blank optional answer and refuses a blank required one", () => {
    expect(checkParameter(p, "")).toBeUndefined();
    expect(checkParameter(par("x", { required: true }), "")).toBe("This needs an answer.");
  });
  it("counts characters, not bytes", () => {
    expect(checkParameter(p, "abcde")).toBeUndefined();
    expect(checkParameter(par("x", { max_length: 2 }), "\u{1F600}\u{1F600}")).toBeUndefined();
    expect(checkParameter(p, "abcdef")).toBe("At most 5 characters; this has 6.");
  });
  it("refuses a line break in a single line and allows lines in a multi-line value", () => {
    expect(checkParameter(par("x"), "a\nb")).toBe("This is one line: it has a line break.");
    expect(checkParameter(par("x"), "a\u0007b")).toBe("This has a control character.");
    expect(checkParameter(par("x", { multiline: true }), "a\n\tb")).toBeUndefined();
    expect(checkParameter(par("x", { multiline: true }), "a\u0007b")).toBe(
      "This has a control character. Lines and tabs are fine.",
    );
  });
  it("leaves a pattern that the browser can't read to the daemon", () => {
    expect(checkParameter(par("x", { pattern: "^(?s:.*)$" }), "anything")).toBeUndefined();
  });
  it("builds a body with only the answers, and none when nothing was answered", () => {
    const f = { name: "m", cpus: "", memory: "", disk: "", ports: [], parameters: PARAMS };
    expect(launchBody({ ...f, answers: { team: "", license_key: KEY } }, false)).toEqual({
      name: "m",
      parameters: { license_key: KEY },
    });
    expect(launchBody({ ...f, answers: {} }, false)).toEqual({ name: "m" });
    // an answer for a name that the box does not declare is not sent
    expect(launchBody({ ...f, answers: { other: "x" } }, false)).toEqual({ name: "m" });
  });
});

describe("Launch on a catalog entry", () => {
  const cbox = (version: string, o: Partial<CatalogBox> = {}): CatalogBox => ({
    version,
    type: "container",
    built: false,
    recipe_hash: "a".repeat(64),
    outdated: false,
    ...o,
  });
  const entry = (o: Partial<CatalogEntry> = {}): CatalogEntry => ({
    name: "catalog/licensed",
    box: "catalog/licensed",
    title: "The licensed database",
    description: "About it.",
    licence: "x",
    upstream: "https://example.com/",
    origin: "/etc/wei/catalogs",
    types: ["container"],
    arch: ["amd64"],
    supported: true,
    egress: ["deb.debian.org:80,443"],
    versions: [{ version: "3", default: true }],
    boxes: [cbox("3")],
    parameters: PARAMS,
    ...o,
  });
  const handlers = (e: CatalogEntry) => [
    serverReady,
    runningOps(),
    (u: string) => (u === "/wei/1.0/box-catalog" ? sync([e]) : undefined),
    (u: string) => (u === "/wei/1.0/box-catalog/problems" ? sync([]) : undefined),
    (u: string, i: RequestInit) => (u === "/wei/1.0/boxes/:create" && i.method === "POST" ? sync(op, 202) : undefined),
  ];
  const op = { id: "op1", action: "box_create", status: "running", created_at: T };
  const row = async () => (await screen.findByTestId("catalog-catalog/licensed")) as HTMLElement;
  const done = (status: "succeeded" | "failed", error?: string) =>
    watched.w!.onEvent({ kind: "done", operation: { ...op, status, error } });

  it("hands over the built box at once", async () => {
    const launched: Box[] = [];
    stubApi(...handlers(entry({ boxes: [cbox("3", { built: true, box_id: "a".repeat(64) })] })));
    renderApp(() => <CatalogSection boxes={[box()]} onLaunch={(b) => launched.push(b)} />);
    await userEvent.click(within(await row()).getByRole("button", { name: "Launch catalog/licensed" }));
    expect(launched).toEqual([box()]);
    expect(screen.queryByRole("dialog")).toBeNull();
  });

  it("builds first when the box is not built, then hands it over", async () => {
    const launched: Box[] = [];
    const calls = stubApi(...handlers(entry()));
    const [boxes, setBoxes] = createSignal<Box[]>([]);
    renderApp(() => <CatalogSection boxes={boxes()} onLaunch={(b) => launched.push(b)} />);
    await userEvent.click(within(await row()).getByRole("button", { name: "Launch catalog/licensed" }));
    const d = await screen.findByRole("dialog", { name: "Build catalog/licensed, then launch" });
    expect(d.textContent).toContain("It is built first");
    await userEvent.click(within(d).getByRole("button", { name: "Build and launch" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith("/boxes/:create"))).toBe(true));
    expect(await within(d).findByText(/When the box is built, the dialog for launching a machine/)).toBeTruthy();
    expect(launched).toEqual([]);
    done("succeeded");
    await within(d).findByText(/The box is ready/);
    expect(launched).toEqual([]); // the box is not in the list yet
    setBoxes([box()]);
    await waitFor(() => expect(launched).toEqual([box()]));
  });

  it("stays in the build dialog, with the error, when the build fails", async () => {
    const launched: Box[] = [];
    stubApi(...handlers(entry()));
    const [boxes] = createSignal<Box[]>([]);
    renderApp(() => <CatalogSection boxes={boxes()} onLaunch={(b) => launched.push(b)} />);
    await userEvent.click(within(await row()).getByRole("button", { name: "Launch catalog/licensed" }));
    const d = await screen.findByRole("dialog", { name: "Build catalog/licensed, then launch" });
    await userEvent.click(within(d).getByRole("button", { name: "Build and launch" }));
    await waitFor(() => expect(watched.w).toBeTruthy());
    done("failed", "build: the build machine stopped");
    expect(await within(d).findByText(/Building the box failed. build: the build machine stopped/)).toBeTruthy();
    expect(within(d).queryByRole("button", { name: /Launch a machine/ })).toBeNull();
    expect(launched).toEqual([]);
  });

  it("leaves Build as it was: the dialog is titled Build and a built box is not launched by it", async () => {
    const launched: Box[] = [];
    stubApi(...handlers(entry()));
    renderApp(() => <CatalogSection boxes={[]} onLaunch={(b) => launched.push(b)} />);
    await userEvent.click(within(await row()).getByRole("button", { name: "Build catalog/licensed" }));
    const d = await screen.findByRole("dialog", { name: "Build catalog/licensed" });
    expect(within(d).getByRole("button", { name: "Build" })).toBeTruthy();
    expect(d.textContent).not.toContain("then the dialog for launching");
  });

  it("keeps Launch off for an entry that is not built for this computer, and says why", async () => {
    stubApi(...handlers(entry({ supported: false, arch: ["arm64"] })));
    renderApp(() => <CatalogSection boxes={[]} onLaunch={() => {}} />);
    const b = within(await row()).getByRole("button", { name: "Launch catalog/licensed" });
    expect(b.getAttribute("aria-disabled")).toBe("true");
    expect(b.getAttribute("title")).toContain("arm64");
  });
});
