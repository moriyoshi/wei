import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { test, expect } from "./fixtures";
import { clippedContent, scan } from "./checks";

// The Volumes section of an environment page and the machine's volumes in its Settings tab, against the mock (web/mock/volumes.mjs).
// Nothing exists to begin with: a test makes what it needs, through the page or, for what only the daemon does, through the API.
const PLANTED = "PLANTED-hunter2-4f9c";
// A call of the API, as the command line makes it: with the page's own session.
const api = async (page: Page, method: string, path: string, data?: unknown) => {
  const token = await page.evaluate(() => sessionStorage.getItem("wei.session")!);
  return page.request.fetch(`/wei/1.0${path}`, {
    method,
    data,
    headers: { Authorization: `Bearer ${token}` },
  });
};
const calls = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/volumes/calls")).json()) as {
      calls: { method: string; path: string; body?: any }[];
    }
  ).calls;
const held = async (page: Page) =>
  (
    (await (await page.request.get("/__mock/volumes/secrets")).json()) as {
      secrets: Record<string, Record<string, string>>;
    }
  ).secrets;
const section = (page: Page) => page.getByTestId("env-volumes");
const card = (page: Page, name: string) => section(page).getByTestId(`volume-${name}`);

test.beforeEach(async ({ app }) => app.reset());

/** Makes a volume through the page's own form. */
async function make(page: Page, name: string, kind: "shared" | "config" | "secret", members = "") {
  await section(page).getByRole("button", { name: "Add a volume..." }).click();
  const d = page.getByRole("dialog", { name: "Add a volume" });
  await d.getByLabel("Name").fill(name);
  await d.getByLabel("Kind").selectOption(kind);
  if (members) await d.getByLabel("Machines that have it").fill(members);
  await d.getByRole("button", { name: "Add volume" }).click();
  await expect(d).toBeHidden();
  await expect(card(page, name)).toBeVisible();
}

