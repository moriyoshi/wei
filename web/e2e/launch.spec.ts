import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { DEBIAN_BOX, launchMachine } from "./pages";

test.beforeEach(async ({ app }) => app.reset());

const API = "/wei/1.0";
const UBUNTU_BOX = "b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90a1";
const token = (page: Page) => page.evaluate(() => sessionStorage.getItem("wei.session")!);
const dialog = (page: Page, name: string | RegExp) => page.getByRole("dialog", { name });

test("the boxes page says what a box is, and each name leads to its page", async ({ page, app }) => {
  await app.login("/boxes");
  await expect(
    page.getByText(/A box is an image that machines are created from. Adding a box doesn't start anything/),
  ).toBeVisible();
  await page.getByRole("link", { name: "images:debian/13/cloud" }).click();
  await expect(page).toHaveURL(new RegExp(`/boxes/${DEBIAN_BOX}$`));
  await expect(page.getByRole("heading", { level: 1, name: "images:debian/13/cloud" })).toBeVisible();
  const details = page.getByRole("region", { name: "Details" });
  for (const text of ["Debian 13 cloud image", "Container", "204 MiB", DEBIAN_BOX])
    await expect(details).toContainText(text);
});

test("the box page lists machines from every environment, live", async ({ page, app, request }) => {
  await app.login(`/boxes/${DEBIAN_BOX}`);
  const table = page.getByRole("table", { name: "Machines from this box" });
  for (const m of ["web", "db", "worker", "runner"])
    await expect(table.getByRole("link", { name: m, exact: true })).toBeVisible();
  await expect(table.getByRole("link", { name: "site" })).toHaveCount(0); // another box
  await expect(table.getByRole("link", { name: "vm1" })).toHaveCount(0); // another box
  const db = table.getByRole("row", { name: /db/ });
  await expect(db).toContainText("Running");
  await request.post(`${API}/environments/shop/:halt`, {
    headers: { Authorization: `Bearer ${await token(page)}` },
    data: { machines: ["db"] },
  });
  await expect(db).toContainText("Stopped");
  await expect(db.getByRole("button", { name: "Start db" })).toBeEnabled();
  await db.getByRole("link", { name: "db", exact: true }).click();
  await expect(page).toHaveURL(/\/environments\/shop\/machines\/db$/);
});

test("stop and start a machine from the box page", async ({ page, app }) => {
  await app.login(`/boxes/${DEBIAN_BOX}`);
  const worker = page.getByRole("row", { name: /worker/ });
  await worker.getByRole("button", { name: "Stop worker" }).click();
  await expect(worker).toContainText("Stopped");
  await worker.getByRole("button", { name: "Start worker" }).click();
  await expect(worker).toContainText("Running");
});

test("launch a container: a free name, progress, then what to do next", async ({ page, app }) => {
  await app.login("/boxes");
  await page
    .getByRole("button", {
      name: "Launch a machine from images:debian/13/cloud",
    })
    .click();
  const d = dialog(page, "Launch a machine from images:debian/13/cloud");
  await expect(d.getByLabel("Name")).toHaveValue("debian-13-cloud");
  await d.getByText("More options").click();
  await d.getByLabel("CPUs").fill("2");
  await d.getByRole("button", { name: "Add a port" }).click();
  await d.getByLabel("Machine port").fill("8080");
  await d.getByLabel("Host port").fill("18080");
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByRole("link", { name: "View log" })).toBeVisible();
  await expect(d.getByText(/is ready/)).toBeVisible({ timeout: 20_000 });
  await expect(d.getByRole("link", { name: "Open 127.0.0.1:18080" })).toHaveAttribute(
    "href",
    "http://127.0.0.1:18080/",
  );
  await d.getByRole("link", { name: "Open terminal" }).click();
  await expect(page).toHaveURL(/\/environments\/debian-13-cloud\/machines\/debian-13-cloud\/terminal$/);
  await expect(page.getByText("Connected", { exact: true })).toBeVisible();
  // The new environment is in the sidebar and shows where it came from.
  await page.goto("/");
  const card = page.getByRole("region", { name: "debian-13-cloud" });
  await expect(card).toContainText("Launched from images:debian/13/cloud");
  await expect(card).not.toContainText("/home/");
});

test("a virtual machine says its first start takes longer and restarts itself", async ({ page, app }) => {
  await app.login(`/boxes/${UBUNTU_BOX}`);
  await page.getByRole("button", { name: "Launch a machine" }).first().click();
  const d = dialog(page, /Launch a machine from/);
  await expect(d).toContainText("takes longer to start the first time: the image restarts itself once");
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByText(/restarts itself once on its first start/)).toBeVisible({ timeout: 10_000 });
  await expect(d.getByText("is ready")).toBeVisible({ timeout: 20_000 });
});

