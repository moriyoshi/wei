import { createSignal, For, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useEnvironments } from "../api/queries";
import {
  deleteTailnetDefault,
  disableTailnetAll,
  enableTailnetAll,
  envDefaultOf,
  envKeyOf,
  useTailnet,
} from "../api/tailnet";
import type { TailnetMembersResult, TailnetSettings } from "../api/types";
import { toast } from "../lib/toasts";
import { ConfirmDialog, ErrorNotice } from "./Modal";
import { createTailnetForm, TailnetFields } from "./Tailnet";
import { Badge } from "./ui";

/** The settings of a default, in words. */
export function defaultWords(s: TailnetSettings): string {
  return [
    s.incoming_only ? "only answers" : "both directions",
    s.dns ? "tailnet names" : "no tailnet names",
    s.ssh ? "Tailscale SSH on port 22" : "no Tailscale SSH",
    ...(s.follow_recreate ? ["follows the name"] : []),
  ].join(", ");
}

/**
 * Every machine of an environment on the tailnet at once, with one set of settings; optionally as the environment's default, so that a
 * machine made or made again later joins too. The answer lists each machine: some may fail (not made yet), the others are done.
 */
export function EnvTailnetMembers(p: { env: string }) {
  const q = useTailnet();
  const envs = useEnvironments();
  const form = createTailnetForm();
  const [future, setFuture] = createSignal(false);
  const [busy, setBusy] = createSignal(false);
  const [error, setError] = createSignal<unknown>();
  const [result, setResult] = createSignal<TailnetMembersResult>();
  const [leaving, setLeaving] = createSignal(false);
  const machines = () => envs.data?.find((e) => e.name === p.env)?.machines ?? [];
  const members = () => (q.data?.machines ?? []).filter((m) => m.environment === p.env);
  const def = () => envDefaultOf(q.data, p.env);
  const hasKey = () => !!q.data?.auth_key_set || !!envKeyOf(q.data, p.env)?.auth_key_set;
  const blocked = () =>
    !hasKey()
      ? "There is no auth key to join with: set one for the host on the Tailnet page, or for this environment above."
      : machines().length === 0
        ? "This environment has no machines."
        : undefined;

  async function enableAll(e: Event) {
    e.preventDefault();
    setBusy(true);
    setError(undefined);
    setResult(undefined);
    try {
      const r = await enableTailnetAll(p.env, {
        settings: form.request(),
        include_future: future(),
      });
      setResult(r);
      const bad = r.results.filter((x) => !x.ok).length;
      toast({
        kind: bad ? "info" : "success",
        text: bad
          ? `${r.results.length - bad} machines of ${p.env} are joining the tailnet; ${bad} could not be done`
          : `Every machine of ${p.env} is joining the tailnet`,
      });
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  }

  return (
    <div class="card" data-testid="env-members">
      <div class="card-body stack">
        <h3 class="section-title">Machines on the tailnet</h3>
        <dl class="kv">
          <dt>On the tailnet</dt>
          <dd data-testid="env-members-count">
            {members().length} of {machines().length} machines
          </dd>
          <dt>Machines made later</dt>
          <dd data-testid="env-default">
            <Show when={def()} fallback={<span class="muted">They do not join by themselves.</span>}>
              {(d) => (
                <>
                  <Badge tone="ok">Join by themselves</Badge> <span class="muted">{defaultWords(d().settings)}</span>{" "}
                  <button
                    type="button"
                    class="link-btn"
                    onClick={() =>
                      void deleteTailnetDefault(p.env)
                        .then(() =>
                          toast({
                            kind: "success",
                            text: `Machines made later in ${p.env} no longer join by themselves`,
                          }),
                        )
                        .catch(setError)
                    }
                  >
                    Turn this off
                  </button>
                </>
              )}
            </Show>
          </dd>
        </dl>
        <form class="well" aria-label="Tailnet settings for every machine" onSubmit={enableAll}>
          <TailnetFields form={form} what="each machine" idPrefix={`env-${p.env}`} />
          <label class="check">
            <input type="checkbox" checked={future()} onChange={(e) => setFuture(e.currentTarget.checked)} />
            <span>
              Also machines added later: one that is made, or made again, in this environment joins with these settings
              (kept by the daemon, not in the Vagrantfile)
            </span>
          </label>
          <Show when={blocked()}>
            {(w) => (
              <p class="note" role="status" data-testid="env-members-blocked">
                {w()} <A href="/tailnet">Tailnet</A>
              </p>
            )}
          </Show>
          <div class="row">
            <button type="submit" class="btn primary" disabled={busy() || !!blocked()}>
              Put every machine on the tailnet
            </button>
            <button
              type="button"
              class="btn danger"
              disabled={busy() || members().length === 0}
              onClick={() => setLeaving(true)}
            >
              Take every machine off
            </button>
          </div>
          <span class="hint">
            A machine that is on the tailnet already gets these settings and keeps its device. A machine that has not
            been made yet is listed below; it joins once it is made if you ask for machines added later.
          </span>
        </form>
        <Show when={error()}>
          <ErrorNotice error={error()} />
        </Show>
        <Show when={result()}>
          {(r) => (
            <ul class="plain-list" data-testid="env-members-results" aria-label="What happened to each machine">
              <For each={r().results}>
                {(x) => (
                  <li data-ok={x.ok}>
                    <span class="mono">{x.machine}</span>{" "}
                    <Show
                      when={x.ok}
                      fallback={
                        <>
                          <Badge tone="bad">Not done</Badge> <span class="muted">{x.error?.message}</span>
                        </>
                      }
                    >
                      <Badge tone="ok">{x.member ? "Joining" : "Off"}</Badge>
                    </Show>
                  </li>
                )}
              </For>
            </ul>
          )}
        </Show>
        <ConfirmDialog
          open={leaving()}
          onClose={() => setLeaving(false)}
          title={`Take every machine of ${p.env} off the tailnet?`}
          confirmLabel="Take them all off"
          busyWord="Taking them off..."
          danger
          onConfirm={async () => {
            const r = await disableTailnetAll(p.env);
            setResult(r);
            toast({
              kind: "success",
              text: `${r.results.length} machines of ${p.env} are leaving the tailnet`,
            });
          }}
        >
          Each device is logged out and its keys on the host are deleted. The machines keep running and lose only their
          tailnet interface. This also ends the default for machines made later. Putting them back gives each a new
          device and address.
        </ConfirmDialog>
      </div>
    </div>
  );
}
