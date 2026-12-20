import { createSignal, Show } from "solid-js";
import { reportAction } from "../../api/actions";
import { installDesktopDeps } from "../../api/screens";
import { loadDesktopCommand } from "../../lib/screen";
import { CopyButton } from "../CopyButton";
import { ConfirmDialog } from "../Modal";
import { IconSpinner } from "../icons";

/**
 * Says that the machine has no D-Bus, in plain words, and offers to install it. Nothing is installed
 * unless the button is pressed; the installation is an operation like the others, with a log.
 */
export function DBusNotice(p: { env: string; machine: string; busy: boolean }) {
  const [asking, setAsking] = createSignal(false);
  const working = () => asking() || p.busy;
  async function install() {
    setAsking(true);
    try {
      await reportAction(`Installing D-Bus on ${p.machine}`, installDesktopDeps(p.env, p.machine));
    } finally {
      setAsking(false);
    }
  }
  return (
    <div class="notice warn" role="group" aria-label="D-Bus is missing">
      <div class="stack">
        <p class="m-0">
          <strong>This machine has no D-Bus.</strong> Most graphical programs need it, and without it they fail to start
          or start slowly. A minimal image doesn't include it.
        </p>
        <p class="m-0">
          Installing it runs the machine's package manager as root, and needs the machine to reach its package
          repositories. Nothing is installed unless you press the button.
        </p>
        <div class="row">
          <button type="button" class="btn" disabled={working()} onClick={() => void install()}>
            <Show when={working()}>
              <IconSpinner />{" "}
            </Show>
            {working() ? "Installing D-Bus..." : "Install D-Bus"}
          </button>
        </div>
      </div>
    </div>
  );
}

/** Tells people that a program with a window starts on the desktop from any terminal, and how a shell opened earlier gets that too. */
export function TerminalHint(p: {
  /** `ScreenInfo.profile_script`: the file that gives a shell the desktop's variables. */ script?: string;
}) {
  return (
    <div class="hint stack desktop-hint">
      <p class="m-0">
        The desktop is on, so you can start programs with a window from a terminal of this machine, such as{" "}
        <span class="mono">firefox</span> or <span class="mono">foot</span>. They open on the desktop.
      </p>
      <Show when={p.script}>
        {(script) => (
          <>
            <p class="m-0">
              A terminal that was open before the desktop started doesn't know about it yet. Run this in it once:
            </p>
            <div class="row">
              <code class="mono cmd">{loadDesktopCommand(script())}</code>
              <CopyButton small text={() => loadDesktopCommand(script())} label="Copy the command" />
            </div>
          </>
        )}
      </Show>
    </div>
  );
}

/**
 * Says that the desktop runs a program from before an update of the machine's agent, which the update never replaces, so
 * that newer features can fail on it. The way out is to stop the desktop and start it again, which ends what runs on it:
 * the button asks first and says so. `onRestart` starts the restart; it is not waited for here, the page shows the rest.
 */
export function RestartNotice(p: { machine: string; onRestart: () => void }) {
  const [asking, setAsking] = createSignal(false);
  return (
    <div class="notice warn" role="group" aria-label="The desktop is out of date">
      <div class="stack">
        <p class="m-0">
          <strong>This desktop still runs the version from before the update.</strong> Restart it to get the new one;
          programs open in it will close.
        </p>
        <div class="row">
          <button type="button" class="btn" onClick={() => setAsking(true)}>
            Restart desktop
          </button>
        </div>
      </div>
      <ConfirmDialog
        open={asking()}
        onClose={() => setAsking(false)}
        title="Restart the desktop?"
        confirmLabel="Restart desktop"
        danger
        onConfirm={async () => p.onRestart()}
      >
        <p>
          This stops the desktop on <span class="mono">{p.machine}</span> and starts it again. Every app running on it
          ends and anything it hadn't saved is lost, and every screen showing the desktop closes.
        </p>
        <p>
          The new desktop starts empty, with the same size and keyboard layout, and opens here. Files already saved in
          the machine stay.
        </p>
      </ConfirmDialog>
    </div>
  );
}
