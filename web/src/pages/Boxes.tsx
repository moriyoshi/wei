import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { A } from "@solidjs/router";
import { DropdownMenu } from "@kobalte/core/dropdown-menu";
import { addBox, notifyStarted, removeBox } from "../api/actions";
import { ApiError, fieldError } from "../api/client";
import { usePluginImages } from "../api/catalog";
import { useShippedPlugins } from "../api/plugins";
import { useBoxes, useRunningOps, useServer } from "../api/queries";
import { watchOperation } from "../api/opstream";
import type { Box, Operation } from "../api/types";
import { LaunchDialog } from "../components/LaunchDialog";
import { WindowsBoxDialog } from "../components/WindowsBoxDialog";
import { CatalogSection } from "../components/CatalogSection";
import { SuggestedPlugins, suggestedLine } from "../components/SuggestedPlugins";
import { ConfirmDialog, DialogFoot, ErrorNotice, Modal } from "../components/Modal";
import { IconChevron, IconPlus } from "../components/icons";
import { Badge, CancelOp, Empty, Loading, Notice, PageTitle, ProgressBar, Time } from "../components/ui";
import { bytes } from "../lib/format";
import { launchBlocker } from "../lib/launch";
import { evaluationNote } from "../lib/windowsbox";

/**
 * A `box_create` operation is a Windows box (made in an environment of its own, so that the page has a console to watch) or a box of the
 * catalog (no environment). The operation has no field that says so; its environment does.
 */
const windowsBuild = (o: Operation) => !!o.environment;

