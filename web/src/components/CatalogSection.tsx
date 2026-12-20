import { createEffect, createMemo, createSignal, For, on, onCleanup, Show } from "solid-js";
import { A } from "@solidjs/router";
import { buildCatalogBox, useBoxCatalog, useCatalogProblems, usePluginImages } from "../api/catalog";
import { useServer } from "../api/queries";
import { fieldError } from "../api/client";
import { watchOperation } from "../api/opstream";
import type { Box, CatalogEntry, Operation } from "../api/types";
import {
  boxFor,
  boxOf,
  builtBoxes,
  buildState,
  cantBuild,
  CATALOG_STAGES,
  catalogStage,
  defaultVersion,
  destination,
  grantWords,
  isTeamEntry,
  problemWords,
  sourceWords,
  typeWords,
} from "../lib/catalog";
import { plain } from "../lib/egress";
import { launchBlocker } from "../lib/launch";
import { count } from "../lib/words";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { IconExternal } from "./icons";
import { ReasonButton } from "./Reason";
import { Badge, CancelOp, EmptyLine, Loading, Notice, Time } from "./ui";

/**
 * The catalog of ready-made boxes on the Boxes page: the entries (`wei/...` that come with the program and `catalog/...` from the
 * administrator's directory) with their versions, what each build may reach and what each asks for, which of them are built here, and the
 * way to build one; and the entries that the daemon had to leave out, with the file and the field.
 * A built box is an ordinary box: it is in the table above, and a machine is launched from it there (or from the dialog's own button).
 */
