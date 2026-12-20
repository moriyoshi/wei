import { createSignal, onCleanup, Show } from "solid-js";
import { ApiError, api } from "../../api/client";
import type { Environment, Machine, SignInPassword } from "../../api/types";
import { CopyButton } from "../../components/CopyButton";

/** How long a password stays on the page after it was asked for. */
export const SIGN_IN_SHOW_MS = 60_000;

const STATE_TEXT: Record<string, string> = {
  on: "Signs in at boot",
  off: "Off",
  changed: "Off: the password was changed in the machine",
  unavailable: "Could not be set up",
};

/**
 * The console sign-in of a Windows machine, as a row of the Overview's status list: whom the console signs in, and the
 * password for when the screen locks or the user signs out. The password is fetched when the button is pressed, kept in a
 * signal of this component only (never in the query cache, local storage or the URL) and dropped after a minute, when the
 * page is hidden and when the component goes away.
 */
export function ConsoleSignIn(p: { env: Environment; m: Machine }) {
  const [pw, setPw] = createSignal<string>();
  const [busy, setBusy] = createSignal(false);
  const [problem, setProblem] = createSignal<string>();
  let timer: ReturnType<typeof setTimeout> | undefined;
  const si = () => p.m.console_sign_in!;

  function hide() {
    if (timer) clearTimeout(timer);
    timer = undefined;
    setPw(undefined);
  }
  const onVisibility = () => {
    if (document.visibilityState === "hidden") hide();
  };
  document.addEventListener("visibilitychange", onVisibility);
  onCleanup(() => {
    document.removeEventListener("visibilitychange", onVisibility);
    hide();
  });

  async function show() {
    setBusy(true);
    setProblem(undefined);
    try {
      const v = await api<SignInPassword>(
        "GET",
        `/environments/${encodeURIComponent(p.env.name)}/machines/${encodeURIComponent(p.m.name)}/sign-in`,
      );
      setPw(v.password);
      if (timer) clearTimeout(timer);
      timer = setTimeout(hide, SIGN_IN_SHOW_MS);
    } catch (e) {
      setProblem(e instanceof ApiError ? e.message : "Could not get the password.");
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <dt>Console sign-in</dt>
      <dd data-testid="console-sign-in">
        <div>
          <span class={`badge ${si().state === "on" ? "ok" : si().state === "off" ? "" : "warn"}`}>
            {STATE_TEXT[si().state] ?? si().state}
          </span>{" "}
          <span class="muted">user</span> <span class="mono">{si().user}</span>
        </div>
        <Show when={si().detail && si().state !== "on"}>
          <div class="hint">{si().detail}</div>
        </Show>
        <Show when={si().has_password}>
          <div class="row">
            <Show
              when={pw()}
              fallback={
                <>
                  <span class="mono" aria-hidden="true">
                    ••••••••••••
                  </span>
                  <button type="button" class="btn small" disabled={busy()} onClick={() => void show()}>
                    Show password
                  </button>
                </>
              }
            >
              <code class="mono" data-testid="console-password">
                {pw()}
              </code>
              <CopyButton text={() => pw() ?? ""} label="Copy password" copiedStatus="Password copied" small />
              <button type="button" class="btn small" onClick={hide}>
                Hide
              </button>
            </Show>
          </div>
          <Show when={pw()}>
            <div class="hint">
              Hidden again after a minute. For the console: when the screen locks or the user signs out.
            </div>
          </Show>
        </Show>
        <Show when={problem()}>
          <div class="hint" role="alert">
            {problem()}
          </div>
        </Show>
      </dd>
    </>
  );
}
