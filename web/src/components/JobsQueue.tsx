import { createSignal, For, Show } from "solid-js";
import { cancelJob, moveJob, useJobs, useRefreshJobs } from "../api/jobs";
import type { Job } from "../api/types";
import { plain } from "../lib/egress";
import { bytes } from "../lib/format";
import { jobLabel, jobState, memoryWords, queueOf, slotWords, waitWords } from "../lib/jobs";
import { toast } from "../lib/toasts";
import { DialogFoot, ErrorNotice, Modal } from "./Modal";
import { Badge, EmptyLine, Loading } from "./ui";

const notify = (text: string) => toast({ kind: "success", text });

/**
 * The queue of the environment's job plugin (docs/plugins.md, "jobs"): which jobs run, which wait and in what order, the slots and the memory they
 * hold. A machine's agent asks for a turn and keeps it alive; a person here may take a waiting job first or before another, or cancel one (a
 * job that runs is stopped by its machine's agent). The queue is cooperative: it says what the machines asked for, and holds nothing else back.
 * What a job's name says is what its machine wrote: text.
 */
export function JobsQueue(p: { env: string }) {
  const q = useJobs(() => p.env);
  const refresh = useRefreshJobs();
  const [cancelling, setCancelling] = createSignal<Job>();
  const [busy, setBusy] = createSignal<string>();
  const [error, setError] = createSignal<unknown>();
  const [said, setSaid] = createSignal("");
  const jobs = () => q.data?.jobs ?? [];
  const running = () => jobs().filter((j) => j.state === "running");

  async function move(j: Job, to: { first: true } | { before: string }) {
    if (busy()) return;
    setBusy(j.id);
    setError(undefined);
    try {
      const st = await moveJob(p.env, { id: j.id, ...to });
      const now = st.jobs.find((x) => x.id === j.id);
      setSaid(`${jobLabel(j)} moved${now ? `: now number ${now.position} in the ${now.slot} queue` : ""}`);
      void refresh(p.env);
    } catch (e) {
      setError(e);
      void refresh(p.env);
    } finally {
      setBusy(undefined);
    }
  }

  async function cancel() {
    const j = cancelling();
    if (!j || busy()) return;
    setBusy(j.id);
    setError(undefined);
    try {
      await cancelJob(p.env, j.id);
      setSaid(`${jobLabel(j)} cancelled`);
      notify(`Cancelled ${jobLabel(j)}`);
      setCancelling(undefined);
      void refresh(p.env);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(undefined);
    }
  }

  const row = (j: Job, kindQueue: Job[]) => {
    const st = () => jobState(j);
    const index = () => kindQueue.findIndex((x) => x.id === j.id);
    return (
      <tr data-testid="job-row" data-job={j.id} data-state={j.state}>
        <td>
          <span class="mono" title={`Job ${j.id}`}>
            {j.id}
          </span>
        </td>
        <td>
          <Badge tone={st().tone}>{st().text}</Badge>
          <Show when={j.moved}>
            <span class="muted"> (moved by a person)</span>
          </Show>
        </td>
        <td>{j.slot}</td>
        <td>{plain(j.machine)}</td>
        <td class="hide-sm">
          <span title="What the machine called the job: its own words">
            {plain(j.name) || <span class="muted">no name</span>}
          </span>
        </td>
        <td class="hide-md">{j.memory_mib ? bytes(j.memory_mib * 1024 * 1024) : <span class="muted">none</span>}</td>
        <td class="hide-md">{waitWords(j.waited_seconds)}</td>
        <td class="actions">
          <Show when={j.state === "queued"}>
            <button
              type="button"
              class="btn small"
              disabled={!!busy() || index() <= 0}
              onClick={() => void move(j, { first: true })}
              data-testid="job-first"
            >
              First
              <span class="sr-only"> {jobLabel(j)}</span>
            </button>
            <button
              type="button"
              class="btn small"
              disabled={!!busy() || index() <= 0}
              onClick={() => {
                const above = kindQueue[index() - 1];
                if (above) void move(j, { before: above.id });
              }}
              data-testid="job-up"
            >
              Up
              <span class="sr-only"> {jobLabel(j)}</span>
            </button>
          </Show>
          <button
            type="button"
            class="btn small danger"
            disabled={!!busy()}
            onClick={() => setCancelling(j)}
            data-testid="job-cancel"
          >
            Cancel
            <span class="sr-only"> {jobLabel(j)}</span>
          </button>
        </td>
      </tr>
    );
  };

  return (
    <section aria-labelledby="env-jobs" id="jobs" data-testid="jobs-queue">
      <div class="section-head">
        <h2 id="env-jobs" class="group-title">
          Jobs
        </h2>
        <button
          type="button"
          class="btn small"
          disabled={q.isFetching}
          onClick={() => void refresh(p.env)}
          data-testid="jobs-refresh"
        >
          {q.isFetching ? "Refreshing..." : "Refresh"}
        </button>
      </div>
      <p class="hint measure">
        Machines ask for a turn before heavy work (<span class="mono">wei-agent job run</span>) and take it in order, a
        machine at a time in turn. It is cooperative: it holds back only a command that asks, and Incus's limits stay
        what enforces.
      </p>
      <Show when={q.isError}>
        <ErrorNotice error={q.error} label="The job queue" />
      </Show>
      <Show when={!q.isPending} fallback={<Loading what="the queue" />}>
        <Show when={q.data}>
          {(st) => (
            <>
              <p class="row" data-testid="jobs-summary">
                <For each={st().slots}>
                  {(s) => <Badge tone={s.used >= s.total ? "warn" : ""}>{slotWords(s)}</Badge>}
                </For>
                <span data-testid="jobs-memory">{memoryWords(st().memory)}</span>
              </p>
              <Show
                when={jobs().length}
                fallback={
                  <EmptyLine card>No job runs or waits. A machine's heavy work shows here while it does.</EmptyLine>
                }
              >
                <div class="card">
                  <table class="t act-end">
                    <caption class="sr-only">
                      Jobs of {p.env}: {running().length} running, {jobs().length - running().length} waiting
                    </caption>
                    <thead>
                      <tr>
                        <th scope="col">Job</th>
                        <th scope="col">State</th>
                        <th scope="col">Slot</th>
                        <th scope="col">Machine</th>
                        <th scope="col" class="hide-sm">
                          Name
                        </th>
                        <th scope="col" class="hide-md">
                          Memory
                        </th>
                        <th scope="col" class="hide-md">
                          Waited
                        </th>
                        <th scope="col">
                          <span class="sr-only">Actions</span>
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      <For each={jobs()}>{(j) => row(j, queueOf(jobs(), j.slot))}</For>
                    </tbody>
                  </table>
                </div>
              </Show>
            </>
          )}
        </Show>
      </Show>
      <Show when={error() && !cancelling()}>{(e) => <ErrorNotice error={e()} label="The job queue" />}</Show>
      {/* what a move or a cancel did, for those who hear the page and do not see it change */}
      <p class="sr-only" role="status" aria-live="polite" data-testid="jobs-said">
        {said()}
      </p>
      <Modal
        open={!!cancelling()}
        onClose={() => {
          setCancelling(undefined);
          setError(undefined);
        }}
        title="Cancel this job?"
        description={
          <p>
            {cancelling() && (
              <>
                <strong>{jobLabel(cancelling()!)}</strong>{" "}
                {cancelling()!.state === "running"
                  ? "is running. Its machine's agent stops the command within a few seconds, and the slot goes to the next job."
                  : `waits in the ${cancelling()!.slot} queue. It is taken out of it, and the command does not run.`}
              </>
            )}
          </p>
        }
      >
        <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
        <DialogFoot
          onCancel={() => {
            setCancelling(undefined);
            setError(undefined);
          }}
          cancel="Keep it"
          submit="Cancel the job"
          busyWord="Cancelling..."
          busy={!!busy()}
          danger
          onSubmit={() => void cancel()}
        />
      </Modal>
    </section>
  );
}
