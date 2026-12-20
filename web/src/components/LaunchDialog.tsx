import { createEffect, createMemo, createSignal, For, on, onCleanup, Show } from "solid-js";
import { A } from "@solidjs/router";
import { launchBox } from "../api/actions";
import { ApiError, fieldError } from "../api/client";
import { watchOperation } from "../api/opstream";
import { usePluginImages } from "../api/catalog";
import { useShippedPlugins } from "../api/plugins";
import { useEnvironments, useServer } from "../api/queries";
import type { Box, MachinePort, Operation, Parameter } from "../api/types";
import {
  allowProblems,
  checkLaunch,
  checkParameter,
  launchBlocker,
  launchBody,
  pluginProblems,
  suggestName,
  type LaunchForm,
} from "../lib/launch";
import { parseAllowLines, plain } from "../lib/egress";
import { NAME_HINT, NAME_PATTERN } from "../lib/names";
import { portLink } from "../lib/ports";
import { CopyButton } from "./CopyButton";
import { createLaunchOptions, LaunchOptionSections, OPTION_POINTER } from "./LaunchOptions";
import { LaunchPlugins } from "./LaunchPlugins";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { TerminalLink } from "./TerminalLink";
import { CancelOp, Notice, ProgressBar } from "./ui";

const enc = encodeURIComponent;

const FIELD_POINTER = new RegExp(`${OPTION_POINTER.source}|^\\/plugins\\/\\d+(\\/.*)?$`);
/** The daemon's message repeats its field errors, so when each has an input to show it at, the message isn't needed. */
const shownAtFields = (e: unknown) =>
  e instanceof ApiError && e.fields.length > 0 && e.fields.every((f) => FIELD_POINTER.test(f.pointer));

export const VM_FIRST_START = "A virtual machine takes longer to start the first time: the image restarts itself once.";