test.describe("the environment's Volumes section", () => {
  test("says there are none, and a shared volume is made with members that are shown as they stand", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await expect(section(page).getByTestId("vol-none")).toContainText("No volumes");
    await scan(page, "no volumes");
    // the form says what is wrong with the name before it asks
    await section(page).getByRole("button", { name: "Add a volume..." }).click();
    const d = page.getByRole("dialog", { name: "Add a volume" });
    await d.getByLabel("Name").fill("bad name");
    await d.getByRole("button", { name: "Add volume" }).click();
    await expect(d).toContainText("Use letters, digits");
    await d.getByLabel("Name").fill("data");
    await d.getByLabel("Size").fill("lots");
    await d.getByRole("button", { name: "Add volume" }).click();
    await expect(d).toContainText("Give a size such as 512MiB");
    await d.getByLabel("Size").fill("64MiB");
    await d.getByLabel("Machines that have it").fill("web, db");
    await d.getByRole("button", { name: "Add volume" }).click();
    await expect(d).toBeHidden();
    const c = card(page, "data");
    await expect(c.getByTestId("vol-kind")).toHaveText("Shared");
    await expect(c.getByTestId("vol-size")).toContainText("64.0 MiB");
    await expect(c.getByTestId("vol-member-web")).toContainText("/mnt/volumes/data");
    await expect(c.getByTestId("vol-member-web")).toContainText("Read-write");
    await expect(c.getByTestId("vol-attach-web")).toContainText("Attached");
    await expect(c.getByTestId("vol-attach-db")).toContainText("Attached");
    expect((await calls(page)).find((x) => x.method === "POST")?.body).toMatchObject({
      name: "data",
      kind: "shared",
      size_bytes: 64 << 20,
      members: [{ machine: "web" }, { machine: "db" }],
    });
    await scan(page, "a shared volume");
  });

  test("a size the pool can't hold is said, and a member can be added with a path, read-only and on request, and removed", async ({
    page,
    app,
    allow,
  }) => {
    // the daemon's refusal of the path is the answer that the form shows; the browser logs the status
    allow.console.push(/status of 400/);
    await app.login("/environments/shop/volumes");
    await page.request.post("/__mock/volumes/scenario", {
      data: { size_enforced: false },
    });
    await make(page, "data", "shared", "web");
    await expect(card(page, "data").getByTestId("vol-not-enforced")).toBeVisible();
    await card(page, "data").getByRole("button", { name: "Add a member..." }).click();
    const d = page.getByRole("dialog", { name: "Add a member to data" });
    await d.getByLabel("Machine", { exact: true }).fill("db");
    await d.getByLabel("Path in the machine").fill("/etc/evil");
    await d.getByLabel("Access").selectOption("ro");
    await d.getByRole("checkbox").check();
    await d.getByRole("button", { name: "Add member" }).click();
    // the daemon refuses a system directory, naming the field, and the dialog stays with the reason at the field
    await expect(d.locator(".field-error")).toContainText("system directory");
    await d.getByLabel("Path in the machine").fill("/srv/data");
    await d.getByRole("button", { name: "Add member" }).click();
    await expect(d).toBeHidden();
    const m = card(page, "data").getByTestId("vol-member-db");
    await expect(m).toContainText("/srv/data");
    await expect(m).toContainText("Read-only");
    await expect(m).toContainText("On request");
    await expect(card(page, "data").getByTestId("vol-attach-db")).toContainText("Not mounted");
    await m.getByRole("button", { name: "Mount" }).click();
    await expect(card(page, "data").getByTestId("vol-attach-db")).toContainText("Mounted on request");
    await expect(card(page, "data").getByTestId("vol-attach-db")).toContainText("Attached");
    await card(page, "data")
      .getByTestId("vol-attach-db")
      .getByRole("button", { name: /Unmount/ })
      .click();
    await expect(card(page, "data").getByTestId("vol-attach-db")).toContainText("Not mounted");
    // removing a member asks first
    await m.getByRole("button", { name: "Remove db from data" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Remove the member" }).click();
    await expect(card(page, "data").getByTestId("vol-member-db")).toHaveCount(0);
  });

  test("the members of a volume are a table with a caption, a row for each, and the Add a member button at the top right of the volume", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "data", "shared", "web");
    const c = card(page, "data");
    const table = c.getByRole("table", { name: "Members of data" });
    await expect(table.getByRole("columnheader")).toHaveText(["Machine", "Path", "Access", "Mounted", "Remove"]);
    const row = table.getByTestId("vol-member-web");
    await expect(row.getByRole("cell")).toHaveCount(5);
    await expect(row.getByRole("cell").nth(0)).toHaveText("web");
    await expect(row.getByRole("cell").nth(1)).toHaveText("/mnt/volumes/data");
    await expect(row.getByRole("cell").nth(2)).toHaveText("Read-write");
    await expect(row.getByRole("cell").nth(3)).toContainText("Attached");
    await expect(row.getByRole("button", { name: "Remove web from data" })).toBeVisible();
    // the button that adds a member is at the top right of the volume, in the row of its name
    const add = c.getByTestId("vol-member-add-open");
    const [box, head, name] = await Promise.all([
      add.boundingBox(),
      c.boundingBox(),
      c.locator("strong.mono").first().boundingBox(),
    ]);
    expect(box!.x + box!.width).toBeGreaterThan(head!.x + head!.width - 40);
    expect(box!.y).toBeLessThan(head!.y + 40);
    expect(Math.abs(box!.y + box!.height / 2 - (name!.y + name!.height / 2))).toBeLessThan(20);
    await scan(page, "the members table");
  });

  test("a volume that no machine has says so, with no table; a member added in the dialog makes one, and removing it brings the words back", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "scratch", "shared");
    const c = card(page, "scratch");
    await expect(c.getByTestId("vol-no-members")).toHaveText("No machine has this volume yet.");
    await expect(c.getByRole("table", { name: "Members of scratch" })).toHaveCount(0);
    await c.getByTestId("vol-member-add-open").click();
    const d = page.getByRole("dialog", { name: "Add a member to scratch" });
    // the validation stays in the dialog
    await d.getByRole("button", { name: "Add member" }).click();
    await expect(d.locator(".field-error")).toContainText("Name a machine");
    await d.getByLabel("Machine", { exact: true }).fill("web");
    await d.getByRole("button", { name: "Add member" }).click();
    await expect(d).toBeHidden();
    const row = c.getByRole("table", { name: "Members of scratch" }).getByTestId("vol-member-web");
    await expect(row).toContainText("/mnt/volumes/scratch");
    await expect(c.getByTestId("vol-no-members")).toHaveCount(0);
    await row.getByRole("button", { name: "Remove web from scratch" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Remove the member" }).click();
    await expect(c.getByTestId("vol-no-members")).toBeVisible();
    await expect(c.getByRole("table", { name: "Members of scratch" })).toHaveCount(0);
  });

  for (const zoom of [false, true]) {
    test(`the members table scrolls inside its box at 360px${zoom ? " with the text at 200%" : ""}`, async ({
      page,
      app,
    }) => {
      await page.setViewportSize({ width: 360, height: 740 });
      await app.login("/environments/shop/volumes");
      await make(page, "data", "shared", "web, db");
      if (zoom)
        await page.addStyleTag({
          content: "html { font-size: 200% !important }",
        });
      const wrap = card(page, "data").locator(".table-wrap.boxed");
      await expect(wrap).toBeVisible();
      // the table's box stays in the window and scrolls inside: the table does not push the page
      const at = (await wrap.boundingBox())!;
      expect(at.x).toBeGreaterThanOrEqual(0);
      expect(at.x + at.width).toBeLessThanOrEqual(360);
      const room = await wrap.evaluate((e) => ({
        inner: e.scrollWidth,
        outer: e.clientWidth,
      }));
      expect(room.outer).toBeLessThanOrEqual(360);
      expect(room.inner).toBeGreaterThanOrEqual(room.outer);
      const add = (await card(page, "data").getByTestId("vol-member-add-open").boundingBox())!;
      expect(add.x).toBeGreaterThanOrEqual(0);
      expect(add.x + add.width).toBeLessThanOrEqual(360);
      await scan(page, "the members table narrow");
    });
  }

  test("a volume is deleted only when its name is typed", async ({ page, app }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "scratch", "shared");
    await card(page, "scratch").getByTestId("vol-delete").click();
    const d = page.getByRole("dialog");
    const go = d.getByRole("button", { name: "Delete the volume" });
    await expect(go).toBeDisabled();
    await d.getByRole("textbox").fill("scratch");
    await go.click();
    await expect(card(page, "scratch")).toHaveCount(0);
    await expect(section(page).getByTestId("vol-none")).toBeVisible();
  });

  test("the state stream brings a change made elsewhere, and a stopped machine's files wait for its start", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await expect(section(page).getByTestId("vol-none")).toBeVisible();
    // made by the command line, say: the page is not asked
    await api(page, "POST", "/environments/shop/volumes", {
      name: "app",
      kind: "config",
      members: [{ machine: "web" }, { machine: "worker" }],
      files: [{ key: "app.yml", content: "a: 1\n" }],
    });
    await expect(card(page, "app")).toBeVisible();
    await expect(card(page, "app").getByTestId("vol-file-app.yml")).toContainText("5 B");
    await expect(card(page, "app").getByTestId("vol-attach-web")).toContainText("Attached");
    await expect(card(page, "app").getByTestId("vol-attach-web")).toContainText("version 1");
    // a machine that is stopped has it when it starts
    await api(page, "POST", "/environments/shop/:halt", {
      machines: ["worker"],
    });
    await expect(card(page, "app").getByTestId("vol-attach-worker")).toContainText("Waiting");
    await expect(card(page, "app").getByTestId("vol-attach-worker")).toContainText("stopped");
    // another change: the file is replaced, the version of the volume goes up on the page
    await api(page, "PUT", "/environments/shop/volumes/app/files/app.yml", {
      content: "a: 2\n",
    });
    await expect(card(page, "app").getByTestId("vol-attach-web")).toContainText("version 2");
    // a machine says it can't have it
    await page.request.post("/__mock/volumes/attach", {
      data: {
        env: "shop",
        volume: "app",
        machine: "web",
        state: "unsupported",
        reason: "the guest agent is too old",
      },
    });
    await expect(card(page, "app").getByTestId("vol-attach-web")).toContainText("Not possible here");
    await expect(card(page, "app").getByTestId("vol-attach-web")).toContainText("the guest agent is too old");
  });
});

