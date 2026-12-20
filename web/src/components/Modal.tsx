import { createEffect, createSignal, Show, type JSX, type ParentProps } from "solid-js";
import { Dialog } from "@kobalte/core/dialog";
import { ApiError, describeError } from "../api/client";
import { A } from "@solidjs/router";
import { Notice } from "./ui";

export function Modal(
  p: ParentProps<{
    open: boolean;
    onClose: () => void;
    title: string;
    description?: JSX.Element;
    /** Called when the dialog has closed and focus is to go back: return true if it put the focus somewhere better than the opener. */
    restoreFocus?: () => boolean;
  }>,
) {
  // These dialogs are opened by state, not by a Kobalte trigger, so focus has to be handed back by hand.
  let opener: HTMLElement | null = null;
  createEffect(() => {
    if (!p.open) return;
    const a = document.activeElement;
    opener = a instanceof HTMLElement ? a : null;
    // Opened from a menu item: the item goes away with the menu, so focus goes back to the menu's button.
    const menu = a instanceof HTMLElement && a.getAttribute("role") === "menuitem" ? a.closest('[role="menu"]') : null;
    const trigger = menu?.getAttribute("aria-labelledby");
    if (trigger) opener = document.getElementById(trigger) ?? opener;
  });
  return (
    <Dialog open={p.open} onOpenChange={(o) => !o && p.onClose()} modal>
      <Dialog.Portal>
        <Dialog.Overlay class="overlay" />
        <div class="dialog-pos">
          <Dialog.Content
            class="dialog"
            onCloseAutoFocus={(e) => {
              if (p.restoreFocus?.()) {
                e.preventDefault();
                return;
              }
              if (opener?.isConnected) {
                e.preventDefault();
                opener.focus();
              }
            }}
          >
            <Dialog.Title as="h2">{p.title}</Dialog.Title>
            <Show when={p.description}>
              <Dialog.Description as="div" class="stack">
                {p.description}
              </Dialog.Description>
            </Show>
            {p.children}
          </Dialog.Content>
        </div>
      </Dialog.Portal>
    </Dialog>
  );
}

/**
 * The button that opens a dialog around a form, and the dialog: `children` is the form, given a `done` that closes it. A
 * `primary` button is the main action of its place.
 */
export function ModalButton(p: {
  label: JSX.Element;
  title: string;
  description?: JSX.Element;
  primary?: boolean;
  testid?: string;
  children: (done: () => void) => JSX.Element;
}) {
  const [open, setOpen] = createSignal(false);
  return (
    <>
      <button
        type="button"
        class={`btn small ${p.primary ? "primary" : ""}`}
        data-testid={p.testid}
        onClick={() => setOpen(true)}
      >
        {p.label}
      </button>
      <Modal open={open()} onClose={() => setOpen(false)} title={p.title} description={p.description}>
        {p.children(() => setOpen(false))}
      </Modal>
    </>
  );
}

/**
 * The foot of a dialog: Cancel and the button that does it. The submit button says what it does ("Add volume") and, while
 * the call runs, a word for that act in three ASCII dots ("Adding...", never one word for all); it is off while busy or
 * `disabled`. It submits the form it is in, or with `onSubmit` is a plain button. `danger` is the confirming button of a
 * destructive dialog.
 */
export function DialogFoot(p: {
  onCancel: () => void;
  submit: string;
  busyWord: string;
  busy?: boolean;
  disabled?: boolean;
  onSubmit?: () => void;
  danger?: boolean;
  cancel?: string;
}) {
  return (
    <div class="dialog-foot">
      <button type="button" class="btn" onClick={p.onCancel}>
        {p.cancel ?? "Cancel"}
      </button>
      <button
        type={p.onSubmit ? "button" : "submit"}
        class={`btn ${p.danger ? "danger solid" : "primary"}`}
        disabled={p.busy || p.disabled}
        onClick={p.onSubmit}
      >
        {p.busy ? p.busyWord : p.submit}
      </button>
    </div>
  );
}

/** Shows what went wrong and, for a 409, where the blocking operation is. */
export function ErrorNotice(p: {
  error: unknown;
  /** Field errors are shown next to their inputs. */ inline?: boolean;
  label?: string;
}) {
  const op = () => (p.error instanceof ApiError ? p.error.operation : undefined);
  return (
    <Notice tone="bad" role="alert" label={p.label ?? "Error"}>
      {p.inline && p.error instanceof ApiError ? p.error.message : describeError(p.error)}
      <Show when={op()}>
        {" "}
        <A href={`/activity/${op()}`}>View the operation in the way</A>.
      </Show>
    </Notice>
  );
}

export interface ConfirmProps {
  open: boolean;
  onClose: () => void;
  title: string;
  /** Names exactly what is affected. */
  children: JSX.Element;
  confirmLabel: string;
  /** What the button says while the call runs, a word for this act ("Deleting..."). */
  busyWord: string;
  danger?: boolean;
  /** The user must type this to enable the button. */
  requireText?: string;
  onConfirm: () => Promise<unknown>;
}

export function ConfirmDialog(p: ConfirmProps) {
  const [pending, setPending] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [typed, setTyped] = createSignal("");
  const blocked = () => pending() || (p.requireText !== undefined && typed() !== p.requireText);

  async function go() {
    setPending(true);
    setError(undefined);
    try {
      await p.onConfirm();
      setTyped("");
      p.onClose();
    } catch (e) {
      setError(e);
    } finally {
      setPending(false);
    }
  }
  function close() {
    setError(undefined);
    setTyped("");
    p.onClose();
  }

  return (
    <Modal open={p.open} onClose={close} title={p.title} description={p.children}>
      <Show when={p.requireText !== undefined}>
        <div class="field">
          <label for="confirm-text">
            Type <span class="mono">{p.requireText}</span> to confirm
          </label>
          <input
            id="confirm-text"
            class="input mono"
            autocomplete="off"
            value={typed()}
            onInput={(e) => setTyped(e.currentTarget.value)}
          />
        </div>
      </Show>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot
        onCancel={close}
        submit={p.confirmLabel}
        busyWord={p.busyWord}
        busy={pending()}
        disabled={blocked()}
        onSubmit={go}
        danger={p.danger}
      />
    </Modal>
  );
}
