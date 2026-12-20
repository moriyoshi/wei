import { beforeEach, describe, expect, it } from "vitest";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join } from "node:path";
import { screen, waitFor, within, render } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { createSignal } from "solid-js";
import { QueryClient, QueryClientProvider } from "@tanstack/solid-query";
import { Router } from "@solidjs/router";
import { RestartBanner, RestartPendingBadge } from "../src/components/Lifecycle";
import { UpOptionsDialog } from "../src/components/ActionDialogs";
import { ChangeTable } from "../src/components/ChangeTable";
import { ParametersCard } from "../src/pages/machine/Parameters";
import { useEnvironments } from "../src/api/queries";
import { applyStateEvent } from "../src/api/state";
import { keys } from "../src/api/keys";
import type {
  ChangeEntry,
  Environment,
  Machine,
  MachineLifecycle,
  MachineParameter,
  Operation,
} from "../src/api/types";
import { actionWords, KIND_CHOICES, KIND_WORDS } from "../src/lib/changes";
import { failedSentence, joinNames, plainLines, restartWindow, snapshotName } from "../src/lib/lifecycle";
import { label } from "../src/lib/rules";
import { renderApp, serverInfo, serverReady, signIn, stubApi, sync, fail, type Handler } from "./helpers";

beforeEach(async () => {
  await signIn();
});

const T = "2026-12-25T10:00:00Z";
const lc = (o: Partial<MachineLifecycle> = {}): MachineLifecycle => ({
  supported: true,
  phase: "idle",
  launcher: { kind: "unit", state: "ready", restart_timeout: 300 },
  ...o,
});
const machine = (o: Partial<Machine> = {}): Machine => ({
  name: "store",
  state: "running",
  type: "container",
  box: "wei/postgres",
  autostart: true,
  orphaned: false,
  spec_pending: false,
  instance: "blog-store",
  ...o,
});
const env = (machines: Machine[]): Environment => ({
  name: "blog",
  project_path: "/p",
  spec_updated_at: T,
  host_steps: false,
  machines,
});
const pending = (...names: string[]) => names.map((name) => ({ name, apply: "restart" as const }));
const op = (o: Partial<Operation>): Operation => ({
  id: "op1",
  action: "app_restart",
  status: "running",
  environment: "blog",
  machines: ["store"],
  created_at: T,
  ...o,
});

const RESTART = "/wei/1.0/environments/blog/machines/store/:restart-app";
const SNAPSHOT = /\/wei\/1\.0\/environments\/blog\/machines\/store\/snapshots\/wei-pre-restart-[0-9TZ]+$/;

/** The daemon's list of operations for the machine (and the running ones), as a test sets it. */
const operations =
  (list: () => Operation[]): Handler =>
  (u) =>
    u.startsWith("/wei/1.0/operations?") ? sync(list()) : undefined;
const restartStarted: Handler = (u, init) =>
  u === RESTART && init.method === "POST" ? sync(op({ id: "restart1" }), 202) : undefined;
type Calls = { url: string; init: RequestInit }[];
const posted = (calls: Calls) => calls.filter((c) => c.url === RESTART);
const BANNER_TEXT = "log_level changed. The application needs a restart to use it.";
const bannerText = async () => (await screen.findByTestId("restart-text")).textContent?.replace(/\s+/g, " ").trim();

/** The banner for a machine that a test changes, as the state stream does. */
function setup(first: Machine, ...handlers: Handler[]) {
  const [m, setM] = createSignal(first);
  const calls = stubApi(
    serverReady,
    operations(() => []),
    ...handlers,
  );
  renderApp(() => <RestartBanner env={env([m()])} m={m()} />);
  return { setM, calls };
}

