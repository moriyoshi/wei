import { createUniqueId, type JSX, Show } from "solid-js";
import { Tooltip } from "@kobalte/core/tooltip";

/**
 * A square button with only an icon. Its name is `label` (for assistive technology and the tooltip, which shows on hover
 * and on keyboard focus). A button that can't be used stays on the keyboard path, marked `aria-disabled`, and says why
 * in the tooltip and to assistive technology: a `disabled` one can be neither focused nor read.
 */
export function IconButton(p: {
  label: string;
  /** Why it can't be used now (only shown when `disabled`). */
  reason?: string;
  disabled?: boolean;
  danger?: boolean;
  onClick: () => void;
  children: JSX.Element;
}) {
  const why = createUniqueId();
  const reason = () => (p.disabled ? p.reason : undefined);
  return (
    <Tooltip placement="top" openDelay={200} closeDelay={0} gutter={6}>
      <Tooltip.Trigger
        as="button"
        type="button"
        class={`btn icon ${p.danger ? "danger" : ""}`}
        aria-label={p.label}
        aria-disabled={p.disabled ? "true" : undefined}
        aria-describedby={reason() ? why : undefined}
        onClick={() => {
          if (!p.disabled) p.onClick();
        }}
      >
        {p.children}
      </Tooltip.Trigger>
      <Show when={reason()}>
        <span id={why} class="sr-only">
          {reason()}
        </span>
      </Show>
      <Tooltip.Portal>
        <Tooltip.Content class="tip">{reason() ? `${p.label}: ${reason()}` : p.label}</Tooltip.Content>
      </Tooltip.Portal>
    </Tooltip>
  );
}
