import { createEffect, createMemo, createSignal, For, Index, on, onCleanup, Show } from "solid-js";
import { A } from "@solidjs/router";
import { cancelWithToast, launchBox } from "../api/actions";
import { ApiError, fieldError } from "../api/client";
import { watchOperation } from "../api/opstream";
import { useEnvironments } from "../api/queries";
import type { Box, MachinePort, Operation } from "../api/types";
import { checkLaunch, launchBody, suggestName, type LaunchForm, type PortRow } from "../lib/launch";
import { NAME_HINT, NAME_PATTERN } from "../lib/names";
import { portLink } from "../lib/ports";
import { CopyButton } from "./CopyButton";
import { ErrorNotice, Modal } from "./Modal";
import { TerminalLink } from "./TerminalLink";
import { Notice, ProgressBar } from "./ui";

const enc = encodeURIComponent;

const FIELD_POINTER = /^\/(name|cpus|memory_mib|disk_gib)$|^\/forwarded_ports\/\d+\/(guest|host|protocol)$/;
/** The daemon's message repeats its field errors, so when each has an input to show it at, the message isn't needed. */
const shownAtFields = (e: unknown) =>
  e instanceof ApiError && e.fields.length > 0 && e.fields.every((f) => FIELD_POINTER.test(f.pointer));

export const VM_FIRST_START = "A virtual machine takes longer to start the first time: the image restarts itself once.";

