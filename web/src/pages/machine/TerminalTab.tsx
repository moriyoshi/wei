import { lazy, Show, Suspense } from "solid-js";
import { useRuleContext, useScreens } from "../../api/queries";
import type { Environment, Machine } from "../../api/types";
import { TerminalHint } from "../../components/screen/DesktopNotes";
import { TerminalAgentNote } from "../../components/TerminalAgentNote";
import { Empty, Loading } from "../../components/ui";
import { desktopEnabled } from "../../lib/screen";
import { machineActions } from "../../lib/rules";

const TerminalView = lazy(() => import("../../components/TerminalView"));

export function TerminalTab(p: { env: Environment; m: Machine; active: boolean }) {
  const ctx = useRuleContext();
  const a = () => machineActions(p.m, ctx()).terminal;
  // Whether programs started here appear on the desktop is worth saying where people type the commands.
  const screens = useScreens(
    () => p.env.name,
    () => p.m.name,
    { enabled: () => p.m.state === "running", state: () => p.m.state },
  );
  const desktop = () => screens.data?.find((s) => s.kind === "desktop");
  const desktopOn = () => desktopEnabled(desktop());
  return (
    <Show
      when={a().enabled}
      fallback={
        <Empty title="The terminal isn't available yet">
          <p>
            {a().reason}{" "}
            {p.m.state === "running"
              ? "It opens here as soon as the agent is ready."
              : "Start the machine and it opens here."}
          </p>
        </Empty>
      }
    >
      <Show when={desktopOn()}>
        <div class="above">
          <TerminalHint script={desktop()?.profile_script} />
        </div>
      </Show>
      <TerminalAgentNote env={p.env.name} machine={p.m.name} />
      <Suspense fallback={<Loading what="the terminal" />}>
        <TerminalView env={p.env.name} machine={p.m.name} active={p.active} />
      </Suspense>
    </Show>
  );
}