test.describe("the files of a config volume", () => {
  test("are added, shown, edited and removed, and a name that looks like a secret's is refused naming the key", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "app", "config", "web");
    const c = card(page, "app");
    await c.getByTestId("vol-file-add").click();
    const d = page.getByRole("dialog", { name: "Add a file to app" });
    await d.getByLabel("File name").fill("db_password");
    await d.getByLabel("Contents").fill("x");
    await d.getByRole("button", { name: "Add file" }).click();
    await expect(d).toContainText("db_password looks like the name of a secret");
    await d.getByLabel("File name").fill("bad/name");
    await d.getByRole("button", { name: "Add file" }).click();
    await expect(d).toContainText('The name contains "/"');
    await d.getByLabel("File name").fill("app.yml");
    await d.getByLabel("Contents").fill("level: info\n");
    await d.getByRole("button", { name: "Add file" }).click();
    await expect(d).toBeHidden();
    await expect(c.getByTestId("vol-file-app.yml")).toContainText("12 B");
    await expect(c.getByTestId("vol-size")).toContainText("1 file");
    // editing shows what the daemon holds
    await c.getByTestId("vol-file-app.yml").getByRole("button", { name: "Edit app.yml" }).click();
    const e = page.getByRole("dialog", { name: "Edit app.yml" });
    await expect(e.getByLabel("Contents")).toHaveValue("level: info\n");
    await expect(e.getByLabel("File name")).toHaveAttribute("readonly", "");
    await e.getByLabel("Contents").fill("level: debug\n");
    await e.getByRole("button", { name: "Save" }).click();
    await expect(e).toBeHidden();
    await c.getByTestId("vol-file-app.yml").getByRole("button", { name: "Edit app.yml" }).click();
    await expect(page.getByRole("dialog").getByLabel("Contents")).toHaveValue("level: debug\n");
    await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click();
    // a file chosen from the computer goes up with Upload (there is no "read it from a file" in the form)
    await c.getByTestId("vol-file-add").click();
    await expect(
      page.getByRole("dialog", { name: "Add a file to app" }).getByLabel("Or read it from a file"),
    ).toHaveCount(0);
    await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click();
    await c.getByTestId("vol-upload-files-input").setInputFiles({
      name: "blob.bin",
      mimeType: "application/octet-stream",
      buffer: Buffer.from([0, 1, 2, 255]),
    });
    const f = page.getByRole("dialog", { name: "Upload to app" });
    await f.getByRole("button", { name: "Upload 1 file" }).click();
    await expect(f).toBeHidden();
    expect((await calls(page)).find((x) => x.method === "PATCH")?.body.files).toEqual([
      { key: "blob.bin", content_base64: "(value)" },
    ]);
    await expect(c.getByTestId("vol-file-blob.bin")).toContainText("4 B");
    // removal asks first
    await c.getByTestId("vol-file-blob.bin").getByRole("button", { name: "Remove blob.bin" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Remove the file" }).click();
    await expect(c.getByTestId("vol-file-blob.bin")).toHaveCount(0);
    await scan(page, "a config volume");
    expect(await clippedContent(page)).toEqual([]);
  });
});

test.describe("the snapshots of a volume", () => {
  test("a config volume's snapshot is saved, listed, restored (the files come back) and deleted; a secret volume has none", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/status of 400/, /status of 409/);
    await app.login("/environments/shop/volumes");
    await make(page, "app", "config", "web");
    await make(page, "creds", "secret", "web");
    await expect(card(page, "creds").getByTestId("vol-snaps")).toHaveCount(0);
    const c = card(page, "app");
    await c.getByTestId("vol-file-add").click();
    const f = page.getByRole("dialog", { name: "Add a file to app" });
    await f.getByLabel("File name").fill("app.yml");
    await f.getByLabel("Contents").fill("level: info\n");
    await f.getByRole("button", { name: "Add file" }).click();
    await expect(f).toBeHidden();
    await expect(c.getByTestId("vol-snaps")).toContainText("No snapshots yet");
    // the form says what is wrong with the name before it asks
    await c.getByTestId("vol-snap-save-open").click();
    const d = page.getByRole("dialog", { name: "Save a snapshot of app" });
    await d.getByLabel("Name").fill("bad name");
    await expect(d).toContainText("Letters, digits, dots, dashes and underscores");
    await expect(d.getByRole("button", { name: "Save snapshot" })).toBeDisabled();
    await d.getByLabel("Name").fill("before-debug");
    await d.getByRole("button", { name: "Save snapshot" }).click();
    await expect(d).toBeHidden();
    const row = c.getByTestId("vol-snap-before-debug");
    await expect(row).toContainText("1 file");
    // a second snapshot of that name is refused before it is asked
    await c.getByTestId("vol-snap-save-open").click();
    await page.getByRole("dialog").getByLabel("Name").fill("before-debug");
    await expect(page.getByRole("dialog")).toContainText("has a snapshot named before-debug");
    await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click();
    // change the file, then go back
    await c.getByTestId("vol-file-app.yml").getByRole("button", { name: "Edit app.yml" }).click();
    const e = page.getByRole("dialog", { name: "Edit app.yml" });
    await e.getByLabel("Contents").fill("level: debug\n");
    await e.getByRole("button", { name: "Save" }).click();
    await expect(e).toBeHidden();
    await row.getByRole("button", { name: "Restore snapshot before-debug" }).click();
    const r = page.getByRole("dialog", { name: "Restore before-debug?" });
    await expect(r).toContainText("Everything written since is lost");
    await r.getByRole("button", { name: "Restore" }).click();
    await expect(r).toBeHidden();
    await c.getByTestId("vol-file-app.yml").getByRole("button", { name: "Edit app.yml" }).click();
    await expect(page.getByRole("dialog").getByLabel("Contents")).toHaveValue("level: info\n");
    await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click();
    expect((await calls(page)).map((x) => `${x.method} ${x.path}`)).toContain(
      "POST /environments/shop/volumes/app/snapshots/before-debug/restore",
    );
    await scan(page, "a config volume with a snapshot");
    expect(await clippedContent(page)).toEqual([]);
    await row.getByRole("button", { name: "Delete snapshot before-debug" }).click();
    await page.getByRole("dialog").getByRole("button", { name: "Delete the snapshot" }).click();
    await expect(row).toHaveCount(0);
    await expect(c.getByTestId("vol-snaps")).toContainText("No snapshots yet");
  });

  test("a shared volume is restored only when no machine that has it runs, and the dialog says which do", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/status of 409/);
    await app.login("/environments/shop/volumes");
    await make(page, "data", "shared", "web");
    const c = card(page, "data");
    await c.getByTestId("vol-snap-save-open").click();
    await page.getByRole("dialog").getByLabel("Name").fill("clean");
    await page.getByRole("dialog").getByRole("button", { name: "Save snapshot" }).click();
    await expect(c.getByTestId("vol-snap-clean")).toBeVisible();
    await expect(c.getByTestId("vol-snap-clean")).not.toContainText("file");
    await c.getByTestId("vol-snap-clean").getByRole("button", { name: "Restore snapshot clean" }).click();
    const r = page.getByRole("dialog", { name: "Restore clean?" });
    await expect(r.getByTestId("vol-snap-running")).toContainText("web is running and has this volume");
    // the daemon refuses, naming the machine, and the dialog stays with the reason
    await r.getByRole("button", { name: "Restore" }).click();
    await expect(r).toContainText("can't be restored while its machine web is running");
    await r.getByRole("button", { name: "Cancel" }).click();
    // a volume nobody has mounted can be restored
    await make(page, "scratch", "shared");
    const s = card(page, "scratch");
    await s.getByTestId("vol-snap-save-open").click();
    await page.getByRole("dialog").getByLabel("Name").fill("empty");
    await page.getByRole("dialog").getByRole("button", { name: "Save snapshot" }).click();
    await s.getByTestId("vol-snap-empty").getByRole("button", { name: "Restore snapshot empty" }).click();
    await expect(page.getByTestId("vol-snap-running")).toHaveCount(0);
    await page.getByRole("dialog").getByRole("button", { name: "Restore" }).click();
    await expect(page.getByRole("dialog")).toBeHidden();
    await scan(page, "a shared volume with snapshots");
  });
});

