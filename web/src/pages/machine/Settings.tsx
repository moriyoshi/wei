import type { Environment, Machine } from "../../api/types";
import { MachineCertificates } from "../../components/EnvCertsInternal";
import { IntrospectionSection } from "./IntrospectionSection";
import { SshAgentSection } from "./SshAgentSection";
import { TailnetSection } from "./TailnetSection";
import { UsbSection } from "./UsbSection";
import { VolumesSection } from "./VolumesSection";

/**
 * The machine's live settings (Tailnet, SSH agent, Introspection, Volumes, USB devices): switches and forms that act on the running machine at once. Each
 * owns its queries, so none waits for anything else on the page. The read-only spec is in the Overview.
 */
export function Settings(p: { env: Environment; m: Machine }) {
  return (
    <div class="stack">
      <p class="hint">
        These act on the running machine at once. A setting made here wins over the Vagrantfile's until it is reset. The
        Vagrantfile's own settings are in the spec, on the Overview.
      </p>
      <TailnetSection env={p.env} m={p.m} />
      <SshAgentSection env={p.env} m={p.m} />
      <IntrospectionSection env={p.env} m={p.m} />
      <VolumesSection env={p.env} m={p.m} />
      <MachineCertificates env={p.env.name} machine={p.m.name} />
      <UsbSection env={p.env} m={p.m} />
    </div>
  );
}
