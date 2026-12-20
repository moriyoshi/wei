import { type JSX, Show } from "solid-js";
import { Accordion } from "./Accordion";

/**
 * A card for one feature that is switched on or off for a machine (Logs, Telemetry, Tailnet, SSH agent, Introspection): the
 * heading, the switch (`role="switch"`: knob, its name, the word on or off), where the setting came from, and whatever else
 * belongs in the head (a state badge, a Settings button, "Use the Vagrantfile's"); then a body of panes the page lays out.
 *
 * The switch has the name of the feature in the heading, so by default the name is for screen readers only (`showLabel`
 * writes it out, when the heading does not say what the switch is for). While `ready` is false the head shows `fallback`
 * (a loading or an error line) in place of the switch.
 *
 * Inside the body, use `.well` for a box of settings, `FeatureExplain` for the sentence that says what switching on does
 * (the switch is described by it), `.note` for a state line, and `.disclosure` for details.
 */
export function FeatureSwitch(p: {
  /** The heading's id. */
  id: string;
  title: string;
  /** The section's own id (a place to link to), when it has one. */
  sectionId?: string;
  /** More classes of the section (`anchor-section`, or the tab's own). */
  class?: string;
  ready: boolean;
  fallback?: JSX.Element;
  /** The switch's name. */
  label: string;
  showLabel?: boolean;
  on: boolean;
  disabled?: boolean;
  /** The ids of what explains the switch, separated by a space. */
  describedBy?: string;
  onToggle: () => void;
  /** Where the setting came from: "Set by a person", "Set by the project", ... */
  origin: string;
  originTestId: string;
  /** What else goes in the head, after the origin. */
  actions?: JSX.Element;
  children: JSX.Element;
}) {
  return (
    <section class={["card", p.class].filter(Boolean).join(" ")} aria-labelledby={p.id} id={p.sectionId}>
      <header class="card-head pane-head">
        <h2 id={p.id} class="group-title">
          {p.title}
        </h2>
        <Show when={p.ready} fallback={p.fallback}>
          <button
            type="button"
            role="switch"
            class="switch"
            aria-checked={p.on}
            aria-describedby={p.describedBy}
            disabled={p.disabled}
            onClick={() => p.onToggle()}
          >
            <span class="switch-knob" aria-hidden="true" />
            <span classList={{ "sr-only": !p.showLabel }}>{p.label}</span>
            <span class="switch-state" aria-hidden="true">
              {p.on ? "on" : "off"}
            </span>
          </button>
          <span class="pane-origin hint" data-testid={p.originTestId}>
            {p.origin}
          </span>
          {p.actions}
        </Show>
      </header>
      <div class="card-body pane-body stack">{p.children}</div>
    </section>
  );
}

/** The sentence under a feature's switch that says what switching it on does; `id` is what the switch is described by. */
export function FeatureExplain(p: { id: string; children: JSX.Element }) {
  return (
    <p id={p.id} class="hint lead">
      {p.children}
    </p>
  );
}

/**
 * The settings of a feature, folded: an `Accordion` in a box whose body is the well (`children`). The page owns whether it is open (it
 * is open while the feature is off).
 */
export function SettingsAccordion(p: { id: string; open: boolean; onToggle: () => void; children: JSX.Element }) {
  return (
    <Accordion label="Settings" id={p.id} open={p.open} onToggle={p.onToggle} keepMounted bodyClass="well">
      {p.children}
    </Accordion>
  );
}