test("a launch that fails keeps the environment and points to the log", async ({ page, app }) => {
  await app.login("/boxes");
  await page
    .getByRole("button", {
      name: "Launch a machine from images:debian/13/cloud",
    })
    .click();
  const d = dialog(page, /Launch a machine from/);
  await d.getByLabel("Name").fill("fails-here");
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByText(/Launching fails-here failed/)).toBeVisible({
    timeout: 20_000,
  });
  await expect(d.getByText(/The environment stays/)).toBeVisible();
  await d.getByRole("link", { name: "Open the environment" }).click();
  await expect(page.getByRole("region", { name: "fails-here" })).toContainText("Error");
});

test("a name in use is caught before asking, and the daemon's refusal shows too", async ({
  page,
  app,
  request,
  allow,
}) => {
  allow.console.push(/409/);
  await app.login("/boxes");
  await page
    .getByRole("button", {
      name: "Launch a machine from images:debian/13/cloud",
    })
    .click();
  const d = dialog(page, /Launch a machine from/);
  await d.getByLabel("Name").fill("shop");
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByText("An environment called shop already exists. Pick another name.")).toBeVisible();
  await expect(d.getByLabel("Name")).toBeFocused();
  // With the state stream muted, the page doesn't know about a machine another client launches.
  await app.config({ mute_events: true });
  await request.post(`${API}/boxes/${DEBIAN_BOX}/:launch`, {
    headers: { Authorization: `Bearer ${await token(page)}` },
    data: { name: "taken-now" },
  });
  await d.getByLabel("Name").fill("taken-now");
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByRole("alert")).toContainText("already exists");
  await app.config({ mute_events: false });
});

test("the daemon's field errors show at their fields", async ({ page, app, allow }) => {
  allow.console.push(/400/);
  await app.login("/boxes");
  await page
    .getByRole("button", {
      name: "Launch a machine from images:debian/13/cloud",
    })
    .click();
  const d = dialog(page, /Launch a machine from/);
  // The mock checks the same rules as the dialog, so go around the dialog's own checks with a request.
  const r = await page.request.post(`${API}/boxes/${DEBIAN_BOX}/:launch`, {
    headers: { Authorization: `Bearer ${await token(page)}` },
    data: {
      name: "x",
      cpus: 0,
      forwarded_ports: [{ type: "forwarded_port", guest: 0, host: 1 }],
    },
  });
  expect(r.status()).toBe(400);
  const fields = (await r.json()).metadata.fields.map((f: { pointer: string }) => f.pointer);
  expect(fields).toEqual(["/cpus", "/forwarded_ports/0/guest"]);
  await d.getByText("More options").click();
  await d.getByLabel("CPUs").fill("0");
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByText("CPUs must be a whole number of at least 1.")).toBeVisible();
  await expect(d.getByLabel("CPUs")).toBeFocused();
});

test("a host without VMs can't launch a VM box, and says why", async ({ page, app }) => {
  await app.config({ vm: false });
  await app.login("/boxes");
  const row = page.getByRole("row", { name: /images:ubuntu\/24.04\/cloud/ });
  await expect(row).toContainText("Can't launch: this host can't run virtual machines.");
  await expect(row.getByRole("button", { name: /Launch a machine from/ })).toBeDisabled();
  await expect(
    page.getByRole("row", { name: /images:debian\/13\/cloud/ }).getByRole("button", { name: /Launch a machine from/ }),
  ).toBeEnabled();
  await page.goto(`/boxes/${UBUNTU_BOX}`);
  await expect(page.getByText("Launching is unavailable: this host can't run virtual machines.")).toBeVisible();
  await expect(page.getByRole("button", { name: "Launch a machine" }).first()).toBeDisabled();
});

test("the daemon's answers: 501 for a VM box without VMs, and a reserved host port at its field", async ({
  page,
  app,
  allow,
}) => {
  allow.console.push(/400/);
  await app.config({ vm: false });
  await app.login(`/boxes/${DEBIAN_BOX}`);
  const headers = { Authorization: `Bearer ${await token(page)}` };
  const vm = await page.request.post(`${API}/boxes/${UBUNTU_BOX}/:launch`, {
    headers,
    data: { name: "no-kvm" },
  });
  expect(vm.status()).toBe(501);
  expect((await vm.json()).error).toContain("this host can't run virtual machines");
  await app.config({ vm: true });
  await page.getByRole("button", { name: "Launch a machine" }).first().click();
  const d = dialog(page, /Launch a machine from/);
  await d.getByText("More options").click();
  await d.getByRole("button", { name: "Add a port" }).click();
  await d.getByLabel("Machine port").fill("80");
  // The mock keeps its own port, as the daemon does; the dialog can't know it.
  await d.getByLabel("Host port").fill(new URL(page.url()).port);
  await d.getByRole("button", { name: "Launch" }).click();
  await expect(d.getByLabel("Host port")).toHaveAttribute("aria-invalid", "true");
  await expect(d.locator("#launch-host-0-error")).toContainText("is reserved for the web UI or the Incus API");
  await expect(d.getByRole("alert")).toHaveText("Some fields need another value. They are marked above.");
});

