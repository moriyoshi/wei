import { createMemo, createSignal, createUniqueId, For, Show } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { A, useNavigate, useSearchParams } from "@solidjs/router";
import { describeError } from "../../api/client";
import { deleteLogs, noLogs, setLogs, useLogStatus } from "../../api/logs";
import { keys } from "../../api/keys";
import type { Environment, LogRecord, LogStatus, Machine } from "../../api/types";
import { ConfirmDialog, ErrorNotice } from "../../components/Modal";
import { Loading, Notice } from "../../components/ui";
import { LogDetails } from "../../components/logs/LogDetails";
import { LogFilterPanel, LogSearch } from "../../components/logs/LogFilters";
import { LogList, type Seen } from "../../components/logs/LogList";
import { toast } from "../../lib/toasts";
import {
  behindWords,
  droppedWords,
  filtersFrom,
  filtersToParams,
  fullTimeOf,
  lostWords,
  NO_FILTERS,
  sourceWords,
  type LogFilters,
} from "../../lib/logs";

const kib = (b: number) =>
  b < 1024 ? `${b} bytes` : b < 1048576 ? `${(b / 1024).toFixed(0)} KiB` : `${(b / 1048576).toFixed(1)} MiB`;
const ACTIVE = ["following", "behind", "waiting", "failing"];

/** How it goes, in a few words, for the states that need no more: the line of the Follow button (or the page, when there is no list). */
function shortState(s: LogStatus): string | undefined {
  const lost = lostWords(s.dropped);
  const since = lost.length ? ` Since logs were switched on, ${lost.join("; ")}.` : "";
  switch (s.state) {
    case "off":
      return `Logs are off. Nothing new is kept.${(s.records ?? 0) > 0 ? " What was kept before is below." : ""}`;
    case "following":
      return `Following the machine's journal.${since}`;
    case "behind":
      return `Catching up: the newest line read is ${behindWords(s.behind_seconds)} behind the machine. Lines arrive as it reads.${since}`;
    default:
      return undefined;
  }
}

/**
 * What the machine wrote to its journal, kept by the daemon while logs are on for it. Off by default, because logs hold secrets:
 * the switch comes with what it does. Once they are on the page is about the lines: the switch and its settings take one line,
 * the lines take the rest of the window. The lines are text from the machine and are never anything else here.
 */