export function BoxesPage() {
  const q = useBoxes();
  const ops = useRunningOps();
  const running = createMemo(() =>
    (ops.data ?? []).filter((o) => o.action === "box_add" || o.action === "box_remove" || o.action === "box_create"),
  );
  const [adding, setAdding] = createSignal(false);
  const [windows, setWindows] = createSignal(false);
  const [watching, setWatching] = createSignal<Operation>();
  const [removing, setRemoving] = createSignal<Box>();
  const [launching, setLaunching] = createSignal<Box>();
  const server = useServer();
  const pluginImages = usePluginImages();
  const shipped = useShippedPlugins();

  return (
    <>
      <div class="page-head">
        <PageTitle title="Boxes" />
        <span class="hint sub">Images that machines are created from</span>
        <span class="ml-auto">
          <AddBoxMenu add={() => setAdding(true)} windows={() => setWindows(true)} />
        </span>
      </div>
      <p class="muted mb-4">
        A box is an image that machines are created from. Adding a box doesn't start anything: launch a machine from it
        when you want one.
      </p>
      <Show when={running().length > 0}>
        <div class="stack mb-4" role="status">
          <For each={running()}>
            {(o) => (
              <Notice tone="info">
                {o.action === "box_add"
                  ? "Adding a box"
                  : o.action === "box_create"
                    ? windowsBuild(o)
                      ? "Creating a Windows box"
                      : "Building a box of the catalog"
                    : "Removing a box"}
                ... <A href={`/activity/${o.id}`}>View log</A>{" "}
                <Show when={o.action === "box_create" && windowsBuild(o)}>
                  <button
                    type="button"
                    class="link-btn"
                    onClick={() => {
                      setWatching(o);
                      setWindows(true);
                    }}
                  >
                    Show progress
                  </button>{" "}
                </Show>
                <CancelOp id={o.id} small />
              </Notice>
            )}
          </For>
        </div>
      </Show>
      <Show when={q.isError}>
        <Notice tone="bad" role="alert">
          Couldn't load boxes. {q.error?.message}
        </Notice>
      </Show>
      <Show
        when={q.data}
        fallback={
          <Show when={!q.isError}>
            <Loading what="boxes" />
          </Show>
        }
      >
        <Show
          when={q.data!.length > 0}
          fallback={
            <Empty title="No boxes yet">
              <p>
                A box is an image that machines are created from. Add an Incus image such as{" "}
                <span class="mono">images:debian/13/cloud</span>, or a box from a URL. Adding one doesn't start
                anything; you launch a machine from it afterwards.
              </p>
              <AddBoxMenu add={() => setAdding(true)} windows={() => setWindows(true)} />
            </Empty>
          }
        >
          <div class="card table-wrap">
            <table class="t act-end">
              <caption class="sr-only">Boxes</caption>
              <thead>
                <tr>
                  <th scope="col">Name</th>
                  <th scope="col" class="hide-sm">
                    Version
                  </th>
                  <th scope="col" class="hide-sm">
                    Type
                  </th>
                  <th scope="col" class="hide-sm">
                    Size
                  </th>
                  <th scope="col" class="hide-sm">
                    Added
                  </th>
                  <th scope="col">
                    <span class="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                <For each={q.data}>
                  {(b) => (
                    <tr>
                      <td>
                        <A class="mono item-name" href={`/boxes/${b.id}`}>
                          {b.name}
                        </A>
                        <Show when={b.description}>
                          <div class="hint">{b.description}</div>
                        </Show>
                        <Show when={b.catalog}>
                          {(c) => (
                            <div class="hint">
                              <Badge
                                title={`Built from the catalog entry ${c().entry}, recipe ${c().recipe_hash.slice(0, 12)}`}
                              >
                                catalog
                              </Badge>
                            </div>
                          )}
                        </Show>
                        <Show when={evaluationNote(b.evaluation_until)}>
                          {(n) => (
                            <div class="hint">
                              <Badge tone="warn">{n()}</Badge>
                            </div>
                          )}
                        </Show>
                        <div class="hint show-sm">
                          {b.type}
                          {b.version ? `, version ${b.version}` : ""}
                        </div>
                        <div class="hint mono" title={b.id}>
                          {b.id.slice(0, 12)}
                        </div>
                        <Show when={b.suggested_plugins?.length}>
                          <div class="hint" data-testid="box-suggests">
                            Suggests plugins: {suggestedLine(shipped.data ?? [], b.suggested_plugins)}
                          </div>
                        </Show>
                        <Show when={launchBlocker(b, server.data, pluginImages())}>
                          {(why) => <div class="hint">Can't launch: {why()}</div>}
                        </Show>
                      </td>
                      <td class="hide-sm">{b.version ?? <span class="muted">-</span>}</td>
                      <td class="hide-sm">{b.type}</td>
                      <td class="hide-sm">{bytes(b.size_bytes)}</td>
                      <td class="hide-sm">
                        <Time iso={b.added_at} />
                      </td>
                      <td>
                        <span class="row-inline">
                          <button
                            type="button"
                            class="btn small"
                            disabled={!!launchBlocker(b, server.data, pluginImages())}
                            onClick={() => setLaunching(b)}
                            aria-label={`Launch a machine from ${b.name}`}
                          >
                            Launch
                          </button>
                          <button
                            type="button"
                            class="btn small danger"
                            onClick={() => setRemoving(b)}
                            aria-label={`Remove ${b.name}`}
                          >
                            Remove
                          </button>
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
      <CatalogSection boxes={q.data} onLaunch={setLaunching} />
      <AddBoxDialog
        open={adding()}
        onClose={() => setAdding(false)}
        found={(name) => q.data?.find((b) => b.name === name)}
        onLaunch={(b) => {
          setAdding(false);
          setLaunching(b);
        }}
      />
      <WindowsBoxDialog
        open={windows()}
        attach={watching()}
        onClose={() => {
          setWindows(false);
          setWatching(undefined);
        }}
      />
      <LaunchDialog box={launching()} onClose={() => setLaunching(undefined)} />
      <ConfirmDialog
        open={!!removing()}
        onClose={() => setRemoving(undefined)}
        title={`Remove ${removing()?.name ?? ""}?`}
        confirmLabel="Remove box"
        busyWord="Removing..."
        danger
        onConfirm={() => removeBox(removing()!.id).then((op) => notifyStarted(`Removing ${removing()?.name}`, op))}
      >
        <p>
          This removes box <span class="mono">{removing()?.name}</span>
          <Show when={removing()?.version}>
            {" "}
            version <span class="mono">{removing()?.version}</span>
          </Show>{" "}
          ({bytes(removing()?.size_bytes)}) from this host. Machines already created from it keep working. New machines
          that need it will have to download it again.
        </p>
      </ConfirmDialog>
    </>
  );
}

/** "Add box" opens a menu of the ways to get a box: an Incus image or a box from a URL, or a Windows box made from an ISO. */
function AddBoxMenu(p: { add: () => void; windows: () => void }) {
  let box: HTMLSpanElement | undefined;
  return (
    <span class="add-box-menu" ref={(el) => (box = el)}>
      <DropdownMenu placement="bottom-end" modal={false}>
        <DropdownMenu.Trigger class="btn primary">
          <IconPlus /> Add box <IconChevron />
        </DropdownMenu.Trigger>
        <DropdownMenu.Portal mount={box}>
          <DropdownMenu.Content class="menu">
            <DropdownMenu.Item class="menu-item" onSelect={p.add}>
              <span>Add an image or a box from a URL...</span>
            </DropdownMenu.Item>
            <DropdownMenu.Item class="menu-item" onSelect={p.windows}>
              <span>Create a Windows box...</span>
            </DropdownMenu.Item>
          </DropdownMenu.Content>
        </DropdownMenu.Portal>
      </DropdownMenu>
    </span>
  );
}

function AddBoxDialog(p: {
  open: boolean;
  onClose: () => void;
  found: (name: string) => Box | undefined;
  onLaunch: (b: Box) => void;
}) {
  const server = useServer();
  const pluginImages = usePluginImages();
  const [name, setName] = createSignal("");
  const [type, setType] = createSignal<"container" | "vm">("container");
  const [version, setVersion] = createSignal("");
  const [url, setUrl] = createSignal("");
  const [sum, setSum] = createSignal("");
  const [force, setForce] = createSignal(false);
  const shipped = useShippedPlugins();
  const [suggested, setSuggested] = createSignal<string[]>([]);
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  const [op, setOp] = createSignal<Operation>();
  const [pct, setPct] = createSignal<number | undefined>();
  const [msg, setMsg] = createSignal("Starting...");
  const [result, setResult] = createSignal<Operation>();

  let stop: (() => void) | undefined;
  onCleanup(() => stop?.());

  function reset() {
    stop?.();
    setOp(undefined);
    setResult(undefined);
    setError(undefined);
    setPct(undefined);
    setMsg("Starting...");
  }
  function close() {
    reset();
    p.onClose();
  }

  async function submit(e: Event) {
    e.preventDefault();
    setPending(true);
    setError(undefined);
    try {
      const o = await addBox({
        name: name().trim(),
        type: type(),
        ...(version().trim() ? { version: version().trim() } : {}),
        ...(url().trim() ? { url: url().trim() } : {}),
        ...(sum().trim() ? { checksum_sha256: sum().trim() } : {}),
        ...(force() ? { force: true } : {}),
        ...(suggested().length ? { suggested_plugins: suggested() } : {}),
      });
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
    } finally {
      setPending(false);
    }
  }

  createEffect(() => {
    if (!p.open) {
      reset();
      setSuggested([]);
    }
  });
  const err = (ptr: string) => fieldError(error(), ptr);
  // What the daemon said about the suggested plugins: a refusal names `/suggested_plugins/N`.
  const suggestedErr = () => {
    const e = error();
    return e instanceof ApiError
      ? e.fields
          .filter((f) => f.pointer === "/suggested_plugins" || f.pointer.startsWith("/suggested_plugins/"))
          .map((f) => f.reason)
          .join(" ") || undefined
      : undefined;
  };

  return (
    <Modal
      open={p.open}
      onClose={close}
      title="Add a box"
      description={
        <p>Use an Incus image name, or give a download address for a box file. Adding a box doesn't start a machine.</p>
      }
    >
      <Show
        when={op()}
        fallback={
          <form class="stack" onSubmit={submit}>
            <div class="field">
              <label for="box-name">Name</label>
              <input
                id="box-name"
                class="input mono"
                required
                placeholder="images:debian/13/cloud"
                value={name()}
                onInput={(e) => setName(e.currentTarget.value)}
                aria-invalid={err("/name") ? "true" : undefined}
              />
              <Show when={err("/name")}>
                <span class="field-error">{err("/name")}</span>
              </Show>
            </div>
            <div class="row">
              <div class="field grow">
                <label for="box-type">Type</label>
                <select
                  id="box-type"
                  class="select"
                  value={type()}
                  onChange={(e) => setType(e.currentTarget.value as "container" | "vm")}
                >
                  <option value="container">Container</option>
                  <option value="vm">Virtual machine</option>
                </select>
              </div>
              <div class="field grow">
                <label for="box-version">Version (optional)</label>
                <input
                  id="box-version"
                  class="input"
                  value={version()}
                  onInput={(e) => setVersion(e.currentTarget.value)}
                />
              </div>
            </div>
            <div class="field">
              <label for="box-url">Download address (optional)</label>
              <input
                id="box-url"
                class="input mono"
                type="url"
                placeholder="https://example.com/box.tar"
                value={url()}
                onInput={(e) => setUrl(e.currentTarget.value)}
                aria-invalid={err("/url") ? "true" : undefined}
              />
              <Show
                when={err("/url")}
                fallback={<span class="hint">Must start with https://. Leave empty to pull the image by name.</span>}
              >
                <span class="field-error">{err("/url")}</span>
              </Show>
            </div>
            <div class="field">
              <label for="box-sum">SHA-256 checksum (optional)</label>
              <input
                id="box-sum"
                class="input mono"
                pattern="[0-9a-f]{64}"
                value={sum()}
                onInput={(e) => setSum(e.currentTarget.value)}
                aria-invalid={err("/checksum_sha256") ? "true" : undefined}
              />
              <Show when={err("/checksum_sha256")}>
                <span class="field-error">{err("/checksum_sha256")}</span>
              </Show>
            </div>
            <label class="check">
              <input type="checkbox" checked={force()} onChange={(e) => setForce(e.currentTarget.checked)} />
              <span>Replace the box if it is already added</span>
            </label>
            <Show when={(shipped.data ?? []).length}>
              <details class="disclosure" data-testid="box-suggest-plugins" open={!!suggestedErr()}>
                <summary>
                  Suggested plugins
                  <Show when={suggested().length}> ({suggested().length})</Show>
                </summary>
                <div class="more-body stack">
                  <p class="hint">
                    Plugins that usually go with this box. A suggestion turns nothing on: when you launch a machine from
                    the box, the launch dialog offers them ticked, and you accept what each may do there.
                  </p>
                  <SuggestedPlugins
                    list={shipped.data ?? []}
                    value={suggested()}
                    onChange={setSuggested}
                    idPrefix="box-suggest"
                    problem={suggestedErr()}
                  />
                </div>
              </details>
            </Show>
            <Show when={error()}>{(e) => <ErrorNotice error={e()} inline />}</Show>
            <DialogFoot
              onCancel={close}
              submit="Add box"
              busyWord="Adding..."
              busy={pending()}
              disabled={!name().trim()}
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
                <ProgressBar percent={pct()} label="Download progress" />
              </>
            }
          >
            {(r) => (
              <>
                <Notice tone={r().status === "succeeded" ? "ok" : "bad"}>
                  {r().status === "succeeded"
                    ? "The box was added. Nothing is running yet."
                    : r().status === "cancelled"
                      ? "Adding the box was cancelled."
                      : `Adding the box failed. ${r().error ?? ""}`}
                </Notice>
                <Show when={r().status === "succeeded"}>
                  <p>Next, launch a machine from it.</p>
                  <Show when={p.found(name().trim())}>
                    {(b) => (
                      <div>
                        <button
                          type="button"
                          class="btn primary"
                          disabled={!!launchBlocker(b(), server.data, pluginImages())}
                          onClick={() => p.onLaunch(b())}
                        >
                          Launch a machine
                        </button>
                        <Show when={launchBlocker(b(), server.data, pluginImages())}>
                          {(why) => <p class="hint">Launching is unavailable: {why()}</p>}
                        </Show>
                      </div>
                    )}
                  </Show>
                </Show>
              </>
            )}
          </Show>
        </div>
        <div class="dialog-foot">
          <Show when={op() && !result()}>
            <CancelOp id={op()!.id} text="Cancel download" />
          </Show>
          <button type="button" class="btn" onClick={close}>
            {result() ? "Close" : "Continue in background"}
          </button>
        </div>
      </Show>
    </Modal>
  );
}