test("terminate a launched machine: it says what is lost, and the environment goes away", async ({
  page,
  app,
  request,
}) => {
  await app.login(`/boxes/${DEBIAN_BOX}`);
  await launchMachine(request, await token(page), "scratch");
  const row = page.getByRole("row", { name: /scratch/ });
  await expect(row).toContainText("Running");
  await expect(row).toContainText("Launched from images:debian/13/cloud");
  await row.getByRole("button", { name: "Terminate scratch" }).click();
  const d = dialog(page, "Terminate scratch?");
  await expect(d).toContainText("Terminate is the same as Destroy");
  await expect(d).toContainText("all its files and all its snapshots");
  await expect(d).toContainText("its environment scratch goes away with it");
  await d.getByRole("button", { name: "Terminate" }).click();
  await expect(row).toBeHidden();
  await expect(page.getByRole("navigation", { name: "Main" }).getByRole("link", { name: /^scratch/ })).toHaveCount(0);
});

test("the environment and machine pages cope when a launched machine is terminated elsewhere", async ({
  page,
  app,
  request,
}) => {
  await app.login("/");
  const t = await token(page);
  await launchMachine(request, t, "gone-env");
  await launchMachine(request, t, "gone-machine");
  const destroy = (env: string) =>
    request.post(`${API}/environments/${env}/:destroy`, {
      headers: { Authorization: `Bearer ${t}` },
      data: { machines: [env] },
    });

  await page.goto("/environments/gone-env/snapshots");
  await expect(page.getByRole("button", { name: "Save snapshot" })).toBeVisible();
  await destroy("gone-env");
  await expect(page.getByRole("heading", { name: "That environment doesn't exist" })).toBeVisible();
  await expect(page.getByText("goes away with its machine")).toBeVisible();

  await page.goto("/environments/gone-machine/machines/gone-machine/snapshots");
  await expect(page.getByRole("button", { name: "Save snapshot" })).toBeVisible();
  await destroy("gone-machine");
  await expect(page.getByRole("heading", { name: "That machine doesn't exist" })).toBeVisible();
});

test("a project's machine is terminated with a warning that up would create it again", async ({ page, app }) => {
  await app.login(`/boxes/${DEBIAN_BOX}`);
  await page.getByRole("button", { name: "Terminate web" }).click();
  const d = dialog(page, "Terminate web?");
  await expect(d).toContainText("project shop at /home/dev/shop");
  await expect(d).toContainText("The project's Vagrantfile stays, so the next up creates the machine again");
  await d.getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByRole("button", { name: "Terminate web" })).toBeFocused();
});

test("a launched environment shows its box instead of a project folder everywhere", async ({ page, app, request }) => {
  await app.login("/");
  await launchMachine(request, await token(page), "scratch");
  const from = "Launched from images:debian/13/cloud";
  await page.goto("/environments/scratch");
  await expect(page.getByRole("region", { name: "scratch" })).toContainText(from);
  await page.goto("/environments/scratch/machines/scratch");
  await expect(page.getByRole("region", { name: "Status" })).toContainText("images:debian/13/cloud");
  await expect(page.getByText("This machine was launched without a project")).toBeVisible();
  await expect(page.getByRole("region", { name: "Environment" })).toContainText(from);
  await expect(page.getByText("Project folder")).toHaveCount(0);
});

test("adding a box offers to launch a machine, in the dialog and in the toast", async ({ page, app }) => {
  await app.login("/boxes");
  await page.getByRole("button", { name: "Add box" }).first().click();
  await page.getByRole("menuitem", { name: "Add an image or a box from a URL..." }).click();
  const d = dialog(page, "Add a box");
  await expect(d).toContainText("Adding a box doesn't start a machine");
  await d.getByLabel("Name").fill("images:alpine/3.20");
  await d.getByRole("button", { name: "Add box" }).click();
  await expect(d.getByText("The box was added. Nothing is running yet.")).toBeVisible({ timeout: 20_000 });
  await d.getByRole("button", { name: "Launch a machine" }).click();
  const launch = dialog(page, "Launch a machine from images:alpine/3.20");
  await expect(launch.getByLabel("Name")).toHaveValue("alpine-3.20");
  await launch.getByRole("button", { name: "Cancel" }).click();
  const toast = page.locator(".toast", {
    hasText: "The box was added. Nothing is running yet.",
  });
  await expect(toast).toBeVisible();
  await toast.getByRole("link", { name: "Launch a machine" }).click();
  await expect(page.getByRole("heading", { level: 1, name: "images:alpine/3.20" })).toBeVisible();
  await expect(page.getByText("No machine was created from this box yet.")).toBeVisible();
});

test("the empty environments page offers launching from a box and names the CLI", async ({ page, app }) => {
  await app.reset("empty");
  await app.login("/");
  await expect(page.getByRole("heading", { name: "No environments yet" })).toBeVisible();
  await page.getByRole("link", { name: "Launch from a box" }).click();
  await expect(page).toHaveURL(/\/boxes$/);
});
