import { createMemo, createSignal, Show } from "solid-js";
import { A, useParams } from "@solidjs/router";
import { useBoxes, useEnvironments, useServer } from "../api/queries";
import { BoxMachines, machinesOf } from "../components/BoxMachines";
import { CopyButton } from "../components/CopyButton";
import { LaunchDialog } from "../components/LaunchDialog";
import { ScreenLink } from "../components/ScreenLink";
import { TerminalLink } from "../components/TerminalLink";
import { IconPlus } from "../components/icons";
import { Empty, Loading, Notice, PageTitle, Time } from "../components/ui";
import { bytes, decodeParam } from "../lib/format";
import { launchBlocker } from "../lib/launch";

export function BoxPage() {
  const raw = useParams<{ id: string }>();
  const id = () => decodeParam(raw.id);
  const boxes = useBoxes();
  const envs = useEnvironments();
  const server = useServer();
  const box = () => boxes.data?.find((b) => b.id === id());
  const items = createMemo(() => (box() && envs.data ? machinesOf(box()!, envs.data) : []));
  const [launching, setLaunching] = createSignal(false);
  // With exactly one machine up, the likely next step is to open it.
  const only = () => {
    const up = items().filter((x) => x.m.state === "running");
    return up.length === 1 ? up[0] : undefined;
  };
  const blocked = () => (box() ? launchBlocker(box()!, server.data) : undefined);

  return (
    <Show
      when={boxes.data}
      fallback={
        <Show when={boxes.isError} fallback={<Loading what="the box" />}>
          <Notice tone="bad" role="alert">
            Couldn't load boxes. {boxes.error?.message}
          </Notice>
        </Show>
      }
    >
      <Show
        when={box()}
        fallback={
          <Empty page title="That box doesn't exist">
            <p class="m-0">It may have been removed, or the address is wrong.</p>
            <A class="btn" href="/boxes">
              Back to boxes
            </A>
          </Empty>
        }
      >
        {(b) => (
          <>
            <div class="page-head">
              <nav class="crumbs" aria-label="Breadcrumb">
                <A href="/boxes">Boxes</A> <span aria-hidden="true">/</span>
              </nav>
              <PageTitle title={b().name}>
                <span class="mono">{b().name}</span>
              </PageTitle>
              <span class="badge">{b().type}</span>
              <div class="open-actions ml-auto">
                <Show when={only()}>
                  {(x) => (
                    <>
                      <TerminalLink env={x().env} m={x().m} primary named />
                      <ScreenLink env={x().env} m={x().m} named />
                    </>
                  )}
                </Show>
                <button
                  type="button"
                  class={`btn ${only() ? "" : "primary"}`}
                  disabled={!!blocked()}
                  onClick={() => setLaunching(true)}
                >
                  <IconPlus /> Launch a machine
                </button>
              </div>
            </div>
            <Show when={blocked()}>
              {(why) => (
                <p class="hint" role="status">
                  Launching is unavailable: {why()}
                </p>
              )}
            </Show>
            <div class="stack">
              <p class="m-0 muted">
                A box is an image that machines are created from. Adding a box doesn't start anything: launch a machine
                from it when you want one.
              </p>
              <section class="card" aria-labelledby="box-details">
                <h2 id="box-details" class="card-head section-title">
                  Details
                </h2>
                <dl class="kv card-body">
                  <dt>Name</dt>
                  <dd class="mono">{b().name}</dd>
                  <Show when={b().version}>
                    <dt>Version</dt>
                    <dd>{b().version}</dd>
                  </Show>
                  <dt>Type</dt>
                  <dd>{b().type === "vm" ? "Virtual machine" : "Container"}</dd>
                  <Show when={b().description}>
                    <dt>Description</dt>
                    <dd>{b().description}</dd>
                  </Show>
                  <dt>Size</dt>
                  <dd>{bytes(b().size_bytes)}</dd>
                  <dt>Added</dt>
                  <dd>
                    <Time iso={b().added_at} />
                  </dd>
                  <dt>ID</dt>
                  <dd class="row-inline">
                    <span class="mono">{b().id}</span>
                    <CopyButton text={() => b().id} label="Copy the box ID" icon small />
                  </dd>
                </dl>
              </section>
              <section class="card" aria-labelledby="box-machines">
                <h2 id="box-machines" class="card-head section-title">
                  Machines from this box
                </h2>
                <Show
                  when={envs.data}
                  fallback={
                    <div class="card-body">
                      <Loading what="machines" />
                    </div>
                  }
                >
                  <Show
                    when={items().length}
                    fallback={
                      <div class="card-body stack">
                        <p class="m-0 muted">No machine was created from this box yet.</p>
                        <div>
                          <button type="button" class="btn" disabled={!!blocked()} onClick={() => setLaunching(true)}>
                            <IconPlus /> Launch a machine
                          </button>
                        </div>
                      </div>
                    }
                  >
                    <BoxMachines box={b()} items={items()} />
                  </Show>
                </Show>
              </section>
            </div>
            <LaunchDialog box={launching() ? b() : undefined} onClose={() => setLaunching(false)} />
          </>
        )}
      </Show>
    </Show>
  );
}
