import { createUniqueId, type JSX, type ParentProps, Show, splitProps } from "solid-js";
import { DropdownMenu } from "@kobalte/core/dropdown-menu";
import { useNavigate } from "@solidjs/router";

/**
 * A control that is off for a reason stays on the keyboard path and says why: `aria-disabled` (not `disabled`, which can
 * be neither focused nor read), the reason as its description, and a click that does nothing. These three are the one
 * way to do it for a button, a link and a menu item. (`IconButton` does the same with a tooltip.)
 */

type ButtonProps = Omit<JSX.ButtonHTMLAttributes<HTMLButtonElement>, "disabled" | "onClick">;

/**
 * A button. While `enabled` is false it is `aria-disabled`, ignores clicks and is described by `reason`. The reason is a
 * `.hint` before the button when `visible` (the place has room for it), else it is the title and a description for
 * screen readers. `describedBy` names an element of the caller's that already says it (the same words, always shown).
 */
export function ReasonButton(
  p: ParentProps<
    ButtonProps & {
      enabled: boolean;
      reason?: string;
      visible?: boolean;
      describedBy?: string;
      onClick: () => void;
    }
  >,
) {
  const why = createUniqueId();
  const [own, rest] = splitProps(p, [
    "enabled",
    "reason",
    "visible",
    "describedBy",
    "onClick",
    "class",
    "children",
    "type",
  ]);
  const reason = () => (own.enabled ? undefined : own.reason);
  return (
    <>
      <Show when={reason() && own.visible}>
        <span id={why} class="hint">
          {reason()}
        </span>
      </Show>
      <button
        {...rest}
        type={own.type ?? "button"}
        class={own.class ? `btn ${own.class}` : "btn"}
        aria-disabled={own.enabled ? undefined : "true"}
        aria-describedby={own.describedBy ?? (reason() ? why : undefined)}
        title={reason() && !own.visible ? reason() : rest.title}
        onClick={() => {
          if (own.enabled) own.onClick();
        }}
      >
        {own.children}
      </button>
      <Show when={reason() && !own.visible && !own.describedBy}>
        <span id={why} class="sr-only">
          {reason()}
        </span>
      </Show>
    </>
  );
}

/**
 * A menu item that is off for a reason: not a Kobalte `disabled` one, which the keyboard cannot reach, and the reason
 * (`.why`) is the point. Selecting an off item keeps the menu open.
 */
export function ReasonItem(
  p: ParentProps<{
    enabled: boolean;
    reason?: string;
    danger?: boolean;
    onSelect: () => void;
  }>,
) {
  return (
    <DropdownMenu.Item
      class={`menu-item ${p.danger ? "danger" : ""} ${p.enabled ? "" : "is-off"}`}
      aria-disabled={p.enabled ? undefined : "true"}
      closeOnSelect={p.enabled}
      onSelect={() => p.enabled && p.onSelect()}
    >
      <span>{p.children}</span>
      <Show when={p.reason}>
        <span class="why">{p.reason}</span>
      </Show>
    </DropdownMenu.Item>
  );
}

/**
 * A link that opens something (the terminal, the screen). It is always one element: a real link while it can open, so it
 * can go to a new tab, and the same element without an address, marked disabled, while it can't, so that it turns active
 * by itself without losing the keyboard focus and the reason stays on screen (`reason` is the whole line, shown beside it).
 */
export function ActionLink(
  p: ParentProps<{
    href: string;
    enabled: boolean;
    reason?: string;
    primary?: boolean;
    small?: boolean;
    /** The accessible name, where the text alone does not say whose it is. */
    label?: string;
    /** Called when the link is followed inside the app, so a dialog around it can close. */
    onNavigate?: () => void;
  }>,
) {
  const navigate = useNavigate();
  const why = createUniqueId();
  return (
    <span class="row-inline tight">
      <a
        class={`btn ${p.small ? "small" : ""} ${p.primary && p.enabled ? "primary" : ""}`}
        href={p.enabled ? p.href : undefined}
        role={p.enabled ? undefined : "link"}
        aria-disabled={p.enabled ? undefined : "true"}
        tabindex={p.enabled ? undefined : 0}
        aria-label={p.label}
        aria-describedby={p.enabled ? undefined : why}
        onClick={(e) => {
          if (!p.enabled) return e.preventDefault();
          // Let the browser handle new-tab clicks; stay inside the app otherwise.
          if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
          e.preventDefault();
          p.onNavigate?.();
          navigate(p.href);
        }}
        onKeyDown={(e) => {
          // A link without an address does nothing on Enter; say so rather than looking broken.
          if (!p.enabled && e.key === "Enter") e.preventDefault();
        }}
      >
        {p.children}
      </a>
      <Show when={!p.enabled && p.reason}>
        <span id={why} class="hint">
          {p.reason}
        </span>
      </Show>
    </span>
  );
}