test.describe("export and import of a volume", () => {
  test("a shared volume is saved as a file, a secret volume says why it has no Export, and the archive comes back as another volume", async ({
    page,
    app,
    allow,
  }, testInfo) => {
    allow.console.push(/status of 400/, /status of 409/);
    await app.login("/environments/shop/volumes");
    await make(page, "data", "shared");
    await make(page, "creds", "secret");
    await api(page, "POST", "/environments/shop/volumes/data/snapshots", {
      name: "clean",
    });
    await expect(card(page, "creds").getByTestId("vol-export")).toHaveCount(0);
    await expect(card(page, "creds").getByTestId("vol-no-export")).toContainText("secret");
    // The browser follows a link that carries a token, so that it saves the archive to disk as it arrives (the page holds none of it).
    const [download] = await Promise.all([
      page.waitForEvent("download"),
      card(page, "data").getByTestId("vol-export").click(),
    ]);
    expect(download.suggestedFilename()).toBe("wei-volume-shop-data.tar.gz");
    const file = testInfo.outputPath("data.tar.gz");
    await download.saveAs(file);
    expect(download.url()).toMatch(/\/wei\/1\.0\/environments\/shop\/volumes\/data\/export\?token=[\w-]{20,}$/);
    expect(readFileSync(file, "utf8")).toContain("MOCKARCHIVE data shared");
    await expect(page.getByText("Volume data: the download of wei-volume-shop-data.tar.gz has started")).toBeVisible();
    // Import it again under its own name: refused, naming the way out, in the dialog.
    await section(page).getByRole("button", { name: "Import a volume..." }).click();
    const d = page.getByRole("dialog", { name: "Import a volume" });
    await expect(d.getByRole("button", { name: "Import volume" })).toBeDisabled();
    await d.getByTestId("vol-import-file").setInputFiles(file);
    await d.getByRole("button", { name: "Import volume" }).click();
    await expect(d).toContainText("--name");
    await expect(card(page, "data")).toHaveCount(1);
    // Under another name, it is made, with its snapshot and no members.
    await d.getByLabel("Name").fill("copy");
    await d.getByRole("button", { name: "Import volume" }).click();
    await expect(d).toBeHidden();
    await expect(card(page, "copy")).toBeVisible();
    await expect(card(page, "copy").getByTestId("vol-snap-imported-1")).toBeVisible();
    expect(
      (await calls(page))
        .map((x) => `${x.method} ${x.path}`)
        .filter((x) => x.includes("export") || x.includes("import")),
    ).toEqual([
      "POST /environments/shop/volumes/data/:export-token",
      "GET /environments/shop/volumes/data/export",
      "POST /environments/shop/volume-import",
      "POST /environments/shop/volume-import?name=copy",
    ]);
    await scan(page, "volumes tab after an import");
  });

  test("every browser gets the same download, a link with a token that works once and is not the session; a refusal is said in the page", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/status of 403/, /status of 401/);
    // Chromium has a file picker, which this page no longer uses: the download is the same where it has one.
    await page.addInitScript(() => {
      (window as unknown as Record<string, unknown>).showSaveFilePicker = () => {
        throw new Error("the page must not use the file picker");
      };
    });
    await app.login("/environments/shop/volumes");
    await make(page, "app", "config");
    const [download] = await Promise.all([
      page.waitForEvent("download"),
      card(page, "app").getByTestId("vol-export").click(),
    ]);
    expect(download.suggestedFilename()).toBe("wei-volume-shop-app.tar.gz");
    await expect(page.getByText("Volume app: the download of wei-volume-shop-app.tar.gz has started")).toBeVisible();
    const url = new URL(download.url());
    expect(url.search).toMatch(/^\?token=[\w-]{20,}$/);
    // The link was followed once; followed again it is refused, in the daemon's words, and the session's token is not in it.
    expect(download.url()).not.toContain(await page.evaluate(() => sessionStorage.getItem("wei.session")!));
    const again = await page.request.get(url.pathname + url.search);
    expect(again.status()).toBe(401);
    expect((await again.json()).metadata.code).toBe("export_token_invalid");
    // A token is for one volume.
    await make(page, "other", "config");
    const ask = await api(page, "POST", "/environments/shop/volumes/app/:export-token");
    const { token } = (await ask.json()).metadata as { token: string };
    expect((await page.request.get(`/wei/1.0/environments/shop/volumes/other/export?token=${token}`)).status()).toBe(
      401,
    );
    expect((await page.request.get(`/wei/1.0/environments/shop/volumes/app/export?token=${token}`)).status()).toBe(401);
    // What the daemon refuses when the token is asked for is said in the page, and no link is followed.
    await page.request.post("/__mock/volumes/scenario", {
      data: { insecure: true },
    });
    const before = (await calls(page)).length;
    await card(page, "app").getByTestId("vol-export").click();
    await expect(page.getByText("not decided over plain http")).toBeVisible();
    await expect(card(page, "app").getByTestId("vol-export")).toBeEnabled();
    expect((await calls(page)).slice(before)).toEqual([]);
  });

  test("an archive that is not one is refused in the dialog, naming the problem", async ({
    page,
    app,
    allow,
  }, testInfo) => {
    allow.console.push(/status of 400/);
    await app.login("/environments/shop/volumes");
    const notes = testInfo.outputPath("notes.txt");
    writeFileSync(notes, "hello\n");
    await section(page).getByRole("button", { name: "Import a volume..." }).click();
    const d = page.getByRole("dialog", { name: "Import a volume" });
    await d.getByTestId("vol-import-file").setInputFiles(notes);
    await d.getByRole("button", { name: "Import volume" }).click();
    await expect(d.getByTestId("vol-import-archive-hint")).toContainText("not an export made by wei");
    await expect(d.getByTestId("vol-import-file")).toHaveAttribute("aria-invalid", "true");
    await d.getByLabel("Name").fill("bad name");
    await expect(d).toContainText("Use letters");
    await expect(d.getByRole("button", { name: "Import volume" })).toBeDisabled();
    await scan(page, "the import dialog with a refusal");
  });

  test("the cap's meter marks what snapshots take, and a snapshot over the cap is refused naming it", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/status of 409/);
    await app.login("/environments/shop/volumes");
    await page.request.post("/__mock/volumes/scenario", {
      data: { max_total_bytes: 200 << 20 },
    });
    await api(page, "POST", "/environments/shop/volumes", {
      name: "data",
      size_bytes: 64 << 20,
    });
    await page.reload();
    const cap = page.getByTestId("vol-cap");
    await expect(cap.getByRole("meter")).toBeVisible();
    await expect(cap.getByTestId("meter-part")).toHaveCount(0);
    expect(
      (
        await api(page, "POST", "/environments/shop/volumes/data/snapshots", {
          name: "one",
        })
      ).status(),
    ).toBe(200);
    await expect(cap).toContainText("1 snapshot");
    await expect(cap.getByTestId("meter-part")).toBeVisible();
    await expect(cap).toContainText("128 MiB of 200 MiB");
    await expect(cap).toContainText("in snapshots");
    expect(
      (
        await api(page, "POST", "/environments/shop/volumes/data/snapshots", {
          name: "two",
        })
      ).status(),
    ).toBe(200);
    const r = await api(page, "POST", "/environments/shop/volumes/data/snapshots", { name: "three" });
    expect(r.status()).toBe(409);
    expect(await r.text()).toContain("volumes.max_total_bytes");
    await scan(page, "volumes tab with snapshots in the cap");
  });
});

