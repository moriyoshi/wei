import { type JSX, Show } from "solid-js";
import { A } from "@solidjs/router";
import { useIntrospection } from "../../api/introspection";
import { useSSHAgent, useMachineSSHAgent } from "../../api/sshagent";
import { memberOf, STATE_TEXT, STATE_TONE, useTailnet } from "../../api/tailnet";
import type { Environment, Machine } from "../../api/types";
import { endpointWords } from "../../lib/introspection";
import { agentReach, reachLabel, reachWords, waitingSignatures } from "../../lib/sshagent";
import { Badge, OnOff } from "../../components/ui";
import { count } from "../../lib/words";

/** One row of the status list: the feature, whether it is on, what else is to be said (`children`), and the way to its section. */
function SettingsRow(p: {
  term: string;
  testid: string;
  to: string;
  on: boolean;
  known: boolean;
  failed: boolean;
  children?: JSX.Element;
}) {
  return (
    <>
      <dt>{p.term}</dt>
      <dd data-testid={p.testid}>
        <OnOff on={p.on} known={p.known} failed={p.failed} />
        {p.children}{" "}
        <A class="hint" href={p.to} aria-label={`${p.term} settings`}>
          Settings
        </A>
      </dd>
    </>
  );
}

/**
 * Three rows (and a fourth, USB, while the machine has a device) for the status list of the Overview: whether the machine is on the tailnet, whether it gets the person's SSH agent, and
 * whether its AI agent has the endpoint for the host's tools. Only a read-out, with a word of state where the daemon has one (what waits
 * for a person, what is not supported); the switches and forms are in the Settings tab, and each row links to its section there.
 * Each follows what the section follows: the tailnet, SSH agent and introspection events of the state stream.
 */
export function LiveSummary(p: { env: Environment; m: Machine }) {
  const to = (id: string) =>
    `/environments/${encodeURIComponent(p.env.name)}/machines/${encodeURIComponent(p.m.name)}/settings#${id}`;

  const tail = useTailnet();
  const member = () => memberOf(tail.data, p.env.name, p.m.name);

  const ssh = useSSHAgent();
  const sshM = useMachineSSHAgent(
    () => p.env.name,
    () => p.m.name,
  );
  const sshOff = () => ssh.data?.enabled === false;
  const waiting = () =>
    sshOff()
      ? 0
      : waitingSignatures(ssh.data?.pending).filter((x) => x.environment === p.env.name && x.machine === p.m.name)
          .length;

  const reach = () => (sshOff() ? undefined : agentReach(sshM.data, ssh.data?.global.message));

  const intro = useIntrospection();
  const line = () => intro.data?.machines.find((x) => x.environment === p.env.name && x.machine === p.m.name);
  const introOff = () => intro.data?.enabled === false;
  const introOn = () => !introOff() && !!line()?.endpoint.on;
  const endpoint = () => endpointWords(line()?.endpoint.state);

  return (
    <>
      <SettingsRow
        term="Tailnet"
        testid="ov-tailnet"
        to={to("tailnet")}
        on={!!member()?.enabled}
        known={!!tail.data}
        failed={tail.isError}
      >
        <Show when={member()?.enabled}>
          {" "}
          <Badge tone={STATE_TONE[member()!.state]}>{STATE_TEXT[member()!.state]}</Badge>
        </Show>
      </SettingsRow>
      <SettingsRow
        term="SSH agent"
        testid="ov-ssh-agent"
        to={to("ssh-agent")}
        on={!!sshM.data?.policy.enabled && !sshOff()}
        known={!!sshM.data || sshOff()}
        failed={sshM.isError}
      >
        <Show when={sshOff()}>
          {" "}
          <span class="muted">turned off in the daemon</span>
        </Show>
        <Show when={reachLabel(reach())}>
          {" "}
          <Badge tone="warn" data-testid="ov-ssh-agent-reach" title={reachWords(reach())}>
            {reachLabel(reach())}
          </Badge>
        </Show>
        <Show when={waiting() > 0}>
          {" "}
          <Badge tone="warn">{waiting()} waiting</Badge>
        </Show>
      </SettingsRow>
      <SettingsRow
        term="Introspection"
        testid="ov-introspection"
        to={to("introspection")}
        on={introOn()}
        known={!!intro.data}
        failed={intro.isError}
      >
        <Show when={introOff()}>
          {" "}
          <span class="muted">turned off in the daemon</span>
        </Show>
        <Show when={introOn() && line()!.endpoint.state !== "connected"}>
          {" "}
          <Badge tone={endpoint().tone} title={endpoint().what}>
            {endpoint().label}
          </Badge>
        </Show>
        <Show when={!introOff() && (line()?.proposals ?? 0) > 0}>
          {" "}
          <Badge tone="warn">{line()!.proposals} waiting</Badge>
        </Show>
      </SettingsRow>
      {/* Devices of the host that the machine has: the state stream says so, and the section of the Settings tab is where they are changed. */}
      <Show when={p.m.usb?.length}>
        <dt>USB</dt>
        <dd data-testid="ov-usb">
          {count(p.m.usb!.length, "device")} attached{" "}
          <A class="hint" href={to("usb")} aria-label="USB settings">
            Settings
          </A>
        </dd>
      </Show>
    </>
  );
}
