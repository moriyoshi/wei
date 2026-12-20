import { createMemo, createSignal, For, Match, onCleanup, Show, Switch } from "solid-js";
import { A } from "@solidjs/router";
import { notifyStarted, restartApp, saveSnapshot, waitForOperation } from "../api/actions";
import { useRecentOperations, useRuleContext } from "../api/queries";
import type { Environment, Machine } from "../api/types";
import { plain } from "../lib/egress";
import {
  bannerView,
  failedSentence,
  joinNames,
  pendingNames,
  restartAvailability,
  restartWindow,
  snapshotName,
} from "../lib/lifecycle";
import { IconClock } from "./icons";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { ReasonButton } from "./Reason";
import { Badge, Notice, Time } from "./ui";

/**
 * "Restart pending": the application inside the machine was given a setting that it reads only at its start, and has not been restarted since
 * (`Machine.lifecycle.pending`). The words say it; the title names the parameters (the box's own names, as text).
 */
export function RestartPendingBadge(p: { m: Machine }) {
  const names = () => pendingNames(p.m);
  return (
    <Show when={names().length > 0}>
      <Badge
        tone="warn"
        data-testid="restart-pending-badge"
        title={`The application needs a restart to use a change of ${joinNames(names())}.`}
      >
        <IconClock size={12} />
        Restart pending
      </Badge>
    </Show>
  );
}

/**
 * The machine page's banner (every tab): the application needs a restart to use a changed setting, or is restarting, or did not come back.
 * **The button never restarts by itself**: it opens the confirmation, which says what becomes unavailable and for how long. Names of
 * parameters and the text of a failure are the box's and the daemon's: text only, cleaned, wrapped.
 */
export function RestartBanner(p: { env: Environment; m: Machine }) {
  const ops = useRecentOperations(
    () => p.env.name,
    () => p.m.name,
    () => pendingNames(p.m).length > 0 || p.m.lifecycle?.phase === "restarting",
  );
  const ctx = useRuleContext();
  const view = createMemo(() => bannerView(p.m, ops.data));
  const [asking, setAsking] = createSignal(false);
  // "Not now" is for this view of the page only: it comes back on a reload or when the page is opened again (the state is in `Machine`).
  const [turnedAway, setTurnedAway] = createSignal<ReadonlySet<string>>(new Set());
  // What was turned away is remembered with what it was about, so that a new change brings the banner back.
  const key = () => {
    const v = view();
    return v && v.kind !== "restarting" ? `${p.env.name}/${p.m.name}/${v.kind}/${v.names.join(",")}` : "";
  };
  const failed = () => {
    const v = view();
    return v?.kind === "failed" ? v : undefined;
  };
  const waiting = () => {
    const v = view();
    return v?.kind === "pending" ? v : undefined;
  };
  const hidden = () => !!key() && turnedAway().has(key());
  const can = () => restartAvailability(p.m, ctx());
  const notNow = () => setTurnedAway(new Set([...turnedAway(), key()]));
  const logOf = () => {
    const v = view();
    if (v?.kind === "failed") return v.op.id;
    if (v?.kind === "restarting") return v.op?.id ?? p.m.operation;
    return undefined;
  };

  return (
    <>
      <Show when={view() && !hidden()}>
        <Notice
          tone={view()!.kind === "failed" ? "bad" : view()!.kind === "restarting" ? "info" : "warn"}
          role="status"
          label="Restart of the application"
          class="banner"
          testid="restart-banner"
        >
          <Switch>
            <Match when={view()?.kind === "restarting"}>
              <div class="banner-body">
                <p data-testid="restart-text">Restarting the application...</p>
                <Show when={logOf()}>
                  {(id) => (
                    <p class="row banner-actions">
                      <A href={`/activity/${id()}`} data-testid="restart-log">
                        View log
                      </A>
                    </p>
                  )}
                </Show>
              </div>
            </Match>
            <Match when={failed()}>
              {(v) => (
                <div class="banner-body">
                  <p data-testid="restart-text" class="banner-text">
                    {failedSentence(v().op.error)}
                  </p>
                  <p class="banner-more" data-testid="restart-more">
                    Nothing was rolled back, and the restart stays pending until one works.{" "}
                    <Show when={v().op.finished_at}>
                      {(t) => (
                        <>
                          It ended <Time iso={t()} />.
                        </>
                      )}
                    </Show>
                  </p>
                  <div class="row banner-actions">
                    <A class="btn small" href={`/activity/${v().op.id}`} data-testid="restart-log">
                      View log
                    </A>
                    <ReasonButton
                      class="small primary"
                      enabled={can().enabled}
                      reason={can().reason}
                      onClick={() => setAsking(true)}
                    >
                      Restart again
                    </ReasonButton>
                    <button type="button" class="btn small" onClick={notNow}>
                      Not now
                    </button>
                  </div>
                </div>
              )}
            </Match>
            <Match when={waiting()}>
              {(v) => (
                <div class="banner-body">
                  <p data-testid="restart-text" class="banner-text">
                    <NamesText names={v().names} /> changed. The application needs a restart to use{" "}
                    {v().names.length === 1 ? "it" : "them"}.
                  </p>
                  <div class="row banner-actions">
                    <ReasonButton
                      class="small primary"
                      enabled={can().enabled}
                      reason={can().reason}
                      onClick={() => setAsking(true)}
                    >
                      Restart application
                    </ReasonButton>
                    <button type="button" class="btn small" onClick={notNow}>
                      Not now
                    </button>
                  </div>
                </div>
              )}
            </Match>
          </Switch>
        </Notice>
      </Show>
      <RestartDialog env={p.env} m={p.m} open={asking()} onClose={() => setAsking(false)} />
    </>
  );
}

