import type { TailnetFunnelAsk, TailnetFunnelRule, TailnetOverview } from "../api/types";
import { plain } from "./egress";
import { count } from "./words";

/** The ports Funnel serves (api.FunnelPublicPorts): one public port reaches one port of the machine. */
export const FUNNEL_PUBLIC_PORTS = [443, 8443, 10000] as const;

/** The sentence every place that offers to open a rule says, word for word (api.FunnelNotice). */
export const FUNNEL_NOTICE =
  "Anyone on the internet can reach this service. Nothing on this computer or in the tailnet's rules asks them who they are.";

/** Whether what a person typed is the public address: case and one trailing slash do not matter, nothing else (api.SameFunnelURL). */
export function sameFunnelUrl(typed: string, want: string | undefined): boolean {
  const norm = (s: string) => s.trim().toLowerCase().replace(/\/$/, "");
  return !!want && norm(typed) !== "" && norm(typed) === norm(want);
}

export type PublicMachine = { env: string; machine: string; rules: TailnetFunnelRule[] };

/** The machines that something is public on, with what is, from the stream's overview. */
export function publicMachines(o: TailnetOverview | undefined): PublicMachine[] {
  return (o?.machines ?? [])
    .filter((m) => (m.funnel?.length ?? 0) > 0)
    .map((m) => ({ env: m.environment, machine: m.machine, rules: m.funnel! }));
}

/** What the Vagrantfiles ask for and nobody has answered: those wait for a person. */
export const waitingFunnelAsks = (o: TailnetOverview | undefined): TailnetFunnelAsk[] =>
  (o?.funnel_requests ?? []).filter((a) => a.state === "pending");

export const funnelAskKey = (a: Pick<TailnetFunnelAsk, "environment" | "machine" | "public_port" | "machine_port">) =>
  `funnel:${a.environment}/${a.machine}:${a.public_port}>${a.machine_port}`;

export const funnelAskAnnouncement = (a: TailnetFunnelAsk, waiting: number): string =>
  `${plain(a.machine)} asks to make its port ${a.machine_port} public on the internet. ${count(waiting, "request")} waiting.`;

export const FUNNEL_STATE_WORDS: Record<string, string> = {
  pending: "Starting",
  up: "Public",
  error: "Not served",
  halted: "Machine not running",
};

/** The address of a rule without its trailing slash, as a person reads it. */
export const shownUrl = (url: string | undefined): string => (url ?? "").replace(/\/$/, "");

export function publicSummary(l: PublicMachine[]): string {
  const n = l.reduce((a, m) => a + m.rules.length, 0);
  return `${count(n, "service")} on ${count(l.length, "machine")} ${n === 1 ? "is" : "are"} public on the internet`;
}