test.describe("the files of a secret volume", () => {
  test("have write-only values: set, replaced and removed without the page or the API ever showing one", async ({
    page,
    app,
    allow,
  }) => {
    allow.console.push(/status of 409/);
    await app.login("/environments/shop/volumes");
    await make(page, "creds", "secret", "web");
    const c = card(page, "creds");
    await expect(c.getByTestId("vol-kind")).toHaveText("Secret");
    await c.getByTestId("vol-file-add").click();
    const d = page.getByRole("dialog", { name: "Add a file to creds" });
    await d.getByLabel("File name").fill("token");
    const box = d.getByLabel("Value");
    await expect(box).toHaveAttribute("type", "password");
    await expect(box).toHaveAttribute("autocomplete", "new-password");
    await box.fill(PLANTED);
    await d.getByRole("button", { name: "Add file" }).click();
    await expect(d).toBeHidden();
    const row = c.getByTestId("vol-file-token");
    await expect(row).toContainText("set");
    await expect(row).toContainText(`${PLANTED.length} B`);
    // the daemon has it; nothing on the page does
    expect((await held(page))["shop/creds"]?.token).toBe(PLANTED);
    expect(await page.content()).not.toContain(PLANTED);
    expect(JSON.stringify(await calls(page))).not.toContain(PLANTED);
    // the files answer carries no value
    const files = await (await api(page, "GET", "/environments/shop/volumes/creds/files")).text();
    expect(files).not.toContain(PLANTED);
    // replacing opens an empty box, not the old value
    await row.getByRole("button", { name: "Replace token" }).click();
    const r = page.getByRole("dialog", { name: "Replace token" });
    await expect(r.getByLabel("New value for token")).toHaveValue("");
    await r.getByLabel("New value for token").fill(`${PLANTED}-2`);
    await r.getByRole("button", { name: "Save" }).click();
    await expect(r).toBeHidden();
    expect((await held(page))["shop/creds"]?.token).toBe(`${PLANTED}-2`);
    expect(await page.content()).not.toContain(PLANTED);
    // a value that is typed and refused is wiped from the form
    await c.getByTestId("vol-file-add").click();
    const f = page.getByRole("dialog", { name: "Add a file to creds" });
    await f.getByLabel("File name").fill("other");
    await f.getByLabel("Value").fill(PLANTED);
    await page.request.post("/__mock/volumes/scenario", {
      data: { refuse_files: "the daemon is not taking files today" },
    });
    await f.getByRole("button", { name: "Add file" }).click();
    await expect(f.getByRole("alert")).toContainText("the daemon is not taking files today");
    await expect(f.getByLabel("Value")).toHaveValue("");
    await expect(f).toContainText("cleared from this form");
    expect(await page.content()).not.toContain(PLANTED);
    await page.keyboard.press("Escape");
  });

  test("a secret's file is removed with its confirmation, and the dialogs pass the accessibility scan", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "creds", "secret", "web");
    await api(page, "PUT", "/environments/shop/volumes/creds/files/token", {
      content: PLANTED,
    });
    const c = card(page, "creds");
    await expect(c.getByTestId("vol-file-token")).toBeVisible();
    await c.getByTestId("vol-file-add").click();
    await scan(page, "the file form of a secret");
    await page.keyboard.press("Escape");
    await c.getByRole("button", { name: "Add a member..." }).click();
    await scan(page, "the member form");
    await page.keyboard.press("Escape");
    await c.getByTestId("vol-file-token").getByRole("button", { name: "Remove token" }).click();
    await scan(page, "the confirmation");
    await page.getByRole("dialog").getByRole("button", { name: "Remove the file" }).click();
    await expect(c.getByTestId("vol-file-token")).toHaveCount(0);
    await scan(page, "the environment page with volumes");
    // The changes of the volumes are in Activity, and a secret's value is not there: only the name of its key.
    await section(page).getByTestId("vol-changes-link").getByRole("link", { name: "Changes of these volumes" }).click();
    await expect(page).toHaveURL(/\/activity\?env=shop&kind=volume$/);
    const changes = page.getByTestId("changes");
    await expect(changes).toContainText("Volume files changed");
    await expect(changes).toContainText("creds");
    await expect(changes).not.toContainText(PLANTED);
  });
});

