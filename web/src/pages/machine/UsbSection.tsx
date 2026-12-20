import { createEffect, createMemo, createSignal, createUniqueId, For, on, Show } from "solid-js";
import { useQueryClient } from "@tanstack/solid-query";
import { createStore, reconcile } from "solid-js/store";
import { ApiError, describeError } from "../../api/client";
import { keys } from "../../api/keys";
import type { Environment, Machine, USBAttachment, USBHostDevice } from "../../api/types";
import { attachUsb, detachUsb, useHostUsb, useMachineUsb } from "../../api/usb";
import { ConfirmDialog, DialogFoot, ErrorNotice, Modal } from "../../components/Modal";
import { ReasonButton } from "../../components/Reason";
import { Badge, EmptyLine, Loading, Time } from "../../components/ui";
import { toast } from "../../lib/toasts";
import { attachBlocker, choice, usbClasses, usbIds, usbName, usbSpeed } from "../../lib/usb";

/**
 * The machine's USB devices: the devices of the host that it has (Attach and Detach are acts on the running machine, like the volumes beside
 * this section) and the way to give it another. What is refused is said where the person looks: before the press for what is known (the daemon's
 * USB is off, the machine is isolated or not made yet, a device is a hub or in use) and in the daemon's own words for what only the daemon knows.
 * What the machine has is `Machine.usb`, which the state stream carries; the host's list has no event, so the dialog asks for it every few seconds.
 */