/** Asks for a name and the optional sizes, launches, then shows progress and what to do next. */
export function LaunchDialog(p: { box?: Box; onClose: () => void }) {
  const envs = useEnvironments();
  const server = useServer();
  const pluginImages = usePluginImages();
  // The buttons that open this dialog are disabled for such a box; this is for a dialog that was opened anyway (the catalog arrived late).
  const blocked = () => (p.box ? launchBlocker(p.box, server.data, pluginImages()) : undefined);
  const [name, setName] = createSignal("");
  // The options a launch shares with an added machine: parameters, sizes, ports, network and the SSH agent.
  const o = createLaunchOptions(() => p.box);
  const { answer, wanting, touched, sentLines, setSentLines } = o;
  // The plugins to turn on: the ones that ship with the daemon, ticked by name, each with the manifest hash that was on the screen when it was ticked
  // (that hash is the person's word, as in the dialog that turns a plugin on afterwards). A daemon without the plugin service lists none.
  const shipped = useShippedPlugins();
  const pluginList = () => shipped.data ?? [];
  const [ticked, setTicked] = createSignal<Record<string, string>>({});
  const [sentPlugins, setSentPlugins] = createSignal<string[]>([]);
  const [launchedPlugins, setLaunchedPlugins] = createSignal<string[]>([]);
  // In the order the daemon lists them, so that an error at `/plugins/N` names the same one in every rendering.
  const chosen = createMemo(() =>
    pluginList()
      .filter((x) => ticked()[x.name] !== undefined)
      .map((x) => ({ name: x.name, accept: ticked()[x.name]!, title: x.title })),
  );
  const [tried, setTried] = createSignal(false);
  const [edited, setEdited] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  const [op, setOp] = createSignal<Operation>();
  const [launched, setLaunched] = createSignal("");
  const [msg, setMsg] = createSignal("Starting...");
  const [pct, setPct] = createSignal<number>();
  const [result, setResult] = createSignal<Operation>();
  let stop: (() => void) | undefined;
  onCleanup(() => stop?.());

  const vm = o.vm;
  const form = (): LaunchForm => ({
    ...o.form(),
    name: name(),
    plugins: chosen().map(({ name, accept }) => ({ name, accept })),
  });
  const clientErrors = createMemo(() => (tried() ? checkLaunch(form(), envs.data ?? []) : {}));
  // What the daemon said about a plugin that was sent (its entry is `/plugins/N/...`, N the place in what was sent).
  const pluginErr = createMemo(() => {
    const e = error();
    return e instanceof ApiError ? pluginProblems(e.fields, sentPlugins()) : {};
  });
  const err = (ptr: string) => clientErrors()[ptr] ?? fieldError(error(), ptr);
  // A parameter's message: after the field was left or Launch was pressed, then what the daemon said at `/parameters/NAME`.
  const paramErr = (x: Parameter) => {
    const ptr = `/parameters/${x.name}`;
    if (clientErrors()[ptr]) return clientErrors()[ptr];
    if (touched()[x.name]) {
      const m = checkParameter(x, answer(x));
      if (m) return m;
    }
    return fieldError(error(), ptr);
  };
  // What the daemon said about the destinations: a line each, with the text line it is about.
  const allowErr = () => {
    const client = clientErrors()["/egress/allow"];
    if (client) return client;
    const e = error();
    return e instanceof ApiError ? allowProblems(e.fields, sentLines()).join(" ") || undefined : undefined;
  };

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
        o.reset();
        setTicked({});
        setSentPlugins([]);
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

  // The box's suggested plugins are ticked once the daemon's list is here, each with the manifest hash of what is on the screen, as if the person had
  // ticked it: they can still untick, and nothing is ticked again for them after that. A suggestion changes nothing in the launch request: only
  // what is ticked is sent, with the hash that was shown.
  let seeded: Box | undefined;
  createEffect(() => {
    const box = p.box;
    const list = shipped.data;
    if (!box) {
      seeded = undefined;
      return;
    }
    if (seeded === box || !list) return;
    seeded = box;
    const next: Record<string, string> = {};
    for (const n of box.suggested_plugins ?? []) {
      const x = list.find((y) => y.name === n);
      if (x) next[x.name] = x.manifest.hash;
    }
    setTicked(next);
  });
  const suggested = () => p.box?.suggested_plugins ?? [];
  // Suggested names the daemon does not ship, or all of them when it has no plugin service; not before the list has been asked for.
  const unavailable = () =>
    shipped.isPending ? [] : suggested().filter((n) => !pluginList().some((x) => x.name === n));

  // The environments may arrive after the dialog opens; keep the suggestion free until the user types.
  createEffect(() => {
    const taken = (envs.data ?? []).map((e) => e.name);
    if (p.box && !edited() && !pending() && !op()) setName(suggestName(p.box.name, taken));
  });

  async function submit(e: Event) {
    e.preventDefault();
    if (blocked()) return;
    setTried(true);
    setError(undefined);
    if (Object.keys(clientErrors()).length) return showFirstProblem();
    setSentLines(parseAllowLines(o.allow()).lines);
    setSentPlugins(chosen().map((x) => x.name));
    setPending(true);
    try {
      const o = await launchBox(p.box!.id, launchBody(form(), vm()));
      setLaunched(name().trim());
      setLaunchedPlugins(chosen().map((x) => x.title));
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
      const d = bad?.closest("details");
      if (d) d.open = true;
      bad?.focus();
    });
  }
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
            <Show when={blocked()}>
              {(why) => (
                <Notice tone="warn" role="alert">
                  A machine can't be launched from {plain(p.box?.name)}: {why()}
                </Notice>
              )}
            </Show>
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
            <LaunchOptionSections
              o={o}
              box={p.box}
              idp="launch"
              err={err}
              paramErr={paramErr}
              allowErr={allowErr}
              afterNetwork={
                <Show when={pluginList().length || unavailable().length}>
                  <details class="disclosure" data-testid="launch-plugins" open={suggested().length > 0}>
                    <summary>
                      Plugins
                      <Show when={chosen().length}> ({chosen().length} ticked)</Show>
                    </summary>
                    <div class="more-body">
                      <LaunchPlugins
                        list={pluginList()}
                        ticked={Object.fromEntries(Object.keys(ticked()).map((k) => [k, true]))}
                        onTick={(x, on) =>
                          // The hash is the manifest that is shown now; unticking forgets it, and ticking again shows the manifest again.
                          setTicked((t) => {
                            const next = { ...t };
                            if (on) next[x.name] = x.manifest.hash;
                            else delete next[x.name];
                            return next;
                          })
                        }
                        problem={(name) => pluginErr()[name]}
                        suggested={suggested()}
                        unavailable={unavailable()}
                      />
                    </div>
                  </details>
                </Show>
              }
            />
            <Show when={error()}>
              {(e) => (
                <Show
                  when={!shownAtFields(e())}
                  fallback={
                    <p class="field-error" role="alert">
                      Some fields need another value. They are marked above.
                    </p>
                  }
                >
                  <ErrorNotice error={e()} inline />
                </Show>
              )}
            </Show>
            <DialogFoot
              onCancel={p.onClose}
              submit={chosen().length ? "Accept and launch" : "Launch"}
              busyWord="Launching..."
              busy={pending()}
              disabled={wanting().length > 0 || !!blocked()}
            />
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
                <Ready name={launched()} plugins={launchedPlugins()} onNavigate={p.onClose} />
              </Show>
            )}
          </Show>
        </div>
        <div class="dialog-foot">
          <Show when={op() && !result()}>
            <CancelOp id={op()!.id} text="Cancel launch" />
          </Show>
          <button type="button" class="btn" onClick={p.onClose}>
            {result() ? "Close" : "Continue in background"}
          </button>
        </div>
      </Show>
    </Modal>
  );
}

function Ready(p: { name: string; plugins: string[]; onNavigate: () => void }) {
  const envs = useEnvironments();
  const env = () => envs.data?.find((e) => e.name === p.name);
  const m = () => env()?.machines[0];
  const base = () => `/environments/${enc(p.name)}/machines/${enc(p.name)}`;
  return (
    <>
      <Notice tone="ok">
        <strong class="mono">{p.name}</strong> is ready. It is running now.
      </Notice>
      <Show when={p.plugins.length}>
        <p data-testid="launch-plugins-on">
          Plugins turned on in the environment: {p.plugins.map(plain).join(", ")}.{" "}
          <A href={`/environments/${enc(p.name)}#plugins`} onClick={p.onNavigate}>
            Their tab
          </A>
        </p>
      </Show>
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