test.describe("the machine's volumes", () => {
  test("are in the Settings tab with how each stands, and an on-request one is mounted and unmounted there", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await api(page, "POST", "/environments/shop/volumes", {
      name: "app",
      kind: "config",
      members: [{ machine: "web", path: "/srv/app" }],
      files: [{ key: "k", content: "v" }],
    });
    await api(page, "POST", "/environments/shop/volumes", {
      name: "data",
      members: [{ machine: "web", mount: "on_demand" }],
    });
    await page.goto("/environments/shop/machines/web/settings");
    const s = page.getByTestId("machine-volumes");
    await expect(s.getByRole("heading", { name: "Volumes" })).toBeVisible();
    await expect(s.getByTestId("mvol-app")).toContainText("Config");
    await expect(s.getByTestId("mvol-app")).toContainText("/srv/app");
    await expect(s.getByTestId("mvol-app")).toContainText("Read-only");
    await expect(s.getByTestId("mvol-app")).toContainText("Attached");
    await expect(s.getByTestId("mvol-data")).toContainText("Not mounted");
    await s.getByTestId("mvol-data").getByRole("button", { name: "Mount data" }).click();
    await expect(s.getByTestId("mvol-data")).toContainText("Attached");
    await expect(s.getByTestId("mvol-data")).toContainText("Mounted on request");
    await s.getByTestId("mvol-data").getByRole("button", { name: "Unmount data" }).click();
    await expect(s.getByTestId("mvol-data")).toContainText("Not mounted");
    await scan(page, "the machine's volumes");
    // a machine with none says where to make one
    await page.goto("/environments/shop/machines/db/settings");
    await expect(page.getByTestId("mvol-none")).toContainText("environment page");
  });
});

