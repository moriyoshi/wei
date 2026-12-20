import type { APIRequestContext } from "@playwright/test";

export interface PageSpec {
  name: string;
  path: string;
  /** Wait for something page-specific before looking. */
  ready: (p: import("@playwright/test").Page) => Promise<void>;
  /** Needs the login screen, not the app. */
  loggedOut?: boolean;
}

/** Id of the operation currently running in the mock (the busy lab/runner). */
export async function runningOperationId(request: APIRequestContext, token: string): Promise<string> {
  const r = await request.get("/wei/1.0/operations", {
    headers: { Authorization: `Bearer ${token}` },
  });
  const list = (await r.json()).metadata as { id: string; status: string }[];
  return list.find((o) => o.status === "running")!.id;
}

/** Saves a snapshot on every machine of `shop`, waits for the end, and returns the operation's id. */
export async function multiMachineOperationId(request: APIRequestContext, token: string): Promise<string> {
  const headers = { Authorization: `Bearer ${token}` };
  const r = await request.put("/wei/1.0/environments/shop/snapshots/shot-all", {
    headers,
    data: { force: true },
  });
  const id = (await r.json()).metadata.id as string;
  for (let i = 0; i < 100; i++) {
    const op = (await (await request.get(`/wei/1.0/operations/${id}`, { headers })).json()).metadata;
    if (op.status !== "running") return id;
    await new Promise((res) => setTimeout(res, 100));
  }
  throw new Error("the snapshot operation didn't end");
}

export const DEBIAN_BOX = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90";

/** Launches a machine from the Debian box through the API, as another client would, and waits for it to be running. */
/** Starts a launch and returns at once, so a test can watch the machine come up. */
export async function startLaunch(
  request: APIRequestContext,
  token: string,
  name: string,
  box = DEBIAN_BOX,
): Promise<string> {
  const r = await request.post(`/wei/1.0/boxes/${box}/:launch`, {
    headers: { Authorization: `Bearer ${token}` },
    data: { name },
  });
  return (await r.json()).metadata.id as string;
}

export async function launchMachine(
  request: APIRequestContext,
  token: string,
  name: string,
  box = DEBIAN_BOX,
): Promise<string> {
  const headers = { Authorization: `Bearer ${token}` };
  const r = await request.post(`/wei/1.0/boxes/${box}/:launch`, {
    headers,
    data: { name },
  });
  const id = (await r.json()).metadata.id as string;
  for (let i = 0; i < 150; i++) {
    const op = (await (await request.get(`/wei/1.0/operations/${id}`, { headers })).json()).metadata;
    if (op.status !== "running") return id;
    await new Promise((res) => setTimeout(res, 100));
  }
  throw new Error("the launch didn't end");
}

const heading = (name: string | RegExp) => async (p: import("@playwright/test").Page) => {
  await p.getByRole("heading", { level: 1, name }).waitFor();
};