/** The parameter names, as text, each in the mono face, and joined with the words of a list. */
function NamesText(p: { names: readonly string[] }) {
  const shown = () => p.names.slice(0, 4);
  const more = () => p.names.length - shown().length;
  return (
    <>
      <For each={shown()}>
        {(n, i) => (
          <>
            {i() > 0 ? (i() === shown().length - 1 && more() === 0 ? " and " : ", ") : ""}
            <span class="mono item-name">{n}</span>
          </>
        )}
      </For>
      <Show when={more() > 0}> and {more()} more</Show>
    </>
  );
}

/**
 * The confirmation. It says what becomes unavailable and for how long (the box's `restart_timeout`), and offers a snapshot first, off by
 * default. With the snapshot ticked, the snapshot is saved and waited for, and **a snapshot that fails stops the restart**. Closing the
 * dialog while the snapshot is being taken also stops it: nothing restarts that a person turned away from.
 */
export function RestartDialog(p: { env: Environment; m: Machine; open: boolean; onClose: () => void }) {
  const [snap, setSnap] = createSignal(false);
  const [stage, setStage] = createSignal<"" | "snapshot" | "restart">("");
  const [error, setError] = createSignal<unknown>();
  const names = () => pendingNames(p.m);
  const timeout = () => p.m.lifecycle?.launcher?.restart_timeout;
  let abort: AbortController | undefined;
  onCleanup(() => abort?.abort());

  function close() {
    abort?.abort();
    setError(undefined);
    setStage("");
    setSnap(false);
    p.onClose();
  }

  async function go() {
    setError(undefined);
    abort = new AbortController();
    const signal = abort.signal;
    try {
      if (snap()) {
        setStage("snapshot");
        const name = snapshotName();
        const taken = await waitForOperation((await saveSnapshot(p.env.name, p.m.name, name, false)).id, signal);
        if (taken.status !== "succeeded")
          throw new Error(
            `The snapshot ${name} was not taken${taken.error ? `: ${plain(taken.error)}` : ` (${taken.status})`}. The application was not restarted.`,
          );
      }
      signal.throwIfAborted();
      setStage("restart");
      const op = await restartApp(p.env.name, p.m.name);
      notifyStarted("Restarting the application", op);
      setStage("");
      setSnap(false);
      p.onClose();
    } catch (e) {
      if (signal.aborted) return;
      setStage("");
      setError(e);
    }
  }

  return (
    <Modal
      open={p.open}
      onClose={close}
      title="Restart the application"
      description={
        <>
          <p>
            The application in <span class="mono">{p.m.name}</span> will be <strong>unavailable</strong> while it
            restarts: {restartWindow(timeout())}. Connections to it are dropped. The machine itself is not restarted.
          </p>
          <Show when={names().length > 0}>
            <p>
              It restarts to use a change of <NamesText names={names()} />.
            </p>
          </Show>
          <p class="hint">
            If it does not come back, nothing is rolled back: it stays down and the change stays pending until a restart
            works.
          </p>
        </>
      }
    >
      <label class="check">
        <input
          type="checkbox"
          data-testid="restart-snapshot"
          checked={snap()}
          disabled={stage() !== ""}
          onChange={(e) => setSnap(e.currentTarget.checked)}
        />
        <span>
          Take a snapshot first
          <span class="why">
            Saves a snapshot of this machine, named <span class="mono">wei-pre-restart-...</span>, then restarts. It
            takes a moment, and the restart waits for it. If the snapshot fails, the application is not restarted.
          </span>
        </span>
      </label>
      <Show when={stage() !== ""}>
        <p class="hint" role="status" data-testid="restart-stage">
          {stage() === "snapshot" ? "Taking the snapshot..." : "Starting the restart..."}
        </p>
      </Show>
      <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
      <DialogFoot
        onCancel={close}
        submit="Restart application"
        busyWord={stage() === "snapshot" ? "Taking the snapshot..." : "Restarting..."}
        busy={stage() !== ""}
        onSubmit={() => void go()}
      />
    </Modal>
  );
}
