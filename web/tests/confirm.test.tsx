import { describe, expect, it, vi } from "vitest";
import { createSignal } from "solid-js";
import { screen, waitFor } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { ConfirmDialog } from "../src/components/Modal";
import { ApiError } from "../src/api/client";
import { renderApp } from "./helpers";

function Harness(p: { onConfirm: () => Promise<unknown>; requireText?: string }) {
  const [open, setOpen] = createSignal(true);
  return (
    <ConfirmDialog
      open={open()}
      onClose={() => setOpen(false)}
      title="Destroy web?"
      confirmLabel="Destroy"
      busyWord="Destroying..."
      danger
      requireText={p.requireText}
      onConfirm={p.onConfirm}
    >
      <p>
        This deletes <span class="mono">web</span>.
      </p>
    </ConfirmDialog>
  );
}

describe("ConfirmDialog", () => {
  it("shows what is affected and does nothing until confirmed", async () => {
    const onConfirm = vi.fn(async () => {});
    renderApp(() => <Harness onConfirm={onConfirm} />);
    expect(await screen.findByRole("dialog", { name: "Destroy web?" })).toBeTruthy();
    expect(screen.getByText("web", { selector: ".mono" })).toBeTruthy();
    expect(onConfirm).not.toHaveBeenCalled();
  });

  it("runs the action on confirm and closes", async () => {
    const onConfirm = vi.fn(async () => {});
    renderApp(() => <Harness onConfirm={onConfirm} />);
    await userEvent.click(await screen.findByRole("button", { name: "Destroy" }));
    expect(onConfirm).toHaveBeenCalledOnce();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("cancel closes without running anything", async () => {
    const onConfirm = vi.fn(async () => {});
    renderApp(() => <Harness onConfirm={onConfirm} />);
    await userEvent.click(await screen.findByRole("button", { name: "Cancel" }));
    expect(onConfirm).not.toHaveBeenCalled();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("stays open and explains a failure, with a link to the operation in the way", async () => {
    const onConfirm = vi.fn(async () => {
      throw new ApiError(409, "web is busy.", [], "op-1");
    });
    renderApp(() => <Harness onConfirm={onConfirm} />);
    await userEvent.click(await screen.findByRole("button", { name: "Destroy" }));
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toContain("web is busy.");
    const link = screen.getByRole("link", { name: /operation in the way/i });
    expect(link.getAttribute("href")).toBe("/activity/op-1");
    expect(screen.getByRole("dialog")).toBeTruthy();
  });

  it("needs the name typed when asked to", async () => {
    const onConfirm = vi.fn(async () => {});
    renderApp(() => <Harness onConfirm={onConfirm} requireText="shop" />);
    const btn = (await screen.findByRole("button", { name: "Destroy" })) as HTMLButtonElement;
    expect(btn.disabled).toBe(true);
    await userEvent.type(screen.getByLabelText(/Type/), "sho");
    expect(btn.disabled).toBe(true);
    await userEvent.type(screen.getByLabelText(/Type/), "p");
    expect(btn.disabled).toBe(false);
    await userEvent.click(btn);
    expect(onConfirm).toHaveBeenCalledOnce();
  });

  it("says a word for the act while it runs, with three ASCII dots", async () => {
    let finish: () => void = () => {};
    const onConfirm = vi.fn(() => new Promise<void>((r) => (finish = r)));
    renderApp(() => <Harness onConfirm={onConfirm} />);
    await userEvent.click(await screen.findByRole("button", { name: "Destroy" }));
    const busy = (await screen.findByRole("button", { name: "Destroying..." })) as HTMLButtonElement;
    expect(busy.disabled).toBe(true);
    finish();
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });
});
