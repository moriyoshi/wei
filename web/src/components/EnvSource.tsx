import { Show } from "solid-js";
import { IconBox, IconClock, IconFile, IconFolder, IconSend } from "./icons";
import { Time } from "./ui";
import type { Environment } from "../api/types";

/** Where an environment comes from: its project folder, or the box it was launched from. */
export function EnvSource(p: { env: Pick<Environment, "project_path" | "launched_from"> }) {
  return (
    <Show
      when={p.env.project_path}
      fallback={
        <span>
          Launched from <span class="mono">{p.env.launched_from ?? "a box"}</span>
        </span>
      }
    >
      <span class="mono">{p.env.project_path}</span>
    </Show>
  );
}

/** A larger icon that says at a glance whether the environment comes from a Vagrantfile (it has a project folder) or was launched from a box. */
export function EnvKind(p: { env: Pick<Environment, "project_path"> }) {
  const label = () => (p.env.project_path ? "From a Vagrantfile" : "Launched from a box");
  return (
    <span
      class="env-kind"
      role="img"
      aria-label={label()}
      title={label()}
      data-kind={p.env.project_path ? "vagrantfile" : "box"}
    >
      <Show when={p.env.project_path} fallback={<IconBox size={22} />}>
        <IconFile size={22} />
      </Show>
    </span>
  );
}

/**
 * Where an environment comes from and when, as small icons with the figures: the words are for a screen reader and the tooltip.
 * A project: its folder and when its spec was last sent. A launched one: its box or image and when it was launched.
 */
export function EnvMeta(p: { env: Pick<Environment, "project_path" | "launched_from" | "spec_updated_at"> }) {
  return (
    <>
      <Show
        when={p.env.project_path}
        fallback={
          <span
            class="env-meta env-meta-src"
            title={`Launched from ${p.env.launched_from ?? "a box"}`}
            data-testid="env-source"
          >
            <IconBox size={14} />
            <span class="sr-only">Launched from </span>
            <span class="mono truncate-1">{p.env.launched_from ?? "a box"}</span>
          </span>
        }
      >
        <span class="env-meta env-meta-src" title={`Project folder ${p.env.project_path}`} data-testid="env-source">
          <IconFolder size={14} />
          <span class="sr-only">Project folder </span>
          <span class="mono truncate-1">{p.env.project_path}</span>
        </span>
      </Show>
      <span class="env-meta" data-testid="env-when">
        <Show
          when={p.env.project_path}
          fallback={
            <>
              <IconClock size={14} />
              <span class="sr-only">Launched </span>
            </>
          }
        >
          <IconSend size={14} />
          <span class="sr-only">Spec last </span>sent{" "}
        </Show>
        <Time iso={p.env.spec_updated_at} />
      </span>
    </>
  );
}