export function UsbSection(p: { env: Environment; m: Machine }) {
  const qc = useQueryClient();
  const host = useHostUsb();
  const mine = useMachineUsb(
    () => p.env.name,
    () => p.m.name,
  );
  const [attaching, setAttaching] = createSignal(false);
  const [detaching, setDetaching] = createSignal<USBAttachment>();
  const note = createUniqueId();

  // What the machine has changed (the state stream says so, also when another window did it): `present` and who holds what are asked again.
  createEffect(
    on(
      () => JSON.stringify(p.m.usb ?? []),
      () => {
        void qc.invalidateQueries({ queryKey: keys.machineUsb(p.env.name, p.m.name) });
        void qc.invalidateQueries({ queryKey: keys.hostUsb });
      },
      { defer: true },
    ),
  );

  const off = () => {
    const e = host.error;
    return e instanceof ApiError && e.code === "usb_off" ? e : undefined;
  };
  const hostFailed = () => host.isError && !off();
  const blocker = () => attachBlocker(p.m, host.data?.settings);
  /** The one line that says why Attach is off, in the daemon's words when it is the daemon's. */
  const why = () => off()?.message ?? blocker();
  // The rows are the machine's own `usb` (the state stream keeps it current, and a row stays the same element while the rest is asked for);
  // whether the computer has the device now comes from the machine's list.
  // (A memo, so the query is read, and so watched, also while there is no row: a query nobody reads is not asked for again.)
  const presence = createMemo(() => new Map((mine.data ?? []).map((a) => [a.id, a.present])));
  const present = (id: string) => presence().get(id);

  return (
    <section class="card anchor-section" id="usb" aria-labelledby="usb-h" data-testid="machine-usb">
      <header class="card-head">
        <h2 id="usb-h" class="group-title">
          USB devices
        </h2>
        <span class="row-inline loose card-actions">
          <ReasonButton
            class="small"
            enabled={!why()}
            reason={why()}
            describedBy={why() ? note : undefined}
            onClick={() => setAttaching(true)}
          >
            Attach a device...
          </ReasonButton>
        </span>
      </header>
      <div class="card-body stack">
        <p class="hint lead measure">
          A USB device that is plugged into this computer is given to the machine and goes back when you detach it.
          While the machine has it, the computer can't use it.
        </p>
        <Show when={why()}>
          <p id={note} class="note warn" data-testid="usb-why">
            {why()}
          </p>
        </Show>
        <Show when={hostFailed()}>
          <p class="note warn" role="alert">
            Couldn't read the computer's USB devices. {describeError(host.error)}
          </p>
        </Show>
        <Show
          when={(p.m.usb?.length ?? 0) > 0}
          fallback={<EmptyLine data-testid="usb-none">No USB devices attached.</EmptyLine>}
        >
          <div class="table-wrap boxed">
            <table class="t act-end">
              <caption class="sr-only">USB devices of this machine</caption>
              <thead>
                <tr>
                  <th scope="col">Device</th>
                  <th scope="col" class="hide-sm">
                    Attached
                  </th>
                  <th scope="col">Plugged in</th>
                  <th scope="col">
                    <span class="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                <For each={p.m.usb}>
                  {(a) => (
                    <tr data-testid={`usb-${a.id}`}>
                      <td>
                        <span class="item-name">{usbName(a)}</span>
                        <div class="hint mono">{usbIds(a)}</div>
                        <Show when={a.serial}>
                          <div class="hint">
                            Serial number <span class="mono">{a.serial}</span>
                          </div>
                        </Show>
                        <Show when={a.bus !== undefined && a.address !== undefined}>
                          <div class="hint">
                            Matched by its place on the bus,{" "}
                            <span class="mono">
                              {a.bus}-{a.address}
                            </span>
                            : another port ends the attachment.
                          </div>
                        </Show>
                        <div class="hint show-sm">
                          Attached <Time iso={a.at} />, {a.by === "vagrantfile" ? "by the Vagrantfile" : "by a person"}
                        </div>
                      </td>
                      <td class="hide-sm">
                        <Time iso={a.at} />
                        <div class="hint">{a.by === "vagrantfile" ? "By the Vagrantfile" : "By a person"}</div>
                      </td>
                      <td>
                        <Show when={present(a.id) !== undefined} fallback={<span class="muted">-</span>}>
                          <Badge
                            tone={present(a.id) ? "ok" : "warn"}
                            title={
                              present(a.id)
                                ? "The computer has this device now"
                                : "The computer has no such device now. The machine gets it when it is plugged in again."
                            }
                          >
                            {present(a.id) ? "Yes" : "Not now"}
                          </Badge>
                        </Show>
                      </td>
                      <td>
                        <button
                          type="button"
                          class="btn small"
                          aria-label={`Detach ${usbName(a)}`}
                          onClick={() => setDetaching(a)}
                        >
                          Detach...
                        </button>
                      </td>
                    </tr>
                  )}
                </For>
              </tbody>
            </table>
          </div>
        </Show>
      </div>
      <AttachDialog env={p.env} m={p.m} open={attaching()} onClose={() => setAttaching(false)} />
      <ConfirmDialog
        open={!!detaching()}
        onClose={() => setDetaching(undefined)}
        title={`Detach ${detaching() ? usbName(detaching()!) : ""}?`}
        confirmLabel="Detach"
        busyWord="Detaching..."
        onConfirm={async () => {
          const a = detaching()!;
          await detachUsb(p.env.name, p.m.name, a.id);
          void qc.invalidateQueries({ queryKey: keys.machineUsb(p.env.name, p.m.name) });
          void qc.invalidateQueries({ queryKey: keys.hostUsb });
          toast({ kind: "success", text: `Detached ${usbName(a)} from ${p.m.name}` });
        }}
      >
        <p>
          The device goes back to this computer. A program in <span class="mono">{p.m.name}</span> that is using it
          loses it
          {p.m.state === "running" ? " at once" : ""}.
        </p>
        <Show when={detaching()?.by === "vagrantfile"}>
          <p>
            The Vagrantfile attached it. The next <span class="mono">up</span> attaches it again for as long as the
            Vagrantfile names it.
          </p>
        </Show>
      </ConfirmDialog>
    </section>
  );
}

