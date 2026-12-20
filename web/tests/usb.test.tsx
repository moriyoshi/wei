import { createSignal } from "solid-js";
import { beforeEach, describe, expect, it } from "vitest";
import { screen, waitFor, within } from "@solidjs/testing-library";
import userEvent from "@testing-library/user-event";
import { UsbSection } from "../src/pages/machine/UsbSection";
import type { Environment, Machine, USBAttachment, USBHostDevice, USBSettings } from "../src/api/types";
import { actionWords, KIND_CHOICES } from "../src/lib/changes";
import { attachBlocker, choice, usbName } from "../src/lib/usb";
import { fail, renderApp, serverReady, signIn, stubApi, sync } from "./helpers";

const T = "2026-01-01T00:00:00Z";
const machine = (o: Partial<Machine> = {}): Machine => ({
  name: "web",
  state: "running",
  type: "container",
  box: "b",
  autostart: true,
  orphaned: false,
  spec_pending: false,
  instance: "shop-web",
  ...o,
});
const env = (m: Machine): Environment => ({
  name: "shop",
  project_path: "/p",
  spec_updated_at: T,
  host_steps: false,
  machines: [m],
});
const settings = (o: Partial<USBSettings> = {}): USBSettings => ({
  enabled: true,
  spec: "refuse",
  allow_isolated: false,
  allow: [],
  deny: [],
  ...o,
});
const dev = (id: string, o: Partial<USBHostDevice> = {}): USBHostDevice => {
  const [bus, address] = id.split("-").map(Number) as [number, number];
  return {
    id,
    bus,
    address,
    vendor_id: "10c4",
    product_id: "ea60",
    vendor: "Silicon Labs",
    product: "CP210x UART Bridge",
    speed_mbit: 12,
    interfaces: [{ class: "Vendor Specific", class_id: 255, subclass_id: 0 }],
    attachable: true,
    held_by: [],
    ...o,
  };
};
const att = (o: Partial<USBAttachment> = {}): USBAttachment => ({
  id: "10c4-ea60-aaaaaa",
  vendor_id: "10c4",
  product_id: "ea60",
  vendor: "Silicon Labs",
  product: "CP210x UART Bridge",
  by: "person",
  at: T,
  ...o,
});
const HOST = [
  dev("1-2", { serial: "0001" }),
  dev("1-3", {
    vendor_id: "0483",
    product_id: "df11",
    vendor: "STMicroelectronics",
    product: "STM Device in DFU Mode",
  }),
  dev("1-5", {
    vendor_id: "05e3",
    product_id: "0610",
    product: "Hub",
    vendor: undefined,
    attachable: false,
    reason: "a USB hub",
  }),
  dev("2-1", {
    vendor_id: "18d1",
    product_id: "4ee7",
    product: "Phone",
    vendor: undefined,
    held_by: [{ environment: "shop", machine: "db" }],
  }),
  dev("2-2", {
    vendor_id: "0403",
    product_id: "6001",
    product: "FT232",
    vendor: undefined,
    held_by: [{ instance: "other" }],
  }),
];

const hostHandler =
  (devices = HOST, s = settings()) =>
  (u: string, i: RequestInit) =>
    u === "/wei/1.0/usb" && (i.method ?? "GET") === "GET" ? sync({ devices, settings: s }) : undefined;
const mineHandler = (list: (USBAttachment & { present?: boolean })[]) => (u: string, i: RequestInit) =>
  u === "/wei/1.0/environments/shop/machines/web/usb" && (i.method ?? "GET") === "GET" ? sync(list) : undefined;
const bodyOf = (c?: { init: RequestInit }) => JSON.parse(c!.init.body as string);

beforeEach(async () => {
  await signIn();
});