export function CatalogSection(p: { boxes: Box[] | undefined; onLaunch: (b: Box) => void }) {
  const q = useBoxCatalog();
  const problems = useCatalogProblems();
  const [building, setBuilding] = createSignal<string>();
  // The build was asked for by "Launch...": when the box is there, the launch dialog opens.
  const [thenLaunch, setThenLaunch] = createSignal(false);
  const entry = createMemo(() => q.data?.find((e) => e.name === building()));
  const startBuild = (name: string, launch: boolean) => {
    setThenLaunch(launch);
    setBuilding(name);
  };

  return (
    <section aria-labelledby="catalog-h" data-testid="catalog" id="catalog" class="stack anchor-section">
      <h2 id="catalog-h" class="group-title">
        Catalog
      </h2>
      <p class="hint lead measure">
        Ready-made boxes that this computer builds from a recipe. Nothing is downloaded ready-made but the base image
        and the packages or release files the recipe installs. A machine whose Vagrantfile names one, such as{" "}
        <span class="mono">wei/base</span>, has it built the first time it is brought up.
      </p>
      <Show when={q.isError}>
        <Notice tone="bad" role="alert">
          Couldn't load the catalog. {q.error?.message}
        </Notice>
      </Show>
      <Show
        when={q.data}
        fallback={
          <Show when={!q.isError}>
            <Loading what="the catalog" />
          </Show>
        }
      >
        <Show
          when={q.data!.length > 0}
          fallback={
            <div class="card">
              <EmptyLine card data-testid="catalog-none">
                The catalog has no entries.
              </EmptyLine>
            </div>
          }
        >
          <div class="card table-wrap">
            <table class="t act-end">
              <caption class="sr-only">Catalog of ready-made boxes</caption>
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col" class="hide-sm">
                    Versions
                  </th>
                  <th scope="col" class="hide-sm">
                    Needs
                  </th>
                  <th scope="col">Built here</th>
                  <th scope="col">
                    <span class="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                <For each={q.data}>
                  {(e) => (
                    <tr data-testid={`catalog-${e.box}`}>
                      <td>
                        <span class="mono item-name">{e.box}</span>
                        <div class="hint">{plain(e.title)}</div>
                        <div class="row tight">
                          <Badge
                            tone={isTeamEntry(e) ? "info" : ""}
                            title={`Where the entry was read from: ${sourceWords(e)}`}
                          >
                            {isTeamEntry(e) ? "Team" : "Built in"}
                          </Badge>
                          <Show when={e.plugin_image}>
                            {(plugin) => (
                              <Badge
                                title={`The daemon builds this box for the plugin ${plugin()}'s container. A machine is not launched from it.`}
                              >
                                Plugin image: {plugin()}
                              </Badge>
                            )}
                          </Show>
                          <Show when={e.service}>
                            <Badge title="A machine made from it runs one server for the other machines of its environment">
                              Service
                            </Badge>
                          </Show>
                          <Show when={e.preview}>
                            <Badge tone="warn" title="A young project: the entry says so">
                              Preview
                            </Badge>
                          </Show>
                          <Show when={!e.supported}>
                            <Badge tone="warn" title={cantBuild(e)}>
                              Not for this computer
                            </Badge>
                          </Show>
                        </div>
                        <Show when={isTeamEntry(e)}>
                          <div class="hint mono">{sourceWords(e)}</div>
                        </Show>
                        <div class="hint show-sm">
                          Versions:{" "}
                          {e.versions.map((v) => (v.default ? `${v.version} (default)` : v.version)).join(", ")}
                        </div>
                      </td>
                      <td class="hide-sm">
                        <span class="row tight">
                          <For each={e.versions}>
                            {(v) => (
                              <span class="row-inline">
                                <span class="mono">{v.version}</span>
                                <Show when={v.default}>
                                  <span class="tag" title="A machine gets this version when its box names none">
                                    default
                                  </span>
                                </Show>
                              </span>
                            )}
                          </For>
                        </span>
                        <div class="hint">{e.types.map(typeWords).join(", ").toLowerCase()}</div>
                      </td>
                      <td class="hide-sm">
                        <NeedsList e={e} />
                      </td>
                      <td>
                        <BuiltHere e={e} />
                      </td>
                      <td>
                        <span class="row tight row-end">
                          <Show when={!e.plugin_image}>
                            <ReasonButton
                              class="small"
                              enabled={e.supported}
                              reason={cantBuild(e)}
                              aria-label={`Launch ${e.box}`}
                              onClick={() => {
                                // A box that is built is launched from; one that is not is built first, and then launched.
                                const b = launchable(p.boxes, e);
                                if (b) p.onLaunch(b);
                                else startBuild(e.name, true);
                              }}
                            >
                              Launch...
                            </ReasonButton>
                          </Show>
                          <ReasonButton
                            class="small"
                            enabled={e.supported}
                            reason={cantBuild(e)}
                            aria-label={`Build ${e.box}`}
                            onClick={() => startBuild(e.name, false)}
                          >
                            Build...
                          </ReasonButton>
                        </span>
                      </td>
                    </tr>
                  )}
                </For>
              </tbody>
            </table>
          </div>
        </Show>
      </Show>
      <Show when={problems.data?.length}>
        <LeftOut problems={problems.data!} />
      </Show>
      <BuildDialog
        entry={entry()}
        boxes={p.boxes}
        thenLaunch={thenLaunch()}
        onClose={() => setBuilding(undefined)}
        onLaunch={(b) => {
          setBuilding(undefined);
          p.onLaunch(b);
        }}
      />
    </section>
  );
}

/**
 * "Launch a machine" for a box that is there: disabled, with the reason beside it, where the box can't be launched from (the image of a
 * plugin, a virtual machine on a host without them, Incus not ready), as the Boxes page and the box's page do.
 */
function LaunchButton(p: { box: Box; label: string; small?: boolean; primary?: boolean; onLaunch: (b: Box) => void }) {
  const server = useServer();
  const pluginImages = usePluginImages();
  const why = () => launchBlocker(p.box, server.data, pluginImages());
  return (
    <>
      <button
        type="button"
        class={`btn${p.small ? " small" : ""}${p.primary ? " primary" : ""}`}
        disabled={!!why()}
        onClick={() => p.onLaunch(p.box)}
      >
        {p.label}
      </button>
      <Show when={why()}>{(w) => <p class="hint">Launching is unavailable: {w()}</p>}</Show>
    </>
  );
}

/** The built box that "Launch..." starts a machine from: the entry's default version as its first type, else any built one. */
function launchable(boxes: Box[] | undefined, e: CatalogEntry): Box | undefined {
  const first = boxFor(boxes, e, defaultVersion(e), e.types[0] ?? "container");
  if (first) return first;
  for (const c of builtBoxes(e)) {
    const b = boxFor(boxes, e, c.version, c.type);
    if (b) return b;
  }
  return undefined;
}

