import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { A } from "@solidjs/router";
import { ApiError, fieldError } from "../api/client";
import { cancelWithToast } from "../api/actions";
import { watchOperation } from "../api/opstream";
import type { Operation, OperationEvent, WindowsEdition, WindowsISO } from "../api/types";
import {
  createWindowsBox,
  deleteUploadSession,
  forget,
  inspectWindowsUpload,
  loadKept,
  uploadFile,
} from "../api/windowsbox";
import { ErrorNotice, Modal } from "./Modal";
import { Notice, ProgressBar } from "./ui";
import { screenHref } from "./ScreenLink";
import { bytes } from "../lib/format";
import { currentStage, defaultBoxName, licenceOf, STAGES } from "../lib/windowsbox";

type Phase = "choose" | "uploading" | "inspecting" | "refused" | "form" | "building" | "done";

/**
 * "Create a Windows box": drop the installation ISO, see what it is, accept its terms, watch the build.
 * `attach` is a box_create operation that is already running (the page was reloaded): the dialog follows it.
 */
export function WindowsBoxDialog(p: { open: boolean; onClose: () => void; attach?: Operation }) {
  const [phase, setPhase] = createSignal<Phase>("choose");
  const [file, setFile] = createSignal<File>();
  const [sent, setSent] = createSignal(0);
  const [resumed, setResumed] = createSignal(false);
  const [upload, setUpload] = createSignal<string>();
  const [iso, setIso] = createSignal<WindowsISO>();
  const [problem, setProblem] = createSignal<string>();
  const [error, setError] = createSignal<unknown>();
  const [dragging, setDragging] = createSignal(false);

  const [edition, setEdition] = createSignal("");
  const [name, setName] = createSignal("");
  const [nameEdited, setNameEdited] = createSignal(false);
  const [key, setKey] = createSignal("");
  const [disk, setDisk] = createSignal("64");
  const [accepted, setAccepted] = createSignal(false);
  const [keepIso, setKeepIso] = createSignal(false);
  const [fetchDrivers, setFetchDrivers] = createSignal(false);
  const [pending, setPending] = createSignal(false);

  const [op, setOp] = createSignal<Operation>();
  const [events, setEvents] = createSignal<OperationEvent[]>([]);
  const [pct, setPct] = createSignal<number | undefined>();
  const [result, setResult] = createSignal<Operation>();

  let abort: AbortController | undefined;
  let stop: (() => void) | undefined;
  let input!: HTMLInputElement;
  onCleanup(() => {
    abort?.abort();
    stop?.();
  });

  const ed = createMemo<WindowsEdition | undefined>(() => iso()?.editions.find((e) => e.id === edition()));
  const lic = createMemo(() => (iso() && ed() ? licenceOf(iso()!, ed()!) : undefined));
  const stage = createMemo(() => currentStage(events()));
  const doneStages = createMemo(() => {
    const at = stage();
    const i = STAGES.findIndex((s) => s.id === at);
    return result()?.status === "succeeded" ? STAGES.length : i < 0 ? 0 : i;
  });
  // The machine that installs Windows, once the daemon says which (a step that names it, on an operation with an environment).
  const watchHref = createMemo(() => {
    const env = op()?.environment;
    let m: string | undefined;
    for (const e of events()) if (e.kind === "step" && e.machine) m = e.machine;
    return env && m ? screenHref(env, m) : undefined;
  });

  function reset() {
    abort?.abort();
    stop?.();
    setPhase("choose");
    setFile(undefined);
    setSent(0);
    setResumed(false);
    setUpload(undefined);
    setIso(undefined);
    setProblem(undefined);
    setError(undefined);
    setEdition("");
    setName("");
    setNameEdited(false);
    setKey("");
    setDisk("64");
    setAccepted(false);
    setKeepIso(false);
    setFetchDrivers(false);
    setPending(false);
    setOp(undefined);
    setEvents([]);
    setPct(undefined);
    setResult(undefined);
  }
  function close() {
    p.onClose();
  }
  createEffect(() => {
    if (!p.open) reset();
  });

  function follow(o: Operation) {
    setOp(o);
    setPhase("building");
    stop?.();
    stop = watchOperation(o.id, {
      onEvent: (ev) => {
        if (ev.kind === "done") {
          setResult(ev.operation);
          setPhase("done");
        } else {
          setEvents((l) => [...l, ev].slice(-200));
          if (ev.kind === "progress") setPct(ev.percent);
          if (ev.kind === "step") setPct(undefined);
        }
      },
    });
  }
  createEffect(() => {
    if (p.open && p.attach && !op()) follow(p.attach);
  });

  async function choose(f: File | undefined) {
    if (!f) return;
    setFile(f);
    setError(undefined);
    setProblem(undefined);
    setPhase("uploading");
    abort = new AbortController();
    const mine = abort;
    try {
      const id = await uploadFile(
        f,
        (pr) => {
          setSent(pr.sent);
          setResumed(pr.resumed);
        },
        mine.signal,
      );
      setUpload(id);
      setPhase("inspecting");
      try {
        const d = await inspectWindowsUpload(id);
        setIso(d);
        const first = d.editions.length === 1 ? d.editions[0] : undefined;
        if (first) pick(first.id, d);
        setPhase("form");
      } catch (e) {
        if (e instanceof ApiError && e.code === "iso_refused") setProblem(e.message);
        else setError(e);
        setPhase("refused");
      }
    } catch (e) {
      if (mine.signal.aborted) return;
      setError(e);
      setPhase("refused");
    }
  }

  function pick(id: string, d: WindowsISO | undefined = iso()) {
    setEdition(id);
    const e = d?.editions.find((x) => x.id === id);
    if (e && !nameEdited()) setName(defaultBoxName(e.name));
    if (e?.evaluation) setKey("");
  }

  async function cancelUpload() {
    const kept = loadKept();
    abort?.abort();
    forget();
    if (kept) await deleteUploadSession(kept.session).catch(() => undefined);
    setFile(undefined);
    setPhase("choose");
  }

  async function submit(e: Event) {
    e.preventDefault();
    const d = iso();
    const l = lic();
    const x = ed();
    if (!d || !l || !x || !upload()) return;
    setPending(true);
    setError(undefined);
    try {
      const o = await createWindowsBox({
        upload: upload()!,
        edition: x.id,
        name: name().trim(),
        accept_licence: accepted(),
        licence_sha256: l.sha256,
        ...(x.evaluation ? {} : { product_key: key().trim() }),
        ...(Number(disk()) ? { disk_gib: Number(disk()) } : {}),
        ...(keepIso() ? { keep_iso: true } : {}),
        ...(fetchDrivers() ? { fetch_drivers: true } : {}),
      });
      setKey("");
      follow(o);
    } catch (err) {
      setError(err);
    } finally {
      setPending(false);
    }
  }

  const err = (ptr: string) => fieldError(error(), ptr);
  const canBuild = () =>
    !!ed() && accepted() && name().trim() !== "" && (ed()!.evaluation || key().trim() !== "") && !pending();

  return (
    <Modal
      open={p.open}
      onClose={close}
      title="Create a Windows box"
      description={
        <p>
          Bring a Windows installation ISO that you have the right to use. It is read here and never leaves this
          computer; nothing is downloaded from Microsoft.
        </p>
      }
    >
      <Show when={phase() === "choose"}>
        <div
          class={`drop ${dragging() ? "over" : ""}`}
          data-testid="drop-area"
          onDragEnter={(e) => {
            e.preventDefault();
            setDragging(true);
          }}
          onDragOver={(e) => {
            e.preventDefault();
            setDragging(true);
          }}
          onDragLeave={() => setDragging(false)}
          onDrop={(e) => {
            e.preventDefault();
            setDragging(false);
            void choose(e.dataTransfer?.files?.[0]);
          }}
        >
          <p class="m-0">
            <strong>Drop the ISO file here</strong>
          </p>
          <p class="hint m-0">or</p>
          <button type="button" class="btn primary" onClick={() => input.click()}>
            Choose a file
          </button>
          <input
            ref={input}
            type="file"
            accept=".iso,application/x-iso9660-image"
            class="sr-only"
            tabindex="-1"
            aria-label="Windows installation ISO"
            onChange={(e) => {
              void choose(e.currentTarget.files?.[0]);
              e.currentTarget.value = "";
            }}
          />
        </div>
        <Show when={loadKept()}>
          <p class="hint m-0">An upload was interrupted. Choose the same file again and it goes on where it stopped.</p>
        </Show>
        <div class="dialog-foot">
          <button type="button" class="btn" onClick={close}>
            Close
          </button>
        </div>
      </Show>

      <Show when={phase() === "uploading"}>
        <div class="stack" role="status" aria-live="polite">
          <span>
            {resumed() ? "Going on with " : "Sending "}
            <span class="mono">{file()?.name}</span>: {bytes(sent())} of {bytes(file()?.size)}
            {file() ? ` (${Math.floor((sent() * 100) / Math.max(1, file()!.size))}%)` : ""}
          </span>
          <ProgressBar
            percent={file() ? (sent() * 100) / Math.max(1, file()!.size) : undefined}
            label="Upload progress"
          />
          <p class="hint m-0">
            If the page is closed, choose the same file again later and the upload goes on from where it stopped.
          </p>
        </div>
        <div class="dialog-foot">
          <button type="button" class="btn" onClick={() => void cancelUpload()}>
            Cancel upload
          </button>
        </div>
      </Show>

      <Show when={phase() === "inspecting"}>
        <div class="stack" role="status" aria-live="polite">
          <span>Reading the ISO...</span>
          <ProgressBar percent={undefined} label="Reading the ISO" />
        </div>
      </Show>

      <Show when={phase() === "refused"}>
        <div class="stack">
          <Show when={problem()} fallback={<ErrorNotice error={error()} />}>
            <Notice tone="bad" role="alert" label="This file can't be used">
              <strong>This file can't be used.</strong> {problem()}
            </Notice>
          </Show>
        </div>
        <div class="dialog-foot">
          <button type="button" class="btn" onClick={close}>
            Close
          </button>
          <button
            type="button"
            class="btn primary"
            onClick={() => {
              setError(undefined);
              setProblem(undefined);
              setPhase("choose");
            }}
          >
            Choose another file
          </button>
        </div>
      </Show>

      <Show when={phase() === "form" && iso()}>
        {(d) => (
          <form class="stack" onSubmit={submit}>
            <Notice tone="info" label="What the file is">
              <strong>{d().product}</strong>, version <span class="mono">{d().version}</span>; language
              {d().languages.length === 1 ? "" : "s"}: {d().languages.join(", ")}.
            </Notice>
            <div class="field">
              <label for="win-edition">Edition</label>
              <select
                id="win-edition"
                class="select"
                value={edition()}
                required
                onChange={(e) => pick(e.currentTarget.value)}
              >
                <Show when={d().editions.length > 1}>
                  <option value="" disabled>
                    Choose an edition
                  </option>
                </Show>
                <For each={d().editions}>
                  {(e) => (
                    <option value={e.id}>
                      {e.name}
                      {e.evaluation ? " (evaluation)" : ""}
                    </option>
                  )}
                </For>
              </select>
              <Show when={err("/edition")}>
                <span class="field-error">{err("/edition")}</span>
              </Show>
            </div>
            <Show when={ed()}>
              {(e) => (
                <>
                  <Show when={e().evaluation}>
                    <Notice tone="warn" label="Evaluation edition">
                      An evaluation version is for trying things out. Its terms don't allow daily work or production
                      use, and its machines stop being licensed after 180 days. It needs no product key.
                    </Notice>
                  </Show>
                  <div class="field">
                    <label for="win-name">Box name</label>
                    <input
                      id="win-name"
                      class="input mono"
                      required
                      value={name()}
                      onInput={(ev) => {
                        setName(ev.currentTarget.value);
                        setNameEdited(true);
                      }}
                      aria-invalid={err("/name") ? "true" : undefined}
                    />
                    <Show when={err("/name")}>
                      <span class="field-error">{err("/name")}</span>
                    </Show>
                  </div>
                  <Show when={!e().evaluation}>
                    <div class="field">
                      <label for="win-key">Product key</label>
                      <input
                        id="win-key"
                        class="input mono"
                        type="password"
                        autocomplete="off"
                        spellcheck={false}
                        required
                        value={key()}
                        onInput={(ev) => setKey(ev.currentTarget.value)}
                        aria-invalid={err("/product_key") ? "true" : undefined}
                      />
                      <Show
                        when={err("/product_key")}
                        fallback={<span class="hint">Used for the installation. It isn't stored or shown again.</span>}
                      >
                        <span class="field-error">{err("/product_key")}</span>
                      </Show>
                    </div>
                  </Show>
                  <div class="field">
                    <label for="win-disk">Disk size (GiB)</label>
                    <input
                      id="win-disk"
                      class="input"
                      type="number"
                      min="32"
                      step="1"
                      value={disk()}
                      onInput={(ev) => setDisk(ev.currentTarget.value)}
                      aria-invalid={err("/disk_gib") ? "true" : undefined}
                    />
                    <Show when={err("/disk_gib")}>
                      <span class="field-error">{err("/disk_gib")}</span>
                    </Show>
                  </div>
                  <div class="field">
                    <label class="check">
                      <input
                        id="win-fetch"
                        type="checkbox"
                        checked={fetchDrivers()}
                        onChange={(ev) => setFetchDrivers(ev.currentTarget.checked)}
                        aria-invalid={err("/fetch_drivers") ? "true" : undefined}
                      />
                      <span>
                        Download the Windows drivers if this computer doesn't have them yet: virtio-win (about 790 MB,
                        from the Fedora project) and WinFsp (from its project on GitHub). Both are checked against known
                        checksums.
                      </span>
                    </label>
                    <Show when={err("/fetch_drivers")}>
                      <span class="field-error">{err("/fetch_drivers")}</span>
                    </Show>
                    <label class="check">
                      <input
                        id="win-keep"
                        type="checkbox"
                        checked={keepIso()}
                        onChange={(ev) => setKeepIso(ev.currentTarget.checked)}
                      />
                      <span>
                        Keep the ISO on this computer after the box is made (it is deleted by default; it takes 5 GB or
                        more).
                      </span>
                    </label>
                  </div>
                  <div class="field">
                    <span class="label" id="win-terms-label">
                      Licence terms of this edition, from the ISO
                    </span>
                    <pre
                      class="licence"
                      tabindex="0"
                      role="region"
                      aria-labelledby="win-terms-label"
                      data-testid="licence-text"
                    >
                      {lic()?.text ?? "The ISO has no licence text for this edition."}
                    </pre>
                    <span class="hint">
                      The full terms:{" "}
                      <a href={d().terms_url} target="_blank" rel="noopener noreferrer">
                        {d().terms_url}
                      </a>
                    </span>
                  </div>
                  <label class="check">
                    <input
                      type="checkbox"
                      checked={accepted()}
                      onChange={(ev) => setAccepted(ev.currentTarget.checked)}
                    />
                    <span>I have read these terms and the full terms, and I accept them.</span>
                  </label>
                </>
              )}
            </Show>
            <Show when={error()}>{(x) => <ErrorNotice error={x()} inline />}</Show>
            <div class="dialog-foot">
              <button type="button" class="btn" onClick={close}>
                Close
              </button>
              <button type="submit" class="btn primary" disabled={!canBuild()}>
                {pending() ? "Starting..." : "Create the box"}
              </button>
            </div>
          </form>
        )}
      </Show>

      <Show when={phase() === "building" || phase() === "done"}>
        <div class="stack" role="status" aria-live="polite">
          <ol class="stages" aria-label="Stages">
            <For each={STAGES}>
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
          <Show when={!result()}>
            <ProgressBar percent={pct()} label="Stage progress" />
            <Show when={watchHref()}>
              {(h) => (
                <A class="btn" href={h()} onClick={close}>
                  Watch the installation
                </A>
              )}
            </Show>
          </Show>
          <Show when={result()}>
            {(r) => (
              <Notice tone={r().status === "succeeded" ? "ok" : "bad"} role="alert">
                {r().status === "succeeded"
                  ? "The box was created. Nothing is running yet: launch a machine from it."
                  : r().status === "cancelled"
                    ? "Creating the box was cancelled, and what was made was removed."
                    : `Creating the box failed. ${r().error ?? ""} The installation machine is kept for an hour for a look at its console.`}
              </Notice>
            )}
          </Show>
        </div>
        <div class="dialog-foot">
          <Show when={op() && !result()}>
            <button type="button" class="btn danger" onClick={() => void cancelWithToast(op()!.id)}>
              Cancel
            </button>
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
    </Modal>
  );
}
