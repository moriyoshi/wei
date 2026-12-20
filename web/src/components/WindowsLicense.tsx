import { Show } from "solid-js";
import type { Machine } from "../api/types";
import { count } from "../lib/words";
import { IconExternal, IconWarn } from "./icons";

type License = NonNullable<Machine["windows_license"]>;

/** Microsoft's own pages, with no language in the path: microsoft.com sends a person to their own. */
export const BUY_SERVER_URL = "https://www.microsoft.com/windows-server/pricing";
export const BUY_CLIENT_URL = "https://www.microsoft.com/windows/get-windows-11";

/** Under this many days the evaluation is shown as a warning. */
export const LICENSE_WARN_DAYS = 14;

/** The license of a machine, if it is a Windows evaluation (the only one that has something to say or to buy). */
export function evaluationOf(m: Pick<Machine, "windows_license">): License | undefined {
  const l = m.windows_license;
  return l && l.evaluation ? l : undefined;
}

/** "Evaluation, 12 days left", "Evaluation expired", or just "Evaluation" when the guest could not say when it ends. */
export function licenseText(l: License): string {
  if (!l.evaluation) return "";
  if (l.expired) return "Evaluation expired";
  const d = l.days_left;
  if (d === undefined) return "Evaluation";
  if (d === 0) return "Evaluation, less than a day left";
  return `Evaluation, ${count(d, "day")} left`;
}

/** Whether the evaluation is near its end (or over): the line turns to a warning. */
export function licenseIsUrgent(l: License): boolean {
  return !!l.expired || (l.days_left !== undefined && l.days_left < LICENSE_WARN_DAYS);
}

/** Where to buy: Microsoft's Windows Server page for a Server edition, Windows' own for a client one. */
export function buyUrl(l: License): string {
  return l.server ? BUY_SERVER_URL : BUY_CLIENT_URL;
}

/** The accessible name of the button. */
export function buyLabel(l: License): string {
  return `Buy a ${l.server ? "Windows Server" : "Windows"} license (opens microsoft.com)`;
}

/** "Buy a license": a plain link to Microsoft in a new tab. Nothing is sent to Microsoft from here. */
export function BuyLicenseButton(p: { license: License; small?: boolean }) {
  return (
    <a
      class={`btn buy-license ${p.small ? "small" : ""}`}
      data-testid="buy-license"
      href={buyUrl(p.license)}
      target="_blank"
      rel="noopener noreferrer"
      aria-label={buyLabel(p.license)}
      title="Opens microsoft.com in a new tab. To use the license afterwards, convert the edition (see the Windows page of the manual)."
    >
      Buy a license <IconExternal size={12} />
    </a>
  );
}

/** The one line of a machine pane's warning row: the evaluation and how long it has left, with the button where it is not in the header. */
export function LicenseLine(p: { m: Machine; button?: boolean }) {
  return (
    <Show when={evaluationOf(p.m)}>
      {(l) => (
        <span
          class={licenseIsUrgent(l()) ? "note-warn license-line" : "note-info license-line"}
          data-testid="license-line"
          data-urgent={licenseIsUrgent(l())}
        >
          <Show when={licenseIsUrgent(l())}>
            <IconWarn size={14} />{" "}
          </Show>
          <span>{licenseText(l())}</span>
          <Show when={p.button}>
            {" "}
            <BuyLicenseButton license={l()} small />
          </Show>
        </span>
      )}
    </Show>
  );
}