/** What an entry asks for: the destinations its build may reach, and the settings its machines are given. */
function NeedsList(p: { e: CatalogEntry }) {
  return (
    <ul class="plain-list" aria-label={`What ${p.e.box} needs`}>
      <Show when={p.e.egress.length > 0}>
        <li>
          <span class="hint">Build reaches</span>
          <ul class="plain-list">
            <For each={p.e.egress}>
              {(d) => {
                const x = destination(d);
                return (
                  <li class="mono">
                    {plain(x.host)}
                    <Show when={x.ports}>
                      <span class="muted">:{plain(x.ports)}</span>
                    </Show>
                  </li>
                );
              }}
            </For>
          </ul>
        </li>
      </Show>
      <Show when={p.e.grants?.length}>
        <li>
          <span class="row tight">
            <For each={p.e.grants}>
              {(g) => (
                <Badge tone="info" title={grantWords(g)}>
                  {g === "nesting" ? "Nesting" : g}
                </Badge>
              )}
            </For>
          </span>
        </li>
      </Show>
    </ul>
  );
}

/** The boxes of an entry that are built, each with its version, and the word that says whether the recipe has moved on since. */
function BuiltHere(p: { e: CatalogEntry }) {
  const many = () => p.e.types.length > 1;
  return (
    <Show when={builtBoxes(p.e).length > 0} fallback={<span class="muted">Not built</span>}>
      <span class="row tight">
        <For each={builtBoxes(p.e)}>
          {(b) => (
            <Badge
              tone={b.outdated ? "warn" : "ok"}
              title={
                b.outdated
                  ? `Built from another recipe than the entry has now. ${plain(b.reason)}`
                  : "Built here from the recipe the entry has now"
              }
            >
              {b.version}
              {many() ? ` ${b.type}` : ""}
              {b.outdated ? ": out of date" : ": built"}
            </Badge>
          )}
        </For>
      </span>
    </Show>
  );
}

/** The entries that the daemon read from the administrator's directory and left out, each with its file and the field. */
function LeftOut(p: { problems: ReturnType<typeof useCatalogProblems>["data"] & object }) {
  return (
    <div class="stack" data-testid="catalog-problems">
      <h3 id="catalog-left-h" class="section-title">
        Left out of the catalog
      </h3>
      <p class="hint lead measure">
        The daemon reads the entries of the administrator's directory when it starts.{" "}
        {count(p.problems.length, "entry", "entries")} could not be loaded and {p.problems.length === 1 ? "is" : "are"}{" "}
        not in the list above; the others are. Fix the file and restart the daemon: it does not read the directory again
        while it runs.
      </p>
      <div class="card table-wrap">
        <table class="t">
          <caption class="sr-only">Catalog entries that were left out</caption>
          <thead>
            <tr>
              <th scope="col">File</th>
              <th scope="col">Field</th>
              <th scope="col">Why</th>
            </tr>
          </thead>
          <tbody>
            <For each={p.problems}>
              {(x) => {
                const w = problemWords(x);
                return (
                  <tr>
                    <td>
                      <span class="mono item-name">{w.file}</span>
                      <Show when={x.path}>
                        <div class="hint mono">{w.origin}</div>
                      </Show>
                    </td>
                    <td class="mono">{w.field || <span class="muted">-</span>}</td>
                    <td>{w.reason}</td>
                  </tr>
                );
              }}
            </For>
          </tbody>
        </table>
      </div>
    </div>
  );
}