describe("the banner", () => {
  it("shows what waits for a restart, from the machine's state, and goes when the state clears", async () => {
    const { setM } = setup(machine({ lifecycle: lc({ pending: pending("log_level") }) }));
    expect(await bannerText()).toBe(BANNER_TEXT);
    expect(screen.getByRole("button", { name: "Restart application" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Not now" })).toBeTruthy();
    expect(screen.getByRole("status", { name: "Restart of the application" })).toBeTruthy();
    setM(machine({ lifecycle: lc() }));
    await waitFor(() => expect(screen.queryByTestId("restart-banner")).toBeNull());
    // and back, with two names
    setM(machine({ lifecycle: lc({ pending: pending("log_level", "maxmemory") }) }));
    expect(await bannerText()).toBe("log_level and maxmemory changed. The application needs a restart to use them.");
  });

  it("is not there for a machine with nothing pending, with no lifecycle, or whose pending list is empty", () => {
    for (const m of [machine(), machine({ lifecycle: lc() }), machine({ lifecycle: lc({ pending: [] }) })]) {
      stubApi(
        serverReady,
        operations(() => []),
      );
      const r = renderApp(() => <RestartBanner env={env([m])} m={m} />);
      expect(screen.queryByTestId("restart-banner")).toBeNull();
      r.unmount();
    }
  });

  it("'Not now' turns it away for this page view, and a new change brings it back", async () => {
    const user = userEvent.setup();
    const { setM } = setup(machine({ lifecycle: lc({ pending: pending("log_level") }) }));
    await bannerText();
    await user.click(screen.getByRole("button", { name: "Not now" }));
    expect(screen.queryByTestId("restart-banner")).toBeNull();
    setM(machine({ lifecycle: lc({ pending: pending("log_level", "databases") }) }));
    expect(await bannerText()).toBe("log_level and databases changed. The application needs a restart to use them.");
  });

  it("names the parameters as text: markup, controls, direction marks and a very long name stay text and are cut", async () => {
    const long = "x".repeat(300);
    setup(
      machine({
        lifecycle: lc({ pending: pending("<img src=x onerror=alert(1)>", "a‮b\u0007c", long) }),
      }),
    );
    const t = await screen.findByTestId("restart-text");
    expect(t.querySelector("img")).toBeNull();
    expect(t.textContent).toContain("<img src=x onerror=alert(1)>");
    expect(t.textContent).not.toMatch(/[‮\u0007]/);
    expect(t.textContent).toContain("a�b�c");
    expect(t.textContent!.length).toBeLessThan(200);
  });

  it("offers the button off, with the reason, when the machine isn't running", async () => {
    setup(machine({ state: "poweroff", lifecycle: lc({ pending: pending("log_level") }) }));
    const b = await screen.findByRole("button", { name: "Restart application" });
    expect(b.getAttribute("aria-disabled")).toBe("true");
    expect(b.getAttribute("title")).toBe("The machine isn't running.");
  });

  it("says a box with no launcher, and an agent that can't, as the reason", async () => {
    setup(machine({ lifecycle: { supported: true, phase: "idle", pending: pending("a") } }));
    expect((await screen.findByRole("button", { name: "Restart application" })).getAttribute("title")).toBe(
      "This machine's box has no launcher to restart.",
    );
  });

  it("says that it is restarting while the phase is restarting, with the log of the operation", async () => {
    const calls = stubApi(
      serverReady,
      operations(() => [op({})]),
    );
    renderApp(() => (
      <RestartBanner env={env([])} m={machine({ lifecycle: lc({ phase: "restarting", pending: pending("a") }) })} />
    ));
    expect(await bannerText()).toBe("Restarting the application...");
    await waitFor(() =>
      expect((screen.getByRole("link", { name: "View log" }) as HTMLAnchorElement).href).toContain("/activity/op1"),
    );
    expect(screen.queryByRole("button", { name: "Restart application" })).toBeNull();
    expect(calls.length).toBeGreaterThan(0);
  });
});

describe("the confirmation", () => {
  const withPending = () =>
    machine({
      lifecycle: lc({
        pending: pending("log_level"),
        launcher: { kind: "unit", state: "ready", restart_timeout: 300 },
      }),
    });

  it("opens from the button and restarts nothing: the call is made only by the confirm button", async () => {
    const user = userEvent.setup();
    const { calls } = setup(withPending(), restartStarted);
    await user.click(await screen.findByRole("button", { name: "Restart application" }));
    const d = await screen.findByRole("dialog", { name: "Restart the application" });
    expect(d.textContent).toContain("unavailable");
    expect(d.textContent).toContain("up to 5 minutes");
    expect(d.textContent).toContain("log_level");
    expect(d.textContent).toContain("If it does not come back, nothing is rolled back");
    const box = within(d).getByRole("checkbox", { name: /Take a snapshot first/ }) as HTMLInputElement;
    expect(box.checked).toBe(false);
    expect(posted(calls)).toHaveLength(0);
    // Cancel leaves it as it was
    await user.click(within(d).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(posted(calls)).toHaveLength(0);
    // confirm
    await user.click(await screen.findByRole("button", { name: "Restart application" }));
    const d2 = await screen.findByRole("dialog", { name: "Restart the application" });
    await user.click(within(d2).getByRole("button", { name: "Restart application" }));
    await waitFor(() => expect(posted(calls)).toHaveLength(1));
    expect(posted(calls)[0]!.init.method).toBe("POST");
    expect(posted(calls)[0]!.init.body).toBe("{}");
    expect(calls.filter((c) => c.url.includes("/snapshots/"))).toHaveLength(0);
    expect(calls.filter((c) => /:up|:reload/.test(c.url))).toHaveLength(0);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("says the box's own time: a launcher that may take 90 seconds, or 20 minutes", async () => {
    const user = userEvent.setup();
    const slow = machine({
      lifecycle: lc({ pending: pending("a"), launcher: { kind: "unit", state: "ready", restart_timeout: 1200 } }),
    });
    setup(slow);
    await user.click(await screen.findByRole("button", { name: "Restart application" }));
    expect((await screen.findByRole("dialog")).textContent).toContain("up to 20 minutes");
    expect(restartWindow(90)).toBe("up to 90 seconds");
    expect(restartWindow(undefined)).toBe("up to 5 minutes");
  });

  it("with 'Take a snapshot first' saves the snapshot, waits for it, then restarts, in that order", async () => {
    const user = userEvent.setup();
    const { calls } = setup(
      withPending(),
      (u, init) =>
        SNAPSHOT.test(u) && init.method === "PUT" ? sync(op({ id: "snap1", action: "snapshot_save" }), 202) : undefined,
      (u) =>
        u === "/wei/1.0/operations/snap1"
          ? sync(op({ id: "snap1", action: "snapshot_save", status: "succeeded" }))
          : undefined,
      restartStarted,
    );
    await user.click(await screen.findByRole("button", { name: "Restart application" }));
    const d = await screen.findByRole("dialog");
    await user.click(within(d).getByRole("checkbox", { name: /Take a snapshot first/ }));
    await user.click(within(d).getByRole("button", { name: "Restart application" }));
    await waitFor(() => expect(posted(calls)).toHaveLength(1));
    const urls = calls.map((c) => `${c.init.method ?? "GET"} ${c.url}`);
    const put = urls.findIndex((u) => u.startsWith("PUT ") && SNAPSHOT.test(u.slice(4)));
    const waited = urls.indexOf("GET /wei/1.0/operations/snap1");
    const restart = urls.indexOf(`POST ${RESTART}`);
    expect(put).toBeGreaterThanOrEqual(0);
    expect(waited).toBeGreaterThan(put);
    expect(restart).toBeGreaterThan(waited);
    // not forced: a snapshot of that name that exists is a refusal, not replaced
    expect(JSON.parse(String(calls[put]!.init.body))).toEqual({ force: false });
  });

  it("does not restart when the snapshot fails, and shows why", async () => {
    const user = userEvent.setup();
    const { calls } = setup(
      withPending(),
      (u, init) =>
        SNAPSHOT.test(u) && init.method === "PUT" ? sync(op({ id: "snap1", action: "snapshot_save" }), 202) : undefined,
      (u) =>
        u === "/wei/1.0/operations/snap1"
          ? sync(op({ id: "snap1", action: "snapshot_save", status: "failed", error: "no space left on device" }))
          : undefined,
      restartStarted,
    );
    await user.click(await screen.findByRole("button", { name: "Restart application" }));
    const d = await screen.findByRole("dialog");
    await user.click(within(d).getByRole("checkbox", { name: /Take a snapshot first/ }));
    await user.click(within(d).getByRole("button", { name: "Restart application" }));
    const alert = await within(d).findByRole("alert");
    expect(alert.textContent).toContain("no space left on device");
    expect(alert.textContent).toContain("The application was not restarted");
    expect(posted(calls)).toHaveLength(0);
    expect(screen.getByRole("dialog")).toBeTruthy();
  });

  it("does not restart when the snapshot call itself is refused", async () => {
    const user = userEvent.setup();
    const { calls } = setup(
      withPending(),
      (u, init) =>
        SNAPSHOT.test(u) && init.method === "PUT" ? fail(409, "Snapshot wei-pre-restart-x already exists.") : undefined,
      restartStarted,
    );
    await user.click(await screen.findByRole("button", { name: "Restart application" }));
    const d = await screen.findByRole("dialog");
    await user.click(within(d).getByRole("checkbox", { name: /Take a snapshot first/ }));
    await user.click(within(d).getByRole("button", { name: "Restart application" }));
    expect((await within(d).findByRole("alert")).textContent).toContain("already exists");
    expect(posted(calls)).toHaveLength(0);
  });

  it("shows the daemon's refusal of the restart in the dialog, naming it, and keeps the dialog", async () => {
    const user = userEvent.setup();
    setup(withPending(), (u) =>
      u === RESTART
        ? fail(409, "The machine is not running.", {
            fields: [{ pointer: "/machine/lifecycle/launcher", reason: "x" }],
          })
        : undefined,
    );
    await user.click(await screen.findByRole("button", { name: "Restart application" }));
    const d = await screen.findByRole("dialog");
    await user.click(within(d).getByRole("button", { name: "Restart application" }));
    expect((await within(d).findByRole("alert")).textContent).toContain("The machine is not running.");
  });
});

describe("a restart that failed", () => {
  const ERR =
    "the application did not come back: nothing listens on port 6379 (nothing was rolled back: change the answer back and run `up`, or restore a snapshot)";
  const failedOp = op({
    id: "r1",
    status: "failed",
    error: ERR,
    finished_at: "2026-12-25T10:05:00Z",
    created_at: "2026-12-25T10:04:00Z",
  });

  it("shows the operation's error once, says nothing was rolled back, links to the log and keeps the restart pending", async () => {
    stubApi(
      serverReady,
      operations(() => [failedOp]),
    );
    const m = machine({
      lifecycle: lc({
        pending: pending("databases"),
        launcher: { kind: "unit", state: "failed", restart_timeout: 300 },
      }),
    });
    renderApp(() => <RestartBanner env={env([m])} m={m} />);
    await waitFor(() => expect(screen.getByTestId("restart-text").textContent).toContain("did not come back"));
    const t = await bannerText();
    expect(t).toBe(ERR[0]!.toUpperCase() + ERR.slice(1));
    expect(t!.match(/did not come back/g)).toHaveLength(1);
    expect(screen.getByTestId("restart-more").textContent).toContain(
      "Nothing was rolled back, and the restart stays pending until one works.",
    );
    expect((screen.getByRole("link", { name: "View log" }) as HTMLAnchorElement).href).toContain("/activity/r1");
    expect(screen.getByRole("button", { name: "Restart again" })).toBeTruthy();
    // pending stays in the state, so the plain pending view is not shown instead
    expect(screen.queryByText(/needs a restart to use/)).toBeNull();
  });

  it("prefixes an error that does not say it, and cleans and cuts the text of the box", () => {
    expect(failedSentence("the unit failed")).toBe("The application did not come back: the unit failed");
    expect(failedSentence(undefined)).toBe("The application did not come back.");
    const s = failedSentence("<b>x</b>‮\u0000" + "y".repeat(1000));
    expect(s).not.toMatch(/[‮\u0000]/);
    expect(s.length).toBeLessThan(450);
  });

  it("is the plain banner again once a hook ran after the failure (the answer was changed and applied again)", async () => {
    stubApi(
      serverReady,
      operations(() => [failedOp]),
    );
    const m = machine({
      lifecycle: lc({
        pending: pending("databases"),
        last: { hook: "configure", ok: true, at: "2026-12-25T10:30:00Z" },
      }),
    });
    renderApp(() => <RestartBanner env={env([m])} m={m} />);
    expect(await bannerText()).toBe("databases changed. The application needs a restart to use it.");
  });

  it("shows nothing when a restart failed but nothing is pending any more", async () => {
    stubApi(
      serverReady,
      operations(() => [failedOp]),
    );
    const m = machine({ lifecycle: lc() });
    renderApp(() => <RestartBanner env={env([m])} m={m} />);
    expect(screen.queryByTestId("restart-banner")).toBeNull();
  });
});

describe("another window", () => {
  it("shows and clears the banner from the state stream's events, without a reload", async () => {
    stubApi(
      serverReady,
      operations(() => []),
    );
    const qc = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    qc.setQueryData(keys.server, serverInfo());
    const first = env([machine({ lifecycle: lc() })]);
    qc.setQueryData(keys.environments, [first]);
    function Page() {
      const q = useEnvironments();
      const m = () => q.data?.find((e) => e.name === "blog")?.machines.find((x) => x.name === "store");
      return (
        <>
          <RestartPendingBadge m={m()!} />
          <RestartBanner env={q.data![0]!} m={m()!} />
        </>
      );
    }
    render(() => (
      <QueryClientProvider client={qc}>
        <Router root={(p) => <>{p.children}</>}>{[{ path: "*", component: Page }]}</Router>
      </QueryClientProvider>
    ));
    expect(screen.queryByTestId("restart-banner")).toBeNull();
    applyStateEvent(qc, {
      kind: "environment",
      environment: env([machine({ lifecycle: lc({ pending: pending("log_level") }) })]),
    });
    expect(await bannerText()).toBe(BANNER_TEXT);
    expect(screen.getByTestId("restart-pending-badge").textContent).toBe("Restart pending");
    applyStateEvent(qc, { kind: "environment", environment: env([machine({ lifecycle: lc() })]) });
    await waitFor(() => expect(screen.queryByTestId("restart-banner")).toBeNull());
    expect(screen.queryByTestId("restart-pending-badge")).toBeNull();
  });
});

describe("the web never restarts in the same click as a save", () => {
  it("up (and up with options) sends no restart_app, whatever the machine is waiting for", async () => {
    const user = userEvent.setup();
    const m = machine({ lifecycle: lc({ pending: pending("log_level") }) });
    const calls = stubApi(
      serverReady,
      operations(() => []),
      (u, init) =>
        u === "/wei/1.0/environments/blog/:up" && init.method === "POST"
          ? sync(op({ id: "up1", action: "up" }), 202)
          : undefined,
    );
    renderApp(() => (
      <UpOptionsDialog
        action="up"
        scope={{ env: env([m]), machines: ["store"], single: true }}
        open
        onClose={() => {}}
      />
    ));
    await user.click(await screen.findByRole("button", { name: "Up" }));
    await waitFor(() => expect(calls.some((c) => c.url.endsWith(":up"))).toBe(true));
    const up = calls.find((c) => c.url.endsWith(":up"))!;
    expect(JSON.parse(String(up.init.body))).not.toHaveProperty("restart_app");
    expect(String(up.init.body)).not.toContain("restart_app");
    expect(calls.some((c) => c.url === RESTART)).toBe(false);
  });

  it("no code of the page names restart_app (the generated schema is the one place); a client that wants it must add it on purpose, and this test", () => {
    const hits: string[] = [];
    const walk = (dir: string) => {
      for (const f of readdirSync(dir)) {
        const p = join(dir, f);
        if (statSync(p).isDirectory()) walk(p);
        else if (
          /\.(ts|tsx)$/.test(f) &&
          !p.endsWith(join("api", "schema.d.ts")) &&
          /restart_app/.test(readFileSync(p, "utf8"))
        )
          hits.push(p);
      }
    };
    walk(join(__dirname, "..", "src"));
    expect(hits).toEqual([]);
  });
});

const par = (o: Partial<MachineParameter> & { name: string }): MachineParameter => ({
  value: "",
  apply: "refuse",
  ...o,
});

describe("the Parameters card", () => {
  it("lists name, title, value and what a change needs, for each apply", () => {
    stubApi(serverReady);
    renderApp(() => (
      <ParametersCard
        m={machine({
          parameters: [
            par({ name: "zone", title: "Zone", value: "east", apply: "refuse" }),
            par({ name: "log_level", title: "Log level", value: "notice", apply: "none" }),
            par({ name: "maxmemory", title: "Memory limit", value: "256mb", apply: "configure" }),
            par({ name: "databases", title: "Databases", value: "16", apply: "restart" }),
          ],
        })}
      />
    ));
    const rows = screen.getAllByTestId("param-row");
    expect(rows.map((r) => r.getAttribute("data-param"))).toEqual(["zone", "log_level", "maxmemory", "databases"]);
    expect(rows.map((r) => within(r).getByTestId("param-apply").textContent)).toEqual([
      "fixed when the machine is made",
      "applied at once",
      "applied by the box's configure step",
      "applied after a restart",
    ]);
    expect(rows[0]!.textContent).toContain("Zone");
    expect(rows[0]!.textContent).toContain("east");
    expect(screen.getByRole("table", { name: /Parameters of this machine/ })).toBeTruthy();
  });

  it("marks a parameter that waits for a restart with the words and a tone, and the others as they were", () => {
    stubApi(serverReady);
    renderApp(() => (
      <ParametersCard
        m={machine({
          lifecycle: lc({ pending: pending("databases") }),
          parameters: [
            par({ name: "databases", value: "32", apply: "restart" }),
            par({ name: "tls", value: "x", apply: "restart" }),
          ],
        })}
      />
    ));
    const [a, b] = screen.getAllByTestId("param-apply");
    expect(a!.textContent).toBe("applied after restart");
    expect(a!.className).toContain("warn");
    expect(b!.textContent).toBe("applied after a restart");
  });

  it("is not there when the machine has no parameters", () => {
    stubApi(serverReady);
    renderApp(() => (
      <>
        <ParametersCard m={machine()} />
        <ParametersCard m={machine({ parameters: [] })} />
      </>
    ));
    expect(screen.queryByTestId("parameters-pane")).toBeNull();
  });

  it("shows a hostile value as text: markup, controls, direction marks and a long word stay text, folded to one value", async () => {
    const user = userEvent.setup();
    stubApi(serverReady);
    const long = "A".repeat(1024);
    renderApp(() => (
      <ParametersCard
        m={machine({
          parameters: [
            par({ name: "markup", value: "<img src=x onerror=alert(1)><script>alert(2)</script>" }),
            par({ name: "controls", value: "a\u0000b\u001b[31mc\u007fd‮evil" }),
            par({ name: "long", value: long, truncated: true }),
            par({ name: "lines", value: "-----BEGIN-----\r\nline two\r\nline three\r\n-----END-----" }),
            par({ name: "empty", value: "" }),
            par({ name: "<b>evil title</b>", title: "<i>t</i>‮", value: "v" }),
          ],
        })}
      />
    ));
    const pane = screen.getByTestId("parameters-pane");
    expect(pane.querySelector("img, script, b, i")).toBeNull();
    const row = (n: string) => pane.querySelector(`[data-param="${n}"]`) as HTMLElement;
    expect(row("markup").textContent).toContain("<img src=x onerror=alert(1)><script>alert(2)</script>");
    expect(row("controls").textContent).not.toMatch(/[\u0000\u001b\u007f‮]/);
    expect(row("controls").textContent).toContain("a�b�[31mc�d�evil");
    // the long one is folded, says (cut), and can be opened
    expect(within(row("long")).getByTestId("param-cut").textContent).toBe("(cut)");
    const lt = within(row("long")).getByTestId("param-text");
    expect(lt.className).not.toContain("open");
    await user.click(within(row("long")).getByRole("button", { name: "Show all of long" }));
    expect(within(row("long")).getByTestId("param-text").className).toContain("open");
    expect(within(row("long")).getByRole("button", { name: "Show less of long" }).getAttribute("aria-expanded")).toBe(
      "true",
    );
    // several lines: the first line only until opened, and the count says how many
    const lines = within(row("lines"));
    expect(lines.getByTestId("param-text").textContent).toBe("-----BEGIN-----");
    expect(lines.getByRole("button", { name: "Show all of lines" }).textContent).toContain("(4 lines)");
    await user.click(lines.getByRole("button", { name: "Show all of lines" }));
    expect(lines.getByTestId("param-text").textContent).toBe("-----BEGIN-----\nline two\nline three\n-----END-----");
    // an empty value, and the title as text
    expect(row("empty").textContent).toContain("(empty)");
    expect(pane.textContent).toContain("<b>evil title</b>");
    expect(pane.textContent).toContain("<i>t</i>�");
  });

  it("keeps an opened value open when the state is sent again", async () => {
    const user = userEvent.setup();
    stubApi(serverReady);
    const [m, setM] = createSignal(
      machine({ parameters: [par({ name: "cert", value: "a\nb" }), par({ name: "x", value: "1" })] }),
    );
    renderApp(() => <ParametersCard m={m()} />);
    await user.click(screen.getByRole("button", { name: "Show all of cert" }));
    expect(screen.getByRole("button", { name: "Show less of cert" })).toBeTruthy();
    setM(machine({ parameters: [par({ name: "cert", value: "a\nb" }), par({ name: "x", value: "2" })] }));
    expect(screen.getByRole("button", { name: "Show less of cert" })).toBeTruthy();
    expect(screen.getByTestId("parameters-pane").textContent).toContain("2");
  });

  it("never lists the service's password, even if something sent it", () => {
    stubApi(serverReady);
    renderApp(() => (
      <ParametersCard
        m={machine({
          parameters: [
            par({ name: "password", title: "Password", value: "MOCK-SERVICE-PASSWORD-9d3f" }),
            par({ name: "user", value: "app" }),
          ],
        })}
      />
    ));
    expect(document.body.textContent).not.toContain("MOCK-SERVICE-PASSWORD-9d3f");
    expect(screen.getAllByTestId("param-row")).toHaveLength(1);
  });
});

describe("the words", () => {
  const entry = (o: Partial<ChangeEntry>): ChangeEntry => ({
    id: "1",
    time: T,
    kind: "lifecycle",
    action: "configure",
    by: "machine:store",
    by_class: "machine",
    outcome: "ok",
    ...o,
  });

  it("says the lifecycle changes in words, with the names of the parameters", () => {
    expect(actionWords(entry({ detail: "maxmemory" }))).toBe("Application configured after a change of maxmemory");
    expect(actionWords(entry({ action: "restart" }))).toBe("Application restarted");
    expect(actionWords(entry({ action: "restart", outcome: "failed" }))).toBe("Application restart");
    expect(actionWords(entry({ action: "pending", detail: "databases, tls" }))).toBe(
      "Application: restart pending for databases, tls",
    );
    expect(actionWords(entry({ action: "settled" }))).toBe("Application: nothing pending any more");
    expect(actionWords(entry({ action: "brand_new" }))).toBe("Application: brand_new");
    // the box's text is cleaned
    expect(actionWords(entry({ action: "pending", detail: "a‮b" }))).toBe("Application: restart pending for a�b");
    // an unknown kind is shown as the daemon says it
    expect(actionWords(entry({ kind: "something" as ChangeEntry["kind"], action: "x" }))).toBe("something: x");
  });

  it("has the kind in the filter", () => {
    expect(KIND_CHOICES).toContainEqual(["lifecycle", "Application"]);
    expect(KIND_WORDS.lifecycle).toBe("Application");
  });

  it("knows the operation: 'restarting the application'", () => {
    expect(label("app_restart")).toBe("restarting the application");
  });

  it("shows the lifecycle lines in the change table, the detail once", () => {
    stubApi(
      serverReady,
      operations(() => []),
    );
    renderApp(() => (
      <ChangeTable
        caption="c"
        entries={[
          entry({ id: "2", action: "pending", detail: "databases" }),
          entry({ id: "3", action: "restart", outcome: "failed", detail: "databases" }),
        ]}
      />
    ));
    const rows = screen.getAllByTestId("change");
    expect(rows[0]!.textContent).toContain("Application: restart pending for databases");
    expect(rows[0]!.textContent!.match(/databases/g)).toHaveLength(1);
    expect(rows[0]!.textContent).toContain("Application");
    // a failed line keeps its detail
    expect(rows[1]!.textContent).toContain("Application restart");
    expect(rows[1]!.textContent!.match(/databases/g)).toHaveLength(1);
  });

  it("makes a snapshot name that the daemon accepts, and lists names briefly", () => {
    const n = snapshotName(new Date("2026-12-25T10:15:30.123Z"));
    expect(n).toBe("wei-pre-restart-20261225T101530Z");
    expect(n).toMatch(/^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$/);
    expect(joinNames(["a"])).toBe("a");
    expect(joinNames(["a", "b", "c"])).toBe("a, b and c");
    expect(joinNames(["a", "b", "c", "d", "e", "f"])).toBe("a, b, c, d and 2 more");
    expect(plainLines("a\r\nb\tc\u0000")).toBe("a\nb\tc�");
  });
});