export default function Logs(p: { env: Environment; m: Machine }) {
  const qc = useQueryClient();
  const status = useLogStatus(
    () => p.env.name,
    () => p.m.name,
  );
  const st = () => status.q.data;
  const [sp, setSp] = useSearchParams();
  const filters = createMemo<LogFilters>(() => filtersFrom(sp as Record<string, string | string[] | undefined>));
  const changeFilters = (f: LogFilters) => setSp(filtersToParams(f) as Record<string, string | undefined>);
  const [seen, setSeen] = createSignal<Seen>({ units: [], boots: [] });
  const [open, setOpen] = createSignal<LogRecord>();
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [fromStart, setFromStart] = createSignal(false);
  const [deleting, setDeleting] = createSignal(false);
  const [gen, setGen] = createSignal(0);
  // A view that was sent with a trace in it opens the filters, so that the trace is seen to be one.
  const [filtersOpen, setFiltersOpen] = createSignal(!!filters().trace);
  const navigate = useNavigate();
  const telemetryBase = () =>
    `/environments/${encodeURIComponent(p.env.name)}/machines/${encodeURIComponent(p.m.name)}/telemetry`;
  // The settings are open while logs are off (that is when what they say is needed) and folded once they are on, until a person decides.
  const [settingsPick, setSettingsPick] = createSignal<boolean>();
  const on = () => st()?.enabled === true;
  const settingsOpen = () => settingsPick() ?? !on();
  const ids = createUniqueId();

  async function change(enabled: boolean | null) {
    setBusy(true);
    setError(undefined);
    try {
      status.set(await setLogs(p.env.name, p.m.name, enabled, fromStart()));
      setSettingsPick(undefined);
      void qc.invalidateQueries({ queryKey: keys.logStatus(p.env.name, p.m.name) });
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  }

  const listed = (s: LogStatus) => (s.enabled && ACTIVE.includes(s.state)) || (s.records ?? 0) > 0;
  const live = (s: LogStatus) => s.enabled && ACTIVE.includes(s.state);
  const origin = (s: LogStatus) =>
    s.source === "person" ? "Set by a person" : s.source === "project" ? "Set by the project" : "Not set by anyone";

  return (
    <section class="card logs" aria-labelledby="logs-h">
      <header class="card-head log-head">
        <h2 id="logs-h" class="section-title">
          Logs
        </h2>
        <Show when={st()}>
          {(s) => (
            <>
              <button
                type="button"
                role="switch"
                class="log-switch"
                aria-checked={on()}
                aria-describedby={`${ids}-explain ${ids}-source`}
                disabled={busy() || s().state === "unsupported"}
                onClick={() => void change(!on())}
              >
                <span class="log-switch-knob" aria-hidden="true" />
                <span>Keep this machine's logs</span>
                <span class="log-switch-state" aria-hidden="true">
                  {on() ? "on" : "off"}
                </span>
              </button>
              <span class="log-origin hint" data-testid="log-origin">
                {origin(s())}
              </span>
              <button
                type="button"
                class="btn small log-settings-btn"
                aria-expanded={settingsOpen()}
                aria-controls={`${ids}-settings`}
                onClick={() => setSettingsPick(!settingsOpen())}
              >
                Settings
              </button>
            </>
          )}
        </Show>
      </header>
      <div class="card-body logs-body stack">
        <Show
          when={st()}
          fallback={
            <Show when={status.q.isError} fallback={<Loading what="the log settings" />}>
              <Show
                when={noLogs(status.q.error)}
                fallback={
                  <Notice tone="bad" role="alert">
                    Couldn't read the log settings. {describeError(status.q.error)}{" "}
                    <button type="button" class="btn small" onClick={() => void status.q.refetch()}>
                      Try again
                    </button>
                  </Notice>
                }
              >
                <Notice tone="info">
                  This daemon doesn't keep machine logs. Its setting logs.store is off; set it to auto (the default) and
                  install the package wei-logs to keep them (see logs.md). Nothing can be turned on here until then; the
                  daemon's own log of what it does is in Activity.
                </Notice>
              </Show>
            </Show>
          }
        >
          {(s) => (
            <>
              <div id={`${ids}-settings`} class="log-settings" hidden={!settingsOpen()}>
                <p id={`${ids}-explain`} class="m-0 log-explain">
                  Switching this on makes the daemon read this machine's journal while it runs and keep the lines on the
                  host, for 7 days and up to 512 MiB shared by every machine; it starts from now, and nothing is
                  installed in the machine. Logs often hold secrets (passwords in command lines, tokens in addresses,
                  other people's data): everyone who can sign in to this page can read them, so switch them on only
                  where that is right.
                </p>
                <Show when={!on() && s().state !== "unsupported"}>
                  <label class="log-fromstart">
                    <input
                      type="checkbox"
                      checked={fromStart()}
                      onChange={(e) => setFromStart(e.currentTarget.checked)}
                    />{" "}
                    When switching on, also read what the journal already holds
                  </label>
                </Show>
                <p id={`${ids}-source`} class="hint m-0">
                  <span data-testid="log-source">{sourceWords(s())}</span>
                  <Show when={s().source === "person"}>
                    {" "}
                    <button type="button" class="linklike" disabled={busy()} onClick={() => void change(null)}>
                      Forget this choice
                    </button>{" "}
                    to go back to what the project says, or to off.
                  </Show>
                  <Show when={s().source === "project"}>
                    {" "}
                    Your choice here stays until the next <span class="mono">up</span> of a Vagrantfile that says it.
                  </Show>
                </p>
                <Show when={droppedWords(s().dropped).length > 0}>
                  <p class="hint m-0" data-testid="log-dropped">
                    Since logs were switched on: {droppedWords(s().dropped).join("; ")}.
                  </p>
                </Show>
                <Show when={(s().records ?? 0) > 0}>
                  <p class="log-kept m-0">
                    <span data-testid="log-kept">
                      {(s().records ?? 0).toLocaleString("en-US")} {s().records === 1 ? "line is" : "lines are"} kept
                      for this machine ({kib(s().bytes ?? 0)}
                      {s().oldest ? `, the oldest from ${fullTimeOf(s().oldest!)}` : ""}).
                    </span>{" "}
                    <button type="button" class="btn small danger" onClick={() => setDeleting(true)}>
                      Delete the kept lines
                    </button>
                  </p>
                </Show>
                <Show when={error()}>
                  <ErrorNotice error={error()} />
                </Show>
              </div>

              <Show when={!listed(s())}>
                <Show when={shortState(s())}>
                  {(t) => (
                    <p class="m-0 log-state-line" role="status" aria-label="State of the logs">
                      {t()}
                    </p>
                  )}
                </Show>
              </Show>
              <StateNotice s={s()} onRetry={() => void status.q.refetch()} />

              <Show when={listed(s()) && filters().trace}>
                <p
                  class="m-0 log-state-line"
                  role="status"
                  aria-label="The trace in view"
                  data-testid="log-trace-filter"
                >
                  Only the lines written inside the trace <span class="mono">{filters().trace}</span>.{" "}
                  <A href={`${telemetryBase()}?trace=${filters().trace}`}>Open the trace</A>{" "}
                  <button type="button" class="linklike" onClick={() => changeFilters({ ...filters(), trace: "" })}>
                    Show every line
                  </button>
                </p>
              </Show>

              <Show when={listed(s())}>
                <For each={[gen()]}>
                  {() => (
                    <LogList
                      env={p.env.name}
                      machine={p.m.name}
                      filters={filters()}
                      live={live(s())}
                      stateText={shortState(s())}
                      onSeen={setSeen}
                      onStatus={status.set}
                      onOpen={setOpen}
                      onClear={() => changeFilters({ ...NO_FILTERS })}
                      lead={
                        <LogSearch
                          filters={filters()}
                          onChange={changeFilters}
                          open={filtersOpen()}
                          onToggle={() => setFiltersOpen(!filtersOpen())}
                          panelId={`${ids}-filters`}
                        />
                      }
                      drawer={
                        <LogFilterPanel
                          id={`${ids}-filters`}
                          filters={filters()}
                          seen={seen()}
                          onChange={changeFilters}
                          open={filtersOpen()}
                        />
                      }
                    />
                  )}
                </For>
              </Show>
              <ConfirmDialog
                open={deleting()}
                onClose={() => setDeleting(false)}
                title="Delete the kept logs?"
                confirmLabel="Delete the lines"
                danger
                onConfirm={async () => {
                  const r = await deleteLogs(p.env.name, p.m.name);
                  toast({
                    kind: "success",
                    text: `Deleted ${r.records.toLocaleString("en-US")} lines of ${p.m.name}.`,
                  });
                  void qc.invalidateQueries({ queryKey: keys.logStatus(p.env.name, p.m.name) });
                  setGen((g) => g + 1); // the list starts again
                }}
              >
                <p>
                  This removes the {(s().records ?? 0).toLocaleString("en-US")} lines kept for{" "}
                  <strong>{p.m.name}</strong> ({kib(s().bytes ?? 0)}). It can't be undone.
                  {on()
                    ? " Logs stay on: new lines are kept from now."
                    : " Logs are off, so nothing is kept after this."}{" "}
                  Destroying the machine or its environment removes its logs too.
                </p>
              </ConfirmDialog>
            </>
          )}
        </Show>
      </div>
      <LogDetails
        record={open()}
        onClose={() => setOpen(undefined)}
        onUnit={(unit) => (setOpen(undefined), changeFilters({ ...filters(), unit }))}
        onBoot={(boot) => (setOpen(undefined), changeFilters({ ...filters(), boot }))}
        onTrace={(trace) => (
          setOpen(undefined),
          changeFilters({ ...filters(), trace, source: filters().source === "journal" ? "" : filters().source })
        )}
        onOpenTrace={(trace) => (setOpen(undefined), navigate(`${telemetryBase()}?trace=${trace}`))}
      />
    </section>
  );
}

/** The states that need more than a few words, and what a person can do about each. */
function StateNotice(p: { s: LogStatus; onRetry: () => void }) {
  return (
    <>
      <Show when={p.s.state === "waiting"}>
        <Notice tone="info" role="status" label="State of the logs">
          Waiting for the machine{p.s.reason ? `: ${p.s.reason}` : ""}. What it writes meanwhile stays in its journal
          and is read when it is back: start it, and the log catches up by itself.
        </Notice>
      </Show>
      <Show when={p.s.state === "no_journal"}>
        <Notice tone="info" role="status" label="State of the logs">
          This machine has no systemd journal
          {p.s.reason
            ? ` (${p.s.reason.replace(/^this machine has no systemd journal\s*/i, "").replace(/^\(|\)$/g, "") || "no journalctl"})`
            : ""}
          , so there is nothing to keep. Logs need a machine whose image runs systemd; switch the setting off if you
          don't want it asked again.
        </Notice>
      </Show>
      <Show when={p.s.state === "unsupported"}>
        <Notice tone="info" role="status" label="State of the logs">
          Logs are not supported for this kind of machine yet{p.s.reason ? `: ${p.s.reason}` : ""}. Nothing is kept, and
          nothing can be done here.
        </Notice>
      </Show>
      <Show when={p.s.state === "failing"}>
        <Notice tone="bad" role="status" label="State of the logs">
          Keeping the logs fails{p.s.reason ? `: ${p.s.reason}` : ""}. Lines already kept are below. The daemon tries
          again by itself; you can too.{" "}
          <button type="button" class="btn small" onClick={p.onRetry}>
            Check again
          </button>
        </Notice>
      </Show>
    </>
  );
}