/** The settings an entry's machines get, and what a service is, for the dialog. */
function EntryFacts(p: { e: CatalogEntry }) {
  const link = () => (/^https?:\/\//.test(p.e.upstream) ? p.e.upstream : undefined);
  return (
    <details class="disclosure">
      <summary>About this entry</summary>
      <dl class="kv dense">
        <dt>Source</dt>
        <dd class={isTeamEntry(p.e) ? "mono" : undefined}>{sourceWords(p.e)}</dd>
        <dt>License</dt>
        <dd>{plain(p.e.licence)}</dd>
        <dt>Project</dt>
        <dd>
          <Show when={link()} fallback={<span class="mono">{plain(p.e.upstream)}</span>}>
            {(u) => (
              <a href={u()} target="_blank" rel="noopener noreferrer">
                {plain(u())} <IconExternal size={12} />
                <span class="sr-only"> (opens in a new tab)</span>
              </a>
            )}
          </Show>
        </dd>
        <dt>Built for</dt>
        <dd>{p.e.arch.join(", ")}</dd>
        <Show when={p.e.grants?.length}>
          <dt>Gives its machines</dt>
          <dd>
            <ul class="plain-list">
              <For each={p.e.grants}>{(g) => <li>{grantWords(g)}</li>}</For>
            </ul>
          </dd>
        </Show>
        <Show when={p.e.service}>
          {(s) => (
            <>
              <dt>Service</dt>
              <dd>
                <ul class="plain-list">
                  <li>
                    Listens on{" "}
                    {s()
                      .ports.map((x) => `${x.port} (${plain(x.name)})`)
                      .join(", ")}
                  </li>
                  <li>
                    The password is in the secret volume <span class="mono">{plain(s().credentials_volume)}</span>,
                    never shown here.
                  </li>
                </ul>
              </dd>
            </>
          )}
        </Show>
        <Show when={p.e.parameters?.length}>
          <dt>Parameters</dt>
          <dd>
            <p class="hint">
              What a machine made from it asks for: given in the Vagrantfile (
              <span class="mono">i.parameter "NAME", "VALUE"</span>), with <span class="mono">up -P</span>, or in the
              launch dialog.
            </p>
            <ul class="plain-list" data-testid="catalog-parameters">
              <For each={p.e.parameters}>
                {(x) => (
                  <li>
                    <span class="mono">{plain(x.name)}</span>{" "}
                    <span class="hint">
                      {x.secret
                        ? "(made by the daemon, never shown)"
                        : x.required
                          ? "(required)"
                          : `(default ${x.default ? plain(x.default) : "empty"})`}
                    </span>
                    <Show when={x.description}>
                      <div class="hint">{plain(x.description)}</div>
                    </Show>
                  </li>
                )}
              </For>
            </ul>
          </dd>
        </Show>
      </dl>
    </details>
  );
}

/**
 * Builds a box of the catalog: the version and the type (when there are several), what the build may reach and how the box stands now, then
 * the stages of the operation, and a way to launch a machine from the box once it is there. Mirrors `wei box catalog build NAME@VERSION
 * --type TYPE [--force]`; a box that is built from the current recipe is built again on purpose ("Build again").
 */
function BuildDialog(p: {
  entry?: CatalogEntry;
  boxes: Box[] | undefined;
  /** The person asked to launch, and the box is not there: the build is the first half, and the launch dialog opens when it is done. */
  thenLaunch?: boolean;
  onClose: () => void;
  onLaunch: (b: Box) => void;
}) {
  const [version, setVersion] = createSignal("");
  const [type, setType] = createSignal<"container" | "vm">("container");
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  const [op, setOp] = createSignal<Operation>();
  const [steps, setSteps] = createSignal<string[]>([]);
  const [result, setResult] = createSignal<Operation>();
  let stop: (() => void) | undefined;
  onCleanup(() => stop?.());

  const [opened, setOpened] = createSignal(false);
  function reset() {
    stop?.();
    setOpened(false);
    setOp(undefined);
    setResult(undefined);
    setSteps([]);
    setError(undefined);
  }
  // A dialog for another entry starts from that entry's default version and type.
  // (A memo: `on` runs again whenever its source notifies, and the entry is a new object each time the catalog is asked for again,
  // which a finished build does. Only another entry starts the dialog over.)
  const entryName = createMemo(() => p.entry?.name);
  createEffect(
    on(entryName, () => {
      reset();
      const e = p.entry;
      if (!e) return;
      setVersion(defaultVersion(e));
      setType(e.types[0] ?? "container");
    }),
  );
  function close() {
    reset();
    p.onClose();
  }

  const box = () => (p.entry ? boxOf(p.entry, version(), type()) : undefined);
  const state = () => buildState(box());
  const stage = createMemo(() => catalogStage(steps()));
  const doneStages = () => {
    const i = CATALOG_STAGES.findIndex((s) => s.id === stage());
    return result()?.status === "succeeded" ? CATALOG_STAGES.length : i < 0 ? 0 : i;
  };
  // What the build said besides its stages: a build that was done already says so ("nothing to do").
  const said = () =>
    steps()
      .filter((s) => !s.startsWith("Stage: "))
      .at(-1);
  const made = () => (p.entry ? boxFor(p.boxes, p.entry, version(), type()) : undefined);
  // "Launch..." on an entry that was not built: once the build has succeeded and the box is in the list, the launch dialog takes over. A build
  // that fails stays here, with its error, and opens nothing.
  createEffect(() => {
    const b = made();
    if (p.thenLaunch && !p.entry?.plugin_image && result()?.status === "succeeded" && b && !opened()) {
      setOpened(true);
      p.onLaunch(b);
    }
  });

  async function submit(ev: Event) {
    ev.preventDefault();
    const e = p.entry;
    if (!e) return;
    setPending(true);
    setError(undefined);
    try {
      const o = await buildCatalogBox({
        catalog: { name: e.name, version: version(), type: type() },
        // A box that is built from the current recipe is built again only when asked, which is what the button says.
        ...(state() === "built" ? { force: true } : {}),
      });
      setOp(o);
      stop = watchOperation(o.id, {
        onEvent: (x) => {
          if (x.kind === "step") setSteps((s) => [...s, x.message]);
          else if (x.kind === "done") setResult(x.operation);
        },
      });
    } catch (err) {
      setError(err);
    } finally {
      setPending(false);
    }
  }

  const err = (ptr: string) => fieldError(error(), ptr);

  return (
    <Modal
      open={!!p.entry}
      onClose={close}
      title={p.thenLaunch ? `Build ${p.entry?.box ?? ""}, then launch` : `Build ${p.entry?.box ?? ""}`}
      description={<p>{plain(p.entry?.description)}</p>}
    >
      <Show when={p.entry}>
        {(e) => (
          <Show
            when={op()}
            fallback={
              <form class="stack" onSubmit={submit} data-testid="catalog-build">
                <Show when={e().versions.length > 1 || e().types.length > 1}>
                  <div class="row">
                    <Show when={e().versions.length > 1}>
                      <div class="field grow">
                        <label for="catalog-version">Version</label>
                        <select
                          id="catalog-version"
                          class="select"
                          value={version()}
                          onChange={(x) => setVersion(x.currentTarget.value)}
                          aria-invalid={err("/catalog/version") ? "true" : undefined}
                        >
                          <For each={e().versions}>
                            {(v) => (
                              <option value={v.version} selected={v.version === version()}>
                                {v.version}
                                {v.default ? " (default)" : ""}
                              </option>
                            )}
                          </For>
                        </select>
                        <Show when={err("/catalog/version")}>
                          <span class="field-error">{err("/catalog/version")}</span>
                        </Show>
                      </div>
                    </Show>
                    <Show when={e().types.length > 1}>
                      <div class="field grow">
                        <label for="catalog-type">Type</label>
                        <select
                          id="catalog-type"
                          class="select"
                          value={type()}
                          onChange={(x) => setType(x.currentTarget.value as "container" | "vm")}
                          aria-invalid={err("/catalog/type") ? "true" : undefined}
                        >
                          <For each={e().types}>
                            {(t) => (
                              <option value={t} selected={t === type()}>
                                {typeWords(t)}
                              </option>
                            )}
                          </For>
                        </select>
                        <Show when={err("/catalog/type")}>
                          <span class="field-error">{err("/catalog/type")}</span>
                        </Show>
                      </div>
                    </Show>
                  </div>
                </Show>
                <div role="status" aria-label="State of the box" data-testid="catalog-state" data-state={state()}>
                  <Show when={state() === "missing"}>
                    <p class="note">
                      <span class="mono">{e().box}</span> {version()} ({typeWords(type()).toLowerCase()}) is not built
                      here yet.
                      <Show when={p.thenLaunch}>
                        {" "}
                        It is built first; then the dialog for launching a machine opens.
                      </Show>
                    </p>
                  </Show>
                  <Show when={state() === "built"}>
                    <div class="note ok stack tight">
                      <p>
                        <Show when={box()?.built_at} fallback="Built here from the recipe the entry has now.">
                          {(t) => (
                            <>
                              Built here <Time iso={t()} /> from the recipe the entry has now.
                            </>
                          )}
                        </Show>{" "}
                        Building it again replaces the box; machines already made from it keep working.
                      </p>
                      <Show when={made()}>
                        {(b) => <LaunchButton box={b()} small label="Launch a machine..." onLaunch={p.onLaunch} />}
                      </Show>
                    </div>
                  </Show>
                  <Show when={state() === "outdated"}>
                    <div class="note warn stack tight">
                      <p>
                        Built here from another recipe than the entry has now. {plain(box()?.reason)} Building it again
                        replaces the box.
                      </p>
                      <Show when={made()}>
                        {(b) => (
                          <LaunchButton
                            box={b()}
                            small
                            label="Launch a machine from the old box..."
                            onLaunch={p.onLaunch}
                          />
                        )}
                      </Show>
                    </div>
                  </Show>
                  <Show when={state() === "cant"}>
                    <Notice tone="warn">
                      {plain(box()?.reason) || cantBuild(e()) || "This box can't be built on this computer."}
                    </Notice>
                  </Show>
                </div>
                <div class="field">
                  <span class="label" id="catalog-reach-label">
                    What the build may reach
                  </span>
                  <ul class="plain-list mono" aria-labelledby="catalog-reach-label" data-testid="catalog-reach">
                    <For each={e().egress}>{(d) => <li>{plain(d)}</li>}</For>
                  </ul>
                  <span class="hint">
                    The temporary machine that builds the box has no network of its own: only these hosts and ports can
                    be reached, and nothing asks you. The recipe's downloads are checked against checksums it pins.
                  </span>
                </div>
                <EntryFacts e={e()} />
                <Show when={error()}>{(x) => <ErrorNotice error={x()} inline />}</Show>
                <DialogFoot
                  onCancel={close}
                  submit={state() === "built" ? "Build again" : p.thenLaunch ? "Build and launch" : "Build"}
                  busyWord="Starting..."
                  busy={pending()}
                  disabled={state() === "cant"}
                />
              </form>
            }
          >
            <div class="stack" role="status" aria-live="polite" data-testid="catalog-progress">
              <ol class="plain-list stages" aria-label="Stages">
                <For each={CATALOG_STAGES}>
                  {(s, i) => (
                    <li
                      data-state={i() < doneStages() ? "done" : i() === doneStages() && !result() ? "active" : "todo"}
                      aria-current={i() === doneStages() && !result() ? "step" : undefined}
                    >
                      <span class="stage-name">{s.label}</span>
                      <span class="hint">{s.hint}</span>
                    </li>
                  )}
                </For>
              </ol>
              <Show when={p.thenLaunch && !result()}>
                <p class="hint">When the box is built, the dialog for launching a machine from it opens.</p>
              </Show>
              <Show when={result()}>
                {(r) => (
                  <Notice tone={r().status === "succeeded" ? "ok" : "bad"}>
                    {r().status === "succeeded"
                      ? p.entry?.plugin_image
                        ? `The box is ready. It is the image of the plugin ${p.entry.plugin_image}: the daemon uses it for the plugin's container, and no machine is launched from it.`
                        : "The box is ready. Nothing is running yet: launch a machine from it."
                      : r().status === "cancelled"
                        ? "Building the box was cancelled, and the temporary machine was removed."
                        : `Building the box failed. ${plain(r().error)}`}
                    <Show when={r().status === "succeeded" && said()}>{(t) => <> {plain(t())}</>}</Show>
                  </Notice>
                )}
              </Show>
              <Show when={result()?.status === "succeeded" && made()}>
                {(b) => (
                  <div class="stack tight">
                    <LaunchButton box={b()} label="Launch a machine" primary onLaunch={p.onLaunch} />
                    <Show when={p.entry?.plugin_image}>
                      <A class="btn" href={`/boxes/${b().id}`} onClick={close}>
                        Open the box
                      </A>
                    </Show>
                  </div>
                )}
              </Show>
            </div>
            <div class="dialog-foot">
              <Show when={op() && !result()}>
                <CancelOp id={op()!.id} />
              </Show>
              <Show when={op()}>
                {(o) => (
                  <A class="btn" href={`/activity/${o().id}`} onClick={close}>
                    View log
                  </A>
                )}
              </Show>
              <button type="button" class="btn" onClick={close}>
                {result() ? "Close" : "Continue in background"}
              </button>
            </div>
          </Show>
        )}
      </Show>
    </Modal>
  );
}
