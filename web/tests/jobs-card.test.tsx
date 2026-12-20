import { afterEach, describe, expect, it, vi } from "vitest";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import type { Job, JobsStatus } from "../src/api/types";
import { JobsQueue } from "../src/components/JobsQueue";
import { fail, renderApp, signIn, stubApi, sync } from "./helpers";

const job = (o: Partial<Job>): Job => ({
  id: "0123abcd",
  machine: "web",
  slot: "heavy",
  state: "queued",
  source: "agent",
  position: 1,
  queued_at: "2027-01-01T00:00:00Z",
  waited_seconds: 12,
  ...o,
});
const status = (jobs: Job[]): JobsStatus => ({
  heartbeat_seconds: 15,
  slots: [
    { kind: "heavy", used: 1, total: 1 },
    { kind: "light", used: 0, total: 4 },
  ],
  memory: { budget_mib: 12288, used_mib: 8192, host_mib: 16384, source: "host" },
  jobs,
});
const answer = (status: number, body: unknown) => sync({ status, body: JSON.stringify(body) });
/** The plugin call route as the daemon has it: {method, path, body} -> {status, body}. */
const plugin =
  (list: () => JobsStatus, seen: { path: string; body: unknown }[] = []) =>
  (url: string, init: RequestInit) => {
    if (!url.endsWith("/environments/shop/plugins/jobs/:call")) return undefined;
    const req = JSON.parse(String(init.body)) as { method: string; path: string; body?: string };
    if (req.method === "GET") return answer(200, list());
    seen.push({ path: req.path, body: JSON.parse(req.body ?? "{}") });
    return req.path === "/v1/cancel"
      ? answer(200, { id: "x", released: true })
      : answer(404, { error: "no such job: it ended", field: "/id" });
  };

afterEach(() => vi.unstubAllGlobals());

describe("the job queue card", () => {
  it("lists the jobs as a table with the machine's words cleaned, and the first in line cannot go up", async () => {
    await signIn();
    stubApi(
      plugin(() =>
        status([
          job({ id: "aaaaaaaa", state: "running", position: 0, name: "e2e" }),
          job({ id: "bbbbbbbb", position: 1, name: "make‮ test", machine: "db" }),
          job({ id: "cccccccc", position: 2 }),
        ]),
      ),
    );
    renderApp(() => <JobsQueue env="shop" />);
    await waitFor(() => expect(screen.getAllByTestId("job-row")).toHaveLength(3));
    const rows = screen.getAllByTestId("job-row");
    expect(rows[0]!.textContent).toContain("Running");
    expect(rows[1]!.textContent).toContain("Waiting, number 1");
    expect(rows[1]!.textContent).not.toContain("‮");
    expect(screen.getByRole("table")).toBeTruthy();
    expect(screen.getByTestId("jobs-memory").textContent).toContain("of 12 GiB held");
    const first = rows[1]!.querySelector('[data-testid="job-first"]') as HTMLButtonElement;
    expect(first.disabled).toBe(true);
    const second = rows[2]!.querySelector('[data-testid="job-first"]') as HTMLButtonElement;
    expect(second.disabled).toBe(false);
    expect(second.textContent).toContain("job cccccccc of web");
  });

  it("says that nothing runs when the queue is empty", async () => {
    await signIn();
    stubApi(plugin(() => status([])));
    renderApp(() => <JobsQueue env="shop" />);
    await waitFor(() => expect(screen.getByText(/No job runs or waits/)).toBeTruthy());
  });

  it("asks before it cancels, sends the id, and says what it did", async () => {
    await signIn();
    const seen: { path: string; body: unknown }[] = [];
    stubApi(plugin(() => status([job({ id: "bbbbbbbb", name: "tests" })]), seen));
    renderApp(() => <JobsQueue env="shop" />);
    const user = userEvent.setup();
    await waitFor(() => expect(screen.getAllByTestId("job-row")).toHaveLength(1));
    await user.click(screen.getByTestId("job-cancel"));
    expect(await screen.findByRole("dialog")).toBeTruthy();
    expect(seen).toHaveLength(0);
    await user.click(screen.getByRole("button", { name: "Cancel the job" }));
    await waitFor(() => expect(seen).toEqual([{ path: "/v1/cancel", body: { id: "bbbbbbbb" } }]));
    await waitFor(() => expect(screen.getByTestId("jobs-said").textContent).toContain("cancelled"));
  });

  it("shows the plugin's refusal with the field it names", async () => {
    await signIn();
    stubApi(plugin(() => status([job({ id: "bbbbbbbb" }), job({ id: "cccccccc", position: 2 })])));
    renderApp(() => <JobsQueue env="shop" />);
    const user = userEvent.setup();
    await waitFor(() => expect(screen.getAllByTestId("job-row")).toHaveLength(2));
    const row = screen.getAllByTestId("job-row")[1]!;
    await user.click(row.querySelector('[data-testid="job-first"]') as HTMLElement);
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("/id: no such job"));
  });

  it("says so when the plugin is off", async () => {
    await signIn();
    stubApi((url) =>
      url.endsWith("/plugins/jobs/:call") ? fail(409, "the plugin jobs is not enabled in this environment") : undefined,
    );
    renderApp(() => <JobsQueue env="shop" />);
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("not enabled"));
  });
});