export const PAGES: PageSpec[] = [
  {
    name: "overview",
    path: "/",
    ready: async (p) => {
      await heading("Overview")(p);
      await p.getByRole("link", { name: "runner", exact: true }).waitFor();
    },
  },
  {
    name: "environment",
    path: "/environments/shop",
    ready: async (p) => {
      await heading("shop")(p);
      await p.getByRole("tablist", { name: "Environment sections" }).waitFor();
    },
  },
  {
    name: "environment-network",
    path: "/environments/shop/network",
    ready: async (p) => {
      await heading("shop")(p);
      await p.getByRole("heading", { level: 2, name: "Network access" }).waitFor();
      await p.getByRole("heading", { level: 2, name: "Tailnet" }).waitFor();
    },
  },
  {
    name: "environment-snapshots",
    path: "/environments/shop/snapshots",
    ready: async (p) => {
      await heading("shop")(p);
      await p.getByRole("button", { name: "Restore baseline" }).waitFor();
    },
  },
  {
    name: "environment-activity",
    path: "/environments/shop/activity",
    ready: async (p) => {
      await heading("shop")(p);
      await p.getByRole("tab", { name: "Activity", selected: true }).waitFor();
      await p.getByTestId("env-activity").waitFor();
    },
  },
  {
    name: "environment-volumes",
    path: "/environments/shop/volumes",
    ready: async (p) => {
      await heading("shop")(p);
      await p.getByRole("button", { name: "Add a volume..." }).waitFor();
    },
  },
  {
    name: "environment-plugins",
    path: "/environments/shop/plugins",
    ready: async (p) => {
      await heading("shop")(p);
      await p.getByTestId("plugin-certs").waitFor();
    },
  },
  {
    name: "environment-busy",
    path: "/environments/lab/snapshots",
    ready: async (p) => {
      await heading("lab")(p);
      await p.getByText(/Saving is unavailable/).waitFor();
    },
  },
  {
    name: "machine-overview",
    path: "/environments/shop/machines/web",
    ready: async (p) => {
      await heading("web")(p);
      await p.getByText("Provisioners").first().waitFor();
      await p.getByText("trigger before :up").waitFor();
    },
  },
  {
    name: "machine-service",
    path: "/environments/blog/machines/store",
    ready: async (p) => {
      await heading("store")(p);
      await p.getByRole("region", { name: "Service" }).getByTestId("service-state").waitFor();
    },
  },
  {
    name: "machine-usage",
    path: "/environments/shop/machines/web/usage",
    ready: async (p) => {
      await heading("web")(p);
      await p.getByRole("heading", { name: "Processors in use" }).waitFor();
      await p.getByTestId("usage-readout").first().waitFor();
    },
  },
  {
    name: "machine-logs",
    path: "/environments/shop/machines/web/logs",
    ready: async (p) => {
      await heading("web")(p);
      await p.getByRole("switch", { name: "Keep this machine's logs" }).waitFor();
    },
  },
  {
    name: "machine-operations",
    path: "/environments/lab/machines/runner/operations",
    ready: async (p) => {
      await heading("runner")(p);
      await p.getByRole("link", { name: "Log of provision" }).waitFor();
    },
  },
  {
    name: "machine-terminal",
    path: "/environments/shop/machines/web/terminal",
    ready: async (p) => {
      await p.getByText("Connected").waitFor();
      await p.getByText("Welcome to web").waitFor();
    },
  },
  {
    name: "machine-screen",
    path: "/environments/shop/machines/web/screen",
    ready: async (p) => {
      await p.getByRole("button", { name: "Open the desktop" }).waitFor();
      await p.getByText(/Not available: A container has no display/).waitFor();
    },
  },
  {
    name: "machine-snapshots",
    path: "/environments/blog/machines/site/snapshots",
    ready: async (p) => {
      await p.getByRole("button", { name: "Restore clean" }).waitFor();
    },
  },
  {
    name: "machine-settings",
    path: "/environments/shop/machines/web/settings",
    ready: async (p) => {
      await p.locator("#introspection").waitFor();
    },
  },
  {
    name: "box",
    path: `/boxes/${DEBIAN_BOX}`,
    ready: async (p) => {
      await heading("images:debian/13/cloud")(p);
      await p.getByRole("table", { name: "Machines from this box" }).waitFor();
    },
  },
  {
    name: "boxes",
    path: "/boxes",
    ready: async (p) => {
      await p.getByText("team/static-site").waitFor();
    },
  },
  {
    name: "activity",
    path: "/activity",
    ready: async (p) => {
      await heading("Activity")(p);
      await p.getByRole("link", { name: "Log" }).first().waitFor();
    },
  },
  {
    name: "ai-clients",
    path: "/ai",
    ready: async (p) => {
      await p.request.post("/__mock/ai/session", { data: {} });
      await p.request.post("/__mock/ai/screen", { data: {} });
      await p.reload();
      await p.getByRole("table", { name: "Terminals held by AI clients" }).waitFor();
      await p.getByRole("table", { name: "MCP tokens" }).waitFor();
    },
  },
  {
    name: "login",
    path: "/",
    loggedOut: true,
    ready: async (p) => {
      await heading("Sign in to continue")(p);
    },
  },
];

/** A desktop open on `shop/web`, with the viewer connected. */
export async function openDesktop(p: import("@playwright/test").Page, path = "/environments/shop/machines/web/screen") {
  await p.goto(path);
  await p.getByRole("button", { name: "Open the desktop" }).click();
  await p.locator(".screen-status").getByText("Keys go to the machine now").waitFor({ timeout: 20_000 });
}