// Uploading a folder or several files to the files of a config or secret volume: the picker path (a directory given to the input), and
// a drop of files; what a dropped folder's entries give is walked by tests/volumeupload.test.ts (a browser can't be made to drop one).
test.describe("uploading files and folders to a volume", () => {
  /** A folder on disk with a few kinds of file: what the volume takes, what it holds already, and what it can't take. */
  function folder() {
    const root = mkdtempSync(join(tmpdir(), "wei-up-"));
    const dir = join(root, "conf");
    mkdirSync(join(dir, "sub"), { recursive: true });
    writeFileSync(join(dir, "app.yml"), "name: new\n");
    writeFileSync(join(dir, "extra.json"), "{}\n");
    writeFileSync(join(dir, "db_password"), "not for a config volume");
    writeFileSync(join(dir, ".hidden"), "dot");
    writeFileSync(join(dir, "sub", "nested.yml"), "deep: true\n");
    writeFileSync(join(dir, "big.bin"), Buffer.alloc((1 << 20) + 1, 1));
    return dir;
  }
  const rowOf = (page: Page, key: string) =>
    page.getByRole("dialog").locator(`[data-testid="vol-upload-row"][data-key="${key}"]`);

  test("a folder is reviewed whole: what it adds, what it replaces and every file that can't be taken, with the reason; nothing goes until it is clean or the refused are left out", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "app", "config", "web");
    await api(page, "PUT", "/environments/shop/volumes/app/files/app.yml", {
      content: "name: old\n",
    });
    const c = card(page, "app");
    await expect(c.getByTestId("vol-file-app.yml")).toBeVisible();
    // the ways in are two buttons: Add a file, and Upload (a menu of Files and A folder)
    await expect(c.getByRole("button", { name: "Add a file..." })).toBeVisible();
    await c.getByTestId("vol-upload").click();
    await expect(page.getByRole("menuitem", { name: "Files..." })).toBeVisible();
    await expect(page.getByRole("menuitem", { name: "A folder..." })).toBeVisible();
    await page.keyboard.press("Escape");
    await c.getByTestId("vol-upload-folder-input").setInputFiles(folder());
    const d = page.getByRole("dialog", { name: "Upload to app" });
    await expect(d).toBeVisible();
    await expect(d.getByTestId("vol-upload-summary")).toHaveText("6 files: 4 can't be taken");
    await expect(rowOf(page, "app.yml")).toHaveAttribute("data-state", "replace");
    await expect(rowOf(page, "app.yml")).toContainText("Replaces the file");
    await expect(rowOf(page, "extra.json")).toHaveAttribute("data-state", "add");
    await expect(rowOf(page, "extra.json")).toContainText("New file");
    // a file in a subfolder: said, with its path
    await expect(rowOf(page, "nested.yml")).toHaveAttribute("data-state", "refused");
    await expect(rowOf(page, "nested.yml")).toContainText("conf/sub/nested.yml");
    await expect(rowOf(page, "nested.yml")).toContainText("In a subfolder");
    await expect(rowOf(page, "big.bin")).toContainText("Too big");
    await expect(rowOf(page, "db_password")).toContainText("Looks like the name of a secret");
    await expect(rowOf(page, ".hidden")).toContainText("starts with a dot");
    // not by colour alone: each refused row says "Can't be taken"
    await expect(d.getByText("Can't be taken", { exact: true })).toHaveCount(4);
    const send = d.getByRole("button", { name: /^Upload \d+ files?$/ });
    await expect(send).toBeDisabled();
    await scan(page, "the upload review");
    expect((await calls(page)).filter((x) => x.method === "PATCH")).toHaveLength(0);
    // leaving the refused ones out is an explicit choice, and then the rest go in one request
    await d.getByTestId("vol-upload-skip").check();
    await expect(send).toHaveText("Upload 2 files");
    await send.click();
    await expect(d).toBeHidden();
    await expect(c.getByTestId("vol-file-extra.json")).toBeVisible();
    const patches = (await calls(page)).filter((x) => x.method === "PATCH");
    expect(patches).toHaveLength(1);
    expect(patches[0]!.body.files.map((f: { key: string }) => f.key).sort()).toEqual(["app.yml", "extra.json"]);
    const shown = (await api(page, "GET", "/environments/shop/volumes/app/files").then((r) => r.json())).metadata;
    expect(shown.files.find((f: { key: string }) => f.key === "app.yml").content).toBe("name: new\n");
  });

  test("a long refused name and its reason are read in the review: nothing sticks out, the name is not a letter a line", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "app", "config", "web");
    const c = card(page, "app");
    await c.getByTestId("vol-upload-files-input").setInputFiles([
      {
        name: "サウンドレコーディング レコーディング (2).m4a",
        mimeType: "audio/mp4",
        buffer: Buffer.alloc((1 << 20) + 1, 1), // refused for its size: a Japanese name is no reason any more
      },
      { name: "ok.yml", mimeType: "text/plain", buffer: Buffer.from("a: 1\n") },
    ]);
    const d = page.getByRole("dialog", { name: "Upload to app" });
    const row = rowOf(page, "サウンドレコーディング レコーディング (2).m4a");
    await expect(row).toHaveAttribute("data-state", "refused");
    await expect(row).toContainText("Too big");
    const m = await d.evaluate((dlg) => {
      const dr = dlg.getBoundingClientRect();
      const wrap = dlg.querySelector(".table-wrap")!;
      const out: string[] = [];
      for (const e of dlg.querySelectorAll<HTMLElement>("*")) {
        if (e.closest("thead, .sr-only")) continue;
        const b = e.getBoundingClientRect();
        if (b.width > 0 && b.right > dr.right + 1) out.push(`${e.tagName}.${e.className} leaves the dialog`);
      }
      const cell = dlg.querySelector<HTMLElement>("[data-key] td:first-child")!;
      const size = dlg.querySelectorAll<HTMLElement>("[data-key] td:nth-child(2)");
      return {
        out,
        nameW: cell.getBoundingClientRect().width,
        charW: parseFloat(getComputedStyle(cell).fontSize),
        sizeLines: [...size].map((s) => {
          const r = document.createRange();
          r.selectNodeContents(s);
          return new Set([...r.getClientRects()].map((x) => Math.round(x.top))).size;
        }),
        scrolls: wrap.scrollWidth > wrap.clientWidth + 1,
      };
    });
    expect(m.out).toEqual([]);
    expect(m.nameW, "the name cell is wider than eight characters").toBeGreaterThan(m.charW * 8);
    expect(
      m.sizeLines.every((n) => n === 1),
      "a size is on one line",
    ).toBe(true);
    expect(m.scrolls, "the table fits the dialog at this width").toBe(false);
  });

  test("a file with a Japanese name, spaces and parentheses is taken, a decomposed name is stored composed, and a name that Windows would not keep is refused naming the part", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "app", "config", "web");
    const c = card(page, "app");
    const jp = "レコーディング (2).m4a";
    await c.getByTestId("vol-upload-files-input").setInputFiles([
      { name: jp, mimeType: "audio/mp4", buffer: Buffer.alloc(2048, 7) },
      {
        name: "e\u0301cole 1.txt",
        mimeType: "text/plain",
        buffer: Buffer.from("composed\n"),
      },
      { name: "NOTES.txt", mimeType: "text/plain", buffer: Buffer.from("n\n") },
      { name: "notes.txt", mimeType: "text/plain", buffer: Buffer.from("n\n") },
      { name: "con.txt", mimeType: "text/plain", buffer: Buffer.from("x") },
      {
        name: "evil\u202Etxt.exe",
        mimeType: "text/plain",
        buffer: Buffer.from("x"),
      },
    ]);
    const d = page.getByRole("dialog", { name: "Upload to app" });
    await expect(d.getByTestId("vol-upload-summary")).toHaveText("6 files: 3 can't be taken");
    await expect(rowOf(page, jp)).toHaveAttribute("data-state", "add");
    await expect(rowOf(page, "\u00e9cole 1.txt")).toHaveAttribute("data-state", "add");
    await expect(rowOf(page, "NOTES.txt")).toHaveAttribute("data-state", "add");
    await expect(rowOf(page, "notes.txt")).toContainText("The same name as NOTES.txt");
    await expect(rowOf(page, "con.txt")).toContainText("Windows device CON");
    await expect(rowOf(page, "evil<U+202E>txt.exe")).toContainText("invisible format character U+202E");
    await scan(page, "the upload review with Japanese names");
    await d.getByTestId("vol-upload-skip").check();
    await d.getByRole("button", { name: "Upload 3 files" }).click();
    await expect(d).toBeHidden();
    await expect(c.getByTestId(`vol-file-${jp}`)).toBeVisible();
    const patches = (await calls(page)).filter((x) => x.method === "PATCH");
    expect(patches).toHaveLength(1);
    expect(patches[0]!.body.files.map((f: { key: string }) => f.key).sort()).toEqual(
      ["NOTES.txt", "\u00e9cole 1.txt", jp].sort(),
    );
    const shown = (await api(page, "GET", "/environments/shop/volumes/app/files").then((r) => r.json())).metadata;
    expect(shown.files.map((f: { key: string }) => f.key).sort()).toEqual(["NOTES.txt", "\u00e9cole 1.txt", jp].sort());
    // one file is set by its name in the path, escaped once: the page's own call
    await c.getByTestId(`vol-file-${jp}`).waitFor();
    const put = await api(page, "PUT", `/environments/shop/volumes/app/files/${encodeURIComponent("日本語 (3).txt")}`, {
      content: "x",
    });
    expect(put.status()).toBe(200);
    const two = await api(page, "PUT", "/environments/shop/volumes/app/files/a%2Fb", { content: "x" });
    expect(two.status()).toBe(400);
  });

  test("Cancel sends nothing, and too many bytes together is said once for the selection", async ({ page, app }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "app", "config", "web");
    const dir = mkdtempSync(join(tmpdir(), "wei-up-"));
    for (const n of ["a", "b", "c", "d", "e"]) writeFileSync(join(dir, `${n}.bin`), Buffer.alloc(1 << 20, 2));
    const c = card(page, "app");
    await c.getByTestId("vol-upload-folder-input").setInputFiles(dir);
    const d = page.getByRole("dialog", { name: "Upload to app" });
    await expect(d.getByTestId("vol-upload-problem")).toContainText("in all");
    await expect(d.getByRole("button", { name: /^Upload/ })).toBeDisabled();
    await d.getByRole("button", { name: "Cancel" }).click();
    await expect(d).toBeHidden();
    expect((await calls(page)).filter((x) => x.method === "PATCH")).toHaveLength(0);
  });

  test("several files go up into a secret volume as they are: the values are not on the page, and they are in the daemon", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "creds", "secret", "web");
    const c = card(page, "creds");
    await c.getByTestId("vol-upload-files-input").setInputFiles([
      {
        name: "db_password",
        mimeType: "text/plain",
        buffer: Buffer.from(PLANTED),
      },
      {
        name: "cert.p12",
        mimeType: "application/octet-stream",
        buffer: Buffer.from([0xff, 0xfe, 0x00, 0x01]),
      },
    ]);
    const d = page.getByRole("dialog", { name: "Upload to creds" });
    await expect(rowOf(page, "db_password")).toContainText("New file");
    await expect(rowOf(page, "cert.p12")).toContainText("New file");
    expect(await page.content()).not.toContain(PLANTED);
    await d.getByRole("button", { name: "Upload 2 files" }).click();
    await expect(d).toBeHidden();
    await expect(c.getByTestId("vol-file-db_password")).toContainText("set");
    expect(await page.content()).not.toContain(PLANTED);
    expect((await held(page))["shop/creds"]?.["db_password"]).toBe(PLANTED);
    const patch = (await calls(page)).find((x) => x.method === "PATCH")!;
    expect(JSON.stringify(patch.body)).not.toContain(PLANTED);
    expect(patch.body.files).toEqual([
      { key: "db_password", content: "(value)" },
      { key: "cert.p12", content_base64: "(value)" },
    ]);
    await scan(page, "a secret volume after an upload");
  });

  test("the volume's file list shows where a drop lands, with words and an outline, and takes dropped files into the review", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await make(page, "app", "config", "web");
    const files = card(page, "app").getByTestId("vol-files");
    const drag = (type: string) =>
      files.evaluate((el, type) => {
        const dt = new DataTransfer();
        dt.items.add(new File(["a: 1\n"], "dropped.yml"));
        el.dispatchEvent(
          new DragEvent(type, {
            dataTransfer: dt,
            bubbles: true,
            cancelable: true,
          }),
        );
      }, type);
    await drag("dragenter");
    await expect(files.getByTestId("vol-drop-hint")).toContainText("Drop files or a folder here to upload them to app");
    expect(await files.evaluate((el) => getComputedStyle(el).outlineStyle)).toBe("dashed");
    await scan(page, "a volume's files while dragging over");
    await drag("drop");
    await expect(files.getByTestId("vol-drop-hint")).toHaveCount(0);
    const d = page.getByRole("dialog", { name: "Upload to app" });
    await expect(rowOf(page, "dropped.yml")).toContainText("New file");
    await d.getByRole("button", { name: "Upload 1 file" }).click();
    await expect(card(page, "app").getByTestId("vol-file-dropped.yml")).toBeVisible();
  });

  test("the buttons work with the keyboard, and the review fits at 360px with the text at 200%", async ({
    page,
    app,
  }) => {
    await page.setViewportSize({ width: 360, height: 740 });
    await app.login("/environments/shop/volumes");
    await make(page, "app", "config", "web");
    const c = card(page, "app");
    await c.getByTestId("vol-upload-folder-input").setInputFiles(folder());
    await page.addStyleTag({ content: "html { font-size: 200% !important }" });
    const d = page.getByRole("dialog", { name: "Upload to app" });
    await expect(d).toBeVisible();
    const at = (await d.boundingBox())!;
    expect(at.x).toBeGreaterThanOrEqual(0);
    expect(at.x + at.width).toBeLessThanOrEqual(360);
    await expect(d.getByRole("button", { name: "Cancel" })).toBeVisible();
    await scan(page, "the upload review narrow");
    await page.keyboard.press("Escape");
    await expect(d).toBeHidden();
  });
});

