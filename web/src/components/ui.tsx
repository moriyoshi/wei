import { createEffect, type JSX, type ParentProps, Show, splitProps } from "solid-js";
import { A } from "@solidjs/router";
import { cancelWithToast } from "../api/actions";
import type { BadgeTone, MachineState, Tone } from "../api/types";
import { absoluteTime, relativeTime } from "../lib/format";
import { useNow } from "../lib/clock";
import {
  IconCancel,
  IconCheck,
  IconClock,
  IconCross,
  IconError,
  IconInfo,
  IconNotCreated,
  IconPoweroff,
  IconRunning,
  IconSaved,
  IconSpinner,
} from "./icons";

export const STATE_LABEL: Record<MachineState, string> = {
  not_created: "Not created",
  running: "Running",
  poweroff: "Stopped",
  saved: "Suspended",
  error: "Error",
};

export function stateIcon(state: MachineState) {
  switch (state) {
    case "running":
      return <IconRunning />;
    case "poweroff":
      return <IconPoweroff />;
    case "saved":
      return <IconSaved />;
    case "error":
      return <IconError />;
    default:
      return <IconNotCreated />;
  }
}

export function StateBadge(p: { state: MachineState }) {
  return (
    <span class={`state ${p.state}`}>
      {stateIcon(p.state)}
      {STATE_LABEL[p.state]}
    </span>
  );
}

export type { BadgeTone, Tone };

/**
 * A `.badge` (pill). `tone` picks the ground, `class` adds more classes, and the rest (title, role, data-testid) goes to the span.
 */
export function Badge(p: ParentProps<JSX.HTMLAttributes<HTMLSpanElement> & { tone?: BadgeTone }>) {
  const [own, rest] = splitProps(p, ["tone", "class", "children"]);
  return (
    <span {...rest} class={["badge", own.tone, own.class].filter(Boolean).join(" ")}>
      {own.children}
    </span>
  );
}

const OP_LABEL: Record<string, string> = {
  running: "Running",
  succeeded: "Succeeded",
  failed: "Failed",
  cancelled: "Cancelled",
};

/**
 * The state of an operation or of a provisioner run as a badge: "Running", "Succeeded", ... in words, or with `raw` the status as
 * the daemon wrote it (a provisioner's). A status nobody knows gets a clock and no tone.
 */
export function StatusBadge(p: { status: string; raw?: boolean }) {
  const tone = (): BadgeTone =>
    p.status === "succeeded"
      ? "ok"
      : p.status === "failed"
        ? "bad"
        : p.status === "running"
          ? "info"
          : p.status === "cancelled"
            ? "warn"
            : "";
  const icon = () =>
    p.status === "succeeded" ? (
      <IconCheck />
    ) : p.status === "failed" ? (
      <IconCross />
    ) : p.status === "running" ? (
      <IconSpinner />
    ) : p.status === "cancelled" ? (
      <IconCancel />
    ) : (
      <IconClock />
    );
  return (
    <Badge tone={tone()}>
      {icon()}
      {(!p.raw && OP_LABEL[p.status]) || p.status}
    </Badge>
  );
}

/** "On" or "Off" for one feature; it says "..." until the daemon has answered, and "Unknown" when it could not. */
export function OnOff(p: { on: boolean; known: boolean; failed?: boolean }) {
  return (
    <Show when={p.known} fallback={<span class="muted">{p.failed ? "Unknown" : "..."}</span>}>
      <Badge tone={p.on ? "ok" : ""}>{p.on ? "On" : "Off"}</Badge>
    </Show>
  );
}

/** What is known about an auth key that is kept: that it is, whether it is ephemeral, and whether the host program has it. */
export function KeyBadges(p: { ephemeral?: boolean; held: boolean }) {
  return (
    <>
      <Badge tone="ok">Kept</Badge>
      <Show when={p.ephemeral}>
        {" "}
        <Badge tone="info">ephemeral</Badge>
      </Show>
      <Show when={!p.held}>
        {" "}
        <Badge tone="warn">not held by the host program</Badge>
      </Show>
    </>
  );
}

export function Time(p: { iso: string }) {
  const now = useNow();
  return (
    <time datetime={p.iso} title={absoluteTime(p.iso)}>
      {relativeTime(p.iso, now())}
    </time>
  );
}

export function Notice(
  p: ParentProps<{
    tone: Tone;
    role?: "alert" | "status";
    /** A name for a live region, so that it is not one of several unnamed ones. */ label?: string;
    /** One more class (a notice that holds buttons, `banner`). */
    class?: string;
    testid?: string;
  }>,
) {
  return (
    <div
      class={`notice ${p.tone}${p.class ? ` ${p.class}` : ""}`}
      role={p.role}
      aria-label={p.label}
      data-testid={p.testid}
    >
      {p.tone === "info" || p.tone === "ok" ? <IconInfo /> : <IconError />}
      <div>{p.children}</div>
    </div>
  );
}

export function PageTitle(p: ParentProps<{ title: string }>) {
  // The document title tells screen-reader users which page they landed on.
  document.title = `${p.title} - wei`;
  return (
    <h1 class="page-title" tabindex="-1">
      {p.children ?? p.title}
    </h1>
  );
}

/** `page` makes the title the page's h1, for dead ends that replace a whole page. */
export function Empty(p: ParentProps<{ title: string; page?: boolean }>) {
  return (
    <div class="empty card">
      {p.page ? <PageTitle title={p.title} /> : <h2>{p.title}</h2>}
      {p.children}
    </div>
  );
}

/**
 * An empty list inside a pane or a card, as one plain muted line: "No snapshots yet." `card` is for when it is the whole body of the card
 * (it takes the card's padding). `role`, `aria-label` and `data-testid` go to the paragraph. A page with nothing to show is `Empty`.
 */
export function EmptyLine(p: ParentProps<JSX.HTMLAttributes<HTMLParagraphElement> & { card?: boolean }>) {
  const [own, rest] = splitProps(p, ["card", "class", "children"]);
  return (
    <p {...rest} class={["empty-line", own.card && "card-body", own.class].filter(Boolean).join(" ")}>
      {own.children}
    </p>
  );
}

export function Loading(p: { what: string }) {
  return (
    <p class="muted" role="status">
      Loading {p.what}...
    </p>
  );
}

export function OpLink(p: { id: string; children?: JSX.Element }) {
  return <A href={`/activity/${p.id}`}>{p.children ?? "View log"}</A>;
}

/** Cancels a running operation (and says so in a toast). Always red: it stops work somebody started. `label` names the operation where several buttons share a page. */
export function CancelOp(p: { id: string; small?: boolean; label?: string; text?: string }) {
  return (
    <button
      type="button"
      class={`btn ${p.small ? "small" : ""} danger`}
      aria-label={p.label}
      onClick={() => void cancelWithToast(p.id)}
    >
      {p.text ?? "Cancel"}
    </button>
  );
}

export function Mono(p: ParentProps) {
  return <span class="mono">{p.children}</span>;
}

/** A progress bar that is indeterminate while the percentage is unknown. */
export function ProgressBar(p: { percent: number | undefined; label: string }) {
  return (
    <progress
      class="bar"
      max="100"
      aria-label={p.label}
      ref={(el) =>
        createEffect(() => {
          if (p.percent === undefined) el.removeAttribute("value");
          else el.value = p.percent;
        })
      }
    />
  );
}