/** Asks for a name and the optional sizes, launches, then shows progress and what to do next. */
export function LaunchDialog(p: { box?: Box; onClose: () => void }) {
  const envs = useEnvironments();
  const [name, setName] = createSignal("");
  const [cpus, setCpus] = createSignal("");
  const [memory, setMemory] = createSignal("");
  const [disk, setDisk] = createSignal("");
  const [ports, setPorts] = createSignal<PortRow[]>([]);
  const [tried, setTried] = createSignal(false);
  const [edited, setEdited] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  const [op, setOp] = createSignal<Operation>();
  const [launched, setLaunched] = createSignal("");
  const [msg, setMsg] = createSignal("Starting...");
  const [pct, setPct] = createSignal<number>();
  const [result, setResult] = createSignal<Operation>();
  let more: HTMLDetailsElement | undefined;
  let stop: (() => void) | undefined;
  onCleanup(() => stop?.());

  const vm = () => p.box?.type === "vm";
  const form = (): LaunchForm => ({ name: name(), cpus: cpus(), memory: memory(), disk: disk(), ports: ports() });
  const clientErrors = createMemo(() => (tried() ? checkLaunch(form(), envs.data ?? []) : {}));
  const err = (ptr: string) => clientErrors()[ptr] ?? fieldError(error(), ptr);

  // A new box, or the same one opened again, starts from a clean form with a free name.
  createEffect(
    on(
      () => p.box,
      (box) => {
        stop?.();
        setOp(undefined);
        setResult(undefined);
        setError(undefined);
        setPct(undefined);
        setMsg("Starting...");
        setTried(false);
        setEdited(false);
        setCpus("");
        setMemory("");
        setDisk("");
        setPorts([]);
        if (box)
          setName(
            suggestName(
              box.name,
              (envs.data ?? []).map((e) => e.name),
            ),
          );
      },
    ),
  );

  // The environments may arrive after the dialog opens; keep the suggestion free until the user types.
  createEffect(() => {
    const taken = (envs.data ?? []).map((e) => e.name);
    if (p.box && !edited() && !pending() && !op()) setName(suggestName(p.box.name, taken));
  });

  async function submit(e: Event) {
    e.preventDefault();
    setTried(true);
    setError(undefined);
    if (Object.keys(clientErrors()).length) return showFirstProblem();
    setPending(true);
    try {
      const o = await launchBox(p.box!.id, launchBody(form(), vm()));
      setLaunched(name().trim());
      setOp(o);
      stop = watchOperation(o.id, {
        onEvent: (ev) => {
          if (ev.kind === "progress") {
            setPct(ev.percent);
            setMsg(ev.message);
          } else if (ev.kind === "step") setMsg(ev.message);
          else if (ev.kind === "done") setResult(ev.operation);
        },
      });
    } catch (err) {
      setError(err);
      showFirstProblem();
    } finally {
      setPending(false);
    }
  }
  // Errors in the options are hidden while the section is closed, so open it and move to the first one.
  function showFirstProblem() {
    queueMicrotask(() => {
      const bad = document.querySelector<HTMLElement>('.launch-form [aria-invalid="true"]');
      if (bad?.closest("details") && more) more.open = true;
      bad?.focus();
    });
  }
  const setPort = (i: number, patch: Partial<PortRow>) =>
    setPorts((l) => l.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  // Getters, so the attributes follow the errors as they change.
  const fieldProps = (ptr: string, id: string) => ({
    id,
    get "aria-invalid"() {
      return err(ptr) ? ("true" as const) : undefined;
    },
    get "aria-describedby"() {
      return err(ptr) ? `${id}-error` : undefined;
    },
  });
  const Problem = (q: { ptr: string; id: string }) => (
    <Show when={err(q.ptr)}>
      {(m) => (
        <span id={`${q.id}-error`} class="field-error">
          {m()}
        </span>
      )}
    </Show>
  );

  return (
    <Modal
      open={!!p.box}
      onClose={p.onClose}
      title={`Launch a machine from ${p.box?.name ?? ""}`}
      description={
        <>
          <p>This creates one machine from the box and starts it. It gets its own environment with the same name.</p>
          <Show when={vm()}>
            <p>{VM_FIRST_START}</p>
          </Show>
        </>
      }
    >
      <Show
        when={op()}
        fallback={
          <form class="stack launch-form" onSubmit={submit} noValidate>
            <div class="field">
              <label for="launch-name">Name</label>
              <input
                {...fieldProps("/name", "launch-name")}
                class="input mono"
                required
                pattern={NAME_PATTERN}
                autocomplete="off"
                value={name()}
                onInput={(e) => {
                  setEdited(true);
                  setName(e.currentTarget.value);
                }}
              />
              <Problem ptr="/name" id="launch-name" />
              <Show when={!err("/name")}>
                <span class="hint">{NAME_HINT}</span>
              </Show>
            </div>
            <details class="more" ref={more}>
              <summary>More options</summary>
              <div class="stack more-body">
                <div class="row row-start">
                  <div class="field grow">
                    <label for="launch-cpus">CPUs</label>
                    <input
                      {...fieldProps("/cpus", "launch-cpus")}
                      class="input"
                      inputmode="numeric"
                      placeholder="Default"
                      value={cpus()}
                      onInput={(e) => setCpus(e.currentTarget.value)}
                    />
                    <Problem ptr="/cpus" id="launch-cpus" />
                  </div>
                  <div class="field grow">
                    <label for="launch-memory">Memory (MiB)</label>
                    <input
                      {...fieldProps("/memory_mib", "launch-memory")}
                      class="input"
                      inputmode="numeric"
                      placeholder="Default"
                      value={memory()}
                      onInput={(e) => setMemory(e.currentTarget.value)}
                    />
                    <Problem ptr="/memory_mib" id="launch-memory" />
                  </div>
                  <div class="field grow">
                    <label for="launch-disk">Disk (GiB)</label>
                    <input
                      {...fieldProps("/disk_gib", "launch-disk")}
                      class="input"
                      inputmode="numeric"
                      placeholder="Default"
                      value={disk()}
                      onInput={(e) => setDisk(e.currentTarget.value)}
                    />
                    <Problem ptr="/disk_gib" id="launch-disk" />
                  </div>
                </div>
                <fieldset class="stack">
                  <legend class="label">Forwarded ports</legend>
                  <span class="hint">
                    Reach a service in the machine from this host. {vm() ? "Virtual machines forward TCP only." : ""}
                  </span>
                  {/* By position, so a row keeps its inputs, and their focus, while it is edited. */}
                  <Index each={ports()}>
                    {(row, i) => (
                      <div class="row row-end">
                        <div class="field grow">
                          <label for={`launch-guest-${i}`}>Machine port</label>
                          <input
                            {...fieldProps(`/forwarded_ports/${i}/guest`, `launch-guest-${i}`)}
                            class="input"
                            inputmode="numeric"
                            value={row().guest}
                            onInput={(e) => setPort(i, { guest: e.currentTarget.value })}
                          />
                          <Problem ptr={`/forwarded_ports/${i}/guest`} id={`launch-guest-${i}`} />
                        </div>
                        <div class="field grow">
                          <label for={`launch-host-${i}`}>Host port</label>
                          <input
                            {...fieldProps(`/forwarded_ports/${i}/host`, `launch-host-${i}`)}
                            class="input"
                            inputmode="numeric"
                            value={row().host}
                            onInput={(e) => setPort(i, { host: e.currentTarget.value })}
                          />
                          <Problem ptr={`/forwarded_ports/${i}/host`} id={`launch-host-${i}`} />
                        </div>
                        <Show when={!vm()}>
                          <div class="field">
                            <label for={`launch-proto-${i}`}>Protocol</label>
                            <select
                              id={`launch-proto-${i}`}
                              class="select"
                              value={row().protocol}
                              onChange={(e) => setPort(i, { protocol: e.currentTarget.value as "tcp" | "udp" })}
                            >
                              <option value="tcp">TCP</option>
                              <option value="udp">UDP</option>
                            </select>
                          </div>
                        </Show>
                        <button
                          type="button"
                          class="btn small"
                          aria-label={`Remove port ${i + 1}`}
                          onClick={() => setPorts((l) => l.filter((_, j) => j !== i))}
                        >
                          Remove
                        </button>
                      </div>
                    )}
                  </Index>
                  <div>
                    <button
                      type="button"
                      class="btn small"
                      onClick={() => setPorts((l) => [...l, { guest: "", host: "", protocol: "tcp" }])}
                    >
                      Add a port
                    </button>
                  </div>
                </fieldset>
              </div>
            </details>
            <Show when={error()}>
              {(e) => (
                <Show
                  when={!shownAtFields(e())}
                  fallback={
                    <p class="field-error m-0" role="alert">
                      Some fields need another value. They are marked above.
                    </p>
                  }
                >
                  <ErrorNotice error={e()} inline />
                </Show>
              )}
            </Show>
            <div class="dialog-foot">
              <button type="button" class="btn" onClick={p.onClose}>
                Cancel
              </button>
              <button type="submit" class="btn primary" disabled={pending()}>
                {pending() ? "Launching..." : "Launch"}
              </button>
            </div>
          </form>
        }
      >
        <div class="stack" role="status" aria-live="polite">
          <Show
            when={result()}
            fallback={
              <>
                <span>
                  {msg()}
                  {pct() !== undefined ? ` ${pct()}%` : ""}
                </span>
                <ProgressBar percent={pct()} label="Launch progress" />
                <A href={`/activity/${op()!.id}`} onClick={p.onClose}>
                  View log
                </A>
              </>
            }
          >
            {(r) => (
              <Show
                when={r().status === "succeeded"}
                fallback={<Failed op={r()} name={launched()} onNavigate={p.onClose} />}
              >
                <Ready name={launched()} onNavigate={p.onClose} />
              </Show>
            )}
          </Show>
        </div>
        <div class="dialog-foot">
          <Show when={op() && !result()}>
            <button type="button" class="btn danger" onClick={() => void cancelWithToast(op()!.id)}>
              Cancel launch
            </button>
          </Show>
          <button type="button" class="btn" onClick={p.onClose}>
            {result() ? "Close" : "Continue in background"}
          </button>
        </div>
      </Show>
    </Modal>
  );
}

function Ready(p: { name: string; onNavigate: () => void }) {
  const envs = useEnvironments();
  const env = () => envs.data?.find((e) => e.name === p.name);
  const m = () => env()?.machines[0];
  const base = () => `/environments/${enc(p.name)}/machines/${enc(p.name)}`;
  return (
    <>
      <Notice tone="ok">
        <strong class="mono">{p.name}</strong> is ready. It is running now.
      </Notice>
      <div class="row">
        <Show
          when={env() && m()}
          fallback={
            <A class="btn primary" href={`${base()}/terminal`} onClick={p.onNavigate}>
              Open terminal
            </A>
          }
        >
          <TerminalLink env={env()!} m={m()!} primary onNavigate={p.onNavigate} />
        </Show>
        <A class="btn" href={base()} onClick={p.onNavigate}>
          Machine page
        </A>
        <For each={m()?.ports ?? []}>{(port) => <PortButton port={port} />}</For>
      </div>
    </>
  );
}

/** A web port opens in a new tab; anything else is copied, because a browser can't speak it. */
function PortButton(p: { port: MachinePort }) {
  const where = () => `${p.port.host_ip || "127.0.0.1"}:${p.port.host}`;
  const link = () => portLink(p.port);
  return (
    <Show when={link()} fallback={<CopyButton text={where} label={`Copy ${where}`} small />}>
      {(href) => (
        <a class="btn" href={href()} target="_blank" rel="noopener noreferrer">
          Open {where()}
        </a>
      )}
    </Show>
  );
}

function Failed(p: { op: Operation; name: string; onNavigate: () => void }) {
  return (
    <>
      <Notice tone="bad">
        {p.op.status === "cancelled" ? "Launching was cancelled." : `Launching ${p.name} failed. ${p.op.error ?? ""}`}{" "}
        The environment stays, so you can read the log and start it again from its page.
      </Notice>
      <div class="row">
        <A class="btn" href={`/activity/${p.op.id}`} onClick={p.onNavigate}>
          View log
        </A>
        <A class="btn" href={`/environments/${enc(p.name)}`} onClick={p.onNavigate}>
          Open the environment
        </A>
      </div>
    </>
  );
}
