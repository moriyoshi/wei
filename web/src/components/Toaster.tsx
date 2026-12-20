import { For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { dismissToast, toasts } from "../lib/toasts";
import { IconCheck, IconError, IconInfo } from "./icons";

export function Toaster() {
  return (
    <>
      <div class="toast-region" role="status" aria-live="polite" aria-label="Notifications">
        <For each={toasts.filter((t) => t.kind !== "error")}>{(t) => <ToastItem id={t.id} />}</For>
      </div>
      <div class="toast-region top" role="alert" aria-label="Error notifications">
        <For each={toasts.filter((t) => t.kind === "error")}>{(t) => <ToastItem id={t.id} />}</For>
      </div>
    </>
  );
}

function ToastItem(p: { id: number }) {
  const t = () => toasts.find((x) => x.id === p.id);
  return (
    <Show when={t()}>
      {(t) => (
        <div class={`toast ${t().kind}`}>
          {t().kind === "error" ? <IconError /> : t().kind === "success" ? <IconCheck /> : <IconInfo />}
          <div class="toast-body">
            {t().text}
            <Show when={t().href}>
              {" "}
              <A href={t().href!} onClick={() => dismissToast(p.id)}>
                {t().linkLabel ?? "Open"}
              </A>
            </Show>
          </div>
          <button type="button" class="btn small ghost" aria-label="Dismiss" onClick={() => dismissToast(p.id)}>
            x
          </button>
        </div>
      )}
    </Show>
  );
}