/** Chooses one of the computer's devices for the machine, from a list that is asked for again while the dialog is open. */
function AttachDialog(p: { env: Environment; m: Machine; open: boolean; onClose: () => void }) {
  const qc = useQueryClient();
  const host = useHostUsb({ poll: () => p.open });
  const [chosen, setChosen] = createSignal<string>();
  const [error, setError] = createSignal<unknown>();
  const [pending, setPending] = createSignal(false);
  createEffect(() => {
    if (!p.open) return;
    setChosen(undefined);
    setError(undefined);
    // The list is as fresh as the person's look at it.
    void qc.invalidateQueries({ queryKey: keys.hostUsb });
  });
  // The list is asked for again every few seconds and on opening, and each answer is a new object for every device. Reconciled by the device's
  // place, a device that is still there stays the same row, so that the keyboard focus and the choice are not lost with the old row.
  const [list, setList] = createStore<USBHostDevice[]>([]);
  createEffect(() => setList(reconcile(host.data?.devices ?? [], { key: "id" })));
  const devices = () => list;
  const device = () => devices().find((d) => d.id === chosen());
  const picked = () => {
    const d = device();
    return d && choice(d, p.env.name, p.m.name).enabled ? d : undefined;
  };
  const off = () => (host.error instanceof ApiError && host.error.code === "usb_off" ? host.error : undefined);

  async function submit(e: Event) {
    e.preventDefault();
    const d = picked();
    if (!d) return;
    setPending(true);
    setError(undefined);
    try {
      // The ids go with the place, so that a device plugged in again in between is not taken for the one that was shown.
      await attachUsb(p.env.name, p.m.name, { device: d.id, vendor_id: d.vendor_id, product_id: d.product_id });
      void qc.invalidateQueries({ queryKey: keys.machineUsb(p.env.name, p.m.name) });
      void qc.invalidateQueries({ queryKey: keys.hostUsb });
      toast({ kind: "success", text: `Attached ${usbName(d)} to ${p.m.name}` });
      p.onClose();
    } catch (err) {
      setError(err);
      // Most refusals are about what the host has now: look again.
      void qc.invalidateQueries({ queryKey: keys.hostUsb });
    } finally {
      setPending(false);
    }
  }

  return (
    <Modal
      open={p.open}
      onClose={p.onClose}
      title={`Attach a USB device to ${p.m.name}`}
      description={
        <p>
          Choose a device of this computer. The machine has it until you detach it, also after it restarts. A virtual
          machine takes the whole device; a container gets the device's node.
        </p>
      }
    >
      <form class="stack" onSubmit={submit} data-testid="usb-attach">
        <Show when={off()}>{(e) => <p class="note warn">{e().message}</p>}</Show>
        <Show when={host.isError && !off()}>
          <ErrorNotice error={host.error} />
        </Show>
        <Show
          when={host.data}
          fallback={
            <Show when={!host.isError}>
              <Loading what="the computer's USB devices" />
            </Show>
          }
        >
          <Show
            when={devices().length > 0}
            fallback={
              <EmptyLine data-testid="usb-host-none">
                The computer has no USB devices that the daemon can see.
              </EmptyLine>
            }
          >
            <fieldset class="stack" aria-describedby="usb-host-hint">
              <legend class="label">Devices of this computer</legend>
              <For each={devices()}>
                {(d) => (
                  <DeviceChoice d={d} env={p.env.name} machine={p.m.name} chosen={chosen()} onChoose={setChosen} />
                )}
              </For>
            </fieldset>
            <span id="usb-host-hint" class="hint">
              The list is asked for again every few seconds, so a device you plug in shows up here. A device's place
              changes when you plug it into another port.
            </span>
          </Show>
        </Show>
        <Show when={error()}>{(e) => <ErrorNotice error={e()} />}</Show>
        <DialogFoot
          onCancel={p.onClose}
          submit="Attach"
          busyWord="Attaching..."
          busy={pending()}
          disabled={!picked()}
        />
      </form>
    </Modal>
  );
}

function DeviceChoice(p: {
  d: USBHostDevice;
  env: string;
  machine: string;
  chosen: string | undefined;
  onChoose: (id: string) => void;
}) {
  const c = () => choice(p.d, p.env, p.machine);
  const speed = () => usbSpeed(p.d.speed_mbit);
  const classes = () => usbClasses(p.d);
  return (
    <label class="check" classList={{ "is-off": !c().enabled }} data-testid={`usb-device-${p.d.id}`}>
      <input
        type="radio"
        name="usb-device"
        value={p.d.id}
        checked={p.chosen === p.d.id}
        disabled={!c().enabled}
        onChange={() => p.onChoose(p.d.id)}
      />
      <span>
        <strong>{usbName(p.d)}</strong> <span class="mono muted">{usbIds(p.d)}</span>
        <span class="why">
          Port <span class="mono">{p.d.id}</span>
          {speed() ? `, ${speed()}` : ""}
          {classes() ? `, ${classes()}` : ""}
          <Show when={p.d.serial}>
            , serial number <span class="mono">{p.d.serial}</span>
          </Show>
        </span>
        <Show when={c().why}>
          <span class="why" data-testid="usb-choice-why">
            {c().why}
          </span>
        </Show>
      </span>
    </label>
  );
}
