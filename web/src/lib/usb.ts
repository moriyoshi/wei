import type { Machine, USBAttachment, USBHolder, USBHostDevice, USBSettings } from "../api/types";
import { plain } from "./egress";

/** A device's ids as `lsusb` shows them. */
export const usbIds = (d: { vendor_id: string; product_id: string }) => `${d.vendor_id}:${d.product_id}`;

/**
 * What a device is called: the vendor's name and the product's, from the host's USB database and the device itself (the daemon cleans them;
 * `plain` is for the same reason again). Many devices have no name: then the ids are all there is.
 */
export function usbName(d: { vendor?: string; product?: string; vendor_id: string; product_id: string }): string {
  const name = plain([d.vendor, d.product].filter(Boolean).join(" ")).trim();
  return name || `Unnamed device ${usbIds(d)}`;
}

/** The speed as the daemon gives it: 480, 12, 1.5. */
export const usbSpeed = (mbit: number | undefined) => (mbit ? `${mbit.toLocaleString("en-US")} Mbit/s` : "");

/** The classes of a device's interfaces, once each: what a person looks at to notice a storage device. */
export function usbClasses(d: USBHostDevice): string {
  return [...new Set(d.interfaces.map((i) => plain(i.class)).filter(Boolean))].join(", ");
}

/** Who has a device, in words. */
export function holderWords(h: USBHolder): string {
  if (h.machine) return `machine ${plain(h.machine)}${h.environment ? ` of environment ${plain(h.environment)}` : ""}`;
  return `the Incus instance ${plain(h.instance)}`;
}

/** Whether a device of the host is one of the machine's attachments (the same ids, and the same serial number when it has one). */
export const sameDevice = (a: USBAttachment, d: USBHostDevice) =>
  a.vendor_id === d.vendor_id && a.product_id === d.product_id && (!a.serial || a.serial === d.serial);

/**
 * Whether a device of the host can be chosen for this machine, and why not: what the daemon says is refused (a hub, a keyboard or mouse,
 * `usb.allow` and `usb.deny`: its `reason`, as it words it), and who has it already (one device, one machine; the daemon would refuse with the
 * same facts).
 */
export function choice(d: USBHostDevice, env: string, machine: string): { enabled: boolean; why?: string } {
  if (!d.attachable)
    return { enabled: false, why: `Can't be attached: ${plain(d.reason) || "the daemon refuses it"}.` };
  const mine = d.held_by.some((h) => h.machine === machine && h.environment === env);
  if (mine) return { enabled: false, why: "Already attached to this machine." };
  const other = d.held_by[0];
  if (other) return { enabled: false, why: `In use by ${holderWords(other)}. Detach it there first.` };
  return { enabled: true };
}

/**
 * Why a machine can't be given a device now, before the daemon is asked: the machine isn't made yet, or its network is isolated and the
 * daemon doesn't allow devices on isolated machines (a USB network adapter would give it a way out that egress doesn't see). The daemon is
 * the one that refuses; this says it before the press, in the daemon's own words where it has them (`usb_off` is the daemon's message).
 */
export function attachBlocker(m: Machine, settings: USBSettings | undefined): string | undefined {
  if (m.state === "not_created") return "This machine isn't made yet. Bring it up first.";
  const iso = m.isolation ?? "none";
  if (iso !== "none" && settings && !settings.allow_isolated)
    return `This machine's network is isolated (${iso}), and the daemon doesn't allow USB devices on isolated machines (usb.allow_isolated): a USB network adapter would give the machine a way out that the network rules don't see. Turn the isolation off for this machine to attach a device.`;
  return undefined;
}