describe("a machine's USB devices", () => {
  it("says there are none, and offers to attach", async () => {
    stubApi(serverReady, hostHandler(), mineHandler([]));
    const m = machine();
    renderApp(() => <UsbSection env={env(m)} m={m} />);
    expect(await screen.findByTestId("usb-none")).toBeTruthy();
    const b = screen.getByRole("button", { name: "Attach a device..." });
    expect(b.getAttribute("aria-disabled")).toBeNull();
    expect(screen.queryByTestId("usb-why")).toBeNull();
  });

  it("lists what the machine has, by name, ids and serial number, with whether the computer has it now", async () => {
    stubApi(
      serverReady,
      hostHandler(),
      mineHandler([
        { ...att({ serial: "0001" }), present: true },
        {
          ...att({
            id: "0483-df11-bbbbbb",
            vendor_id: "0483",
            product_id: "df11",
            vendor: "ST",
            product: "DFU",
            by: "vagrantfile",
          }),
          present: false,
        },
      ]),
    );
    const m = machine({
      usb: [
        att({ serial: "0001" }),
        att({
          id: "0483-df11-bbbbbb",
          vendor_id: "0483",
          product_id: "df11",
          vendor: "ST",
          product: "DFU",
          by: "vagrantfile",
        }),
      ],
    });
    renderApp(() => <UsbSection env={env(m)} m={m} />);
    const a = await screen.findByTestId("usb-10c4-ea60-aaaaaa");
    expect(a.textContent).toContain("Silicon Labs CP210x UART Bridge");
    expect(a.textContent).toContain("10c4:ea60");
    expect(a.textContent).toContain("0001");
    await waitFor(() => expect(a.textContent).toContain("Yes"));
    const b = screen.getByTestId("usb-0483-df11-bbbbbb");
    await waitFor(() => expect(b.textContent).toContain("Not now"));
    expect(b.textContent).toContain("By the Vagrantfile");
  });

  it("names a device that has no name by its ids, and cleans a hostile name", () => {
    expect(usbName({ vendor_id: "dead", product_id: "beef" })).toBe("Unnamed device dead:beef");
    expect(usbName({ vendor: "A‮B", product: "C\u0000", vendor_id: "1", product_id: "2" })).toBe("A�B C�");
  });

  it("chooses from the computer's devices: a hub and a device in use are listed with the reason and can't be chosen", async () => {
    stubApi(serverReady, hostHandler(), mineHandler([]));
    const m = machine();
    renderApp(() => <UsbSection env={env(m)} m={m} />);
    await userEvent.click(await screen.findByRole("button", { name: "Attach a device..." }));
    const d = await screen.findByRole("dialog", { name: "Attach a USB device to web" });
    const hub = await within(d).findByTestId("usb-device-1-5");
    expect(hub.textContent).toContain("Can't be attached: a USB hub.");
    expect((within(hub).getByRole("radio") as HTMLInputElement).disabled).toBe(true);
    const phone = within(d).getByTestId("usb-device-2-1");
    expect(phone.textContent).toContain("In use by machine db of environment shop. Detach it there first.");
    expect(within(d).getByTestId("usb-device-2-2").textContent).toContain("In use by the Incus instance other.");
    // the serial number and the port are shown, the Attach button waits for a choice
    expect(within(d).getByTestId("usb-device-1-2").textContent).toContain("serial number 0001");
    expect((within(d).getByRole("button", { name: "Attach" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("attaches the chosen device with its ids, closes, and asks for the machine's devices again", async () => {
    const calls = stubApi(serverReady, hostHandler(), mineHandler([]), (u, i) =>
      u.endsWith("/machines/web/usb") && i.method === "POST" ? sync({ ...att(), present: true }, 201) : undefined,
    );
    const m = machine();
    renderApp(() => <UsbSection env={env(m)} m={m} />);
    await userEvent.click(await screen.findByRole("button", { name: "Attach a device..." }));
    const d = await screen.findByRole("dialog", { name: "Attach a USB device to web" });
    await userEvent.click(within(await within(d).findByTestId("usb-device-1-3")).getByRole("radio"));
    await userEvent.click(within(d).getByRole("button", { name: "Attach" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    const post = calls.find((c) => c.init.method === "POST")!;
    expect(bodyOf(post)).toEqual({ device: "1-3", vendor_id: "0483", product_id: "df11" });
    expect(
      calls.filter((c) => c.url.endsWith("/machines/web/usb") && (c.init.method ?? "GET") === "GET").length,
    ).toBeGreaterThan(1);
  });

  it("shows the daemon's refusal in its own words and asks for the host's list again", async () => {
    const calls = stubApi(serverReady, hostHandler(), mineHandler([]), (u, i) =>
      u.endsWith("/machines/web/usb") && i.method === "POST"
        ? fail(
            409,
            "the device 1-3 is STM Device in DFU Mode now, not 0483:df11: it was plugged in again; look at the list again",
            {
              code: "usb_device_changed",
            },
          )
        : undefined,
    );
    const m = machine();
    renderApp(() => <UsbSection env={env(m)} m={m} />);
    await userEvent.click(await screen.findByRole("button", { name: "Attach a device..." }));
    const d = await screen.findByRole("dialog", { name: "Attach a USB device to web" });
    await userEvent.click(within(await within(d).findByTestId("usb-device-1-3")).getByRole("radio"));
    const before = calls.filter((c) => c.url === "/wei/1.0/usb").length;
    await userEvent.click(within(d).getByRole("button", { name: "Attach" }));
    expect((await within(d).findByRole("alert")).textContent).toContain(
      "it was plugged in again; look at the list again",
    );
    await waitFor(() => expect(calls.filter((c) => c.url === "/wei/1.0/usb").length).toBeGreaterThan(before));
    // the dialog stays open, with the form
    expect(within(d).getByRole("button", { name: "Attach" })).toBeTruthy();
  });

  it("says in the daemon's words that USB is off, and keeps Attach off with that reason", async () => {
    const text = "USB devices are turned off in this daemon's configuration (usb.enabled)";
    stubApi(
      serverReady,
      (u) => (u === "/wei/1.0/usb" ? fail(409, text, { code: "usb_off" }) : undefined),
      mineHandler([]),
    );
    const m = machine();
    renderApp(() => <UsbSection env={env(m)} m={m} />);
    expect((await screen.findByTestId("usb-why")).textContent).toBe(text);
    const b = screen.getByRole("button", { name: "Attach a device..." });
    expect(b.getAttribute("aria-disabled")).toBe("true");
    expect(b.getAttribute("title")).toBe(text);
    expect(b.getAttribute("aria-describedby")).toBe(screen.getByTestId("usb-why").id);
  });

  it("explains before the press that an isolated machine or one that is not made yet takes no device", async () => {
    stubApi(serverReady, hostHandler(HOST, settings({ allow_isolated: false })), mineHandler([]));
    const m = machine({ isolation: "peers" });
    const r = renderApp(() => <UsbSection env={env(m)} m={m} />);
    expect((await screen.findByTestId("usb-why")).textContent).toContain("isolated (peers)");
    expect(screen.getByTestId("usb-why").textContent).toContain("usb.allow_isolated");
    expect(screen.getByRole("button", { name: "Attach a device..." }).getAttribute("aria-disabled")).toBe("true");
    r.unmount();
    // allowed by the daemon: no note
    stubApi(serverReady, hostHandler(HOST, settings({ allow_isolated: true })), mineHandler([]));
    renderApp(() => <UsbSection env={env(m)} m={m} />);
    await screen.findByTestId("usb-none");
    await waitFor(() => expect(screen.queryByTestId("usb-why")).toBeNull());
  });

  it("detaches after asking, and says when a Vagrantfile attached the device", async () => {
    const calls = stubApi(
      serverReady,
      hostHandler(),
      mineHandler([{ ...att({ by: "vagrantfile" }), present: true }]),
      (u, i) => (u.includes("/machines/web/usb/") && i.method === "DELETE" ? sync({}) : undefined),
    );
    const m = machine({ usb: [att({ by: "vagrantfile" })] });
    renderApp(() => <UsbSection env={env(m)} m={m} />);
    await userEvent.click(await screen.findByRole("button", { name: "Detach Silicon Labs CP210x UART Bridge" }));
    const d = await screen.findByRole("dialog");
    expect(d.textContent).toContain("goes back to this computer");
    expect(d.textContent).toContain("The Vagrantfile attached it");
    await userEvent.click(within(d).getByRole("button", { name: "Detach" }));
    await waitFor(() => expect(calls.some((c) => c.init.method === "DELETE")).toBe(true));
    expect(calls.find((c) => c.init.method === "DELETE")!.url).toBe(
      "/wei/1.0/environments/shop/machines/web/usb/10c4-ea60-aaaaaa",
    );
  });

  it("follows what the machine has when the state stream changes it", async () => {
    const calls = stubApi(serverReady, hostHandler(), mineHandler([]));
    const [m, setM] = createSignal(machine());
    renderApp(() => <UsbSection env={env(m())} m={m()} />);
    await screen.findByTestId("usb-none");
    // let the first requests finish, or the change would only cancel them
    await waitFor(() => expect(calls.some((c) => c.url === "/wei/1.0/usb")).toBe(true));
    await new Promise((r) => setTimeout(r, 50));
    const before = calls.filter((c) => c.url.endsWith("/machines/web/usb")).length;
    setM(machine({ usb: [att()] }));
    expect(await screen.findByTestId("usb-10c4-ea60-aaaaaa")).toBeTruthy();
    await waitFor(() =>
      expect(calls.filter((c) => c.url.endsWith("/machines/web/usb")).length).toBeGreaterThan(before),
    );
    setM(machine());
    await screen.findByTestId("usb-none");
  });
});

describe("the rules a device is chosen by", () => {
  it("separates what the daemon refuses from who has the device", () => {
    expect(choice(dev("1-5", { attachable: false, reason: "a USB hub" }), "shop", "web")).toEqual({
      enabled: false,
      why: "Can't be attached: a USB hub.",
    });
    expect(choice(dev("1-2", { held_by: [{ environment: "shop", machine: "web" }] }), "shop", "web").why).toBe(
      "Already attached to this machine.",
    );
    expect(choice(dev("1-2", { held_by: [{ environment: "lab", machine: "web" }] }), "shop", "web").why).toContain(
      "machine web of environment lab",
    );
    expect(choice(dev("1-2"), "shop", "web")).toEqual({ enabled: true });
  });

  it("explains a machine that is not made yet, and one that is isolated while the daemon allows no device on it", () => {
    expect(attachBlocker(machine({ state: "not_created" }), settings())).toContain("isn't made yet");
    expect(attachBlocker(machine({ isolation: "alone" }), settings())).toContain("isolated (alone)");
    expect(attachBlocker(machine({ isolation: "alone" }), settings({ allow_isolated: true }))).toBeUndefined();
    expect(attachBlocker(machine({ isolation: "none" }), settings())).toBeUndefined();
    // the settings are not known yet: nothing is said that may be wrong
    expect(attachBlocker(machine({ isolation: "alone" }), undefined)).toBeUndefined();
  });

  it("words the change log's USB lines and lets people filter by them", () => {
    expect(KIND_CHOICES.some(([k]) => k === "usb")).toBe(true);
    const e = (action: string) =>
      ({ id: "1", time: T, kind: "usb", action, by: "person", by_class: "person", outcome: "ok" }) as never;
    expect(actionWords(e("attach"))).toBe("USB device attached to a machine");
    expect(actionWords(e("refused"))).toBe("USB device attach refused");
    expect(actionWords(e("whatever"))).toBe("USB device whatever");
  });
});
