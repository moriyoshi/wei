import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { fireEvent, screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { WindowsBoxDialog } from "../src/components/WindowsBoxDialog";
import type { WindowsISO } from "../src/api/types";
import { currentStage, defaultBoxName, evaluationNote } from "../src/lib/windowsbox";
import { fingerprint, forget, keep, loadKept } from "../src/api/windowsbox";
import { fail, renderApp, runningOps, serverReady, signIn, stubApi, sync } from "./helpers";

const T = "2026-01-01T00:00:00Z";
const LICENCE = "TERMS\n" + "line\n".repeat(50);
const SHA = "a".repeat(64);
const disc: WindowsISO = {
  product: "Windows Server 2025",
  version: "10.0.26100.1742",
  languages: ["en-US"],
  editions: [
    {
      id: "1",
      name: "Windows Server 2025 Standard Evaluation (Desktop Experience)",
      architecture: "x64",
      evaluation: true,
      licence_sha256: SHA,
    },
    {
      id: "2",
      name: "Windows Server 2025 Standard (Desktop Experience)",
      architecture: "x64",
      evaluation: false,
      licence_sha256: SHA,
    },
  ],
  licences: [{ sha256: SHA, text: LICENCE }],
  terms_url: "https://aka.ms/useterms",
};
const session = (received: number, size: number) => ({
  id: "s".repeat(32),
  size,
  received,
  piece_max: 16777216,
  expires_at: T,
});
const op = { id: "op1", action: "box_create", status: "running", created_at: T };

/** A daemon that takes an upload in pieces and says what it is. */
function daemon(o: { size: number; received?: number; iso?: WindowsISO | "refused" }) {
  const got: { offset: number; length: number }[] = [];
  let received = o.received ?? 0;
  const calls = stubApi(
    serverReady,
    runningOps(),
    (u, i) => (u === "/wei/1.0/uploads/sessions" && i.method === "POST" ? sync(session(0, o.size)) : undefined),
    (u, i) =>
      u.startsWith("/wei/1.0/uploads/sessions/") && i.method === "GET" ? sync(session(received, o.size)) : undefined,
    (u, i) => {
      if (!u.startsWith("/wei/1.0/uploads/sessions/") || i.method !== "PATCH") return undefined;
      const offset = Number(new URL(u, "http://x").searchParams.get("offset"));
      const length = (i.body as Blob).size;
      got.push({ offset, length });
      received = offset + length;
      return sync(session(received, o.size));
    },
    (u, i) => (u.endsWith("/:finish") && i.method === "POST" ? sync({ id: "u".repeat(64), size: o.size }) : undefined),
    (u) =>
      u === `/wei/1.0/uploads/${"u".repeat(64)}/windows`
        ? o.iso === "refused"
          ? fail(422, "not a Windows installation disc", { code: "iso_refused" })
          : sync(o.iso ?? disc)
        : undefined,
    (u, i) => (u === "/wei/1.0/boxes/:create" && i.method === "POST" ? sync(op, 202) : undefined),
    (u) => (u.startsWith("/wei/1.0/operations/op1/events") ? { status: 200, body: "" } : undefined),
  );
  return { calls, got };
}

const iso = (n = 100, name = "SERVER_EVAL.iso") =>
  new File([new Uint8Array(n).fill(65)], name, { type: "application/x-iso9660-image" });

async function open(file?: File) {
  renderApp(() => <WindowsBoxDialog open onClose={() => {}} />);
  const input = (await screen.findByLabelText("Windows installation ISO")) as HTMLInputElement;
  if (file) await userEvent.upload(input, file);
}

beforeEach(async () => {
  await signIn();
  forget();
});
afterEach(() => forget());

describe("Create a Windows box", () => {
  it("shows a drop area and a button, and takes a dropped file", async () => {
    const d = daemon({ size: 100 });
    await open();
    expect(screen.getByRole("button", { name: "Choose a file" })).toBeTruthy();
    const drop = screen.getByTestId("drop-area");
    fireEvent.drop(drop, { dataTransfer: { files: [iso()] } });
    await screen.findByLabelText("Edition");
    expect(d.got).toEqual([{ offset: 0, length: 100 }]);
  });

  it("sends the file in pieces, shows what it is and keeps the button off until the terms are ticked", async () => {
    const d = daemon({ size: 100 });
    await open(iso());
    expect(await screen.findByText(/Windows Server 2025/, { selector: "strong" })).toBeTruthy();
    expect(d.got.length).toBe(1);
    await userEvent.selectOptions(screen.getByLabelText("Edition"), "1");
    // The licence text is on the page, scrollable, with the link to the full terms.
    // (US spelling in what a person reads; the API's own names keep theirs.)
    expect(screen.getByText(/License terms of this edition/)).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/Licence/);
    const text = screen.getByTestId("licence-text");
    expect(text.textContent).toContain("TERMS");
    expect(screen.getByRole("link", { name: "https://aka.ms/useterms" }).getAttribute("href")).toBe(
      "https://aka.ms/useterms",
    );

    const submit = screen.getByRole("button", { name: "Create the box" }) as HTMLButtonElement;
    const box = screen.getByRole("checkbox", { name: /I have read these terms/ }) as HTMLInputElement;
    expect(box.checked).toBe(false);
    expect(submit.disabled).toBe(true);
    // An evaluation edition takes no key.
    expect(screen.queryByLabelText("Product key")).toBeNull();
    await userEvent.click(box);
    expect(submit.disabled).toBe(false);
    await userEvent.click(submit);
    await waitFor(() => expect(d.calls.some((c) => c.url.endsWith("/boxes/:create"))).toBe(true));
    const body = JSON.parse(d.calls.find((c) => c.url.endsWith("/boxes/:create"))!.init.body as string);
    expect(body).toMatchObject({
      upload: "u".repeat(64),
      edition: "1",
      accept_licence: true,
      licence_sha256: SHA,
      name: "windows-server-2025-standard-evaluation",
    });
    expect(body.product_key).toBeUndefined();
    // The build is shown with its stages and Cancel.
    expect(await screen.findByRole("list", { name: "Stages" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
  });

  it("asks for the key of a licensed edition only, and never writes it down", async () => {
    const d = daemon({ size: 100 });
    await open(iso());
    await screen.findByLabelText("Edition");
    await userEvent.selectOptions(screen.getByLabelText("Edition"), "2");
    const key = (await screen.findByLabelText("Product key")) as HTMLInputElement;
    expect(key.type).toBe("password");
    expect(key.autocomplete).toBe("off");
    await userEvent.click(screen.getByRole("checkbox", { name: /I have read these terms/ }));
    const submit = screen.getByRole("button", { name: "Create the box" }) as HTMLButtonElement;
    expect(submit.disabled).toBe(true); // no key yet
    await userEvent.type(key, "ABCDE-FGHIJ");
    expect(submit.disabled).toBe(false);
    await userEvent.click(submit);
    await waitFor(() => expect(d.calls.some((c) => c.url.endsWith("/boxes/:create"))).toBe(true));
    expect(JSON.parse(d.calls.find((c) => c.url.endsWith("/boxes/:create"))!.init.body as string).product_key).toBe(
      "ABCDE-FGHIJ",
    );
    for (const store of [localStorage, sessionStorage])
      expect(JSON.stringify({ ...store })).not.toContain("ABCDE-FGHIJ");
  });

  it("says why a file that isn't Windows can't be used, and offers another", async () => {
    daemon({ size: 100, iso: "refused" });
    await open(iso());
    const alert = await screen.findByRole("alert", { name: "This file can't be used" });
    expect(alert.textContent).toContain("not a Windows installation disc");
    expect(screen.getByRole("button", { name: "Choose another file" })).toBeTruthy();
    expect(screen.queryByLabelText("Edition")).toBeNull();
  });

  it("goes on from the daemon's offset when the same file is chosen again", async () => {
    const f = iso(100);
    keep({ session: "s".repeat(32), fingerprint: await fingerprint(f) });
    const d = daemon({ size: 100, received: 60 });
    await open(f);
    await screen.findByLabelText("Edition");
    // Only the missing bytes were sent, from where the daemon was; no new session.
    expect(d.got).toEqual([{ offset: 60, length: 40 }]);
    expect(d.calls.some((c) => c.url.endsWith("/uploads/sessions") && c.init.method === "POST")).toBe(false);
    expect(loadKept()).toBeUndefined();
  });

  it("starts again with another file and drops what the daemon holds of the first", async () => {
    keep({ session: "s".repeat(32), fingerprint: await fingerprint(iso(100, "other.iso")) });
    const d = daemon({ size: 100, received: 60 });
    await open(iso(100, "SERVER_EVAL.iso"));
    await screen.findByLabelText("Edition");
    expect(d.calls.some((c) => c.init.method === "DELETE" && c.url.includes("/uploads/sessions/"))).toBe(true);
    expect(d.got[0]).toEqual({ offset: 0, length: 100 });
  });
});

describe("what is kept across a reload", () => {
  it("tells two files of the same name and size apart by their content", async () => {
    const a = new File([new Uint8Array(3_000_000).fill(1)], "x.iso");
    const b = new File([new Uint8Array(3_000_000).fill(2)], "x.iso");
    expect(await fingerprint(a)).not.toBe(await fingerprint(b));
    expect(await fingerprint(a)).toBe(await fingerprint(a));
  });
});

describe("lib", () => {
  it("finds the stage from the events", () => {
    const step = (message: string) => ({ kind: "step" as const, time: T, message });
    expect(currentStage([])).toBeUndefined();
    expect(
      currentStage([
        step("Stage: prepare"),
        step("Stage: install"),
        { kind: "progress", time: T, message: "install", percent: 3 },
      ]),
    ).toBe("install");
    expect(currentStage([step("Stage: nonsense")])).toBeUndefined();
  });
  it("makes a box name from an edition", () => {
    expect(defaultBoxName("Windows Server 2025 Standard Evaluation (Desktop Experience)")).toBe(
      "windows-server-2025-standard-evaluation",
    );
    expect(defaultBoxName("???")).toBe("windows");
  });
  it("words the evaluation date", () => {
    expect(evaluationNote(undefined)).toBeUndefined();
    expect(evaluationNote("2027-05-30T00:00:00Z")).toMatch(/^evaluation, until .*2027/);
  });
});
