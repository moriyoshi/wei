import { createSignal, createUniqueId, onCleanup, Show } from "solid-js";
import { ApiError, api } from "../../api/client";
import { useRuleContext } from "../../api/queries";
import type { BadgeTone, ConsoleSignInState, Environment, Machine, SignInPassword } from "../../api/types";
import { CopyButton } from "../../components/CopyButton";
import { ConfirmDialog } from "../../components/Modal";
import { resetSignInAvailability } from "../../lib/rules";
import { toast } from "../../lib/toasts";
import { Badge } from "../../components/ui";
import { ReasonButton } from "../../components/Reason";

/** How long a password stays on the page after it was asked for. */
export const SIGN_IN_SHOW_MS = 60_000;

const STATE: Record<string, { text: string; tone: BadgeTone }> = {
  on: { text: "Signs in at boot", tone: "ok" },
  off: { text: "Off", tone: "" },
  changed: {
    text: "Off: the password was changed in the machine",
    tone: "warn",
  },
  unavailable: { text: "Could not be set up", tone: "warn" },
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
  const ctx = useRuleContext();
  const canReset = () => resetSignInAvailability(p.m, ctx());
  const whyId = createUniqueId();
  const [asking, setAsking] = createSignal(false);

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

  /** Takes the account back: a new password, set whatever the user has now. The answer is the new state, never the password. */
  async function reset() {
    const v = await api<ConsoleSignInState>(
      "POST",
      `/environments/${encodeURIComponent(p.env.name)}/machines/${encodeURIComponent(p.m.name)}/:reset-sign-in`,
    );
    hide(); // a password shown a moment ago is the old one
    setProblem(undefined);
    toast({
      kind: "success",
      text: `Made a new console password for ${v.user} in ${p.m.name}. Show password has it.`,
    });
  }

  return (
    <>
      <dt>Console sign-in</dt>
      <dd data-testid="console-sign-in">
        <div>
          <Badge tone={STATE[si().state]?.tone ?? "warn"}>{STATE[si().state]?.text ?? si().state}</Badge>{" "}
          <span class="muted">user</span> <span class="mono">{si().user}</span>
        </div>
        <Show when={si().detail && si().state !== "on"}>
          <div class="hint">{si().detail}</div>
        </Show>
        <div class="row">
          <Show when={si().has_password}>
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
          </Show>
          {/* Off for a reason, it stays on the keyboard path (aria-disabled) and the reason is read with it. */}
          <ReasonButton
            class="small"
            enabled={canReset().enabled}
            reason={canReset().reason}
            describedBy={canReset().enabled ? undefined : whyId}
            title="Makes a new password for the console"
            onClick={() => setAsking(true)}
          >
            Reset password...
          </ReasonButton>
        </div>
        <Show when={si().has_password && pw()}>
          <div class="hint">
            Hidden again after a minute. For the console: when the screen locks or the user signs out.
          </div>
        </Show>
        <Show when={!canReset().enabled}>
          <div class="hint" id={whyId}>
            Resetting the password is unavailable: {canReset().reason}
          </div>
        </Show>
        <Show when={problem()}>
          <div class="hint" role="alert">
            {problem()}
          </div>
        </Show>
        <ConfirmDialog
          open={asking()}
          onClose={() => setAsking(false)}
          title="Reset the console password?"
          confirmLabel="Reset password"
          busyWord="Resetting..."
          onConfirm={reset}
        >
          <p>
            This makes a new password for <span class="mono">{si().user}</span> in <span class="mono">{p.m.name}</span>{" "}
            and sets it on the account, whatever the account has now, including a password someone set in the machine.
            The old one stops working: a password you copied earlier, and one a program or a saved sign-in in the
            machine still holds.
          </p>
          <p>
            Automatic sign-in is turned on again if it was off, so the console signs{" "}
            <span class="mono">{si().user}</span> in with the new password at the next boot. The machine keeps running.
            The new password is not shown here: press Show password to see it.
          </p>
        </ConfirmDialog>
      </dd>
    </>
  );
}
