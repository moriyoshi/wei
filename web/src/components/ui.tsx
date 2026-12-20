import { createEffect, type JSX, type ParentProps } from "solid-js";
import { A } from "@solidjs/router";
import type { MachineState, OperationStatus } from "../api/types";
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

const OP_LABEL: Record<OperationStatus, string> = {
  running: "Running",
  succeeded: "Succeeded",
  failed: "Failed",
  cancelled: "Cancelled",
};

export function OpStatus(p: { status: OperationStatus }) {
  const tone = () =>
    p.status === "succeeded" ? "ok" : p.status === "failed" ? "bad" : p.status === "running" ? "info" : "warn";
  const icon = () =>
    p.status === "succeeded" ? (
      <IconCheck />
    ) : p.status === "failed" ? (
      <IconCross />
    ) : p.status === "running" ? (
      <IconSpinner />
    ) : (
      <IconCancel />
    );
  return (
    <span class={`badge ${tone()}`}>
      {icon()}
      {OP_LABEL[p.status]}
    </span>
  );
}

export function ProvisionerStatus(p: { status: string }) {
  const tone = () =>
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
    <span class={`badge ${tone()}`}>
      {icon()}
      {p.status}
    </span>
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

export type NoticeTone = "warn" | "bad" | "info" | "ok";

export function Notice(
  p: ParentProps<{
    tone: NoticeTone;
    role?: "alert" | "status";
    /** A name for a live region, so that it is not one of several unnamed ones. */ label?: string;
  }>,
) {
  return (
    <div class={`notice ${p.tone}`} role={p.role} aria-label={p.label}>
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