// The data volume of a plugin (mock/plugins.mjs makes it when the plugin is turned on): the Volumes tab offers to delete it only once
// the plugin is off, with the call the Plugins tab makes.
test.describe("the data volume of a plugin", () => {
  const pluginCalls = async (page: Page) =>
    (
      (await (await page.request.get("/__mock/plugins/calls")).json()) as {
        calls: { method: string; path: string; body?: any }[];
      }
    ).calls.filter((c) => c.method === "PUT");
  const turnOn = async (page: Page) => {
    const view = (await (await api(page, "GET", "/environments/shop/plugins/certs")).json()) as {
      metadata: { manifest: { hash: string } };
    };
    const r = await api(page, "PUT", "/environments/shop/plugins/certs", {
      enabled: true,
      accept: view.metadata.manifest.hash,
    });
    expect(r.ok()).toBe(true);
  };
  const turnOff = async (page: Page) => {
    const r = await api(page, "PUT", "/environments/shop/plugins/certs", {
      enabled: false,
    });
    expect(r.ok()).toBe(true);
  };

  test("while the plugin is on there is no delete, and the daemon refuses one", async ({ page, app }) => {
    await app.login("/environments/shop/volumes");
    await turnOn(page);
    const c = card(page, "wei-plugin-certs");
    await expect(c.getByTestId("vol-plugin")).toContainText("Data of the plugin certs");
    await expect(c.getByTestId("vol-delete")).toHaveCount(0);
    await expect(c.getByRole("link", { name: "Plugins" })).toBeVisible();
    const r = await api(page, "DELETE", "/environments/shop/volumes/wei-plugin-certs");
    expect(r.status()).toBe(409);
    expect(((await r.json()) as { metadata: { code: string } }).metadata.code).toBe("volume_plugin_owned");
    await expect(c).toBeVisible();
    await scan(page, "volumes tab, plugin on");
  });

  test("once the plugin is off, Delete asks, naming the plugin and that the data is lost, and then turns the plugin off with delete_data", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await turnOn(page);
    await expect(card(page, "wei-plugin-certs")).toBeVisible();
    // Turning it off from the Plugins tab's own call keeps the data; the Volumes tab then offers the delete.
    await turnOff(page);
    const c = card(page, "wei-plugin-certs");
    await expect(c.getByTestId("vol-plugin-off")).toContainText("The plugin is off");
    await c.getByTestId("vol-delete").click();
    const d = page.getByRole("dialog", {
      name: "Delete the data of Certificate manager?",
    });
    await expect(d).toContainText("certs");
    await expect(d).toContainText("can't be undone");
    await scan(page, "volumes tab, delete a plugin's data");
    // Cancel sends nothing.
    const before = (await pluginCalls(page)).length;
    await d.getByRole("button", { name: "Cancel" }).click();
    await expect(d).toBeHidden();
    expect((await pluginCalls(page)).length).toBe(before);
    await expect(c).toBeVisible();

    await c.getByTestId("vol-delete").click();
    await d.getByRole("button", { name: "Delete the data" }).click();
    await expect(d).toBeHidden();
    await expect(card(page, "wei-plugin-certs")).toHaveCount(0);
    const puts = await pluginCalls(page);
    expect(puts.at(-1)!.body).toEqual({ enabled: false, delete_data: true });
    // The Plugins tab has no data left either.
    await page.goto("/environments/shop/plugins");
    await expect(page.getByTestId("plugin-certs")).toBeVisible();
    await expect(page.getByTestId("plugin-data")).toHaveCount(0);
  });

  test("a plugin that is turned on while the question is open takes the question away, and nothing is deleted", async ({
    page,
    app,
  }) => {
    await app.login("/environments/shop/volumes");
    await turnOn(page);
    await turnOff(page);
    const c = card(page, "wei-plugin-certs");
    await c.getByTestId("vol-delete").click();
    const d = page.getByRole("dialog", {
      name: "Delete the data of Certificate manager?",
    });
    await expect(d).toBeVisible();
    await turnOn(page); // in another window
    await expect(d).toBeHidden();
    await expect(c.getByTestId("vol-delete")).toHaveCount(0);
    expect((await pluginCalls(page)).filter((x) => x.body.delete_data)).toHaveLength(0);
    // Off again: the question is not open of itself.
    await turnOff(page);
    await expect(c.getByTestId("vol-delete")).toBeVisible();
    await expect(d).toBeHidden();
  });
});
