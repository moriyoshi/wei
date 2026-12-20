import { api } from "./client";
import { keys } from "./keys";
import { useQuery } from "./query";
import { session } from "./session";
import type { USBAttachment, USBAttachRequest, USBHostList } from "./types";

const enc = encodeURIComponent;
const base = (env: string, machine: string) => `/environments/${enc(env)}/machines/${enc(machine)}/usb`;

/**
 * The host's USB devices and the daemon's USB settings (`GET /usb`). The daemon sends no event when a device is plugged in or out, so
 * a page that shows the list for choosing asks again every few seconds (`poll`); the settings alone are asked for once. A daemon whose
 * `usb.enabled` is false answers 409 `usb_off`, and the page says so in the daemon's words.
 */
export function useHostUsb(opts: { poll?: () => boolean } = {}) {
  return useQuery(() => ({
    queryKey: keys.hostUsb,
    queryFn: ({ signal }) => api<USBHostList>("GET", "/usb", { signal }),
    staleTime: 2_000,
    retry: false,
    refetchInterval: opts.poll?.() ? 3_000 : false,
    enabled: session.auth().signedIn,
  }));
}

/** What the machine has, with `present`: whether the host has a device that matches now. */
export function useMachineUsb(env: () => string, machine: () => string) {
  return useQuery(() => ({
    queryKey: keys.machineUsb(env(), machine()),
    queryFn: ({ signal }) => api<USBAttachment[]>("GET", base(env(), machine()), { signal }),
    staleTime: 5_000,
    retry: false,
    enabled: session.auth().signedIn,
  }));
}

export const attachUsb = (env: string, machine: string, body: USBAttachRequest) =>
  api<USBAttachment>("POST", base(env, machine), { body });
export const detachUsb = (env: string, machine: string, device: string) =>
  api<unknown>("DELETE", `${base(env, machine)}/${enc(device)}`);
